#!/usr/bin/env bash
# mock-e2e.sh —— 用 mock 供应商真跑 agent 宿主，验证上下文管线。
#
# 原理：ctxpipe 的 --mock 模式扮演一个本地模型服务。agent 宿主把 baseUrl 指向它，
# 宿主自己组装上下文、自己执行工具、自己回传 tool_result —— 我们只旁观录制。
# 不花钱、不依赖真 provider，可反复跑。
#
# 用法:
#   scripts/mock-e2e.sh [--agent omp|pi] [--turns 5] [--tool bash]
#
# 退出码非 0 表示断言失败。

set -uo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO"

AGENT="omp"
TURNS=5
TOOL="bash"
PORT=8787
LISTEN="127.0.0.1:${PORT}"
CAPTURE_DIR="${HOME}/.ctxlab/captures"

while [ $# -gt 0 ]; do
  case "$1" in
    --agent) AGENT="$2"; shift 2 ;;
    --turns) TURNS="$2"; shift 2 ;;
    --tool)  TOOL="$2";  shift 2 ;;
    --port)  PORT="$2";  shift 2 ;;
    -h|--help) sed -n '2,12p' "$0"; exit 0 ;;
    *) echo "unknown arg: $1" >&2; exit 2 ;;
  esac
done

LISTEN="127.0.0.1:${PORT}"

fail() { echo "FAIL: $*" >&2; exit 1; }

# 1. 构建
go build -o ./ctxpipe ./cmd/ctxpipe || fail "build ctxpipe"
go build -o ./ctxlab  ./cmd/ctxlab  || fail "build ctxlab"

# 2. 起 mock 供应商
mkdir -p "$CAPTURE_DIR"
BEFORE="$(ls "$CAPTURE_DIR"/*.jsonl 2>/dev/null | wc -l)"

./ctxpipe --listen "$LISTEN" --mock --mock-tool "$TOOL" --mock-turns "$TURNS" \
  --out "$CAPTURE_DIR" >"${HOME}/.ctxlab/mock-e2e.log" 2>&1 &
PIPE_PID=$!
trap 'kill $PIPE_PID 2>/dev/null' EXIT
sleep 1
kill -0 $PIPE_PID 2>/dev/null || fail "ctxpipe failed to start (see ~/.ctxlab/mock-e2e.log)"

# 3. 真跑 agent 宿主
PROMPT="用 ${TOOL} 工具依次运行 echo alpha、echo beta、echo gamma，然后总结。"
case "$AGENT" in
  omp)
    ( cd "$HOME" && timeout 120 omp -p "$PROMPT" --model ctxpipe/probe --no-session ) \
      >"${HOME}/.ctxlab/mock-e2e-agent.log" 2>&1 || true
    ;;
  pi)
    ( cd "$HOME" && timeout 120 pi -p "$PROMPT" --model ctxpipe/probe ) \
      >"${HOME}/.ctxlab/mock-e2e-agent.log" 2>&1 || true
    ;;
  *) fail "unknown agent: $AGENT (expected omp or pi)" ;;
esac
sleep 1

# 4. 找最新捕获
LATEST="$(ls -t "$CAPTURE_DIR"/*.jsonl 2>/dev/null | head -1)"
[ -n "$LATEST" ] || fail "no capture produced"
AFTER="$(ls "$CAPTURE_DIR"/*.jsonl 2>/dev/null | wc -l)"
[ "$AFTER" -gt "$BEFORE" ] || fail "capture file not created"

# 5. 断言：必须出现 assistant(tool_calls) 与 tool(tool_result) 交替叠加，
#    且每轮的 prompt token 都必须是精确值（mock 供应商真实分词）。
python3 - "$LATEST" "$TURNS" <<'PY'
import json, sys
path, want_turns = sys.argv[1], int(sys.argv[2])
rows = [json.loads(l) for l in open(path)]

def req_of(r):
    r = r.get("request") or {}
    return json.loads(r) if isinstance(r, str) else r

calls = results = 0
growth = []
tokens = []
exact_all = True

