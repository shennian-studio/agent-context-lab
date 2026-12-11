# 上下文可视化工具台 · 设计

> 状态：P0.5 线格式路径已落地（`ctxpipe` 录制 + `ctxlab wire` 分析），2026-12-11
> 定位：**只读的上下文可视化工具台**。回答「这轮上下文里到底有什么、怎么跑的」。
> 不做压缩，不做写回，不做干预。

> **历史资料说明**：本文档第 3 章（五家 agent 存储调研）、第 4 章（计量口径里的推算方法）、
> 6.5 节（线格式 vs JSONL 对比）、7.4 节（pi 偏差）记录的是**会话 JSONL 重建路径**的调研与实测。
> 该路径已于 2026-12-11 整条删除，代码不再存在。保留这些内容是因为它们记录了「为什么删」的证据。
> 删除记录见 [`jsonl-path-removed.md`](../jsonl-path-removed.md)。
> **现状：只有线格式一条路径。**

---

## 1. 范围与边界

**做什么**：录下 agent 宿主真正发出去的请求体（线格式），然后用图和表让人看懂它的构成、演进和关键节点。

**不做什么**：

- 不实现压缩器
- 不写回宿主
- 不做遗忘/干预策略
- 不从会话文件重建上下文（该路径已删除）

原因：干预的前提是「知道自己在动什么」。先把尺子做准。

**为什么不用会话文件**：会话 JSONL 是上下文的残骸，不是上下文。重建就得猜，猜错的部分混在报告里看不出来。见 [`jsonl-path-removed.md`](../jsonl-path-removed.md)。

## 2. 四个视图

工具台的全部内容就是这四个视图。任何后续功能要么落进其中一个视图，要么不属于本项目。

### 视图 1 · 组成（Composition）

**问题**：这一轮上下文里，各部分占多少？

把上下文拆成互斥的成分，给出条目数、字符数、token 数、占比：

| 成分 | 含义 |
| --- | --- |
| `system_prompt` | 系统提示词（不含工具定义） |
| `tool_def` | 工具 schema |
| `developer` | 开发者指令 |
| `user` | 用户输入 |
| `assistant` | assistant 文本输出 |
| `reasoning` | 思考内容 |
| `tool_call` | 工具调用参数 |
| `tool_result` | 工具返回内容 |
| `summary` | 压缩摘要 |

**关键区分：活跃上下文 vs 路径累计。**

这是本项目最重要的一个建模决定。一次压缩之后，压缩前的消息已经不在模型窗口里了，但它们仍然躺在会话文件里。如果按文件统计，会得出「上下文有 400 万字符」这种完全误导的结论。

- **活跃上下文**：最后一次压缩的 `firstKeptEntryId` 及其之后的条目，加上那次压缩的摘要
- **路径累计**：从根到活动叶子的全部条目（历史全量）

两个口径都出，默认展示活跃上下文。

### 视图 2 · 演进（Evolution）

**问题**：上下文水位是怎么长起来的？

逐轮展示 `promptTokens` / 消息 token / 工具 schema token / 输出 / 缓存读 / 成本。压缩事件在这条曲线上表现为断崖。

### 视图 3 · 事件（Events）

**问题**：中途发生了什么？

压缩事件（时间、方式、压缩前后 token、保留率、摘要长度、读写文件清单）、工具调用分布（按参数体积排序）、剪枝痕迹（omp 的 `prunedAt` 标记的 toolResult、pi 的 `context_edit` 条目）。

### 视图 4 · 定位（Locator）

**问题**：为什么这一轮是这条路径？

会话文件里会出现多条分支。工具台需要说明「当前上下文」是怎么选出来的。**两个宿主的选法不同，不能共用一套规则**：

| 宿主 | 活动叶子规则 |
| --- | --- |
| omp | 所有叶子中**时间戳最新**的那个 |
| pi | **文件最后一条**；`model_usage` 条目捕获的 `activeLeafId` 优先，捕获的叶子不存在才回退 |

上下文路径 = 沿 `parentId` 回溯到根。

不做这个，视图 1–3 的数字就没有确定的含义。

