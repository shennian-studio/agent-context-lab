#!/usr/bin/env bash
# protocol-e2e.sh —— 三套协议的「录制 → 分析 → 复算」端到端验证。
#
# 与其它两个脚本的分工：
#   mock-e2e.sh      真跑 agent 宿主，验证「上下文管线」这一条主线
#   capability-e2e.sh 直接打 mock 供应商，验证「协议表面」覆盖度
#   protocol-e2e.sh  录下三套协议的请求，跑 ctxlab wire，验证：
#                    分析器复算的 prompt token == mock 上报值，每轮差 0
#
# 用法:
#   scripts/protocol-e2e.sh
#
# 退出码非 0 表示断言失败。

set -uo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO"

PORT="${PORT:-8802}"
LISTEN="127.0.0.1:${PORT}"
CAPTURE_DIR="$(mktemp -d -t ctxlab-protocol-XXXXXX)"

fail() { echo "FAIL: $*" >&2; exit 1; }
cleanup() {
  kill "${PIPE_PID:-}" 2>/dev/null
  rm -rf "$CAPTURE_DIR"
}
trap cleanup EXIT

go build -o ./ctxpipe ./cmd/ctxpipe || fail "build ctxpipe"
go build -o ./ctxlab  ./cmd/ctxlab  || fail "build ctxlab"

./ctxpipe --listen "$LISTEN" --mock --mock-tool bash --mock-turns 3 \
  --out "$CAPTURE_DIR" >"${CAPTURE_DIR}/mock.log" 2>&1 &
PIPE_PID=$!
sleep 1
kill -0 $PIPE_PID 2>/dev/null || fail "ctxpipe failed to start (see $CAPTURE_DIR/mock.log)"

post() {
  curl -s -X POST "http://${LISTEN}$1" \
    -H 'Content-Type: application/json' \
    ${3:+-H "$3"} \
    -d "$2" >/dev/null
}

# ── Chat Completions ────────────────────────────────────────────────
post /v1/chat/completions '{
  "model":"gpt-mock",
  "messages":[
    {"role":"system","content":"you are a careful assistant"},
    {"role":"user","content":"hello chat completions"}
  ],
  "tools":[{"type":"function","function":{"name":"bash","description":"run a shell command",
    "parameters":{"type":"object","properties":{"command":{"type":"string"}}}}}]
}'

# ── Responses API ───────────────────────────────────────────────────
post /v1/responses '{
  "model":"gpt-mock",
  "instructions":"you are a careful assistant",
  "input":[
    {"type":"message","role":"user","content":[{"type":"input_text","text":"hello responses api"}]},
    {"type":"function_call","call_id":"call_1","name":"bash","arguments":"{\"command\":\"echo hi\"}"},
    {"type":"function_call_output","call_id":"call_1","output":"hi"}
  ],
  "tools":[{"type":"function","name":"bash","description":"run a shell command",
    "parameters":{"type":"object","properties":{"command":{"type":"string"}}}}]
}'

# ── Anthropic Messages ──────────────────────────────────────────────
post /v1/messages '{
  "model":"claude-mock",
  "max_tokens":1024,
  "system":"you are a careful assistant",
  "messages":[
    {"role":"user","content":"hello anthropic messages"},
    {"role":"assistant","content":[{"type":"text","text":"hi"}]},
    {"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"tool output"}]}
  ],
  "tools":[{"name":"bash","description":"run a shell command",
    "input_schema":{"type":"object","properties":{"command":{"type":"string"}}}}]
}' 'anthropic-version: 2026-10-21'

# 流式版本也要录到——宿主几乎都用 stream:true
post /v1/chat/completions '{
  "model":"gpt-mock","stream":true,
  "messages":[{"role":"user","content":"streamed chat"}]
}'

sleep 1

CAPTURE="$(ls "$CAPTURE_DIR"/*.jsonl 2>/dev/null | head -1)"
[ -n "$CAPTURE" ] || fail "no capture produced"

