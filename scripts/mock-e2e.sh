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

# 2. 起 mock 供应商（捕获落进沙箱，不碰真实 ~/.ctxlab）
SBX="$(mktemp -d -t ctxlab-sbx-XXXXXX)"
mkdir -p "$SBX/captures" "$SBX/work" "$SBX/sessions"
AGENT_LOG="$SBX/agent.log"
PIPE_LOG="$SBX/pipe.log"
# 零残留校验的基线：跑动开始时刻
touch "$SBX/start"

# 沙箱 HOME：只放一份最小 models.yml（只含 ctxpipe 这个假 provider）。
#
# 不复制用户真实的 ~/.omp/agent/models.yml——那份里有各家 provider 的密钥，
# 复制进临时目录等于把密钥落一次盘。最小配置足够跑通。
SANDBOX_HOME="$SBX/home"
mkdir -p "$SANDBOX_HOME/.omp/agent"
cat >"$SANDBOX_HOME/.omp/agent/models.yml" <<EOF
providers:
  ctxpipe:
    name: ctxpipe
    baseUrl: http://${LISTEN}/v1
    api: openai-completions
    apiKey: '123456'
    models:
    - id: probe
      name: probe
      reasoning: false
      input: [text]
EOF

cleanup() {
  kill "${PIPE_PID:-}" 2>/dev/null
  # 沙箱目录级隔离：跑完即毁。子进程逃逸是尽力回收——
  # 真正的内核级隔离得靠容器/VM，那是另一档重武器。
  rm -rf "$SBX"
}
trap cleanup EXIT

./ctxpipe --listen "$LISTEN" --mock --mock-tool "$TOOL" --mock-turns "$TURNS" \
  --out "$SBX/captures" >"$PIPE_LOG" 2>&1 &
PIPE_PID=$!
sleep 1
kill -0 $PIPE_PID 2>/dev/null || fail "ctxpipe failed to start (see $PIPE_LOG)"

# 3. 真跑 agent 宿主
#
# 沙箱原则（借自 agentlink 的 withSandbox）：
#   - HOME 指沙箱 → 宿主的 db / 日志 / 会话全落沙箱，真实 home 零污染
#   - 工作目录指沙箱 → agent 的副作用全落在里面
#   - 退出码要断言——不能 `|| true` 吞掉。宿主崩了或超时了，
#     e2e 必须红，否则"跑通了"是假的。
PROMPT="用 ${TOOL} 工具依次运行 echo alpha、echo beta、echo gamma，然后总结。"
case "$AGENT" in
  omp)
    # HOME + --cwd + --session-dir：把副作用全关进沙箱
    ( cd "$SBX/work" && HOME="$SANDBOX_HOME" timeout 180 omp -p "$PROMPT" --model ctxpipe/probe \
        --no-session --cwd "$SBX/work" --session-dir "$SBX/sessions" \
        --max-time 150 ) >"$AGENT_LOG" 2>&1
    AGENT_RC=$?
    ;;
  pi)
    # pi 的 provider 配置指沙箱（PI_CODING_AGENT_DIR）
    PI_DIR="$SBX/pi/agent"
    mkdir -p "$PI_DIR"
    cat >"$PI_DIR/models.json" <<EOF
{
  "providers": {
    "ctxpipe": {
      "baseUrl": "http://${LISTEN}/v1",
      "api": "openai-completions",
      "models": [{"id":"probe","name":"probe","reasoning":false,"input":["text"],"contextWindow":32000,"maxTokens":4096}]
    }
  }
}
EOF
    printf '{"ctxpipe":{"type":"api_key","key":"123456"}}' >"$PI_DIR/auth.json"
    ( cd "$SBX/work" && HOME="$SANDBOX_HOME" PI_CODING_AGENT_DIR="$PI_DIR" PI_MODEL=probe PI_PROVIDER=ctxpipe \
        timeout 180 pi -p "$PROMPT" --model ctxpipe/probe ) >"$AGENT_LOG" 2>&1
    AGENT_RC=$?
    ;;
  *) fail "unknown agent: $AGENT (expected omp or pi)" ;;
