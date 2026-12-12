# agent-context-lab

> 多 agent 通用上下文可视化工具台（只读）。

看自己的上下文是怎么跑的：里面有什么、各占多少、怎么长起来的、中间发生了什么。

## 主线：只有一条路

**录下 agent 宿主真正发出去的请求体，切开来给人看。**

```
agent 宿主 ──baseURL──→ ctxpipe（录制层）──→ 上游模型
    ↑                        │
    └── tool_result ──── 录下请求体（真值）
                             ↓
                    ctxlab wire（分析层）→ 组成 / 演进 / 工具定义
```

不重建、不推测。宿主自己组装上下文、自己执行工具、自己回传结果，`ctxpipe` 只旁观。

详见 [`docs/design.md`](docs/design.md)。

## 它解决什么

Agent 上下文超窗时，能动的手段无非压缩、裁剪、遗忘。三者都要求先回答同一个问题：

**这轮上下文里到底有什么？多少 token？哪部分是可再生的？**

没有尺子，所有优化都是猜。本项目提供尺子。

- **线格式录制**：`ctxpipe` 录下宿主真正发出去的请求体——真值
- 四个视图：组成 / 演进 / 事件 / 定位
- CLI + JSON 输出，供 Web 面板消费

## 当前状态

P0.5：线格式录制 + 分析闭环已通。`ctxlab` 只有 `wire` 一个子命令。

```bash
go build -o ctxlab ./cmd/ctxlab

# 分析 ctxpipe 录下的线上请求体
./ctxlab wire ~/.ctxlab/captures/capture-*.jsonl

# 同时输出 JSON（供 Web 面板消费）
./ctxlab wire ~/.ctxlab/captures/capture-*.jsonl --json report.json
```

### 线格式路径（唯一路径）

`ctxpipe` 扮演一个**真正的 OpenAI 兼容供应商**。agent 宿主把 baseURL 指过来，它自己组装上下文、自己执行工具、自己回传结果——我们只旁观录制。不花钱、不依赖真 provider，可反复跑。

mock 供应商不是「返回假字符串的假端点」——它按 OpenAI / Anthropic 官方协议实现完整表面，**usage 里的 token 是真的**：用 OpenAI 官方的 cl100k_base BPE 分词器，按各自的模板与多模态规则计算，不是硬编码的 0。

#### 三套协议，分析器都认

| 协议 | 端点 | 请求形态 | 分析器识别 |
|---|---|---|---|
| **OpenAI Chat Completions** | `/v1/chat/completions` | `messages[]` + 嵌套 `function` 工具 | ✅ |
| **OpenAI Responses** | `/v1/responses` | `input[]` 项数组 + `instructions` + 扁平工具 | ✅ |
| **Anthropic Messages** | `/v1/messages` | 顶层 `system` + `messages[]` + `input_schema` 工具 | ✅ |

协议**优先按路径识别**——路径比 body 形状更硬：Anthropic 的 body 里也有 `messages` 数组，光看形状会认错。

三套协议各自有独立的切分与分词口径，分析器按 `protocol` 分派：

| 差异点 | Chat Completions | Responses | Anthropic |
|---|---|---|---|
| 系统提示词 | `messages` 里 role=system | 顶层 `instructions` | 顶层 `system` |
| 输入项 | `messages[]` | `input[]`（message / function_call / function_call_output / reasoning） | `messages[]`（content 块数组） |
| 工具定义 | 嵌套 `function.parameters` | 扁平 `parameters` | 扁平 `input_schema` |
| 工具结果 | role=tool 的消息 | `function_call_output` 项 | user 消息里的 `tool_result` 块 |
| 工具调用 | assistant 的 `tool_calls` | `function_call` 项 | assistant 的 `tool_use` 块 |
| 图片 token | OpenAI tile 规则 | 同左 | Anthropic 28px patch |

#### 能力矩阵

