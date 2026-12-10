# 上下文归一化 IR 设计

> 状态：设计草案 v1，2026-12-10
> 基础：5 个 agent 上下文本体的实测盘点（omp / pi / dsh / claude code / codex）
> 参考实现：`ref-project/context/dsh-context`（dsh 侧已有成熟 IR，见 §7）

---

## 1. 范围

本项目**不实现压缩**。P0–P2 零写回：只读解析、归一化、报告。

要回答的问题是：

- 这轮上下文里到底有什么？各占多少 token？
- 哪些部分是可再生的（可忘）？哪些是冲突未消解的（不可忘）？
- 裁剪 `tool_calls` 参数能省多少？省了之后缓存前缀还剩多少？

## 2. 实测基础：5 家的存储结构

全部经实测确认，非推测。

| | omp（本机） | pi | dsh | claude code | codex |
|---|---|---|---|---|---|
| **主体** | `~/.omp/agent/sessions/-tmp/*.jsonl` | `~/.pi/agent/sessions/--<cwd>--/*.jsonl` | `~/.dsh/sessions/<ws>/<uuid>/session.v4.jsonl.zstd` | `~/.claude/projects/<enc-cwd>/<uuid>.jsonl` | `~/.codex/sessions/YYYY/MM/DD/rollout-*.jsonl` |
| **格式** | JSONL | JSONL (v3) | JSONL + zstd | JSONL | JSONL |
| **判别** | `type` + `id`/`parentId` 树 | 同上 | `type`=`ns/event` + `seq` | `type` + `parentUuid` | `type` + `payload` |
| **非上下文条目** | `title_change` `model_change` `thinking_level_change` `service_tier_change` | `usage` `label` `branch_summary` | `job/*` `approval/policy` `sandbox/mode` `command/*` | `mode` `permission-mode` `queue-operation` `last-prompt` | `event_msg` 全族 |
| **系统提示词** | 独立 system message | system message 的 `sections{}` | `system/message` 事件 | **不落盘** | `session_meta.base_instructions.text` |
| **工具定义** | system message 内嵌 | `toolsAdded[]`/`toolsRemoved[]` 增量 | `request/header.tools[]` | `attachment{agent_listing_delta}` 增量 | **不在会话**，在模型目录 JSON |
| **项目指令** | — | `AGENTS.md` → `sections.project_context` | — | `CLAUDE.md` | `world_state.state.agents_md` |
| **压缩** | `compaction{summary,firstKeptEntryId,tokensBefore,tokensAfter,method}` | `compaction{summary,firstKeptEntryId,tokensBefore}` | `compaction/start\|end\|summary` | 未验证 | 未验证 |
| **剪枝** | `prunedAt` 字段 + `ttsr_injection` | `context_edit{targetId,replacement}` | `compaction/prune{shadowedSeqs,shadowedTokenCount}` | 未验证 | 未验证 |

### 2.1 codex 侧车 SQLite（实测 schema）

| 库 | 关键表 | 行数 |
|---|---|---|
| `thread_history_1.sqlite` | `thread_turns` / `thread_items` | 279 / 15255 |
| `state_5.sqlite` | `threads` / `thread_dynamic_tools` | 17 / 0 |
| `memories_1.sqlite` | `stage1_outputs{raw_memory,rollout_summary}` | 0 |
| `goals_1.sqlite` | `thread_goals{objective,token_budget}` | 1 |
| `logs_2.sqlite` | `logs` | 25679 |
| `queue_1.sqlite` | `queued_items` | 0 |

上下文主体在 JSONL。SQLite 是**从 JSONL 增量投影出的索引**，不是独立真相——
`thread_history_projection_state{next_rollout_byte_offset, next_rollout_ordinal}` 是水位线
（实测某线程已投影到字节偏移 61689587 / ordinal 15519）。

**JSONL 是唯一真相，SQLite 可滞后。** adapter 以 JSONL 为准，SQLite 仅用于索引查询。

`thread_items.item_json` 的实测 type 分布（抽 2000 行）：