## 3. 五家 agent 的上下文存储（实测，历史资料）

> ⚠️ **本章记录的是会话 JSONL 重建路径的调研**。该路径已删除（见 [`jsonl-path-removed.md`](../jsonl-path-removed.md)）。
> 本章保留作为「为什么不用会话文件重建」的证据，以及未来支持多宿主时对各家存储格式的参考。
> **注意**：这些格式信息只能用来回答「宿主把什么落盘了」，不能用来回答「上下文里有什么」——后者只有线格式能给。

全部经实测确认，非推测。这是「通用工具台」需要面对的现实差异。

| | omp（本机） | pi | dsh | claude code | codex |
|---|---|---|---|---|---|
| **主体** | `~/.omp/agent/sessions/-tmp/*.jsonl` | 本机 `~/.omp/agent/sessions/`（oh-my-pi v18.11.3）；官方 `~/.pi/agent/sessions/--<cwd>--/*.jsonl` | `~/.dsh/sessions/<ws>/<uuid>/session.v4.jsonl.zstd` | `~/.claude/projects/<enc-cwd>/<uuid>.jsonl` | `~/.codex/sessions/YYYY/MM/DD/rollout-*.jsonl` |
| **格式** | JSONL | JSONL (v3) | JSONL + zstd | JSONL | JSONL |
| **判别** | `type` + `id`/`parentId` 树 | 同上 | `type`=`ns/event` + `seq` | `type` + `parentUuid` | `type` + `payload` |
| **非上下文条目** | `title_change` `model_change` `thinking_level_change` `service_tier_change` | `usage`/`model_usage` `label` `custom` `session_info` `model_change` | `job/*` `approval/policy` `sandbox/mode` `command/*` | `mode` `permission-mode` `queue-operation` `last-prompt` | `event_msg` 全族 |
| **系统提示词** | 独立 system message | system message 的 `sections{}` | `system/message` 事件 | **不落盘** | `session_meta.base_instructions.text` |
| **工具定义** | system message 内嵌 | `toolsAdded[]`/`toolsRemoved[]` 增量 | `request/header.tools[]` | `attachment{agent_listing_delta}` 增量 | **不在会话**，在模型目录 JSON |
| **项目指令** | — | `AGENTS.md` → `sections.project_context` | — | `CLAUDE.md` | `world_state.state.agents_md` |
| **压缩** | `compaction{summary,firstKeedEntryId,tokensBefore,tokensAfter,method}` | `compaction{summary,firstKeptEntryId,tokensBefore}` | `compaction/start\|end\|summary` | 未验证 | `thread_items` item type=`contextCompaction` |
| **剪枝** | `prunedAt` 字段 + `ttsr_injection` | `context_edit{targetId,replacement}` | `compaction/prune{shadowedSeqs,shadowedTokenCount}` | 未验证 | 未验证 |

### 3.1 omp 的 content part 结构（实测）

`message.content` 是数组，part 类型：

| role | part 类型 | 计数（12-09 会话） |
| --- | --- | --- |
| assistant | `text` | 517 |
| assistant | `thinking` | 1944 |
| assistant | `toolCall` | 1869 |
| toolResult | `text` | 1870 |
| user | `text` | 354 |
| developer | `text` | 7 |

要点：

- omp 的角色名是 `toolResult`，不是 `tool`
- 工具调用在 assistant 消息的 `toolCall` part 里；`toolCallId`/`toolName` 在 toolResult 消息上
- `custom` 条目的 `customType` 取值：`tool_execution_start`（含 args/toolCallId/toolName/intent）、`session_exit`、`system-prompt-digest`、`todo_hud_state`
- `compactionEpoch` 是压缩代数（每压缩一次 +1），不是压缩次数的替代品

### 3.2 codex 侧车 SQLite（实测 schema）

| 库 | 关键表 | 行数 |
|---|---|---|
| `thread_history_1.sqlite` | `thread_turns` / `thread_items` | 279 / 15255 |
| `state_5.sqlite` | `threads` / `thread_dynamic_tools` | 17 / 0 |

