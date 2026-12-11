# 多宿主接入点

> 本项目的 mock 供应商要能服务真实 agent 宿主。
> 这份表记录各宿主把 baseURL 指到本地假供应商的**注入点**——
> 都是实测过的，不是猜的。

## 为什么要有这张表

agent 宿主各有各的配置方式，找错注入点就等于没接上。
实测五家宿主（codex / dsh / pi / opencode / claude）打同一个本地 mock 供应商，
全部 200。

## 注入点

| 宿主 | 协议 | 端点 | 注入点 | 备注 |
|---|---|---|---|---|
| **omp** | OpenAI Chat | `/v1/chat/completions` | `~/.omp/agent/models.yml` 的 `providers.<name>.baseUrl` | `api: openai-completions` |
| **pi** | OpenAI Chat | `/v1/chat/completions` | `PI_CODING_AGENT_DIR` 下的 `models.json`（`providers.<name>.baseUrl`）+ `auth.json` | `auth.json` 格式 `{provider:{type:"api_key",key:"..."}}` |
| **opencode** | OpenAI Chat | `/v1/chat/completions` | cwd 下的 `opencode.json` → `provider.<name>.npm: "@ai-sdk/openai-compatible"` + `options.baseURL` | **不读 `OPENAI_BASE_URL`** |
| **codex** | OpenAI Responses | `/responses` | `CODEX_HOME/config.toml` 的 `[model_providers.<name>]` | **走 SSE**，路径没有 `/v1` |
| **dsh** | Anthropic Messages | `/v1/messages` | `DEEPSEEK_BASE_URL` + `DEEPSEEK_API_KEY`；会话根 `DSH_HOME` | 流式**必须收到 `message_stop`** 才收尾 |
| **claude** | Anthropic Messages | `/v1/messages` | `ANTHROPIC_BASE_URL` + `ANTHROPIC_API_KEY` | ⚠️ `~/.claude/settings.json` 的 env 块会**覆盖** shell 环境变量 |

## 三个坑

### 1. claude 的 settings 会覆盖环境变量

`~/.claude/settings.json` 里的 `env` 块优先级高于 shell 环境。
不屏蔽它，`ANTHROPIC_BASE_URL` 会被改回真网关（实测 401）。

屏蔽办法：`settingSources: []`（不加载 user/project settings）+ `CLAUDE_CONFIG_DIR` 指沙箱。

### 2. codex 走的是 `/responses`，不是 `/v1/responses`

路径少一层 `/v1`。按路径判协议时要用后缀匹配，不能前缀匹配。

### 3. opencode 不读 `OPENAI_BASE_URL`

它从 cwd 下的 `opencode.json` 发现自定义 provider。配置得放在**工作目录**里。

## 各家真实请求体的差异

| 项 | codex | dsh | pi | opencode | claude |
|---|---|---|---|---|---|
| 协议 | responses | anthropic | openai | openai | anthropic |
| 流式 | SSE | SSE | SSE | SSE | SSE |
| 工具数 | 9 | 3 | 4 | 12 | 12 |
| 特有字段 | — | `dsh_plugin_packages`、`dsh_session_log` | — | — | `context_management` |

**mock 供应商要能吃下这些真实请求体**——实测踩到的两个坑：

- dsh 发 `thinking: {"type":"enabled"}` **不带 `budget_tokens`**。官方 SDK 把它标成
  Required，但真实客户端就这么发。mock 比真 API 还严会把客户端挡在门外——
  请求一 400，这一轮上下文就彻底录不下来了。
- claude 发 `thinking: {"type":"adaptive","display":"updates"}`。`updates` 是 beta 值，
  官方 SDK 的稳定枚举里没有（只有 `summarized` / `omitted`），但 CLI 真在发。

**教训**：mock 的校验要贴着真实客户端走，不能只按 SDK 类型定义来。
`scripts/protocol-e2e.sh` 与本文档一起构成回归防线。

## 分析器侧的对应差异

| 差异点 | Chat Completions | Responses | Anthropic |
|---|---|---|---|
| 系统提示词 | `messages` 里 role=system | 顶层 `instructions` | 顶层 `system` |
| 输入项 | `messages[]` | `input[]` | `messages[]`（content 块数组） |
| 工具定义 | 嵌套 `function.parameters` | 扁平 `parameters` | 扁平 `input_schema` |
| 工具结果 | role=tool 的消息 | `function_call_output` 项 | user 消息里的 `tool_result` 块 |
| 工具调用 | assistant 的 `tool_calls` | `function_call` 项 | assistant 的 `tool_use` 块 |
| **流式 usage 位置** | `chunk.usage` | `chunk.response.usage` | `chunk.message.usage`（message_start） |

最后一行是坑：**Responses 与 Anthropic 的流式 usage 不在顶层**。
只看 `chunk.usage` 会把 codex 和 claude 的上游 token 全读成 0——
`tokensExact` 变 false，复算差值看着像"不一致"，其实是没读出来。

## 复现

```bash
# 在有这五家宿主的机器上（实测环境：laptop / ryzen5-5500u）
scripts/protocol-e2e.sh     # 三套协议的录制与复算
scripts/mock-e2e.sh --agent omp --turns 5 --tool bash
```
