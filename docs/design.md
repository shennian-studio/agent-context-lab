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
| **中间代理** | `internal/proxy`、`cmd/ctxlab proxy` | 站在宿主与上游之间：进来 → **协议官方 SDK 反序列化** → 分析 → 序列化 → 发上游。转发默认走原始字节 |
| **mock 供应商** | `internal/provider` | OpenAI / Anthropic 兼容的模型服务：`/v1/models`、`/v1/chat/completions`、`/v1/responses`、`/v1/messages`、`/v1/messages/count_tokens`，usage 为真实 token |
| **分词器** | `internal/tokenizer` | cl100k_base 精确分词。**只服务 mock 供应商**（让它像真上游一样报 usage）；分析侧不用 |
| **脱敏** | `internal/redact` | 字节级打码密钥字段，不扰动其余字节 |
| **分析层** | `internal/wire` | 切分请求体 → **语义分类 + 构成块** / 工具定义 / 演进 / 消息明细；读响应 usage → 上游自记的总量 |
| **Web 面板** | `internal/web` | 自包含单文件 HTML，四个标签页。组成视图是 **treemap**（squarify 两层嵌套） |
| **CLI** | `cmd/ctxlab wire` / `web` | 终端渲染 + JSON 输出 + HTML 面板 |
| **回归** | `scripts/mock-e2e.sh`、`scripts/capability-e2e.sh`、`scripts/protocol-e2e.sh`、`scripts/proxy-e2e.sh` | 主线：起 mock → 真跑 omp → 断言上下文叠加与分类切分；能力线：打 mock 供应商断言协议表面 60 项；协议线：录三套协议 → 跑分析器 → 断言每套的语义分类正确；代理线：三套协议走通全链路 + 转发字节透明 |

### 中间代理：为什么用官方 SDK，为什么不转发 SDK 的输出

**用官方 SDK 反序列化**：手搓的 JSON 结构只是「我们以为的协议」，
官方 SDK 的类型定义是「协议实际的形状」。两者差在联合类型的字段组合、
omitempty 规则、多模态块的嵌套结构——差一处，切出来的构成就跟着错。

依赖：`github.com/anthropics/anthropic-sdk-go` v1.84.0、
`github.com/openai/openai-go` v1.12.0。

**转发走原始字节，不走 SDK 往返**：实测 SDK 往返会重排键、
**丢掉它不认识的字段**（`weird_unknown_field` 直接消失）。
代理是观测工具，不是改写工具——`--rewrite` 开关留着做实验，默认关。

**不拦流量**：路径不认识就原样转发；SDK 解析失败也照样转发。
宿主可能是对的，SDK 可能漏了新字段。拦住流量比转发出去更糟。

### 一条已撤销的不变量

**「分析器独立复算的 prompt token == mock 供应商上报的 prompt token」这条不变量已经撤销。**

它是「分析 token 用量」时代的产物：分析器自己分词，再跟上游对账。
本项目做的是**可视化理解上下文**——构成用字符数表达，token 只用上游自记的总量。
成分层面不分词，这条不变量没有存在意义，连同复算链路一起删掉了。

保留下来的 mock 上游自己的 usage 只是**模拟上游行为**，不是分析器的账。

### 仍然守着：录制保真

录到的必须是宿主真正发出去的字节，不能被脱敏扰动、不能被 map 往返重排键。

守住它需要：

1. **字节级脱敏**——`internal/redact` 只替换密钥字段的值，键顺序与其余字节原样保留
2. **原始字节保真**——请求体用 `json.RawMessage` 传递；经 map 往返会重排键，
   字节一变，记录到的就不是宿主真正发的东西了

**归一入口唯一**这条也还在：多模态解析（`tokenizer.ContentParts`）与
Responses input 归一（`tokenizer.ResponsesInput`）都放在 tokenizer 里，
provider 用同一份实现。分析侧不再分词，但 mock 上游算 usage 还要用——
两边各写一套，mock 报的数就会跟它自己的实现对不上。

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
| **上下文构成（字符）** | 请求体里各语义分类与构成块的字符数 | **精确**，且与上游用什么分词器无关。treemap 的面积就是它 |
| **上游自记 `prompt_tokens`** | 上游自己记的总量 | **权威、精确、免费、已在录**。上游没报就标「token 未计」 |

**分析侧不算 token。** 成分层面不分词、不估图片/音频/文件的 token。
token 只有一个数：上游自记的总量。

「字符 × 系数 = token」一律禁止——那是折算，不是计量。

### 语义分类与构成块

分析层把请求体切成**语义分类**（`internal/wire/category.go`）：

```
system / tools / user / inject / skill / assistant / tool
```

分类内部再切**构成块**（`internal/wire/block.go`），按来源合并：
工具按工具名、技能按技能名、注入按来源名。块带**完整原文**——
点开看的就是它，这是「可视化理解上下文」与计量的根本差别。

注入与技能靠**内容特征**识别，不看宿主内部状态：