**codex SQLite 是派生投影，不是独立真相。** `thread_history_projection_state{next_rollout_byte_offset,next_rollout_ordinal}` 是水位线（实测某线程 61689587 / 15519）。JSONL 为唯一真相。

### 3.3 pi 的上下文构建管线（官方 session-format）

**这是本项目最重要的方法论结论：会话文件不是聊天记录，是「上下文产生操作的日志」。**

压缩、剪枝、切分支这些会改变模型窗口的操作，pi 全部**持久化成了条目**。所以会话文件本身就足够重建窗口内容，不需要 HTTP dump 当 oracle。

官方三段式管线（`buildContextEntries` → `buildSessionProjection` → `buildSessionContext`），**全部只读文件里的条目**：

**① `buildContextEntries()`** — 从当前 leaf 回溯到根，处理压缩：

- 路径上有多个 `CompactionEntry` 时用**最新那个**
- 顺序 = `compaction` 条目本身 → `[firstKeptEntryId, compaction)` 之间的**非 system** 条目 → `compaction` 之后的条目
- **压缩前的 system message 折叠进 checkpoint，不回放**

**② `buildSessionProjection()`** — 对每个 target 应用 `context_edit`：

- `replacement: null` → target **不进模型上下文**（原始记录在 raw history / UI / 导出 / 记账里原样保留）
- 非 null → 只替换内容，role 与元数据不变
- 同一 target 多次 edit：**活跃分支上最新的那个赢**；edit 是**分支相对**的

**③ `buildSessionContext()`** — 组装最终消息列表：

| 条目类型 | 产生的消息 |
|---|---|
| `compaction` | 完整 system checkpoint + `compactionSummary` |
| `message` | 存下的 `AgentMessage` |
| `branch_summary` | `branchSummary` |
| `custom_message` | `CustomMessage` |
| `context_edit` / `usage` / `custom` | 无 |

**模型最终看到**：`system(checkpoint) + summary + firstKeptEntryId 起的消息`

#### pi 的压缩机制

- 触发：`contextTokens > contextWindow - reserveTokens`（reserve 默认 16384，`~/.pi/agent/settings.json`）
- 切点：从后往前累积 token 估算直到 `keepRecentTokens`（默认 20k）
- **合法切点**：user / assistant / bashExecution / custom 消息；**绝不在 tool result 处切**（tool result 必须跟它的 tool call 一起）
- 单个 user-message span 超预算时在 span 内部切（split user-message span），生成两份摘要合并
- `tokensBefore` 从**重建后、已应用 context_edit 的投影**重算
- 摘要序列化：`serializeConversation()`，**省略 thinking block**，**tool result 截断到 2000 字符**

#### 能推出 / 不能推出

| 能精确推出 | 不能推出 |
|---|---|
| 哪些条目在窗口里、顺序、角色、内容 | provider 实际计费 token |
| 压缩摘要、system checkpoint 的实际形态 | 真实字节序列（StablePrefix 冻结、wire 序列化、图片 token 规则） |
| `context_edit` 造成的剔除/替换效果 | 宿主没落盘的部分（如 claude code 的系统提示词） |

## 4. 计量口径（历史资料：会话 JSONL 路径的方法论）

> ⚠️ **本章记录的是会话 JSONL 重建路径的计量方法**，该路径已删除（见 [`jsonl-path-removed.md`](../jsonl-path-removed.md)）。
> 线格式路径的计量口径简单得多：上游返回 `usage` 就是精确 token，没有就只给字符并标「未计」，**不做任何折算**。
> 本章保留作为「为什么不做折算」的历史记录。

这是工具台可信度的核心。**分级标注，不混用。**

### 4.1 精确值：宿主自记

omp 在 `message.contextSnapshot` 与 `message.usage` 里记录了它自己的账：

```json
"contextSnapshot": { "promptTokens": 203317, "nonMessageTokens": 7308,
                     "toolSchemaTokens": 4322, "compactionEpoch": 2 },
"usage": { "input": 203317, "output": 149, "cacheRead": 183296,
           "cacheWrite": 0, "totalTokens": 203466, "reasoningTokens": 0,
           "cost": { "input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0, "total": 0 } }
```

工具台直接采信这些数字：

