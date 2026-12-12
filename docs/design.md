# 主线：线格式路径

> 状态：2026-12-11 确立。**只有这一条路。**

## 一句话

**录下 agent 宿主真正发出去的请求体，切开来给人看。**

## 为什么是这条

用户要回答的是「知道自己上下文是怎么跑的」。能给出答案的只有一种东西：**宿主真正发出去的那份请求体**。

其他所有做法都是重建——从会话文件反推宿主怎么组装上下文。而组装逻辑每家宿主都不一样、每版都在变、剪枝压缩的语义各不相同。重建出来的是推算值，用户仍无法判断该不该信。错的尺子比没尺子更危险。

所以：**不重建，只观察。**

## 三段结构

```
┌────────────┐   baseURL 指向    ┌────────────┐   真实请求    ┌──────────┐
│ agent 宿主 │ ───────────────→ │  ctxpipe   │ ───────────→ │  上游    │
│ (omp/pi/…) │                  │  (录制层)  │              │  模型服务 │
└────────────┘                  └─────┬──────┘              └──────────┘
      ↑                                │
      │                         录下请求体
      │                        （真值）
      │                                ↓
      │                         ~/.ctxlab/captures/*.jsonl
      │                                │
      │                                ↓
      │                         ┌────────────┐
      └──── tool_result ─────── │ ctxlab wire│ → 组成 / 演进 / 工具定义
        (宿主自己执行工具)      └────────────┘
```

关键：**宿主自己组装上下文、自己执行工具、自己回传结果。** `ctxpipe` 只旁观，不插手。

## 组件

| 组件 | 位置 | 职责 |
|---|---|---|
| **录制层** | `cmd/ctxpipe` | 本地 HTTP 服务。录下请求体与响应体；**按路径识别协议**（`/v1/messages` → anthropic，`/v1/responses` → responses，`/v1/chat/completions` → openai） |
| **mock 供应商** | `internal/provider` | OpenAI / Anthropic 兼容的模型服务：`/v1/models`、`/v1/chat/completions`、`/v1/responses`、`/v1/messages`、`/v1/messages/count_tokens`，usage 为真实 token |
| **分词器** | `internal/tokenizer` | cl100k_base 精确分词。provider 与 wire 共用，保证口径一致 |
| **脱敏** | `internal/redact` | 字节级打码密钥字段，不扰动其余字节 |
| **分析层** | `internal/wire` | 切分请求体 → 成分构成 / 工具定义 / 演进 / 消息明细；读响应 usage → 精确 token |
| **Web 面板** | `internal/web` | 自包含单文件 HTML，四个标签页 |
| **CLI** | `cmd/ctxlab wire` / `web` | 终端渲染 + JSON 输出 + HTML 面板 |
| **回归** | `scripts/mock-e2e.sh`、`scripts/capability-e2e.sh`、`scripts/protocol-e2e.sh` | 主线：起 mock → 真跑 omp → 断言上下文叠加与 token 精确；能力线：打 mock 供应商断言协议表面 60 项；协议线：录三套协议 → 跑分析器 → 断言每套复算差 0 |

### 一条不变量

**分析器独立复算的 prompt token == mock 供应商上报的 prompt token。**

这条不变量是整个计量体系的地基。它成立，意味着分析器的 chat 模板算法与供应商一致、录制到磁盘的请求体没有被脱敏扰动字节、工具定义的 JSON 字节序在两边保持一致。任何一处退化都会让 diff ≠ 0。

守住它需要三件事：

1. **共享分词器**——provider 与 wire 调用同一个 `internal/tokenizer`
2. **字节级脱敏**——`internal/redact` 只替换密钥字段的值，键顺序与其余字节原样保留
3. **原始字节保真**——tools 与 tool_calls 必须用 `json.RawMessage` 传递；经 map 往返会重排键，字节一变分词就变

实测每轮差 0：