| type | 计数 | 含义 |
|---|---:|---|
| `reasoning` | 751 | 推理内容 |
| `agentMessage` | 621 | 模型输出 |
| `commandExecution` | 518 | 命令执行 |
| `fileChange` | 38 | 文件改动 |
| `userMessage` | 27 | 用户输入 |
| `webSearch` | 15 | 联网搜索 |
| `mcpToolCall` | 13 | MCP 调用 |
| `imageView` | 11 | 图片查看 |
| **`contextCompaction`** | **6** | **上下文压缩事件** |

`thread_turns` 状态分布：`completed` 228 / `interrupted` 30 / `failed` 19 / `inProgress` 7（轮次生命周期，非上下文）。

### 2.2 omp 的特例：真实线格式上下文

`~/.omp/logs/http-400-requests/*.json` 存有**完整组装后、真正发出去的请求体**：

```json
{provider, api, model, method, url, headers,
 body: {model, messages[], stream, stream_options, store, tools[], max_completion_tokens},
 errorResponse: {status, message}}
```

这不是会话记录，是上下文本体。**用作 omp adapter 的校准基准**（见 §8）。
局限：仅在 HTTP 400 时落盘。

实测成分拆解（799,152 字符 / 1043 messages / 12 tools）：

| 成分 | 字符 | 占比 |
|---|---:|---:|
| `tool_calls[].function.arguments` | 245,015 | **38.0%** |
| tool result 正文 | 174,013 | 27.0% |
| reasoning | 163,008 | 25.3% |
| tools schema | 19,477 | 3.0% |
| user 输入 | 17,116 | 2.7% |
| assistant 文本 | 13,983 | 2.2% |
| system 提示词 | 11,869 | 1.8% |

`tool_calls` 参数分布：`bash` 121,913 字符（×364）、`write` 113,681（×51）、`edit` 7,894（×1）——前两项占 96%。

## 3. 归一化结论

**可行。锚点是「角色」，不是「条目格式」。**

5 家的在线格式千差万别，但最终都收敛到 OpenAI/Anthropic 消息形状。归一化目标是：

```
{role, parts[], reasoning?}  +  {tool_call}  +  {tool_result}
```

### 3.1 不能归一化的部分（必须显式声明为不可用，不得造假）

| 项 | 问题 | IR 处理 |
|---|---|---|
| 会话结构 | omp/pi/claude 是 `id/parentId` 树（支持 fork）；dsh 是 `seq` 线性流；codex 是 rollout + turn_id | 有序列表 + 可选 `branch_of` |
| dsh 压缩 | `.jsonl.zstd` | adapter 负责解压 |
| codex 双源 | JSONL + 6 个 SQLite | `prov.source` 声明 `jsonl\|sqlite\|both` |
| claude 系统提示词 | 完全不落盘（内置在二进制） | `availability: unavailable` |
| 非上下文条目 | 每家都混装遥测/配置条目 | `kind` 分类，见 §4.4 |

## 4. 统一 IR

### 4.1 条目（Entry）

```ts
interface ContextEntry {
  id: string;                 // 宿主内稳定标识
  kind: EntryKind;            // 见 §4.4
  role?: Role;                // user | assistant | system | tool
  parts?: ContentPart[];      // 归一化后的内容部件
  reasoning?: string;         // 推理内容（独立计量）
  tool?: ToolInfo;            // kind=tool_call/tool_result 时
  tokens: TokenCount;         // 见 §4.5
  source: SourceRef;          // 宿主 + 路径 + 定位
  hash: string;               // 内容哈希，用于去重与稳定性判断
  mutability: Mutability;     // 见 §4.3
  cache_boundary?: CacheBoundary;
  prov: Provenance;           // 见 §4.2
}

interface ContentPart { type: "text" | "image" | "file" | "other"; text?: string; ref?: string; }
```

### 4.2 溯源（Provenance）——`prov`

