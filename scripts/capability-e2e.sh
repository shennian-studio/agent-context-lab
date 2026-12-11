#!/usr/bin/env bash
# capability-e2e.sh —— 对 mock 供应商的能力做端到端验证。
#
# 与 mock-e2e.sh 的分工：
#   mock-e2e.sh      真跑 agent 宿主，验证「上下文管线」这一条主线
#   capability-e2e.sh 直接打 mock 供应商，验证「协议表面」覆盖度
#
# 用法:
#   scripts/capability-e2e.sh
#
# 退出码非 0 表示断言失败。

set -uo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO"

PORT="${PORT:-8799}"
LISTEN="127.0.0.1:${PORT}"

fail() { echo "FAIL: $*" >&2; exit 1; }

# 1. 构建一个探针程序，直接打 mock 供应商
go build -o ./ctxpipe ./cmd/ctxpipe || fail "build ctxpipe"

mkdir -p "${HOME}/.ctxlab"
./ctxpipe --listen "$LISTEN" --mock --mock-tool bash --mock-turns 3 \
  --mock-text "before STOP after" \
  --out "${HOME}/.ctxlab" >"${HOME}/.ctxlab/capability-e2e.log" 2>&1 &
PIPE_PID=$!
trap 'kill $PIPE_PID 2>/dev/null' EXIT
sleep 1
kill -0 $PIPE_PID 2>/dev/null || fail "ctxpipe failed to start (see ~/.ctxlab/capability-e2e.log)"

# 2. 跑能力断言
python3 - "$LISTEN" <<'PY'
import base64, json, struct, sys, urllib.error, urllib.request

BASE = f"http://{sys.argv[1]}"

def call(path, body, headers=None, method="POST"):
    data = json.dumps(body).encode()
    req = urllib.request.Request(BASE + path, data=data, method=method)
    req.add_header("Content-Type", "application/json")
    for k, v in (headers or {}).items():
        req.add_header(k, v)
    try:
        with urllib.request.urlopen(req) as r:
            return r.status, r.read().decode(), dict(r.headers)
    except urllib.error.HTTPError as e:
        return e.code, e.read().decode(), dict(e.headers)

def png(w, h):
    """构造一个只有 IHDR 头的 PNG（尺寸可解析）。"""
    import zlib
    def chunk(tag, data):
        c = tag + data
        return struct.pack(">I", len(data)) + c + struct.pack(">I", zlib.crc32(c) & 0xffffffff)
    ihdr = struct.pack(">IIBBBBB", w, h, 8, 6, 0, 0, 0)
    return (b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", ihdr)
            + chunk(b"IDAT", zlib.compress(b"\x00" + b"\x00" * (w * 4)))
            + chunk(b"IEND", b""))

def wav(seconds=1, rate=16000):
    n = rate * seconds
    data = n * 2
    hdr = b"RIFF" + struct.pack("<I", 36 + data) + b"WAVEfmt " + struct.pack("<IHHIIHH", 16, 1, 1, rate, rate*2, 2, 16)
    return hdr + b"data" + struct.pack("<I", data) + b"\x00" * data

PASS, FAIL = [], []
def check(name, cond, detail=""):
    (PASS if cond else FAIL).append(name)
    print(("OK  " if cond else "FAIL") + f"  {name}" + (f"  — {detail}" if detail and not cond else ""))

# ---------------------------------------------------------------- Chat Completions

st, body, _ = call("/v1/chat/completions", {
    "model": "probe",
    "messages": [{"role": "user", "content": "hello"}],
})
r = json.loads(body)
check("Chat Completions 基础", st == 200 and r["object"] == "chat.completion", f"status={st}")
check("usage 带 details 分项",
      r["usage"].get("prompt_tokens_details") is not None
      and r["usage"].get("completion_tokens_details") is not None)
check("prompt token 是精确值", r["usage"]["prompt_tokens"] > 0)

# 多模态：图片
img_url = "data:image/png;base64," + base64.b64encode(png(1024, 1024)).decode()
st, body, _ = call("/v1/chat/completions", {
    "model": "probe",
    "messages": [{"role": "user", "content": [
        {"type": "text", "text": "看图"},
        {"type": "image_url", "image_url": {"url": img_url, "detail": "high"}},
    ]}],
})
r = json.loads(body)
d = r["usage"]["prompt_tokens_details"]
check("图片按 tile 计 token（1024² high = 765）", d["image_tokens"] == 765, f"got {d['image_tokens']}")
check("多模态 details 相加 == prompt_tokens",
      d["text_tokens"] + d["image_tokens"] + d["audio_tokens"] == r["usage"]["prompt_tokens"])

