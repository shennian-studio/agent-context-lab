#!/usr/bin/env bash
# protocol-e2e.sh —— 三套协议的「录制 → 分析 → 切分」端到端验证。
#
# 与其它两个脚本的分工：
#   mock-e2e.sh      真跑 agent 宿主，验证「上下文管线」这一条主线
#   capability-e2e.sh 直接打 mock 供应商，验证「协议表面」覆盖度
#   protocol-e2e.sh  录下三套协议的请求，跑 ctxlab wire，验证：
#                    三套协议都能正确切分出语义分类与构成块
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

# ── 断言 2：上游 usage 被如实搬运 ──────────────────────────────────
./ctxlab wire "$CAPTURE" --json "$CAPTURE_DIR/report.json" >/dev/null || fail "ctxlab wire failed"
python3 - "$CAPTURE_DIR/report.json" <<'PYEOF'
import json, sys
rep = json.load(open(sys.argv[1]))
if not rep["requests"]:
    sys.exit("FAIL: 报告里没有请求")
bad = []
for r in rep["requests"]:
    if not r["tokensExact"]:
        bad.append(f"{r['protocol']}#{r['seq']} token 非上游自记值")
    if r["promptTokens"] <= 0:
        bad.append(f"{r['protocol']}#{r['seq']} promptTokens=0")
    if r["totalChars"] <= 0:
        bad.append(f"{r['protocol']}#{r['seq']} totalChars=0")
if bad:
    sys.exit("FAIL: 上游 usage 搬运异常: " + "; ".join(bad))
for r in rep["requests"]:
    print(f"OK  {r['protocol']:<10} 上游 {r['promptTokens']:>4} token  {r['totalChars']:>6} 字符")
print(f"OK  {len(rep['requests'])} 次请求，上游 usage 全部搬运到位")
PYEOF
rc=$?
[ $rc -eq 0 ] || exit $rc

# ── 断言 3：语义分类切分按协议生效 ──────────────────────────────────
python3 - "$CAPTURE_DIR/report.json" <<'PYEOF'
import json, sys
rep = json.load(open(sys.argv[1]))
by_prot = {}
for r in rep["requests"]:
    by_prot.setdefault(r["protocol"], []).append(r)

def cats(r):
    return {c["category"] for c in r["categories"]}

# Responses：instructions → system，input 项 → user / tool
for r in by_prot.get("responses", []):
    k = cats(r)
    if "system" not in k:
        sys.exit(f"FAIL: responses 的 instructions 未归入 system：{k}")
    if "user" not in k:
        sys.exit(f"FAIL: responses 的 input message 未归入 user：{k}")
    if "tool" not in k:
        sys.exit(f"FAIL: responses 的 function_call/output 未归入 tool：{k}")

# Anthropic：顶层 system → system，tool_result 块 → tool
for r in by_prot.get("anthropic", []):
    k = cats(r)
    if "system" not in k:
        sys.exit(f"FAIL: anthropic 的顶层 system 未归入 system：{k}")
    if "tool" not in k:
        sys.exit(f"FAIL: anthropic 的 tool_result 块未归入 tool：{k}")
    if "tools" not in k:
        sys.exit(f"FAIL: anthropic 的工具定义未归入 tools：{k}")

# 三套协议都要认得出工具定义（扁平 / 嵌套两种形态）
for prot, reqs in by_prot.items():
    for r in reqs:
        if r["toolCount"] > 0 and not any(t["name"] for t in r["tools"]):
            sys.exit(f"FAIL: {prot} 的工具名没解析出来：{r['tools']}")

# 分类的大小必须与块之和一致——treemap 的面积靠它
for prot, reqs in by_prot.items():
    for r in reqs:
        for g in r["categories"]:
            s = sum(b["size"] for b in g["blocks"])
            if s != g["size"]:
                sys.exit(f"FAIL: {prot} 的 {g['category']} 分类大小 {g['size']} != 块之和 {s}")

for prot, reqs in sorted(by_prot.items()):
    r = reqs[-1]
    print(f"OK  {prot:<10} 分类 {sorted(cats(r))}  工具 {[t['name'] for t in r['tools']]}")
PYEOF
rc=$?
[ $rc -eq 0 ] || exit $rc

echo ""
echo "──────── 三套协议的录制与切分全部通过 ────────"