- `promptTokens` / `nonMessageTokens` / `toolSchemaTokens` → 视图 1 的 `tool_def`、`system_prompt` 两行是**精确值**
- `usage.*` → 视图 2 的水位与成本是**精确值**

**pi 没有 `contextSnapshot`。** pi 只有 `usage`，所以：

- **pi 的 prompt = `usage.input` + `usage.cacheRead`**（pi 的 `input` **不含**缓存；omp 相反——omp 的 `input` 就是 prompt 全量）
- pi 的工具定义与系统提示**只能重建后估算**，全部标 `估算`，没有任何精确行

### 4.2 估算值：成分内部拆分

宿主只记总量，不记「这 203317 个 token 里有多少是 reasoning」。所以成分内部的 token 数是折算出来的：

```
ratio = 末轮 MessageTokens / 活跃段消息字符总数
某成分 token ≈ 该成分字符数 × ratio
```

**为什么必须用末轮而不是首轮**：末轮的 `MessageTokens` 恰好等于当前活跃上下文里全部消息内容的 token，除以对应的活跃段字符数就得到比例。拿首轮去除以全路径字符数会严重低估（实测偏差 4 倍以上）。

**为什么必须用活跃段而不是全路径**：压缩前的消息已不在窗口里，却仍躺在文件里。分母算错，比例就错。

标注方式：成分表里 `口径` 列写 `精确` 或 `估算`，JSON 里 `exact: true/false`。不假装精确。

### 4.3 校验方法

成分表 token 合计应当等于宿主自记的 prompt（omp: `contextSnapshot.promptTokens`；pi: `usage.input + usage.cacheRead`）。这不是巧合——比例就是这么定义的——但它能抓住「活跃段边界算错」「某类成分漏计」这类 bug。P0 的回归测试就钉住了这条不变量。

容差 = 成分数 - 1（每个成分向下取整）。omp 9 类 → ±8；pi 8 类 → ±8。

## 5. 校准 oracle

不同宿主的落盘程度不同，可校准的素材也不同：

| 宿主 | oracle | 用途 |
| --- | --- | --- |
| omp | `~/.omp/logs/http-400-requests/*.json` 存**完整组装后真正发出去的请求体**：`{provider,api,model,method,url,headers,body{model,messages[],stream,tools[],max_completion_tokens},errorResponse}` | 校准「落盘的会话」与「真正发出去的上下文」的差 |
| pi | 官方 `docs/session-format.md` + `docs/compaction.md` | **格式契约 + 构建管线的权威定义** |
| dsh | 事件溯源，`request/header{tools[38]}`、`request/context{provider,model,contextWindow}` | 工具集与窗口大小 |
| claude code | `agent_listing_delta{isInitial:true, addedTypes}` | 工具集重建（fork/resume 未验证） |
| codex | `thread_items.item_json` | item 类型分布 |

### 5.1 omp 线格式实测成分（12-09 会话）

以 `http-400-requests` dump 为准，真正发出去的消息体里：

| 成分 | token | 占比 |
| --- | --- | --- |
| tool_calls 参数 | 245,015 | 38.0% |
| tool_result | 174,013 | 27.0% |
| reasoning | 163,008 | 25.3% |
| tools schema | 19,477 | 3.0% |
| user | 17,116 | 2.7% |
| assistant 文本 | 13,983 | 2.2% |
| system | 11,869 | 1.8% |

tool_calls 参数 Top：bash 121,913（×364）、write 113,681（×51）、edit 7,894（×1）。

**结论：工具调用参数是上下文第一大户。** 这是工具台要让人一眼看到的东西。

## 6. 与 dsh-context 的功能对照

参考实现：`ref-project/context/dsh-context`（bowenliang123/dsh-context，Apache-2.0，5737 stars，v0.92.0）。⚠️ 要求 `dsh >= 0.2.0-rc.2`，laptop 当前 `0.1.7-rc.2`，跑不起来。