```ts
interface Provenance {
  adapter: string;            // "omp" | "pi" | "dsh" | "claude" | "codex"
  source: "jsonl" | "sqlite" | "zstd" | "file" | "http-dump";
  locator: string;            // 文件路径 + 行号 / seq / item id
  replayed?: boolean;         // 是否由 adapter 重放推导而来
  completeness: "complete" | "delta" | "external" | "partial";
}
```

`completeness` 是关键字段，见 §4.3。

### 4.3 缺口声明字段（4 个，现在加成本≈0，后期补 adapter 必改）

**① `completeness`** —— 工具定义/系统提示词是否完整

| 值 | 含义 | 出现在 |
|---|---|---|
| `complete` | 完整快照 | omp system message、dsh `request/header` |
| `delta` | 增量，必须重放累积 | pi `toolsAdded[]`、claude `agent_listing_delta` |
| `external` | 在会话外，需另读 | codex 模型目录 JSON |
| `partial` | 只能部分重建 | claude 系统提示词（不落盘） |

**② `availability`** —— 数据是否存在

```ts
availability?: "available" | "unavailable" | "reconstructed";
```

claude 的系统提示词 = `unavailable`；pi 的 `sections.project_context` 可从 `AGENTS.md` 侧重建 = `reconstructed`。

**③ `source`** —— 见 `prov.source`，codex 双源时取 `both`。

**④ `mutability`** —— 可变性，决定「能不能忘」

```ts
type Mutability =
  | "immutable"     // 不可改：用户原始输入、已确认的结论
  | "replayable"    // 可重放：工具结果、文件内容（重新读即可）
  | "regenerable"   // 可再生：可由工具重新生成的中间产物
  | "referenced"    // 被后续条目引用，删了会断链
  | "volatile";     // 一次性：状态快照、临时探测
```

> 判定原则：**冲突未消解的内容既不可删也不可摘要**，标 `immutable` + `referenced`。

**⑤ `cache_boundary`** —— 供应商前缀缓存边界

```ts
interface CacheBoundary {
  position: number;           // 在前缀中的位置
  stable: boolean;            // 改动是否会导致前缀 miss
  cached_tokens?: number;     // 该段命中缓存的 token
}
```

只有 claude / codex 能给出真实缓存命中数（`cache_read_input_tokens` / `cached_input_tokens`）；
omp / pi 走 OpenAI-completions API，无 prompt cache 计量 → 留空而非填 0。

### 4.4 条目分类（`kind`）

参考 dsh-context 的 `Category`（`user|inject|skill|assistant|tool`），扩展为：

```ts
type EntryKind =
  | "system_prompt"   // 系统提示词（分段）
  | "project_context" // 项目指令（AGENTS.md / CLAUDE.md / world_state）
  | "skill"           // 技能注入
  | "tool_def"        // 工具定义
  | "user"            // 用户输入
  | "assistant"       // 模型输出文本
  | "reasoning"       // 推理内容
  | "tool_call"       // 工具调用及其参数
  | "tool_result"     // 工具执行结果
  | "summary"         // 压缩摘要
  | "attachment"      // 图片/文件
  | "injection"       // 运行时注入（ttsr_injection、custom_message）
  | "telemetry";      // 不参与模型上下文（title_change / job/* / event_msg …）
```

### 4.5 计量模型（TokenCount）

以 claude / codex 最完整的两个为基准：

```ts
interface TokenCount {
  input?: number;          // 总输入
  cached_input?: number;   // 缓存命中（claude: cache_read_input_tokens；codex: cached_input_tokens）
  cache_write?: number;    // 缓存写入（claude: cache_creation_input_tokens；codex: cache_write_input_tokens）
  output?: number;
  reasoning_output?: number;
  total?: number;
  context_window?: number;
  estimated?: boolean;     // true = 估算值，不得与实测混用
}
```

`estimated` 字段很重要：omp 的本地估算曾出现 2.5× 高估污染，估算与实测必须可区分。

**计价维度**（抄 dsh-context 的 `PriceTriple`）：

```ts
interface PriceTriple { hit: number; miss: number; write: number; out: number; }
```

上下文成本的核心变量是**缓存命中**，不是 token 总量。

### 4.6 干预操作（统一语义，P2/P3 用）