| 能力 | OpenAI Chat Completions | OpenAI Responses | Anthropic Messages |
| --- | --- | --- | --- |
| 端点 | `POST /v1/chat/completions` | `POST /v1/responses` | `POST /v1/messages` |
| 流式 | SSE | SSE（6 类事件 + `[DONE]`） | SSE（6 类事件） |
| 图片输入 | `image_url`（data URL / 远程 URL / 裸 base64） | `input_image` | `image` + `source` |
| 音频输入 | `input_audio` | — | — |
| 文件输入 | `file` | `input_file` | `document` |
| 图片 token | detail=high：缩放 → 512×512 tile → `170×tiles+85`；low：85 | 同左 | 28px patch：`ceil(w/28)×ceil(h/28)`，最长边 1568 |
| 音频 token | WAV：100 token/秒（按采样时长）；其他：320 字节/token | — | — |
| Prompt 缓存 | `prompt_cache_key` + 块级 `prompt_cache_breakpoint`；前缀 ≥1024 token 才缓存，按 128 增量 | `prompt_cache_key` | `cache_control: {"type":"ephemeral"}` 断点 |
| Reasoning | `reasoning_effort` → `reasoning_content` + `reasoning_tokens` | `reasoning` 项 + `summary` | `thinking` 块 + `signature` + `thinking_tokens` |
| 工具调用 | `tools` / `tool_choice`（none / auto / required / 指定函数）/ `parallel_tool_calls` | 同左 | `tool_choice`（none / auto / any / 指定工具） |
| 结构化输出 | `response_format`（json_object / json_schema） | `text.format` | — |
| 采样参数 | `temperature` / `top_p` / `n` / `seed` / `stop` / `max_tokens` | 同左 | `temperature` / `top_p` / `top_k`（见下方版本分支） |
| 其他 | `logprobs` + `top_logprobs`、`modalities`（audio） | `instructions`、`previous_response_id` | `system`、`service_tier`、`speed`、`stop_sequences` |
| 错误格式 | `{"error":{"type","message","param","code"}}` | 同左 | `{"type":"error","error":{...},"request_id":"req_..."}` |
| Token 计数 | 响应 `usage` | 响应 `usage.input_tokens` | `POST /v1/messages/count_tokens` |

**Anthropic 版本分支**：`anthropic-version: 2026-10-21`（当前）已移除 `temperature` / `top_p` / `top_k`，传入即 400；`2023-06-01`（旧版）仍接受，`temperature ∈ [0,1]`。缺省头按当前版本处理。

**缓存只读预热**：`max_tokens=0` 不生成内容——返回空 `content`、`stop_reason: "max_tokens"`、`output_tokens: 0`，只把前缀写进缓存。

```bash
go build -o ctxpipe ./cmd/ctxpipe

# 扮演 mock 供应商：每轮返回一个 tool_call，宿主执行后回传 tool_result
./ctxpipe --listen 127.0.0.1:8787 --mock --mock-model probe \
  --mock-tool bash --mock-turns 5 --out ~/.ctxlab/captures

# 另一个终端：真跑宿主
cd ~ && omp -p "用 bash 依次运行 echo a、echo b、echo c" --model ctxpipe/probe --no-session

# 分析录到的真实请求
./ctxlab wire ~/.ctxlab/captures/capture-*.jsonl
```

一条命令跑完整个回归（起 mock 供应商 → 真跑 omp → 断言上下文真的叠加且 token 精确 → 打印分析）：

```bash
scripts/mock-e2e.sh --agent omp --turns 5 --tool bash
```

另一个脚本直接打 mock 供应商，验证协议表面的 60 项断言（多模态 token、缓存命中、reasoning、tool_choice 四态、并行调用、错误码、三套 API 的流式事件）：

```bash
scripts/capability-e2e.sh
```

第三个脚本录下三套协议的请求再跑分析器，验证**每套协议的复算与上游记账都差 0**：

```bash
scripts/protocol-e2e.sh
```