```
#1 7111 ←→ 7111    #4 7255 ←→ 7255
#2 7159 ←→ 7159    #5 7303 ←→ 7303
#3 7207 ←→ 7207    #6 7351 ←→ 7351
```

### 不变量的边界：我们发出的 ≠ 上游看到的

**不变量的对照组是 mock 供应商。** mock 与分析器共用同一套分词与模板，所以差 0 是必然的；
它证明的是「我们的复算和我们的分词实现自洽」，不是「和真实上游一致」。

**后者本来就不该成立——各家上游用自己的词表。** 这不是缺陷，是各家的事实。

我们用的是 OpenAI 官方的 `cl100k_base` 词表——**编译期内嵌在二进制里**
（`internal/tokenizer/data/cl100k_base.tiktoken`，100256 行，
sha256 `223921b76ee99bde995b7ff738513eef100fb51d18c93597a113bcffe865b2a7`）。
不联网、不写 `/tmp/data-gym-cache`、不依赖 `tiktoken-go-loader`——
装上就能用，断网也能用，同一份词表在每台机器上结果一致。

词表通过 `tiktoken.SetBpeLoader` 钩子注入，pattern 与特殊 token 仍走上游实现——
不复制、不重写 BPE 规则，只换掉「词表从哪来」这一件事。

**`Count` 没有降级路径。** 词表是编译期常量，拿不到就是二进制损坏（构建问题），
直接 panic。旧版本有「词表拿不到 → 退化成 `len(s)/4+1` 字符估算」的降级，
会在断网时把估算值当成分 token 显示出来——**已删除**：
折算不是计量，见 [`AGENTS.md`](../AGENTS.md)。

### 口径分层

| | 含义 | 性质 |
|---|---|---|
| **上游自记 `prompt_tokens`** | 上游自己记的总量 | **权威、精确、免费、已在录**——这就是用户要的「是多少 token」 |
| **成分占比（字符）** | 请求体里各成分的字符数占比 | **精确**，且与上游用什么分词器无关 |
| **成分 token（文本，cl100k）** | 按 cl100k 逐段分词的各成分 token | 只用于横向比较各成分体量，**不代表模型眼里的真实计数** |
| **成分 token（图片/音频/文件）** | 各自规则：OpenAI tile（`170×tiles+85`）、音频按字节、文件按类型 | **不是分词**——报告里带 `~` 标记 |

「字符 × 系数 = token」一律禁止——那是折算，不是计量。

`Component.Exact` **按成分记**：一个估算的音频不该把 `system_prompt` 也标成非精确。
CLI 与面板都对非精确成分打 `~`，不假装它们是分词结果。

### 不维护分词器映射

**各家上游用自己的词表，词表还随模型版本变。这张表永远追不上。**

- 上游每次响应都自带 `usage.prompt_tokens`——**每接一家新 provider，它都会用它自己那套口径报数**。
  总量不需要校准，也就不存在「要校准」这回事。
- 官方 count 端点只有四家，且**全都只返回总量、没有成分拆分**——接了只是把上游已报过的数再算一遍：

  | 厂商 | 端点 |
  |---|---|
  | Anthropic | `POST /v1/messages/count_tokens` |
  | Gemini | `POST /v1beta/models/{model}:countTokens` |
  | OpenAI | `POST /v1/responses/input_tokens` |
  | Mistral | `POST /v1/responses/input_tokens` |

- 公开生态里只有 **omp / pi** 内嵌真词表（10 套词表，per-model 注册表，未知模型回退 o200k）。
  它是宿主，要拿 token 数触发压缩，所以值得背那 101MB。观测台没有这个需求——
  我们不做任何基于 token 数的决策。其余项目（dsh-context / DeepSeek DSH / billion-context /
  OpenCode / OpenClaw / Agent OS / 9router / one-api / new-api）全走字符密度估算。

**结论：不引入各家词表依赖、不建 model→tokenizer 映射、不对真实上游做分词器对账。**
字符是请求体里客观存在的量，不依赖任何一家的词表——**用它量结构**。