| 能力 | dsh-context | 本项目 |
| --- | --- | --- |
| 成分分类 | `Category = user\|inject\|skill\|assistant\|tool` | 9 类，含 `reasoning` / `tool_def` / `system_prompt` / `summary` 分开计 |
| 里程碑 | `MilestoneKind = compaction\|prune\|skill\|agent\|spawn\|model\|longest` | 压缩 + 剪枝 + 工具分布 |
| 生效段 | `EffectiveSection` / `PromptChange` | 活跃段边界（`firstKeptEntryId`）+ 路径累计双口径 |
| 价格 | `PriceTriple{hit,miss,write,out}` | 采信宿主 `usage.cost`（omp 自记四档） |
| 币种 | `CostCurrency usd\|cny` | 跟随宿主 |
| 差异 | `DiffOp same\|del\|ins` | 无（只读，不需要 diff） |
| 存储 | 事件溯源 | 树（omp/pi）+ 事件（dsh） |

**可以借鉴的**：`EffectiveSection` 的思路——「当前生效的上下文」和「历史全量」必须分开，这是对的。

**不借鉴的**：dsh-context 的类型系统是为「可写回」设计的（`DiffOp`、`PromptChange`）。本项目只读，不需要。

## 6.5 线格式 vs JSONL 重建（实测对比，历史资料）

> ⚠️ 本节记录的是删除前的对比实测。**JSONL 重建路径已整条删除**，现在只有线格式一条路径。
> 保留本节是因为它就是删除决定的证据。

**同一会话，两条路径的成分比例差 ~2pp，成分种类不同（thinking 是否被计入取决于 provider）。**

| 路径 | 数据源 | 可信度 | 适用 |
|---|---|---|---|
| 线格式 | `ctxpipe` 录制的真实请求体 | **真值** | 当前上下文构成、工具定义、消息序列 |
| JSONL | 宿主落盘的会话文件 | **推测**（成分比例差 ~2pp，token 估算） | 离线/历史审计、压缩回溯、分支选择 |

**当时的结论是「线格式是主路径，JSONL 只在离线或历史场景用」。实际执行时发现：保留一条推算路径的唯一价值是「接不到管道时的兜底」，但它给的是推算值，用户仍无法判断该不该信——错的尺子比没尺子更危险。因此于 2026-12-11 删除 JSONL 路径。**

`ctxpipe` 是一个本地 HTTP 代理（`cmd/ctxpipe`），宿主把 baseURL 指过来即可：

```
# mock 模式（离线实验）
ctxpipe --listen 127.0.0.1:8787 --mock --out ~/.ctxlab/captures

# 转发模式（真实 provider，录到 usage 精确 token）
ctxpipe --listen 127.0.0.1:8787 --upstream https://api.openai.com --out ~/.ctxlab/captures
```

宿主配置（以 omp 为例）：

```yaml
# ~/.omp/agent/models.yml
providers:
  ctxpipe:
    baseUrl: http://127.0.0.1:8787/v1
    api: openai-completions
    apiKey: '123456'
    models:
    - id: probe
      name: probe
      contextWindow: 128000
      maxTokens: 8192
```

切换模型：`omp --model ctxpipe/probe`。

安全：Authorization 头不落盘；请求体中密钥字段打码；录制文件 0600 权限，只留本地。

## 7. 实现

### 7.1 结构

```
cmd/ctxpipe/main.go        本地 HTTP 录制服务：录下宿主真正发出去的请求体
                           --mock 模式扮演模型服务（可返回 tool_call 驱动多轮）
internal/wire/wire.go      解析录制文件 → 成分构成 / 工具定义 / 演进
cmd/ctxlab/main.go         CLI：ctxlab wire <files> [--json out.json]
scripts/mock-e2e.sh        起 mock 供应商 → 真跑 omp → 断言上下文叠加 → 打印分析
```

**容错**：解析器用 `json.RawMessage` 逐字段解，字段类型不匹配只跳过该字段而不是丢弃整条。

### 7.2 JSON 契约（Web 面板消费）