# ── 断言 1：协议识别正确 ────────────────────────────────────────────
python3 - "$CAPTURE" <<'PY'
import glob, json, sys
rows = [json.loads(l) for l in open(sys.argv[1])]
seen = {}
for r in rows:
    seen.setdefault(r["protocol"], 0)
    seen[r["protocol"]] += 1
want = {"openai", "responses", "anthropic"}
missing = want - set(seen)
if missing:
    sys.exit(f"FAIL: 未录到协议 {missing}（实际 {seen}）")
print(f"OK  协议识别: {seen}")
PY
rc=$?
[ $rc -eq 0 ] || exit $rc

# ── 断言 2：分析器复算 == 上游自记（每轮差 0） ──────────────────────
./ctxlab wire "$CAPTURE" --json "$CAPTURE_DIR/report.json" >/dev/null || fail "ctxlab wire failed"
python3 - "$CAPTURE_DIR/report.json" <<'PY'
import json, sys
rep = json.load(open(sys.argv[1]))
if not rep["requests"]:
    sys.exit("FAIL: 报告里没有请求")
bad = []
for r in rep["requests"]:
    diff = r["promptTokens"] - r["layoutTokens"]
    if diff != 0:
        bad.append(f"{r['protocol']}#{r['seq']} diff={diff}")
    if not r["tokensExact"]:
        bad.append(f"{r['protocol']}#{r['seq']} token 非精确值")
    if r["promptTokens"] <= 0:
        bad.append(f"{r['protocol']}#{r['seq']} promptTokens=0")
if bad:
    sys.exit("FAIL: 复算与上游记账不一致: " + "; ".join(bad))
for r in rep["requests"]:
    print(f"OK  {r['protocol']:<10} 上游 {r['promptTokens']:>4}  复算 {r['layoutTokens']:>4}  差 0")
print(f"OK  {len(rep['requests'])} 次请求，复算与上游记账全部一致")
PY
rc=$?
[ $rc -eq 0 ] || exit $rc

# ── 断言 3：成分切分按协议生效 ──────────────────────────────────────
python3 - "$CAPTURE_DIR/report.json" <<'PY'
import json, sys
rep = json.load(open(sys.argv[1]))
by_prot = {}
for r in rep["requests"]:
    by_prot.setdefault(r["protocol"], []).append(r)

def kinds(r):
    return {c["kind"] for c in r["components"]}

# Responses：instructions → system_prompt，input 项 → user/tool_call/tool_result
for r in by_prot.get("responses", []):
    k = kinds(r)
    if "system_prompt" not in k:
        sys.exit(f"FAIL: responses 的 instructions 未计入 system_prompt：{k}")
    if "user" not in k:
        sys.exit(f"FAIL: responses 的 input message 未计入 user：{k}")
    if "tool_call" not in k:
        sys.exit(f"FAIL: responses 的 function_call 未计入 tool_call：{k}")
    if "tool_result" not in k:
        sys.exit(f"FAIL: responses 的 function_call_output 未计入 tool_result：{k}")

# Anthropic：顶层 system → system_prompt，tool_result 块 → tool_result
for r in by_prot.get("anthropic", []):
    k = kinds(r)
    if "system_prompt" not in k:
        sys.exit(f"FAIL: anthropic 的顶层 system 未计入 system_prompt：{k}")
    if "tool_result" not in k:
        sys.exit(f"FAIL: anthropic 的 tool_result 块未计入 tool_result：{k}")
    if "tool_def" not in k:
        sys.exit(f"FAIL: anthropic 的工具定义未计入 tool_def：{k}")

# 三套协议都要认得出工具定义（扁平 / 嵌套两种形态）
for prot, reqs in by_prot.items():
    for r in reqs:
        if r["toolCount"] > 0 and not any(t["name"] for t in r["tools"]):
            sys.exit(f"FAIL: {prot} 的工具名没解析出来：{r['tools']}")

for prot, reqs in sorted(by_prot.items()):
    r = reqs[-1]
    print(f"OK  {prot:<10} 成分 {sorted(kinds(r))}  工具 {[t['name'] for t in r['tools']]}")
PY
rc=$?
[ $rc -eq 0 ] || exit $rc

echo ""
echo "──────── 三套协议的录制与复算全部通过 ────────"