另有一条独立的口径修正：OpenAI 的 `prompt_tokens` 已含缓存，Anthropic 的 `input_tokens` 不含。
总输入量按协议对齐（`usageDetails(resp, protocol)`），否则缓存命中率会算错。

### 三套协议，分析器都认

| 协议 | 端点 | 请求形态 | 分析器识别 |
|---|---|---|---|
| **OpenAI Chat Completions** | `/v1/chat/completions` | `messages[]` + 嵌套 `function` 工具 | ✅ |
| **OpenAI Responses** | `/v1/responses` | `input[]` 项数组 + `instructions` + 扁平工具 | ✅ |
| **Anthropic Messages** | `/v1/messages` | 顶层 `system` + `messages[]` + `input_schema` 工具 | ✅ |

**协议优先按路径识别。** 路径比 body 形状更硬——Anthropic 的 body 里也有 `messages` 数组，光看形状会把 Anthropic 认成 OpenAI。路径不认识时才回退到 body 形状启发。

三套协议各自有独立的切分与分词口径，分析层按 `protocol` 分派：

| 差异点 | Chat Completions | Responses | Anthropic |
|---|---|---|---|
| 系统提示词 | `messages` 里 role=system | 顶层 `instructions` | 顶层 `system` |
| 输入项 | `messages[]` | `input[]`（message / function_call / function_call_output / reasoning） | `messages[]`（content 块数组） |
| 工具定义 | 嵌套 `function.parameters` | 扁平 `parameters` | 扁平 `input_schema` |
| 工具结果 | role=tool 的消息 | `function_call_output` 项 | user 消息里的 `tool_result` 块 |
| 工具调用 | assistant 的 `tool_calls` | `function_call` 项 | assistant 的 `tool_use` 块 |
| 图片 token | OpenAI tile 规则 | 同左 | Anthropic 28px patch |

**归一入口唯一**：多模态解析（`tokenizer.ContentParts`）与 Responses input 归一（`tokenizer.ResponsesInput`）都放在 `internal/tokenizer`，provider 与 wire 共用同一份实现。两边各写一套，diff 立刻不为 0。

### 多宿主实测

mock 供应商要能服务真实 agent 宿主。实测六家（omp / pi / codex / dsh / claude / opencode）
打同一个本地 mock 供应商，全部 200，每轮复算与上游记账差 **0**。

真实客户端暴露了两个 mock 侧的过严校验（已修）：

- dsh 发 `thinking: {"type":"enabled"}` **不带 `budget_tokens`**——官方 SDK 标 Required，
  但真实客户端就这么发。mock 比真 API 还严会把客户端挡在门外，请求一 400 这一轮就录不下来了。
- claude 发 `thinking: {"type":"adaptive","display":"updates"}`——`updates` 是 beta 值，
  官方 SDK 的稳定枚举里没有。

还暴露了一个分析器侧的漏读（已修）：**Responses 与 Anthropic 的流式 usage 不在顶层**
（`chunk.response.usage` / `chunk.message.usage`）。只看 `chunk.usage` 会把 codex 和
claude 的上游 token 全读成 0。

各家的注入点、坑、请求体差异，见 [`multi-host.md`](multi-host.md)。

### 回归沙箱

`mock-e2e.sh` 在一次性 tmpdir 里跑宿主：`HOME`、工作目录、会话目录全指沙箱，
只放一份最小 `models.yml`（**不复制用户真实配置**——那里面有各家 provider 的密钥）。
退出码要断言（不吞掉），跑完校验真实 `~/.omp` 零写入。

诚实边界：tmpdir 是「约定 + 尽力清理」，不是内核级隔离。真正的隔离得靠容器/VM，
那是另一档重武器。

### mock 供应商是真供应商

不是「返回假字符串的假端点」。它按 OpenAI 与 Anthropic 的官方协议实现三套 API：