- `<skill_content name="xxx">` → 技能注入
- `Agent xxx sent a message:` → 注入上下文

这跟 dsh-context 的做法一致——它也是靠内容特征识别注入的。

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

**归一入口唯一**：多模态解析（`tokenizer.ContentParts`）与 Responses input 归一（`tokenizer.ResponsesInput`）都放在 `internal/tokenizer`，provider 用同一份实现。分析侧不再分词，但 mock 上游算 usage 还要用——两边各写一套，mock 报的数就会跟它自己的实现对不上。

### 多宿主实测

mock 供应商要能服务真实 agent 宿主。实测六家（omp / pi / codex / dsh / claude / opencode）
打同一个本地 mock 供应商，全部 200，且每轮都能正确切分出语义分类与构成块。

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
| **上下文构成** | 这轮上下文实际由哪些内容组成？各占多少？点开看原文 | ✅ 真值 | CLI + 面板「上下文构成」 |
| **演进时间线** | 上下文是怎么长起来的？哪一轮涨在哪？ | ✅ 真值 | CLI + 面板「演进时间线」 |
| **消息** | 每条消息是什么、多大？ | ✅ 真值 | 面板「消息」 |
| **工具** | 实际发出去的工具定义有多大、被调用了多少次？ | ✅ 真值 | 面板「工具」 |

早期路线图里的「事件」（压缩/剪枝过程）与「定位」（分支选择）两个视图**未做**——
请求体只有结果、没有过程，wire 上原理性看不到。

**上下文构成视图是 treemap**（squarify 两层嵌套：分类 → 块），
不是表格——表格要人逐行读，treemap 一眼看出「工具定义占了一半」。
每块可点开看**原文**：系统提示词全文、工具 schema、消息正文。

**布局在 Go 侧算，浏览器只画。** `internal/web/treemap.go` 移植了
Bruls/Huizing/van Wijk 的 squarify 算法，算完把几何坐标内嵌进面板数据。
理由是「块有没有互相盖住」「面积是不是正比于字符数」是最要紧的两个几何性质，
**必须能被 Go 测试断言**——曾经真出过这个 bug：块用的是 inner area 的
局部坐标，导致所有分类的块都画到 SVG 原点、互相盖住，而当时的
字符串测试完全抓不到。现在 `internal/web/treemap_test.go` 逐条断言
不重叠、不越界、面积正比。

**消息级明细**：每条消息的角色、类型（文本/推理/工具调用/工具结果）、字符数、内容预览。这是「点开看每条消息」的基础数据。

## 计量口径

**分析侧不做 token 计量。**

上下文构成用**字符数**表达——精确、provider 无关、线格式上直接就有。
token 只有一个数：上游自记的 `usage.prompt_tokens` / `input_tokens`，直接采信。

- 上游返回 `usage` → token 精确值，直接采信
- 上游没返回 → 只给字符，明确标「token 未计」

推算出来的 token 会被当成实测值用。「字符 × 系数 = token」这类折算一律不做。

分析器要能同时读两种响应形态：非流式的 JSON 对象，流式的 SSE 文本（`usage` 在最后一个带 usage 的 data 块里）。**agent 宿主几乎都用 `stream:true`，只认 JSON 会漏掉全部 token。**

### 边界：只读，不管数

**本项目研究上下文结构，不管理 token 数量。**

不算预算、不设阈值、不告警、不触发压缩、不算定价、不给优化建议。
「管理 token 数量」是**宿主**的职责（omp 自己管压缩），我们做不了也不该做——
我们只是观测台，连宿主内部状态都看不到。

推论：**任何需要「精确到能触发行为」的 token 数字，对我们都是过度设计。**
总量用上游自记值（权威、免费、已在录），构成用字符数表达——
这条链路已经能回答用户的问题，再往上加精度就是给自己找活干。

## 能力边界

**能给**：

- **上下文构成**（语义分类 + 构成块，每块带原文）
- **构成的可视化**（treemap，一眼看出谁占地方）
- **注入与技能的识别**（靠内容特征，不依赖宿主内部状态）
- 上下文演进（每轮请求体字符数与增量，逐轮 treemap）
- **上游自记的 token 总量**（上游返回 `usage` 时——mock 供应商总是返回）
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

### 协议线：录制 → 分析 → 切分（三套协议）

```bash
scripts/protocol-e2e.sh
```

录下三套协议的请求，跑 `ctxlab wire`，断言**每套协议的语义分类都切得对**，
且分类大小与块之和一致（treemap 的面积靠它）：

```
OK  协议识别: {'openai': 2, 'responses': 1, 'anthropic': 1}
OK  openai     上游   53 token     205 字符
OK  responses  上游   86 token     217 字符
OK  anthropic  上游   57 token     191 字符
OK  anthropic  分类 ['assistant', 'system', 'tool', 'tools', 'user']  工具 ['bash']
OK  responses  分类 ['system', 'tool', 'tools', 'user']  工具 ['bash']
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
