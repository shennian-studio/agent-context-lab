# agent-context-lab

> 多 agent 通用上下文可视化工具台（只读）。

看自己的上下文是怎么跑的：里面有什么、各占多少、怎么长起来的、中间发生了什么。

## 它解决什么

Agent 上下文超窗时，能动的手段无非压缩、裁剪、遗忘。三者都要求先回答同一个问题：

**这轮上下文里到底有什么？多少 token？哪部分是可再生的？**

没有尺子，所有优化都是猜。本项目提供尺子。

- 只读 adapter 解析不同 agent 宿主的会话存储
- **按宿主的官方上下文构建管线重放**，还原「真正送进模型的上下文」，而不是「文件里躺着的东西」
- 四个视图：组成 / 演进 / 事件 / 定位
- CLI + JSON 输出，供 Web 面板消费

## 当前状态

P0：omp + pi 两个 adapter + CLI 报告 + JSON 契约。

```bash
go build -o ctxlab ./cmd/ctxlab

# omp
./ctxlab omp <session.jsonl> --last 20
# pi
./ctxlab pi  <session.jsonl> --last 20

# 同时输出 JSON（供 Web 面板消费）
./ctxlab pi <session.jsonl> --json report.json
```

### 线格式路径（主路径）

`ctxpipe` 扮演一个本地模型服务。agent 宿主把 baseURL 指过来，它自己组装上下文、自己执行工具、自己回传结果——我们只旁观录制。不花钱、不依赖真 provider，可反复跑。

```bash
go build -o ctxpipe ./cmd/ctxpipe

# 扮演 mock 供应商：每轮返回一个 tool_call，宿主执行后回传 tool_result
./ctxpipe --listen 127.0.0.1:8787 --mock --mock-tool bash --mock-turns 5 \
  --out ~/.ctxlab/captures

# 另一个终端：真跑宿主
cd ~ && omp -p "用 bash 依次运行 echo a、echo b、echo c" --model ctxpipe/probe --no-session

# 分析录到的真实请求
./ctxlab wire ~/.ctxlab/captures/capture-*.jsonl
```

一条命令跑完整个回归（起 mock 供应商 → 真跑 omp → 断言上下文真的叠加 → 打印分析）：

```bash
scripts/mock-e2e.sh --agent omp --turns 5 --tool bash
```

断言的是**行为**而非文本：捕获里必须出现 `assistant(tool_calls)` 与 `tool(tool_result)` 交替叠加，消息数与请求体字节数必须单调增长。否则脚本非 0 退出。

实测一次 5 轮的结果：

```
OK  requests=6  tool_calls=5  tool_results=5
OK  message counts: [2, 4, 6, 8, 10, 12]
OK  body bytes:     [28613, 28846, 29079, 29312, 29545, 29778]
```

### 已知偏差（pi）

pi 的活跃上下文重建尚未完全对齐官方规范（[session-format](https://docs.pi.dev/latest/session-format) 的三段式管线）：

1. `context_edit`（`replacement: null`）应把目标条目**剔出模型上下文**，当前只计了数量，未从字符/token 中扣除
2. 活跃叶子应取**文件最后一条**（`model_usage` 条目回退到它捕获的 `activeLeafId`），当前用的是「时间戳最新的叶子」
3. 压缩保留区间应为 `[firstKeptEntryId, compaction)` 的**非 system** 条目，且压缩前的 system message 折叠进 checkpoint 而不回放
4. `usage` / `model_usage` 条目应计入 token/成本总计但不进上下文，当前未处理

omp 侧需要单独核——它没有 `context_edit` 条目，剪枝走 message 上的 `prunedAt` 字段，机制不同。

## 四个视图

| 视图 | 回答的问题 |
| --- | --- |
| **组成** | 这轮上下文里，各部分占多少？ |
| **演进** | 上下文水位是怎么长起来的？ |
| **事件** | 中途发生了什么？压缩、剪枝、工具调用分布 |
| **定位** | 为什么这一轮是这条路径？（分支选择） |

## 计量口径

分级标注，不混用：

- **精确**：宿主自记。omp 有 `contextSnapshot{promptTokens,nonMessageTokens,toolSchemaTokens,compactionEpoch}`，这部分是精确值；pi **没有** `contextSnapshot`，工具定义与系统提示只能重建后估算。
- **估算**：成分内部拆分，按字符数 × 实测比例折算，成分表里标 `估算`。

活跃上下文与路径累计分开展示——压缩前的消息已不在窗口里，却仍躺在文件里。混为一谈会得出完全误导的结论。

## 设计

详见 [`docs/ir-design.md`](docs/ir-design.md)。

### 上下文怎么量？

| 路径 | 数据源 | 可信度 | 用途 |
|---|---|---|---|
| **线格式（`ctxpipe`）** | 真正发出去的请求体 | **真值** | 主路径：当前上下文构成、工具定义、消息序列、演进 |
| **JSONL（会话文件）** | 宿主的落盘记录 | **推测** | 离线/历史：回溯压缩前后、分支选择；无法接管道时的审计 |

线格式路径通过 `ctxpipe` 录制——一个本地 HTTP 代理，宿主把 baseURL 指过来即可，零插件、零代码改动。

JSONL 路径**不可靠**：成分比例有偏差（实测差 ~2pp），token 是估算，thinking 块在不同 provider 下行为不同。只用于离线分析。

## 路线

| 阶段 | 内容 | 状态 |
| --- | --- | --- |
| P0 | omp + pi adapter + CLI 报告 + JSON 契约 | 进行中（见已知偏差） |
| P0.5 | `ctxpipe` 线格式录制 + mock 供应商 + 多轮回归脚本 | 完成 |
| P1 | Web 面板（静态 HTML，无框架） | 待做 |
| P2 | dsh / claude / codex adapter | 待做 |

## 边界

只读。不压缩、不写回、不干预、不注册插件。

## License

Apache-2.0