```jsonc
{
  "source": "/root/.ctxlab/captures/capture-20261211-073434.jsonl",
  "summary": {
    "requests": 6,
    "models": ["probe"],
    "protocols": ["openai"],
    "finalChars": 27395,
    "finalTokens": 0,
    "tokensExact": false,      // 上游返回 usage 时为 true
    "toolSchemaChars": 16423,
    "toolCount": 11
  },
  "requests": [
    {
      "seq": 6,
      "timestamp": "2026-12-11T07:34:37Z",
      "model": "probe",
      "protocol": "openai",
      "stream": true,
      "messageCount": 12,
      "toolCount": 11,
      "totalChars": 27395,
      "deltaFromPrev": 38,
      "hasReasoning": false,
      "components": [            // 上下文成分构成
        { "kind": "system_prompt", "count": 1, "chars": 10565 },
        { "kind": "tool_def",      "count": 1, "chars": 16423 },
        { "kind": "user",          "count": 1, "chars": 217 },
        { "kind": "tool_call",     "count": 5, "chars": 150 },
        { "kind": "tool_result",   "count": 5, "chars": 40 }
      ],
      "tools": [                 // 实际发出去的工具定义
        { "name": "bash", "descriptionChars": 904, "paramsChars": 591, "totalChars": 1499 }
      ]
    }
  ]
}
```

### 7.3 已验证行为（线格式路径）

**录制层（`ctxpipe`）**：

- 录下宿主真正发出去的请求体——零推测
- Authorization 等凭证头不落盘；请求体密钥形态字段打码
- 录制文件 0600 权限
- OpenAI 与 Anthropic 两种协议，非流式与流式都支持
- mock 模式可返回 `tool_call` 驱动宿主执行工具并回传结果，多轮上下文真叠加

**分析层（`ctxlab wire`）**：

- 成分构成：逐段切分请求体，给出条目数与字符数
- 工具定义：逐个列出 description / schema 字符数
- 演进：每轮请求体字符数与增量
- token：上游返回 `usage` 时为精确值，否则明确标出「未计」，不做折算

**端到端回归**（`scripts/mock-e2e.sh`）：

```
OK  requests=6  tool_calls=5  tool_results=5
OK  message counts: [2, 4, 6, 8, 10, 12]
OK  body bytes:     [28613, 28846, 29079, 29312, 29545, 29778]
```

断言的是行为而非文本：必须出现 `assistant(tool_calls)` 与 `tool(tool_result)` 交替叠加，消息数与请求体字节数必须单调增长。

### 7.4 会话 JSONL 路径（已删除）

`ctxlab omp` / `ctxlab pi` 及其 `internal/omp`、`internal/pi`、`internal/report` 已整条删除。

原 pi 偏差记录（供追溯）：`context_edit` 未扣除、活跃叶子取值规则、压缩保留区间、`usage` 条目处理——随代码一并移除。

删除理由与实测证据见 [`jsonl-path-removed.md`](../jsonl-path-removed.md)。

## 8. 路线

| 阶段 | 内容 | 状态 |
| --- | --- | --- |
| P0.5 | `ctxpipe` 线格式录制 + mock 供应商 + 多轮回归 + `ctxlab wire` | ✅ 已落地 |
| P1 | Web 面板（静态 HTML，无框架） | 待做 |
| P2 | 多宿主支持（dsh / claude / codex） | 待做 |

**排序依据是可证伪性**：线格式对任何 OpenAI / Anthropic 协议宿主都成立，宿主无关；接不上的宿主需要逐个逆向各家存储格式，排后面。

## 9. 未验证项

线格式路径：

- 上游返回 `usage` 的场景尚未实测（转发模式需要真实 provider，未在授权范围内验证）
- Anthropic 协议只验证了请求体解析与响应构造，未接真实 Anthropic 宿主
- 压缩/剪枝过程在线格式里看不到——请求体只有结果，没有过程。这是原理性缺口，不是 bug

历史调研（JSONL 路径，已删除，仅供追溯）：

- claude 压缩摘要的落点
- claude fork 场景下 `isInitial` 的 `agent_listing_delta` 是否断链
- dsh `request/context` 无 token 计量，只能靠 `request/header.tools[]` 重建工具 schema
- pi 的 `usage` 在不同 provider 下的完整字段（已验证 input/output/cacheRead/cacheWrite/reasoning/total/cost）
- omp 侧 `ttsr_injection` 机制未单独建模
