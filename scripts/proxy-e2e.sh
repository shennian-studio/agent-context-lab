#!/usr/bin/env bash
# proxy-e2e.sh —— 中间代理的端到端验证。
#
# 验证三件事：
#   1. 进来 → 反序列化 → 分析 → 序列化 → 发上游，全链路通
#   2. 三套协议都能被**协议官方 SDK** 正确解析
#   3. 转发是**字节透明**的——上游收到的字节与宿主发出的一字不差
#
# 用法:
#   scripts/proxy-e2e.sh
#
# 退出码非 0 表示断言失败。

set -uo pipefail
cd "$(dirname "$0")/.."

fail() { echo "FAIL: $*" >&2; exit 1; }
ok() { echo "OK  $*"; }

for bin in ./ctxlab ./ctxpipe; do
  [ -x "$bin" ] || fail "$bin 不存在——先 go build -o ./ctxlab ./cmd/ctxlab && go build -o ./ctxpipe ./cmd/ctxpipe"
done

WORK="$(mktemp -d -t ctxlab-proxy-e2e-XXXXXX)"
trap 'rm -rf "$WORK"; pkill -f "ctxpipe --listen 127.0.0.1:8895" 2>/dev/null; pkill -f "ctxlab proxy --listen 127.0.0.1:8896" 2>/dev/null; pkill -f "ctxlab-echo-upstream" 2>/dev/null' EXIT

MOCK_PORT=8895
PROXY_PORT=8896
ECHO_PORT=8897

# ── 1. 起 mock 上游 ────────────────────────────────────────────
mkdir -p "$WORK/captures"
./ctxpipe --listen "127.0.0.1:$MOCK_PORT" --mock --out "$WORK/captures" >"$WORK/mock.log" 2>&1 &
MOCK_PID=$!
sleep 1.5
kill -0 $MOCK_PID 2>/dev/null || fail "mock 上游没起来：$(cat "$WORK/mock.log")"

# ── 2. 起回显上游（用来验证字节透明）────────────────────────────
cat >"$WORK/echo.py" <<'PYEOF'
import http.server, json
class H(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        n = int(self.headers.get('Content-Length', 0))
        body = self.rfile.read(n)
        out = json.dumps({"received_len": len(body), "body": body.decode('utf-8', 'replace')}).encode()
        self.send_response(200)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(out)))
        self.end_headers()
        self.wfile.write(out)
    def log_message(self, *a): pass
http.server.HTTPServer(('127.0.0.1', int(__import__('sys').argv[1])), H).serve_forever()
PYEOF
python3 "$WORK/echo.py" "$ECHO_PORT" >"$WORK/echo.log" 2>&1 &
ECHO_PID=$!
sleep 1

# ── 3. 起代理（指向 mock 上游）──────────────────────────────────
./ctxlab proxy --listen "127.0.0.1:$PROXY_PORT" --upstream "http://127.0.0.1:$MOCK_PORT" >"$WORK/proxy.log" 2>&1 &
PROXY_PID=$!
sleep 1.5
kill -0 $PROXY_PID 2>/dev/null || fail "代理没起来：$(cat "$WORK/proxy.log")"

# ── 断言 1：三套协议都能走通全链路 ──────────────────────────────
echo ""
echo "──────── 代理全链路 ────────"
for spec in \
  "openai|/v1/chat/completions|{\"model\":\"gpt-test\",\"messages\":[{\"role\":\"system\",\"content\":\"sys prompt here\"},{\"role\":\"user\",\"content\":\"hello\"}],\"tools\":[{\"type\":\"function\",\"function\":{\"name\":\"bash\",\"description\":\"run\",\"parameters\":{\"type\":\"object\"}}}]}" \
  "anthropic|/v1/messages|{\"model\":\"claude-test\",\"max_tokens\":100,\"system\":\"sys prompt here\",\"messages\":[{\"role\":\"user\",\"content\":\"hello\"}]}" \
  "responses|/v1/responses|{\"model\":\"gpt-5\",\"instructions\":\"sys prompt here\",\"input\":[{\"type\":\"message\",\"role\":\"user\",\"content\":\"hello\"}]}"
