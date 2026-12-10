# agent-context-lab

> 多 agent 通用上下文可视化工具台（只读）。

看自己的上下文是怎么跑的：里面有什么、各占多少、怎么长起来的、中间发生了什么。

## 它解决什么

Agent 上下文超窗时，能动的手段无非压缩、裁剪、遗忘。三者都要求先回答同一个问题：

**这轮上下文里到底有什么？多少 token？哪部分是可再生的？**

没有尺子，所有优化都是猜。本项目提供尺子。

- 只读 adapter 解析不同 agent 宿主的会话存储
- 还原「真正送进模型的上下文」，而不是「文件里躺着的东西」
- 四个视图：组成 / 演进 / 事件 / 定位
- CLI + JSON 输出，供 Web 面板消费

## 当前状态

P0 已落地：omp adapter + CLI 报告 + JSON 契约。

```bash
go build -o ctxlab ./cmd/ctxlab

# 终端报告
./ctxlab omp /root/.omp/agent/sessions/-tmp/<session>.jsonl --last 20

# 同时输出 JSON
./ctxlab omp /root/.omp/agent/sessions/-tmp/<session>.jsonl --json report.json
```

实测输出（2026-12-09 真实会话，活跃上下文）：

```
【当前活跃上下文组成】
  边界：最后一次压缩 2026-12-10T10:23:36.577Z 之后（firstKept=0f7ccb1e，活跃 490 条 / 331747 字符）

  成分                   条目         字符     token       占比 口径
  reasoning           102     140062     43567    39.4% 估算
  tool_call           162      92966     28917    26.2% 估算
  tool_result         162      71291     22175    20.1% 估算
  assistant           160      18922      5885     5.3% 估算
  tool_def              0          0      4322     3.9% 精确
  system_prompt         0          0      2986     2.7% 精确
  summary               1       8506      2645     2.4% 估算
```

## 四个视图

| 视图 | 回答的问题 |
| --- | --- |
| **组成** | 这轮上下文里，各部分占多少？ |
| **演进** | 上下文水位是怎么长起来的？ |
| **事件** | 中途发生了什么？压缩、剪枝、工具调用分布 |
| **定位** | 为什么这一轮是这条路径？（fork 场景下的分支选择） |

## 计量口径

分级标注，不混用：

- **精确**：宿主自记。omp 的 `contextSnapshot{promptTokens,nonMessageTokens,toolSchemaTokens,compactionEpoch}` 与 `usage{input,output,cacheRead,cacheWrite,totalTokens,reasoningTokens,cost}`。
- **估算**：成分内部拆分，按活跃段字符数 × 实测比例折算，成分表里标 `估算`。

活跃上下文与路径累计分开展示——压缩前的消息已不在窗口里，却仍躺在文件里。混为一谈会得出完全误导的结论。

## 设计

详见 [`docs/ir-design.md`](docs/ir-design.md)。要点：

- 四个视图的完整定义与为什么是这四个
- 五家 agent（omp / pi / dsh / claude code / codex）上下文本体的实测盘点
- 校准 oracle：omp 的 `~/.omp/logs/http-400-requests/*.json` 存有真正发出去的请求体
- 与 `dsh-context` 的功能对照

## 路线

| 阶段 | 内容 | 状态 |
| --- | --- | --- |
| P0 | omp adapter + CLI 报告 + JSON 契约 | ✅ |
| P1 | pi adapter + Web 面板（静态 HTML，无框架） | 待做 |
| P2 | dsh / claude / codex adapter | 待做 |

## 边界

只读。不压缩、不写回、不干预、不注册插件。

## License

Apache-2.0