3 家有 3 种剪枝机制，但语义同构——都回答「哪些条目不再参与上下文、省了多少」：

| agent | 机制 | 统一动作 |
|---|---|---|
| omp | `prunedAt` 标记在消息上 | `prune` |
| pi | `context_edit{targetId, replacement}` | `replace` |
| dsh | `compaction/prune{shadowedSeqs, shadowedTokenCount}` | `shadow` |

```ts
interface ForgetOp {
  action: "prune" | "replace" | "shadow";
  targets: string[];        // 条目 id
  tokens_saved?: number;    // 宿主若已记录则直接取
  replacement?: ContextEntry; // replace 时的新内容
  reversible: boolean;      // 原始内容是否仍可取回
}
```

**约束：P2 的 dry-run 必须零写回；P3 写回必须可回滚，原始内容不丢。**

## 5. 5 家映射表

| IR 字段 | omp | pi | dsh | claude | codex |
|---|---|---|---|---|---|
| `kind=system_prompt` | system message | `sections.preamble/rules/docs` | `system/message` | ✗ 不落盘 | `session_meta.base_instructions.text` |
| `kind=project_context` | — | `sections.project_context` | — | `CLAUDE.md` | `world_state.state.agents_md` |
| `kind=skill` | — | `sections.skills` | — | `attachment{skill_listing}` | `<skills_instructions>` developer item |
| `kind=tool_def` | system message 内嵌 | `toolsAdded[]`（delta） | `request/header.tools[]` | `agent_listing_delta`（delta） | 模型目录 JSON（external） |
| `kind=user` | `role:user` | `role:user` | `user/message` | `type:user` | `response_item role:user` |
| `kind=assistant` | `role:assistant` | `role:assistant` | `assistant/message` | `type:assistant` | `response_item role:assistant` |
| `kind=reasoning` | `message.reasoning` | `content[thinking]` | — | `output_tokens_details.thinking_tokens` | `reasoning_output_tokens` |
| `kind=tool_call` | `message.tool_calls[]` | `content[toolCall]` | `tool/call` | content 内联 | `function_call` item |
| `kind=tool_result` | `role:tool` | `role:toolResult` | `tool/result` | `role:user` + `toolUseResult` | `function_call_output` item |
| `kind=summary` | `compaction` | `compaction` | `compaction/summary` | 未验证 | `thread_items` item type=`contextCompaction`（实测 6 条）|
| 剪枝 | `prunedAt` | `context_edit` | `compaction/prune` | 未验证 | 未验证 |
| `telemetry` | `title_change` 等 | `usage` `label` 等 | `job/*` `approval/*` 等 | `mode` `queue-operation` 等 | `event_msg` 全族 |

## 6. Adapter 契约

```ts
interface Adapter {
  id: string;                       // "omp" | "pi" | ...
  detect(paths: Paths): boolean;    // 能否处理该数据源
  parse(paths: Paths): ContextEntry[];  // 产出 IR 条目
  replay?(entries: ContextEntry[]): ContextEntry[]; // 重放推导上下文（可选）
  capabilities: Capability[];
}

type Capability = "read_logs" | "read_live" | "write_back" | "metrics";
```

每个 adapter 必须声明 `capabilities`。**P0 只实现 `read_logs`，其余留空。**

### 6.1 上下文重放

5 家都不落盘「组装好的上下文」，都需重放。重放规则各不相同：

- **omp / pi / claude**：沿 `parentId`/`parentUuid` 回溯取路径
- **pi 额外**：路径上取最新 compaction → `[摘要] + [firstKeptEntryId..compaction) + [compaction..leaf]`；再对每个 `targetId` 应用最新 `context_edit`（值 `null` 表示删除）
- **dsh**：按 `seq` 顺序重放事件流
- **codex**：`response_item` 是最小集；`session_meta` + `turn_context` + `world_state` 提供轮次与环境

pi 的 `session-format.md` 原文：「Replaying them in order yields the current prompt and tools; **there is no separate prompt state entry**」。

## 7. 参考实现：dsh-context