do
  name="${spec%%|*}"; rest="${spec#*|}"; path="${rest%%|*}"; body="${rest#*|}"
  code=$(curl -s -o "$WORK/$name.out" -w '%{http_code}' \
    -X POST "http://127.0.0.1:$PROXY_PORT$path" \
    -H 'Content-Type: application/json' -d "$body")
  [ "$code" = "200" ] || fail "$name 经代理请求失败（HTTP $code）：$(head -c 200 "$WORK/$name.out")"
  ok "$name 经代理请求成功（HTTP 200）"
done

# ── 断言 2：代理的分析结果正确 ──────────────────────────────────
curl -s "http://127.0.0.1:$PROXY_PORT/__ctxlab/summaries" >"$WORK/summaries.json"
python3 - "$WORK/summaries.json" <<'PYEOF'
import json, sys
data = json.load(open(sys.argv[1]))
if len(data) != 3:
    sys.exit(f"FAIL: 期望 3 条分析结果，得到 {len(data)}")
by = {d["protocol"]: d for d in data}
for p in ("openai", "anthropic", "responses"):
    if p not in by:
        sys.exit(f"FAIL: 缺协议 {p} 的分析结果")
    d = by[p]
    if d["totalChars"] <= 0:
        sys.exit(f"FAIL: {p} 的总字符数为 0")
    if d["messageCount"] <= 0:
        sys.exit(f"FAIL: {p} 的消息数为 0")
    if d["systemChars"] != len("sys prompt here"):
        sys.exit(f"FAIL: {p} 的系统字符 = {d['systemChars']}，want {len('sys prompt here')}")
    if d["userChars"] != len("hello"):
        sys.exit(f"FAIL: {p} 的用户字符 = {d['userChars']}，want {len('hello')}")
for p, d in by.items():
    want = d["systemChars"] + d["userChars"] + d["assistantChars"] + d["toolChars"]
    if d["totalChars"] != want:
        sys.exit(f"FAIL: {p} 的总字符 = {d['totalChars']}，want {want}")
if by["openai"]["toolCount"] != 1:
    sys.exit(f"FAIL: openai 的工具数 = {by['openai']['toolCount']}，want 1")
for p, d in sorted(by.items()):
    print(f"OK  {p:<10} 消息 {d['messageCount']}  工具 {d['toolCount']}  系统 {d['systemChars']}  用户 {d['userChars']}  合计 {d['totalChars']}")
PYEOF
rc=$?
[ $rc -eq 0 ] || exit $rc

# ── 断言 3：转发字节透明 ────────────────────────────────────────
echo ""
echo "──────── 字节透明 ────────"
pkill -f "ctxlab proxy --listen 127.0.0.1:$PROXY_PORT" 2>/dev/null
sleep 0.5
./ctxlab proxy --listen "127.0.0.1:$PROXY_PORT" --upstream "http://127.0.0.1:$ECHO_PORT" >"$WORK/proxy2.log" 2>&1 &
PROXY_PID=$!
sleep 1.2

# 带上 SDK 不认识的字段——字节透明的话它必须原样抵达上游
REQ='{"model":"gpt-test","messages":[{"role":"user","content":"byte check"}],"weird_unknown_field":{"x":1}}'
curl -s -X POST "http://127.0.0.1:$PROXY_PORT/v1/chat/completions" \
  -H 'Content-Type: application/json' -d "$REQ" >"$WORK/echo.out"
python3 - "$WORK/echo.out" "$REQ" <<'PYEOF'
import json, sys
d = json.load(open(sys.argv[1]))
sent = sys.argv[2]
if d["received_len"] != len(sent.encode()):
    sys.exit(f"FAIL: 上游收到 {d['received_len']} 字节，原始 {len(sent.encode())}")
if d["body"] != sent:
    sys.exit(f"FAIL: 上游收到的字节与原始不一致\n原始: {sent}\n收到: {d['body']}")
print(f"OK  上游收到 {d['received_len']} 字节，与原始一字不差（含 SDK 不认识的字段）")
PYEOF
rc=$?
[ $rc -eq 0 ] || exit $rc

echo ""
echo "──────── 中间代理全部通过 ────────"
