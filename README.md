# agent-context-lab

> 多 agent 通用上下文观测 + 遗忘策略实验台。

不是又一个压缩器。先测量，再决定忘什么。

## 它解决什么

Agent 上下文超窗时，能动的手段无非三种：压缩、裁剪、遗忘。三者都要求先回答同一个问题：

**这轮上下文里到底有什么？多少 token？哪部分是可再生的？**

没有尺子，所有优化都是猜。

本项目提供尺子：

- 只读 adapter 解析不同 agent 宿主的会话与日志
- 统一 IR 表达，跨宿主可比
- CLI 报告，回答「裁剪 tool_calls 参数能省多少」这类问题

## 当前状态

P0 脚手架，尚未实现。

## 设计

### 统一 IR

每条上下文条目统一表达为：

| 字段 | 含义 |
| --- | --- |
| `id` | 条目唯一标识 |
| `kind` | `system` / `user` / `assistant` / `tool_call` / `tool_result` / `summary` … |
| `role` | 原始角色 |
| `tokens` | 估算 token 数 |
| `source` | 宿主 + 原始路径或偏移 |
| `hash` | 内容哈希，用于去重与稳定性判断 |
| `mutability` | `immutable` / `replayable` / `regenerable` |
| `cache_boundary` | 是否处于供应商前缀缓存边界 |
| `prov` | 来源证明：哪个 adapter、哪次解析 |

### Adapter 契约

每个 adapter 负责：

- `detect`：判断能否处理该数据源
- `parse`：产出 IR 条目
- `render`：把 IR 条目还原成宿主可消费的形式（写回阶段才需要）

capability manifest 声明能力：`read_logs` / `read_live` / `write_back` / `metrics`

### 数据源

- omp：agent session JSONL、运行日志
- pi：session JSONL

## 路线

| 阶段 | 内容 | 写回 |
| --- | --- | --- |
| P0 | 2 只读 adapter + IR + CLI 报告 | 无 |
| P1 | Web 面板 | 无 |
| P2 | 遗忘策略 dry-run | 无 |
| P3 | 写回代理 | 有，可回滚 |

## 约束

- P0–P2 零写回：只读，不改宿主任何状态
- 裁剪与删除必须可回滚，原始内容不丢
- 冲突未消解的内容不删也不摘要

## 历史

本仓库原为 `go-proxy-search`——Go 多引擎搜索聚合器（Bing / 360 / 百度），已被后续项目吸收，
2026-12-10 归档后复用为 agent 上下文实验台。

旧代码完整保留：

- 分支 `archive/search-v1`
- tag `search-v1-final`

原仓库提交未做任何改写或删除。