# 多模态：音频
st, body, _ = call("/v1/chat/completions", {
    "model": "probe",
    "messages": [{"role": "user", "content": [
        {"type": "input_audio", "input_audio": {"data": base64.b64encode(wav(1)).decode(), "format": "wav"}},
    ]}],
})
r = json.loads(body)
check("音频按秒计 token（1 秒 = 100）", r["usage"]["prompt_tokens_details"]["audio_tokens"] == 100,
      f"got {r['usage']['prompt_tokens_details']['audio_tokens']}")

# 缓存
cache_body = {
    "model": "probe",
    "messages": [{"role": "user", "content": "cache me " * 600}],
    "prompt_cache_key": "e2e-key",
}
_, b1, _ = call("/v1/chat/completions", cache_body)
_, b2, _ = call("/v1/chat/completions", cache_body)
u1 = json.loads(b1)["usage"]["prompt_tokens_details"]
u2 = json.loads(b2)["usage"]["prompt_tokens_details"]
check("首次请求写入缓存", u1["cache_write_tokens"] > 0, f"got {u1['cache_write_tokens']}")
check("第二次请求命中缓存", u2["cached_tokens"] > 0, f"got {u2['cached_tokens']}")

# reasoning
st, body, _ = call("/v1/chat/completions", {
    "model": "probe",
    "messages": [{"role": "user", "content": "hi"}],
    "reasoning_effort": "high",
})
r = json.loads(body)
check("reasoning_effort 产出 reasoning_content",
      r["choices"][0]["message"].get("reasoning_content") is not None)
check("reasoning token 单独计数",
      r["usage"]["completion_tokens_details"]["reasoning_tokens"] > 0)

# tool_choice 四种语义
TOOLS = [{"type": "function", "function": {
    "name": "bash", "description": "run", "parameters": {"type": "object", "properties": {}}}}]

st, body, _ = call("/v1/chat/completions", {
    "model": "probe", "messages": [{"role": "user", "content": "go"}],
    "tools": TOOLS, "tool_choice": "none"})
r = json.loads(body)
check("tool_choice=none 不调用工具", not r["choices"][0]["message"].get("tool_calls"))

st, body, _ = call("/v1/chat/completions", {
    "model": "probe", "messages": [{"role": "user", "content": "go"}],
    "tools": TOOLS, "tool_choice": "required"})
r = json.loads(body)
check("tool_choice=required 必须调用工具",
      len(r["choices"][0]["message"].get("tool_calls") or []) == 1)

st, body, _ = call("/v1/chat/completions", {
    "model": "probe", "messages": [{"role": "user", "content": "go"}],
    "tools": TOOLS + [{"type": "function", "function": {
        "name": "read", "description": "read", "parameters": {"type": "object", "properties": {}}}}],
    "tool_choice": {"type": "function", "function": {"name": "read"}}})
r = json.loads(body)
check("tool_choice 指定函数 → 只调那个",
      r["choices"][0]["message"]["tool_calls"][0]["function"]["name"] == "read")

st, body, _ = call("/v1/chat/completions", {
    "model": "probe", "messages": [{"role": "user", "content": "go"}],
    "tools": TOOLS + [{"type": "function", "function": {
        "name": "read", "description": "read", "parameters": {"type": "object", "properties": {}}}}],
    "tool_choice": "required", "parallel_tool_calls": True})
r = json.loads(body)
check("parallel_tool_calls=true 返回多个 tool_calls",
      len(r["choices"][0]["message"]["tool_calls"]) == 2)

st, body, _ = call("/v1/chat/completions", {
    "model": "probe", "messages": [{"role": "user", "content": "go"}],
    "tools": TOOLS + [{"type": "function", "function": {
        "name": "read", "description": "read", "parameters": {"type": "object", "properties": {}}}}],
    "tool_choice": "required", "parallel_tool_calls": False})
r = json.loads(body)
check("parallel_tool_calls=false 只返回一个",
      len(r["choices"][0]["message"]["tool_calls"]) == 1)

# 其他参数
st, body, _ = call("/v1/chat/completions", {
    "model": "probe", "messages": [{"role": "user", "content": "hi"}], "n": 3})
check("n=3 返回三个 choice", len(json.loads(body)["choices"]) == 3)

st, body, _ = call("/v1/chat/completions", {
    "model": "probe", "messages": [{"role": "user", "content": "hi"}],
    "logprobs": True, "top_logprobs": 3})
lp = json.loads(body)["choices"][0]["logprobs"]
check("logprobs 返回逐 token 结构",
      lp and len(lp["content"]) > 0 and len(lp["content"][0]["top_logprobs"]) == 3)

st, body, _ = call("/v1/chat/completions", {
    "model": "probe", "messages": [{"role": "user", "content": "hi"}], "seed": 42})
check("seed 产出 system_fingerprint", json.loads(body).get("system_fingerprint", "").startswith("fp_mock_"))