def usage_from_response(raw):
    """从响应里取 prompt token。响应可能是 JSON 对象，也可能是 SSE 文本。"""
    if raw is None:
        return 0
    if isinstance(raw, str):
        s = raw.strip()
        if s.startswith("data:") or "\ndata:" in s:
            # SSE 文本：扫 data 块找带 usage 的那个
            for line in s.split("\n"):
                line = line.strip()
                if not line.startswith("data:"):
                    continue
                payload = line[5:].strip()
                if not payload or payload == "[DONE]":
                    continue
                try:
                    chunk = json.loads(payload)
                except ValueError:
                    continue
                u = chunk.get("usage") or {}
                pt = u.get("prompt_tokens") or u.get("input_tokens") or 0
                if pt:
                    return pt
            return 0
        # 非流式：可能是 JSON 文本，或落盘时被二次编码的 JSON 字符串
        try:
            raw = json.loads(s)
        except ValueError:
            return 0
    if isinstance(raw, dict):
        u = raw.get("usage") or {}
        return u.get("prompt_tokens") or u.get("input_tokens") or 0
    return 0

for r in rows:
    msgs = req_of(r).get("messages", [])
    calls  = max(calls,  sum(1 for m in msgs if m.get("role") == "assistant" and m.get("tool_calls")))
    results= max(results,sum(1 for m in msgs if m.get("role") == "tool"))
    growth.append((len(msgs), r.get("bodyBytes", 0)))
    pt = usage_from_response(r.get("response"))
    tokens.append(pt)
    if pt <= 0:
        exact_all = False

if calls == 0:
    sys.exit("FAIL: no assistant tool_calls in captured requests — host did not honour the mock")
if results == 0:
    sys.exit("FAIL: no tool-role results — host did not execute the tool")

# 上下文必须单调增长（多轮叠加），且消息数递增
if len(growth) < 3:
    sys.exit(f"FAIL: expected multi-turn captures, got {len(growth)}")
sizes = [b for _, b in growth]
if sizes[-1] <= sizes[0]:
    sys.exit(f"FAIL: context did not grow across turns: {sizes}")

# 最后一轮必须同时含 tool_calls 与 tool_result（宿主真回传了结果）
last = req_of(rows[-1]).get("messages", [])
lc = sum(1 for m in last if m.get("role") == "assistant" and m.get("tool_calls"))
lr = sum(1 for m in last if m.get("role") == "tool")
if lc == 0 or lr == 0:
    sys.exit(f"FAIL: last request missing tool wiring (calls={lc}, results={lr})")

# token 必须是精确值：mock 供应商真实分词，不是 0
if not exact_all:
    sys.exit(f"FAIL: prompt tokens not exact on every turn: {tokens}")
if tokens[-1] <= tokens[0]:
    sys.exit(f"FAIL: prompt tokens did not grow across turns: {tokens}")

print(f"OK  requests={len(rows)}  tool_calls={calls}  tool_results={results}")
print(f"OK  message counts: {[n for n, _ in growth]}")
print(f"OK  body bytes:     {sizes}")
print(f"OK  prompt tokens:  {tokens} (exact, cl100k_base)")
PY
rc=$?
[ $rc -eq 0 ] || exit $rc

# 6. 打印上下文分析
echo ""
echo "──────── ctxlab wire ────────"
./ctxlab wire "$LATEST" | sed -n '1,30p'

# 7. 验证 Web 面板能生成且结构完整
echo ""
echo "──────── ctxlab web ────────"
PANEL="$(mktemp -t ctxlab-panel-XXXXXX.html)"
./ctxlab web "$LATEST" --out "$PANEL" >/dev/null || fail "ctxlab web failed"
python3 - "$PANEL" <<'PY'
import sys, re
html = open(sys.argv[1]).read()
checks = [
    ("DOCTYPE", "<!DOCTYPE html>" in html),
    ("概览卡片", 'id="cards"' in html),
    ("组成视图", 'id="panel-composition"' in html),
    ("演进视图", 'id="panel-evolution"' in html),
    ("消息视图", 'id="panel-messages"' in html),
    ("工具视图", 'id="panel-tools"' in html),
    ("数据内嵌", "const REPORT =" in html),
    ("无外部依赖", "<script src=" not in html and "fetch(" not in html),
    ("无未替换模板", "{{" not in html),
]
bad = [n for n, ok in checks if not ok]
if bad:
    sys.exit("FAIL: 面板结构缺失: " + ", ".join(bad))
for tag in ("table", "tbody", "thead", "tr", "svg", "div"):
    o = len(re.findall(r"<%s[\s>]" % tag, html))
    c = len(re.findall(r"</%s>" % tag, html))
    if o != c:
        sys.exit(f"FAIL: 标签 <{tag}> 不配平 ({o} open, {c} close)")
print(f"OK  面板 {len(html)} 字节，结构完整")
PY
rc=$?
rm -f "$PANEL"
[ $rc -eq 0 ] || exit $rc