| 端点 | 行为 |
|---|---|
| `GET /v1/models` | 返回合法模型列表（`object: list`） |
| `POST /v1/chat/completions` | 非流式 / 流式 / `tool_calls`，错误也是 OpenAI 格式 |
| `POST /v1/responses` | Responses API：6 类 SSE 事件、`reasoning` 输出项、`function_call` 输出项 |
| `POST /v1/messages` | Anthropic Messages API：`thinking` 块、`tool_use` 块、`cache_control` 断点 |
| `POST /v1/messages/count_tokens` | Anthropic token 计数端点 |

**usage 里的 token 是真的**：用 OpenAI 官方的 `cl100k_base` BPE 分词器，按各自的模板与多模态规则计算（每条消息固定开销 + 内容分词 + 名字 token，加上 assistant priming；工具定义整段计入）。不是硬编码的 0，也不是字符估算。

BPE 词表**不在依赖里**：运行时从 openaipublic 拉取，缓存在 `/tmp/data-gym-cache`。
要完全离线需另外引入离线 loader 把词表打进二进制。

#### 能力矩阵

| 能力 | OpenAI Chat Completions | OpenAI Responses | Anthropic Messages |
| --- | --- | --- | --- |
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

**tool_choice 语义分层**：`none` 永不调用；`required` / `any` / 指定函数是请求的硬约束，不受 mock 自身轮数限制；`auto` 才走 mock 配置的工具名与轮次。这样宿主拿到「必须调用工具」的响应时不会空转。

## 四个视图

| 视图 | 回答的问题 | 状态 | 载体 |
|---|---|---|---|
| **组成** | 这轮上下文里，各部分占多少？ | ✅ 真值 | CLI + 面板「组成」 |
| **演进** | 上下文水位是怎么长起来的？ | ✅ 真值（字符 + 精确 token） | CLI + 面板「演进」 |
| **消息** | 每条消息是什么、多大？ | ✅ 真值 | 面板「消息」 |
| **工具** | 实际发出去的工具定义有多大、被调用了多少次？ | ✅ 真值 | 面板「工具」 |

早期路线图里的「事件」（压缩/剪枝过程）与「定位」（分支选择）两个视图**未做**——
请求体只有结果、没有过程，wire 上原理性看不到。

**消息级明细**：每条消息的角色、类型（文本/推理/工具调用/工具结果）、字符、token、内容预览。这是「点开看每条消息」的基础数据。

## 计量口径

**不做折算。**

- 上游返回 `usage` → token 精确值，直接采信
- 上游没返回 → 只给字符，明确标「token 未计」

推算出来的 token 会被当成实测值用。「字符 × 系数 = token」这类折算一律不做。

分析器要能同时读两种响应形态：非流式的 JSON 对象，流式的 SSE 文本（`usage` 在最后一个带 usage 的 data 块里）。**agent 宿主几乎都用 `stream:true`，只认 JSON 会漏掉全部 token。**

### 边界：只报数，不管数

**本项目只回答「是多少 token」，不管理 token 数量。**

不算预算、不设阈值、不告警、不触发压缩、不算定价、不给优化建议。
「管理 token 数量」是**宿主**的职责（omp 自己管压缩），我们做不了也不该做——
我们只是观测台，连宿主内部状态都看不到。

推论：**任何需要「精确到能触发行为」的 token 数字，对我们都是过度设计。**
总量用上游自记值（权威、免费、已在录），成分用 cl100k 口径比较大小，差值只作记录——
这条链路已经能回答用户的问题，再往上加精度就是给自己找活干。

## 能力边界

**能给**：

- 上下文组成（逐成分条目数与字符数）
- 上下文演进（每轮请求体字符数与增量）
- **精确 token**（上游返回 `usage` 时——mock 供应商总是返回）
- 工具定义逐个体积（description / schema）
- 工具调用与结果分布
- 多轮叠加的真实形态

**给不了**：