断言的是**行为**而非文本：捕获里必须出现 `assistant(tool_calls)` 与 `tool(tool_result)` 交替叠加，消息数与请求体字节数必须单调增长，且每轮 prompt token 都必须是精确值。

实测一次 5 轮的结果：

```
OK  requests=6  tool_calls=5  tool_results=5
OK  message counts: [2, 4, 6, 8, 10, 12]
OK  body bytes:     [28613, 28846, 29079, 29312, 29545, 29778]
OK  prompt tokens:  [7111, 7159, 7207, 7255, 7303, 7351] (exact, cl100k_base)
```

### 会话 JSONL 路径已删除

会话 JSONL 重建路径（`ctxlab omp` / `ctxlab pi`）已整条删除，不保留、不复用。

**会话 JSONL 不是上下文，是上下文的残骸**——它和真正送进模型的上下文之间隔着宿主的整套组装逻辑，重建就得猜。实测偏差：成分比例差 ~2pp；provider 未开 reasoning 时线格式里没有 thinking 块而重建路径算进去了；token 全靠估算；活跃条目数与成分条目数对不上。

删除理由、删除范围、遗留缺陷与复现方式，见 [`docs/jsonl-path-removed.md`](docs/jsonl-path-removed.md)。

### 多宿主

mock 供应商要能服务真实 agent 宿主。各家的 baseURL 注入点不一样：

| 宿主 | 协议 | 注入点 |
|---|---|---|
| **omp** | Chat Completions | `~/.omp/agent/models.yml` 的 `providers.<name>.baseUrl` |
| **pi** | Chat Completions | `PI_CODING_AGENT_DIR` 下的 `models.json` + `auth.json` |
| **opencode** | Chat Completions | cwd 下的 `opencode.json` → `provider.<name>.options.baseURL` |
| **codex** | Responses | `CODEX_HOME/config.toml` 的 `[model_providers.<name>]` |
| **dsh** | Anthropic Messages | `DEEPSEEK_BASE_URL` + `DEEPSEEK_API_KEY` |
| **claude** | Anthropic Messages | `ANTHROPIC_BASE_URL`（⚠️ `~/.claude/settings.json` 的 env 块会覆盖它） |

实测五家真实宿主打同一个 mock 供应商，**全部 200**，且每轮复算与上游记账差 **0**。

三个坑、真实请求体的差异、流式 usage 的位置差异，见 [`docs/multi-host.md`](docs/multi-host.md)。

## 四个视图

| 视图 | 回答的问题 | 状态 |
| --- | --- | --- |
| **组成** | 这轮上下文里，各部分占多少？ | ✅ 真值 |
| **演进** | 上下文水位是怎么长起来的？ | ✅ 真值（字符 + 精确 token） |
| **消息** | 每条消息是什么、多大？ | ✅ 真值 |
| **工具** | 实际发出去的工具定义有多大、被调用了多少次？ | ✅ 真值 |

> 早期路线图里的「事件」（压缩/剪枝过程）与「定位」（分支选择）两个视图**未做**——
> 请求体只有结果、没有过程，wire 上原理性看不到。见 [`docs/design.md`](docs/design.md)。

### Web 面板

```bash
./ctxlab web ~/.ctxlab/captures/capture-*.jsonl --out panel.html
```

单文件产出——数据、样式、脚本全内嵌，浏览器直接打开，不需要服务器、不依赖网络。

四个标签页：

| 标签 | 内容 |
|---|---|
| **组成** | 成分堆叠条 + 明细表（条目、字符、字符占比、token、token 占比） |
| **演进** | 每轮 prompt token 柱状图 + 对照表 |
| **消息** | 按轮次切换，列出每条消息的角色、类型、大小、内容预览 |
| **工具** | 实际发出去的工具定义 + 跨请求调用统计 |

## 计量口径

**token 是真分词，不是折算。**

用 OpenAI 官方的 `cl100k_base` BPE 分词器，逐段精确分词。两套口径：

