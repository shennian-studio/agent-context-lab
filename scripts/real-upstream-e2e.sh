#!/usr/bin/env bash
# real-upstream-e2e.sh —— 对真实上游做一次上下文对账。
#
# 目的：量出「我们发出的」与「上游看到的」的差，并判断**差的来源**。
#
# 关键结论（实测）：上游用的**不是** cl100k_base，是它自己的分词器。
# 差值随文本类型变化（中文 -76 / 混排 -151 / 英文散文 +67，且变号），
# 所以主因是**分词器口径差**，不是「服务端注入的固定前缀」。
#
# 这个脚本的职责是守住这个事实：用多样文本探针，断言差值随文本类型变化。
# 若哪天差值对所有文本都相同，说明上游可能改用了 cl100k_base，脚本会红。
#
# 纪律（见 AGENTS.md）：
#   - 只测 agnes-3.0-flash。不要测 deepseek。
#   - key 只在运行时从 ~/.omp/agent/models.yml 读进内存：不落盘、不进 argv、不打印。
#   - 不断言差额为 0——上游用别的分词器，差 0 不可能。
#
# 用法:
#   scripts/real-upstream-e2e.sh [--model agnes-3.0-flash] [--provider cpa]
#
# 退出码非 0 表示断言失败。

set -uo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO"

MODEL="agnes-3.0-flash"
PROVIDER="cpa"
MODELS_YML="${MODELS_YML:-$HOME/.omp/agent/models.yml}"

while [ $# -gt 0 ]; do
  case "$1" in
    --model)    MODEL="$2"; shift 2 ;;
    --provider) PROVIDER="$2"; shift 2 ;;
    -h|--help) sed -n '2,16p' "$0"; exit 0 ;;
    *) echo "unknown arg: $1" >&2; exit 2 ;;
  esac
done

fail() { echo "FAIL: $*" >&2; exit 1; }

case "$MODEL" in
  agnes-3.0-flash) ;;
  *) fail "只允许测 agnes-3.0-flash（模型 '$MODEL' 未被授权）" ;;
esac

[ -f "$MODELS_YML" ] || fail "找不到 $MODELS_YML"
command -v python3 >/dev/null || fail "需要 python3"

go build -o ./ctxlab ./cmd/ctxlab || fail "build ctxlab"

SBX="$(mktemp -d -t ctxlab-real-XXXXXX)"
trap 'rm -rf "$SBX"' EXIT

# ─────────────────────────────────────────────────────────────
# 探针：多种文本类型 × 多协议。
#
# 为什么必须用**多样文本**而不是重复填充：
# 早期版本用 "hello world " 重复填充，得出「差值恒定 +65、分词器与我们一致」
# 的结论——那是假的。重复英文在几乎任何 BPE 下都切得一样，
# 两套分词器碰巧一致，于是把「可变部分」测成了 0，只剩下「恒定部分」。
# 换成中文/英文/混排后，差值立刻变成 -76 / -151 / +67 且变号——
# 上游用的是它自己的分词器，不是 cl100k_base。
#
# 这个脚本的职责就是守住这个事实：差值必须随文本类型变化。
# ─────────────────────────────────────────────────────────────
cat >"$SBX/probe.py" <<'PYEOF'
import json, os, re, sys, time, urllib.request, urllib.error, datetime

model    = sys.argv[1]
provider = sys.argv[2]
yml_path = sys.argv[3]
out_path = sys.argv[4]

# key 只在内存里。绝不 print、绝不写文件、绝不进 argv。
src = open(yml_path, encoding="utf-8").read()
m = re.search(r'^\s{2}' + re.escape(provider) + r':\s*$(.*?)(?=^\s{2}\w+:|\Z)',
              src, re.M | re.S)
if not m:
    sys.exit(f"models.yml 里没有 provider '{provider}'")
block = m.group(1)
base = re.search(r'baseUrl:\s*"?([^"\s]+)', block)
key  = re.search(r'apiKey:\s*["\']?([^\s"\']+)', block)
if not base or not key:
    sys.exit(f"provider '{provider}' 缺 baseUrl 或 apiKey")
base = base.group(1).rstrip('/')
apikey = key.group(1)