- **压缩/剪枝的过程**——请求体只有结果，没有过程。这是原理性缺口，不是 bug
- **宿主内部状态**（缓存命中、路由决策、thinking 配置）

## 验证方式

两条回归线，各管一头。

### 主线：上下文管线（真跑宿主）

```bash
scripts/mock-e2e.sh --agent omp --turns 5 --tool bash
```

断言的是**行为**而非文本：捕获里必须出现 `assistant(tool_calls)` 与 `tool(tool_result)` 交替叠加，消息数与请求体字节数必须单调增长，且每轮 prompt token 都必须是精确值。否则脚本非 0 退出。

实测一次 5 轮：

```
OK  requests=6  tool_calls=5  tool_results=5
OK  message counts: [2, 4, 6, 8, 10, 12]
OK  body bytes:     [28613, 28846, 29079, 29312, 29545, 29778]
OK  prompt tokens:  [7111, 7159, 7207, 7255, 7303, 7351] (exact, cl100k_base)
```

### 能力线：协议表面（直接打 mock）

```bash
scripts/capability-e2e.sh
```

60 项断言，覆盖三套 API 的多模态 token、缓存命中与写入、reasoning、tool_choice 四态、并行调用、结构化输出、错误码与状态码、流式事件序列、Anthropic 版本分支、只读预热。

### 协议线：录制 → 分析 → 复算（三套协议）

```bash
scripts/protocol-e2e.sh
```

录下三套协议的请求，跑 `ctxlab wire`，断言**每套协议的复算与上游记账都差 0**，且成分切分按协议生效：

```
OK  协议识别: {'openai': 2, 'responses': 1, 'anthropic': 1}
OK  openai     上游   53  复算   53  差 0
OK  responses  上游   86  复算   86  差 0
OK  anthropic  上游   57  复算   57  差 0
OK  4 次请求，复算与上游记账全部一致
```

mock 供应商是本地真模型服务——不花钱、不依赖真 provider，可反复跑。

## 边界

只读。不压缩、不写回、不干预、不注册插件、不主动部署。

### 透明转发模式（`ctxpipe --upstream`）

已存在，不是新架构：宿主把 baseURL 指向 ctxpipe，ctxpipe **原样转发**给真实上游，
同时录下请求体。转发用原始 body（不改一个字节），只对**录制副本**脱敏，
**header 一个字都不落盘**，SSE 流式透传。

纪律：

- **默认走 `--mock`。** 真上游要显式指定 `--upstream`。
- 传输层失败重试一次（4xx/5xx 不重试——那是上游的答案，重试只会打穿限流账）。
- 上游失败时宿主只看到稳定的 502，Go 错误串只写本地日志——不把内部细节甩给宿主打断会话。

不做「透明 MITM」：CA 注入拿到的字节和 baseURL 指向拿到的是同一批字节，
而宿主内部账（压缩因果、文件/命令账、agent 树）根本不在 wire 上，插在哪儿都看不见。

## 已删除的路

会话 JSONL 重建路径（`ctxlab omp` / `ctxlab pi`）已整条删除。决定与证据见 [`jsonl-path-removed.md`](jsonl-path-removed.md)。

## 下一步

| 阶段 | 内容 | 状态 |
|---|---|---|
| P0.5 | 录制层 + mock 供应商 + 分析层 + 回归脚本 | ✅ 完成 |
| **P1** | **Web 面板**（静态 HTML，无框架，四个标签页） | ✅ 完成 |
| **P1.5** | **mock 供应商覆盖 OpenAI Chat / Responses / Anthropic 三套协议表面** | ✅ 完成 |
| **P2** | **三套协议的分析器适配**（录制层按路径识别协议，分析层按协议分派口径） | ✅ 完成 |
| **P2.5** | **五家真实宿主实测接入**（omp / pi / codex / dsh / claude / opencode） | ✅ 完成 |
| P3 | 「定位」视图（分支选择路径） | 待做 |