| 口径 | 含义 |
|---|---|
| **内容口径** | 各成分内容相加。回答「上下文里装了什么」 |
| **消息模板口径** | 每条消息固定开销 + 完整 tool_calls JSON。与 OpenAI 计费口径一致 |

上游返回 `usage` 时直接采信，不做任何「字符 × 系数」的推算——推算出来的数字会被当成实测值用，比不给更危险。

**总量用上游自记值**（`usage.prompt_tokens` / `input_tokens`）——那就是权威值，免费且已经在录。
**成分的 token 用 cl100k**，只用来比较各部分谁大谁小，不冒充模型眼里的真实计数。

### 我们不接各家 tokenizer

调研结论（本机实测 + 公开项目源码）：

| | 做法 |
|---|---|
| **omp / pi** | **唯一**内嵌真词表的 agent 项目——10 套词表（cl100k / o200k / Claude×4 / Qwen3 / DeepSeekV3 / KimiK2 / GLM5），per-model 注册表。它是宿主，要拿 token 数触发压缩，所以值得背这 101MB |
| **dsh-context / DeepSeek DSH / billion-context / OpenCode / OpenClaw / Agent OS / 9router / one-api / new-api** | 字符密度估算，标注为估算 |
| **Archestra / llama.cpp UI** | 接了真分词器，但那是应用侧产品，不是观测台 |

官方 count 端点只有 Anthropic / Gemini / OpenAI / Mistral 四家，**且全都只返回总量、没有成分拆分**。

**所以不接。** 接了也只能把总量再算一遍（上游已经报了），成分仍然得靠本地分词器——
而我们缺的正是「本地那套词表」。引入 10 套词表要背 101MB 依赖，换来的收益是「成分占比再准一点」，不值得。

实测 cl100k 与真上游（Qwen3）的差异**只出在中文**：

| 成分 | 字符占比 | cl100k 占比 | 真上游占比 |
|---|---|---|---|
| 中文正文 | 15.4% | 51.7% | **38.0%** |
| 英文正文 | 39.3% | 20.7% | **26.6%** |
| 工具 JSON | 45.3% | 27.5% | **35.4%** |

cl100k 占比离真相 13.7pp，字符占比离真相 22.6pp——**退到字符口径更不准，不是更准**。
而真实场景里工具定义常占 90%+，那部分 cl100k 与上游完全一致。

### 一条不变量

**分析器独立复算的 prompt token == mock 供应商上报的 prompt token。**

实测每轮差 **0**：

```
#1   7111  ←→  7111     #4   7255  ←→  7255
#2   7159  ←→  7159     #5   7303  ←→  7303
#3   7207  ←→  7207     #6   7351  ←→  7351
```

三套协议各自成立（`scripts/protocol-e2e.sh` 实测）：

```
openai     上游  53  复算  53  差 0
responses  上游  86  复算  86  差 0
anthropic  上游  57  复算  57  差 0
```

这条不变量成立意味着：分析器的分词算法与供应商一致、录制到磁盘的请求体没有被脱敏扰动字节、工具定义的 JSON 字节序在两边保持一致。任何一处退化都会让 diff ≠ 0。

守住它需要三件事：

1. **共享分词器**（`internal/tokenizer`）——provider 与 wire 用同一套算法
2. **字节级脱敏**（`internal/redact`）——只替换密钥字段的值，键顺序与其余字节原样保留
3. **原始字节保真**——tools 与 tool_calls 必须用 `json.RawMessage` 传递，经 map 往返会重排键，字节一变分词就变

另外：**归一入口唯一**。多模态解析（`tokenizer.ContentParts`）与 Responses input 归一（`tokenizer.ResponsesInput`）都放在 tokenizer 里，provider 与 wire 共用同一份实现——两边各写一套，diff 立刻不为 0。

### 这条不变量的边界：我们发出的 ≠ 上游看到的

上面那条不变量的对照组是 **mock 供应商**——它和分析器共用同一套分词与模板，所以差 0 是必然的。换成**真实上游**，差 0 不成立。