def post(path, payload, tries=4):
    for i in range(tries):
        req = urllib.request.Request(
            base + path,
            data=json.dumps(payload).encode(),
            headers={'Authorization': 'Bearer ' + apikey,
                     'Content-Type': 'application/json'},
            method='POST')
        try:
            with urllib.request.urlopen(req, timeout=90) as r:
                return r.status, r.read().decode('utf-8', 'replace')
        except urllib.error.HTTPError as e:
            body = e.read(300).decode('utf-8', 'replace')
            if e.code == 429 and i < tries - 1:
                time.sleep(6 * (i + 1)); continue
            return e.code, body
        except Exception as ex:
            if i < tries - 1:
                time.sleep(4); continue
            return -1, str(ex)[:160]
    return -1, 'exhausted'


PROBES = [
    ('chat-zh',       '/chat/completions', 'openai'),
    ('chat-en',       '/chat/completions', 'openai'),
    ('chat-mixed',    '/chat/completions', 'openai'),
    ('responses',     '/responses',        'responses'),
    ('anthropic',     '/messages',         'anthropic'),
    ('chat-tool',     '/chat/completions', 'openai'),
]

# 三类真实分布的文本。不是重复填充——重复文本测不出分词器差异。
ZH = ("上下文可视化工具台记录宿主真正发出去的请求体。"
      "切开来给人看，不压缩不写回不干预。真实上游会注入我们观测不到的内容，"
      "所以精确复算的是我们发出的那一份，而不是模型最终看到的。")
EN = ("The tokenizer must match the vendor exactly or every accounting claim collapses. "
      "Token boundaries are a byte-level fact, not an estimate: characters times a factor "
      "is never acceptable here. The pipeline records what the host actually transmitted.")
MIX = ("ctxpipe --listen 127.0.0.1:8787 --mock --out ~/.ctxlab/captures; "
       "prompt_tokens=42, cached=0; 中文与 English 混排 2026-12-12，"
       "符号 %s %d %f —— 分词边界一旦错，整个账本就走偏了。")

FILL = (ZH + EN + MIX) * 2


def mk_chat(msgs, tools=None, tool_call=None):
    p = {'model': model, 'messages': msgs, 'max_tokens': 8, 'stream': False}
    if tools:
        p['tools'] = tools
        p['tool_choice'] = 'auto'
    if tool_call:
        p['messages'] = msgs + [{
            'role': 'assistant', 'content': None,
            'tool_calls': [{'id': 'call_1', 'type': 'function',
                            'function': {'name': 'get_weather',
                                         'arguments': '{"city":"Beijing"}'}}]}]
    return p

captures = []
failures = []

for name, path, proto in PROBES:
    if name == 'chat-zh':
        body = mk_chat([{'role': 'user', 'content': ZH}])
    elif name == 'chat-en':
        body = mk_chat([{'role': 'user', 'content': EN}])
    elif name == 'chat-mixed':
        body = mk_chat([{'role': 'user', 'content': MIX}])
    elif name == 'chat-tool':
        body = mk_chat([{'role': 'system', 'content': 'S'},
                        {'role': 'user', 'content': FILL}],
                       tools=[{'type': 'function', 'function': {
                           'name': 'get_weather',
                           'description': 'Get weather for a city',
                           'parameters': {'type': 'object',
                                          'properties': {'city': {'type': 'string'}},
                                          'required': ['city']}}}],
                       tool_call=True)
    elif name == 'responses':
        body = {'model': model, 'max_output_tokens': 8,
                'input': [{'role': 'system', 'content': 'S'},
                          {'role': 'user', 'content': FILL}]}
    else:
        body = {'model': model, 'max_tokens': 8,
                'system': 'S',
                'messages': [{'role': 'user', 'content': FILL}]}

    st, raw = post(path, body)
    if st != 200:
        failures.append(f"{name}: HTTP {st} {raw[:160]}")
        print(f"  {name:<12} HTTP {st}  {raw[:120]}")
        continue

    resp = json.loads(raw)
    try:
        usage = resp.get('usage') or {}
        if proto == 'anthropic':
            up = usage.get('input_tokens', 0) + usage.get('cache_read_input_tokens', 0)
        else:
            up = usage.get('prompt_tokens', usage.get('input_tokens', 0))
    except Exception:
        up = 0

    captures.append({
        'seq': len(captures) + 1,
        'timestamp': datetime.datetime.now().isoformat(),
        'method': 'POST', 'path': path, 'model': model,
        'protocol': proto, 'stream': False,
        'messages': len(body.get('messages') or body.get('input') or []),
        'tools': len(body.get('tools') or []),
        'bodyBytes': len(json.dumps(body, separators=(',', ':')).encode()),
        'request': body, 'status': st, 'response': resp,
    })
    print(f"  {name:<12} HTTP {st}  上游自记 {up} token")
    time.sleep(1)