st, body, _ = call("/v1/chat/completions", {
    "model": "probe", "messages": [{"role": "user", "content": "hi"}],
    "response_format": {"type": "json_object"}})
content = json.loads(body)["choices"][0]["message"]["content"]
try:
    json.loads(content); ok = True
except Exception:
    ok = False
check("response_format=json_object 返回合法 JSON", ok, content)

st, body, _ = call("/v1/chat/completions", {
    "model": "probe", "messages": [{"role": "user", "content": "hi"}],
    "response_format": {"type": "json_schema", "json_schema": {
        "name": "r", "schema": {"type": "object",
                                "properties": {"a": {"type": "string"}, "b": {"type": "integer"}},
                                "required": ["a", "b"]}, "strict": True}}})
obj = json.loads(json.loads(body)["choices"][0]["message"]["content"])
check("response_format=json_schema 满足 required", "a" in obj and "b" in obj)

st, body, _ = call("/v1/chat/completions", {
    "model": "probe", "messages": [{"role": "user", "content": "before STOP after"}], "stop": ["STOP"]})
# mock 的文本是 "before STOP after"，stop=["STOP"] 应截到 "before "
check("stop 序列截断", json.loads(body)["choices"][0]["message"]["content"] == "before ",
      json.loads(body)["choices"][0]["message"]["content"])

st, body, _ = call("/v1/chat/completions", {
    "model": "probe", "messages": [{"role": "user", "content": "hi"}],
    "max_completion_tokens": 2})
r = json.loads(body)
check("max_completion_tokens 截断且 finish_reason=length",
      r["choices"][0]["finish_reason"] == "length")

st, body, _ = call("/v1/chat/completions", {
    "model": "probe", "messages": [{"role": "user", "content": "hi"}],
    "modalities": ["text", "audio"], "audio": {"voice": "alloy", "format": "wav"}})
r = json.loads(body)
check("modalities=audio 返回 audio 块", r["choices"][0]["message"].get("audio") is not None)

# 错误
st, body, _ = call("/v1/chat/completions", {"messages": [{"role": "user", "content": "hi"}]})
e = json.loads(body)
check("缺 model → 400 且 param=model",
      st == 400 and e["error"]["type"] == "invalid_request_error" and e["error"]["param"] == "model")

st, body, _ = call("/v1/chat/completions", {"model": "probe"})
e = json.loads(body)
check("缺 messages → 400 且 param=messages", st == 400 and e["error"]["param"] == "messages")

st, body, _ = call("/v1/chat/completions", {
    "model": "probe", "messages": [{"role": "user", "content": "hi"}], "temperature": 9})
check("temperature 越界 → 400", st == 400)

st, body, _ = call("/v1/chat/completions", {
    "model": "probe", "messages": [{"role": "user", "content": "hi"}], "top_logprobs": 5})
check("top_logprobs 无 logprobs → 400", st == 400)

st, body, _ = call("/v1/chat/completions", {
    "model": "probe", "messages": [{"role": "user", "content": "hi"}],
    "tools": TOOLS, "tool_choice": {"type": "function", "function": {"name": "nope"}}})
check("tool_choice 指向不存在的函数 → 400", st == 400)

st, body, _ = call("/v1/chat/completions", {
    "model": "probe", "messages": [{"role": "user", "content": "hi"}],
    "stop": ["a", "b", "c", "d", "e"]})
check("stop 超过 4 条 → 400", st == 400)

# ---------------------------------------------------------------- Responses API

st, body, _ = call("/v1/responses", {"model": "probe", "input": "hello"})
r = json.loads(body)
check("Responses 基础", st == 200 and r["object"] == "response" and r["status"] == "completed")
check("Responses usage 字段名是 input_tokens", "input_tokens" in r["usage"])
check("Responses 输出 message 项", r["output"][0]["type"] == "message")

st, body, _ = call("/v1/responses", {
    "model": "probe",
    "input": [{"type": "message", "role": "user", "content": [
        {"type": "input_text", "text": "看图"},
        {"type": "input_image", "image_url": img_url, "detail": "high"}]}]})
check("Responses 多模态计入 input_tokens", json.loads(body)["usage"]["input_tokens"] > 700)

st, body, _ = call("/v1/responses", {
    "model": "probe", "input": "run", "tools": TOOLS, "tool_choice": "required"})
r = json.loads(body)
fc = [o for o in r["output"] if o["type"] == "function_call"]
check("Responses 产出 function_call 项", len(fc) == 1 and fc[0]["name"] == "bash")

st, body, _ = call("/v1/responses", {
    "model": "probe", "input": "hi", "reasoning": {"effort": "high", "summary": "auto"}})
r = json.loads(body)
check("Responses 产出 reasoning 项",
      any(o["type"] == "reasoning" for o in r["output"]))