`ref-project/context/dsh-context`（bowenliang123/dsh-context，Apache-2.0，5737 stars，v0.92.0）
已在 dsh 侧跑通同一套问题，其类型分层可直接借鉴：

```
types.ts            Category = user|inject|skill|assistant|tool
                    SystemPromptSection / SystemPromptNode
milestones.ts       MilestoneKind = compaction|prune|skill|agent|spawn|model|longest
effectivePrompt.ts  EffectiveSection / PromptChange = added|updated|cleared|reordered|removed|unchanged
pricing.ts          PriceTriple {hit,miss,write,out} + CostCurrency usd|cny
estimate.ts         token 估算
systemSections.ts   系统提示词分段
promptDiff.ts       DiffOp = same|del|ins
```

五个维度与本项目对齐：分类 / 提示词分段 / 遗忘事件 / 缓存命中计价 / 差异对比。

**差异**：dsh-context 是 dsh 专有插件；本项目是多 agent 通用。其 `Category` 可作为 `kind` 的子集起点。

⚠️ 兼容性：dsh-context 要求 `dsh >= 0.2.0-rc.2`，laptop 当前为 `0.1.7-rc.2`，**现版本跑不起来**。

## 8. 校准基准

omp 的 `~/.omp/logs/http-400-requests/*.json` 含真实线格式上下文。

**验收方法**：omp adapter 重放出的上下文，与该 dump 的 `body.messages` 逐条比对——
条目数、角色序列、内容哈希应一致。偏差必须能归因到具体规则（分支、剪枝、压缩）。

这是 P0 唯一能证明「重放正确」的手段。

## 9. 路线

| 阶段 | 内容 | 写回 |
|---|---|---|
| P0 | IR + omp/pi 两个只读 adapter + CLI 报告 | 无 |
| P1 | Web 面板 | 无 |
| P2 | 遗忘策略 dry-run（`ForgetOp` 试算，不落地） | 无 |
| P3 | 写回代理 | 有，可回滚 |

adapter 顺序建议：**omp → pi**（树结构最接近，实现成本最低）→ **dsh**（唯一把剪枝记成一等公民，观测价值最高）→ **claude**（增量工具列表最复杂）→ **codex**（双源最复杂）。

## 10. 已知未验证项

- claude code 的压缩摘要落点与结构
- claude 在 fork / resume 场景下，首条 `agent_listing_delta`（`isInitial=true`）
  可能不在 `parentUuid` 路径上 → 工具集不可重建。
  实测 4/4 会话首条均带 `isInitial=true` 且 `addedTypes` 完整（5–6 个工具），但 fork 场景未验证。
- omp / pi `usage{}` 的完整字段（需与 §4.5 对齐核对）
- dsh 的 `request/context` 仅含 `{provider,model,contextWindow}`，无 token 计量

以上均为 [INFERENCE] 或未验证，不得作为实现依据。

## 11. 可证伪性：各 adapter 的 oracle

重放管道最大的风险不是写不出来，而是**写错了也看不出来**。每家的验证依据不同：

| agent | oracle | 验证方式 |
|---|---|---|
| omp | `~/.omp/logs/http-400-requests/*.json`（真实线格式） | 重放结果与 `body.messages` 逐条比对：条目数、角色序列、内容哈希 |
| pi | 官方 `docs/session-format.md` 写明重放算法 | 按文档实现后逐条对照文档描述的边界（compaction 截断点、context_edit 应用顺序） |
| dsh | 无 | 只能自检：重放结果与 `request/header.tools[]`、`compaction/prune.shadowedTokenCount` 交叉验证 |
| claude | 无 | 只能自检：重放结果与 `attachment` delta 累积结果一致 |
| codex | 无 | 只能自检：重放结果与 `thread_items` 投影一致（SQLite 为派生，滞后时以 JSONL 为准） |

**推论**：P0 只做 omp + pi。omp 有真实线格式，pi 有官方文档当 oracle——
两者都能证明重放正确。dsh / claude / codex 是纯逆向，成本与风险高一档，排到 P1/P2。