with open(out_path, 'w', encoding='utf-8') as f:
    for c in captures:
        f.write(json.dumps(c, ensure_ascii=False) + '\n')

if failures:
    for x in failures:
        print("  ! " + x, file=sys.stderr)
    sys.exit(1)
print(f"  {len(captures)} 条捕获 → {out_path}")
PYEOF

echo "== 对真实上游探针（model=$MODEL provider=$PROVIDER）=="
python3 "$SBX/probe.py" "$MODEL" "$PROVIDER" "$MODELS_YML" "$SBX/captures.jsonl" \
  || fail "探针失败"

[ -s "$SBX/captures.jsonl" ] || fail "没有捕获到任何请求"

echo ""
echo "== 复算对账 =="
./ctxlab wire "$SBX/captures.jsonl" --json "$SBX/report.json" >/dev/null || fail "ctxlab wire 失败"

python3 - "$SBX/captures.jsonl" "$SBX/report.json" <<'PYEOF' || fail "对账断言失败"
import json, sys
caps = [json.loads(l) for l in open(sys.argv[1])]
rep  = json.load(open(sys.argv[2]))

def upstream_prompt(cap):
    u = (cap.get('response') or {}).get('usage') or {}
    if cap['protocol'] == 'anthropic':
        return u.get('input_tokens', 0) + u.get('cache_read_input_tokens', 0)
    return u.get('prompt_tokens', u.get('input_tokens', 0))

NAME = {'/chat/completions': 'chat', '/responses': 'responses', '/messages': 'anthropic'}

print(f"{'探针':<12}{'协议':<11}{'工具':<6}{'上游':<8}{'我们cl100k':<11}{'差':<7}{'上游/我们':<10}")
print('-' * 65)
rows = []
for cap, r in zip(caps, rep['requests']):
    up = upstream_prompt(cap)
    lt = r['layoutTokens']
    gap = up - lt
    rows.append((cap, up, lt, gap))
    name = NAME.get(cap['path'], cap['path'])
    ratio = f"{up / lt:.3f}" if lt else "-"
    print(f"{name:<12}{cap['protocol']:<11}{cap.get('tools', 0):<6}"
          f"{up:<8}{lt:<11}{f'{gap:+d}':<7}{ratio:<10}")

# 只看 chat 的无工具探针：它们是三种文本类型，是判断分词器口径的对照组。
chat_plain = [(c, u, l, g) for c, u, l, g in rows
              if c['protocol'] == 'openai' and not c.get('tools')]
gaps = [g for _, _, _, g in chat_plain]
ratios = [u / l for _, u, l, _ in chat_plain if l]

print()
if len(chat_plain) < 3:
    print("文本类型不足，无法判断分词器口径")
    sys.exit(1)

if len(set(gaps)) > 1:
    print(f"  差值随文本类型变化：{gaps}")
    print(f"  上游/我们 的比值：{[f'{r:.3f}' for r in ratios]}")
    print("  → 上游用的**不是** cl100k_base，是它自己的分词器。")
    print("  → 我们复算的是「以 cl100k 为单位」的量；总量与分摊对非 OpenAI 模型都有偏差。")
    print("  → 上游自记的 prompt_tokens 才是权威总量。")
else:
    print(f"  差值对所有文本类型都是 {gaps[0]:+d} —— 上游可能已改用 cl100k_base。")
    print("  （若不是，请检查探针文本是否退化成重复填充——那样测不出分词器差异。）")
    sys.exit(1)

with_tool = [g for cap, _, _, g in rows if cap.get('tools')]
if with_tool:
    print(f"  带工具探针：差 {with_tool[0]:+d} —— 另含通道对工具定义/模板的另一套计费口径")
PYEOF

echo ""
echo "PASS: 对账完成（差值随文本类型变化 → 上游不是 cl100k_base）"
