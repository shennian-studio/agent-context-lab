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

mock 供应商不是「返回假字符串的假端点」：

- `GET /v1/models` —— 合法模型列表
- `POST /v1/chat/completions` —— 非流式 / 流式 / tool_calls
- **usage 里的 token 是真的**：用 OpenAI 官方的 cl100k_base BPE 分词器，按 chat 模板规则计算，不是硬编码的 0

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

## 四个视图

| 视图 | 回答的问题 |
| --- | --- |
| **组成** | 这轮上下文里，各部分占多少？ |
| **演进** | 上下文水位是怎么长起来的？ |
| **事件** | 中途发生了什么？压缩、剪枝、工具调用分布 |
| **定位** | 为什么这一轮是这条路径？（分支选择） |

## 计量口径

分级标注，不混用：

- **精确**：上游返回的 `usage`（prompt token 等）。线格式路径直接读响应，不折算。
- **字符**：请求体逐段切分后的实际长度。没有上游 usage 时只给字符，并明确标出 token 未计。

不做「字符 × 系数 = token」的推算——推算出来的数字会被当成实测值用，比不给更危险。

## 设计

- 当前主线：[`docs/design.md`](docs/design.md)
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
| P1 | Web 面板（静态 HTML，无框架） | 待做 |
| P2 | 多宿主支持（dsh / claude / codex） | 待做 |

## 边界

只读。不压缩、不写回、不干预、不注册插件。

## License

Apache-2.0