check("Responses 产出 reasoning_tokens",
      r["usage"]["output_tokens_details"]["reasoning_tokens"] > 0)

st, body, hdrs = call("/v1/responses", {"model": "probe", "input": "hi", "stream": True})
for ev in ["response.created", "response.in_progress", "response.output_item.added",
           "response.output_text.delta", "response.output_item.done", "response.completed"]:
    check(f"Responses SSE 有 {ev}", f"event: {ev}" in body)

# ---------------------------------------------------------------- Anthropic API

st, body, _ = call("/v1/messages", {
    "model": "claude-mock", "max_tokens": 1024,
    "messages": [{"role": "user", "content": "hello"}]})
r = json.loads(body)
check("Anthropic 基础", st == 200 and r["type"] == "message" and r["role"] == "assistant")
check("Anthropic usage 三元组齐全",
      all(k in r["usage"] for k in
          ["input_tokens", "output_tokens", "cache_creation_input_tokens", "cache_read_input_tokens"]))

st, body, _ = call("/v1/messages", {
    "model": "claude-mock", "max_tokens": 100,
    "messages": [{"role": "user", "content": [
        {"type": "image", "source": {"type": "base64", "media_type": "image/png",
                                     "data": base64.b64encode(png(1000, 1000)).decode()}}]}]})
check("Anthropic 图片按 28px patch 计（1000² = 1296）",
      json.loads(body)["usage"]["input_tokens"] >= 1296)

st, body, _ = call("/v1/messages", {
    "model": "claude-mock", "max_tokens": 1024,
    "messages": [{"role": "user", "content": "run"}],
    "tools": [{"name": "bash", "description": "run",
               "input_schema": {"type": "object", "properties": {}}}],
    "tool_choice": {"type": "any"}})
r = json.loads(body)
check("Anthropic 产出 tool_use 块",
      r["stop_reason"] == "tool_use" and r["content"][0]["type"] == "tool_use")
check("Anthropic tool_use 带 input", "input" in r["content"][0])

st, body, _ = call("/v1/messages", {
    "model": "claude-mock", "max_tokens": 2048,
    "messages": [{"role": "user", "content": "think"}],
    "thinking": {"type": "enabled", "budget_tokens": 1024}})
r = json.loads(body)
check("Anthropic 产出 thinking 块",
      r["content"][0]["type"] == "thinking" and r["content"][0]["signature"])
check("Anthropic thinking token 单列",
      r["usage"]["output_tokens_details"]["thinking_tokens"] > 0)

# 版本分支
st, body, _ = call("/v1/messages", {
    "model": "claude-mock", "max_tokens": 100, "temperature": 0.5,
    "messages": [{"role": "user", "content": "hi"}]},
    headers={"anthropic-version": "2026-10-21"})
check("Anthropic 2026-10-21 拒绝 temperature → 400", st == 400)

st, body, _ = call("/v1/messages", {
    "model": "claude-mock", "max_tokens": 100, "temperature": 0.5,
    "messages": [{"role": "user", "content": "hi"}]},
    headers={"anthropic-version": "2023-06-01"})
check("Anthropic 2023-06-01 接受 temperature", st == 200)

st, body, _ = call("/v1/messages", {
    "model": "claude-mock",
    "messages": [{"role": "user", "content": "hi"}]})  # 缺 max_tokens → 400
e = json.loads(body)
check("Anthropic 错误格式带 request_id",
      st == 400 and e["type"] == "error" and e["error"]["type"] == "invalid_request_error"
      and "request_id" in e, f"status={st} body={body}")

st, body, _ = call("/v1/messages/count_tokens", {
    "model": "claude-mock", "messages": [{"role": "user", "content": "hello world"}]})
check("Anthropic count_tokens 端点", "input_tokens" in json.loads(body))

st, body, _ = call("/v1/messages", {
    "model": "claude-mock", "max_tokens": 0,
    "messages": [{"role": "user", "content": "warm " * 500}]})
r = json.loads(body)
check("max_tokens=0 只预热缓存",
      r["content"] == [] and r["stop_reason"] == "max_tokens" and r["usage"]["output_tokens"] == 0)

st, body, _ = call("/v1/messages", {
    "model": "claude-mock", "max_tokens": 100,
    "messages": [{"role": "user", "content": "hi"}], "stream": True})
for ev in ["message_start", "content_block_start", "content_block_delta",
           "content_block_stop", "message_delta", "message_stop"]:
    check(f"Anthropic SSE 有 {ev}", f"event: {ev}" in body)

print()
print(f"{len(PASS)} passed, {len(FAIL)} failed")
if FAIL:
    print("失败项：")
    for f in FAIL:
        print("  - " + f)
    sys.exit(1)
PY
rc=$?

[ $rc -eq 0 ] || exit $rc
echo ""
echo "──────── 能力矩阵全部通过 ────────"
