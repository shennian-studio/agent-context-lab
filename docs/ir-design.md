# 上下文可视化工具台 · 设计

> 状态：P0 已落地，2026-12-10
> 定位：**只读的上下文可视化工具台**。回答「这轮上下文里到底有什么、怎么跑的」。
> 不做压缩，不做写回，不做干预。

---

## 1. 范围与边界

**做什么**：把 agent 宿主的会话存储读出来，还原「这一轮真正送进模型的上下文」，然后用图和表让人看懂它的构成、演进和关键节点。

**不做什么**：

- 不实现压缩器
- 不写回宿主
- 不做遗忘/干预策略
- 不做 token 精确分词（成分内部拆分是按比例折算的估算）

原因：干预的前提是「知道自己在动什么」。先把尺子做准。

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

压缩事件（时间、方式、压缩前后 token、保留率、摘要长度、读写文件清单）、工具调用分布（按参数体积排序）、剪枝痕迹（`prunedAt` 标记的 toolResult）。

### 视图 4 · 定位（Locator）

**问题**：为什么这一轮是这条路径？

omp 支持 fork，一个会话文件里会出现多条分支。工具台需要说明「当前上下文」是怎么选出来的：活动叶子 = 所有叶子中时间戳最新的那个；上下文路径 = 沿 `parentId` 回溯到根。

不做这个，视图 1–3 的数字就没有确定的含义。

## 3. 五家 agent 的上下文存储（实测）

全部经实测确认，非推测。这是「通用工具台」需要面对的现实差异。

| | omp（本机） | pi | dsh | claude code | codex |
|---|---|---|---|---|---|
| **主体** | `~/.omp/agent/sessions/-tmp/*.jsonl` | `~/.pi/agent/sessions/--<cwd>--/*.jsonl` | `~/.dsh/sessions/<ws>/<uuid>/session.v4.jsonl.zstd` | `~/.claude/projects/<enc-cwd>/<uuid>.jsonl` | `~/.codex/sessions/YYYY/MM/DD/rollout-*.jsonl` |
| **格式** | JSONL | JSONL (v3) | JSONL + zstd | JSONL | JSONL |
| **判别** | `type` + `id`/`parentId` 树 | 同上 | `type`=`ns/event` + `seq` | `type` + `parentUuid` | `type` + `payload` |
| **非上下文条目** | `title_change` `model_change` `thinking_level_change` `service_tier_change` | `usage` `label` `branch_summary` | `job/*` `approval/policy` `sandbox/mode` `command/*` | `mode` `permission-mode` `queue-operation` `last-prompt` | `event_msg` 全族 |
| **系统提示词** | 独立 system message | system message 的 `sections{}` | `system/message` 事件 | **不落盘** | `session_meta.base_instructions.text` |
| **工具定义** | system message 内嵌 | `toolsAdded[]`/`toolsRemoved[]` 增量 | `request/header.tools[]` | `attachment{agent_listing_delta}` 增量 | **不在会话**，在模型目录 JSON |
| **项目指令** | — | `AGENTS.md` → `sections.project_context` | — | `CLAUDE.md` | `world_state.state.agents_md` |
| **压缩** | `compaction{summary,firstKeptEntryId,tokensBefore,tokensAfter,method}` | `compaction{summary,firstKeptEntryId,tokensBefore}` | `compaction/start\|end\|summary` | 未验证 | `thread_items` item type=`contextCompaction` |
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

## 4. 计量口径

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

成分表 token 合计应当等于 omp 自记的 `promptTokens`（允许 ±2 的舍入误差）。这不是巧合——比例就是这么定义的——但它能抓住「活跃段边界算错」「某类成分漏计」这类 bug。P0 的回归测试就钉住了这条不变量。

## 5. 校准 oracle

不同宿主的落盘程度不同，可校准的素材也不同：

| 宿主 | oracle | 用途 |
| --- | --- | --- |
| omp | `~/.omp/logs/http-400-requests/*.json` 存**完整组装后真正发出去的请求体**：`{provider,api,model,method,url,headers,body{model,messages[],stream,tools[],max_completion_tokens},errorResponse}` | 校准「落盘的会话」与「真正发出去的上下文」的差 |
| pi | 官方 `docs/session-format.md` | 格式契约 |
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

## 7. 实现

### 7.1 结构

```
cmd/ctxlab/main.go        CLI：ctxlab omp <files> [--json out.json] [--last N]
internal/omp/omp.go       会话解析：Entry / Message / Usage / Snapshot / Part / Session
                          ContextPath()  —— 沿 parentId 回溯选活动叶子
internal/omp/report.go    BuildReport() —— 活跃段 / 路径累计双口径统计
internal/report/report.go 渲染层数据契约 + 终端渲染 + JSON 输出
```

### 7.2 JSON 契约（Web 面板消费）

```jsonc
{
  "agent": "omp",
  "sessionId": "01a258e3-...",
  "source": "/root/.omp/agent/sessions/-tmp/....jsonl",
  "generatedAt": "2026-12-10T10:38:00Z",
  "entries": 6962,
  "live": {                       // 活跃上下文边界
    "afterCompaction": true,
    "compactionId": "c2d51e1d",
    "firstKeptEntryId": "0f7ccb1e",
    "compactionTimestamp": "2026-12-10T10:23:36.577Z",
    "entries": 490,
    "chars": 331747
  },
  "composition": [ /* 活跃上下文成分 */ ],
  "history":     [ /* 路径累计成分 */ ],
  "turns":       [ /* 水位演进 */ ],
  "compactions": [ /* 压缩事件 */ ],
  "tools":        [ /* 活跃段工具参数体积 */ ],
  "toolsHistory": [ /* 路径累计工具参数体积 */ ],
  "summary": { /* 峰值 / 累计 / 压缩次数 / 剪枝数 / 成本 */ }
}
```

### 7.3 P0 已验证行为

对 `2026-12-09` 真实会话（6962 条上下文路径条目）：

- 上下文路径正确沿 `parentId` 回溯，排除了 abandoned 的分叉支线
- 活跃段边界 = 最后一次 handoff 压缩的 `firstKeptEntryId`
- 成分 token 合计与 omp 自记 `promptTokens` 偏差 ≤ 3 token
- 剪枝计数：全路径 124 条，与独立统计一致
- 8 次压缩事件全部识别，保留率 11.1%–25.9%

## 8. 路线

| 阶段 | 内容 | 状态 |
| --- | --- | --- |
| P0 | omp adapter + CLI 报告 + JSON 契约 | ✅ 已落地 |
| P1 | pi adapter + Web 面板（静态 HTML，无框架） | 待做 |
| P2 | dsh / claude / codex adapter | 待做 |

**排序依据是可证伪性**：omp 有真实线格式 dump 当 oracle，pi 有官方格式文档当 oracle；dsh / claude / codex 是纯逆向，排在后面。

## 9. 未验证项

- claude 压缩摘要的落点
- claude fork 场景下 `isInitial` 的 `agent_listing_delta` 是否断链
- omp / pi `usage{}` 的完整字段
- dsh `request/context` 无 token 计量，只能靠 `request/header.tools[]` 重建工具 schema