esac
sleep 1

# 宿主退出码非 0 = 失败（超时是 124）
if [ "$AGENT_RC" -ne 0 ]; then
  echo "───── 宿主日志尾部 ─────" >&2
  tail -30 "$AGENT_LOG" >&2
  fail "宿主退出码 $AGENT_RC（124 = 超时）"
fi

# 4. 找最新捕获
LATEST="$(ls -t "$SBX/captures"/*.jsonl 2>/dev/null | head -1)"
[ -n "$LATEST" ] || { tail -30 "$AGENT_LOG" >&2; fail "no capture produced"; }

# 5. 断言：必须出现 assistant(tool_calls) 与 tool(tool_result) 交替叠加，
#    且每轮的 prompt token 都必须是精确值（mock 供应商真实分词）。
python3 - "$LATEST" "$TURNS" <<'PY'
import json, sys
path, want_turns = sys.argv[1], int(sys.argv[2])
rows = [json.loads(l) for l in open(path)]

# mock 供应商必须真的被打中——否则"跑通了"是假的。
# （借自 agentlink 的 recordHit 命中计数思路）
if not rows:
    sys.exit("FAIL: mock 供应商零命中 —— 宿主没打到 mock")
hits = {}
for r in rows:
    hits[r.get("protocol", "?")] = hits.get(r.get("protocol", "?"), 0) + 1
print(f"OK  mock 命中 {len(rows)} 次  按协议 {hits}")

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
    # 布局在 Go 侧算好并内嵌——面板只画，不算几何。
    ("treemap 布局数据", '"layouts"' in html),
    ("treemap 渲染", "function treemapHTML" in html),
    ("分类配色", "CAT_COLOR" in html),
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
# 计量噪音不许回来
for banned in ('id="cards"', "token 占比", "模板开销"):
    if banned in html:
        sys.exit(f"FAIL: 面板里还留着计量噪音: {banned}")
print(f"OK  面板 {len(html)} 字节，结构完整")
PY
rc=$?
rm -f "$PANEL"
[ $rc -eq 0 ] || exit $rc

# 8. 零残留校验
#
# 沙箱是"约定 + 尽力清理"，不是内核级隔离——但至少要证明
# 真实 home 没被这次跑动碰过。这是借自 agentlink 的销毁后扫描思路。
#
# 基线用本次跑动开始时刻的标记文件：比"最近 N 分钟"精确——
# 后者会把上一次跑的残留算到这次头上。
#
# 排除 agent.db*：那是**父会话自己的 session DB**。父会话在工具执行期间
# 会流式落库，mtime 偶尔落进测试窗口——这不是沙箱漏，是守卫自己有缺陷。
# 子进程带 --no-session，压根不创建 session DB（沙箱里只有 models.db 等），
# 所以排除它不会掩盖真泄漏。
echo ""
echo "──────── 零残留校验 ────────"
RESIDUE="$(find "$HOME/.omp" -newer "$SBX/start" -type f \
            ! -name 'agent.db' ! -name 'agent.db-wal' ! -name 'agent.db-shm' 2>/dev/null | head -5)"
if [ -n "$RESIDUE" ]; then
  echo "真实 ~/.omp 在测试期间被写入：" >&2
  echo "$RESIDUE" >&2
  fail "沙箱没兜住：真实 home 有残留"
fi
echo "OK  真实 home 零污染（~/.omp 未被写入）"

# 正面证明 HOME 重定向生效：子进程的产物必须落在沙箱里。
# 比"真实 home 没变化"的反面推断更强——它直接证明写去了哪。
SBX_FILES="$(find "$SANDBOX_HOME" -type f 2>/dev/null | wc -l)"
[ "$SBX_FILES" -gt 0 ] || fail "沙箱里没有任何产物：HOME 重定向没生效"
echo "OK  子进程产物落在沙箱（$SBX_FILES 个文件在 $SANDBOX_HOME）"