而且真实上游用的**不是 cl100k_base**。实测（`scripts/real-upstream-e2e.sh`，agnes 通道）：

| 探针 | 上游自记 | 我们 cl100k 复算 | 差 | 上游/我们 |
|---|---|---|---|---|
| chat · 中文 | 124 | 96 | **+28** | 1.29 |
| chat · 英文散文 | 117 | 49 | **+68** | 2.39 |
| chat · 中英混排 | 155 | 89 | **+66** | 1.74 |
| responses · 混排长文 | 422 | 440 | **−18** | 0.96 |
| anthropic · 混排长文 | 422 | 440 | **−18** | 0.96 |
| chat · 混排 + 工具定义 | 621 | 522 | **+99** | 1.19 |

读法：

- **精确复算只对 OpenAI 模型成立。** 我们用的是 OpenAI 官方的 `cl100k_base` 词表
  （`tiktoken-go` 运行时从 openaipublic 拉取并缓存）。对 Claude / Gemini / GLM / Qwen /
  MiniMax / DeepSeek 等，上游用的是**它自己的分词器**，偏差在 **−20% ~ +30%**，且**随文本类型变号**。
- **差值随文本类型变化**（+28 / +68 / +66 / −18），所以主因是**分词器口径差**，
  不是「服务端注入的固定前缀」。wire 上无法把分词器差与上游模板/注入差分开——
  两者都表现为「上游数 − 我们数」。
- **上游自记的 `prompt_tokens` 才是权威总量。** 我们的复算回答的是「上下文里各部分装了什么」，
  单位是 cl100k token；它对上 OpenAI 模型是真值，对其他模型是**按 cl100k 口径的量**。

报告里这个差记作 `Request.upstreamGap`——只作记录，不当指标展示。

> **踩过的坑**：早期用 `"hello world "` **重复填充**做探针，得出「差值恒定 +65、分词器与我们一致」的结论。
> 那是假的——重复英文在几乎任何 BPE 下都切得一样，把可变部分测成了 0。
> 换成多样文本后差值立刻变号。**测分词器口径必须用多样文本。**

## 设计

- 当前主线：[`docs/design.md`](docs/design.md)
- 多宿主接入点（各家的 baseURL 注入点与三个坑）：[`docs/multi-host.md`](docs/multi-host.md)
- 会话 JSONL 路径的删除决定：[`docs/jsonl-path-removed.md`](docs/jsonl-path-removed.md)
- 归档文档（已不用的历史资料）：[`docs/old/`](docs/old/)

### 上下文怎么量？

**只有一条路径：线格式（`ctxpipe`）。**

数据源是宿主真正发出去的请求体——零推测。`ctxpipe` 是一个本地 HTTP 服务，宿主把 baseURL 指过来即可，零插件、零代码改动、零侵入。

会话 JSONL 重建路径已删除（见 [`docs/jsonl-path-removed.md`](docs/jsonl-path-removed.md)）。

## 路线

| 阶段 | 内容 | 状态 |
| --- | --- | --- |
| P0.5 | `ctxpipe` 线格式录制 + mock 供应商 + 多轮回归脚本 + `ctxlab wire` | 完成 |
| P1 | Web 面板（静态 HTML，无框架） | 完成 |
| P1.5 | mock 供应商覆盖 OpenAI Chat / Responses / Anthropic 三套协议表面 | 完成 |
| **P2** | **三套协议的分析器适配**（录制层按路径识别协议，分析层按协议分派口径） | **完成** |
| **P2.5** | **五家真实宿主（omp / pi / codex / dsh / claude / opencode）实测接入** | **完成** |
| P3 | 「定位」视图（分支选择路径） | 待做——**需用户拍板**：wire 上看不到宿主内部状态，未必做得出来 |

## 边界

只读。不压缩、不写回、不干预、不注册插件。

**只报数，不管数**：不算预算、不设阈值、不告警、不触发压缩、不算定价。
「管理 token 数量」是宿主的职责；本项目要的只是「是多少 token」。

## License

Apache-2.0
