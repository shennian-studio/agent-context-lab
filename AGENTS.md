# 操作约束

> 本文件是给在���仓库上干活的人（人和 agent）的硬约束。
> 与 `README.md` 的项目定位不同：这里记的是**操作纪律**，不是产品介绍。

## 真上游测试

- **测上游只用 `agnes-3.0-flash`。不要测 deepseek。**
  （`agnes` 的真实 model id 是 `agnes-3.0-flash`；`agnes` / `agnes-flash` / `agnes-1` 这些不存在，会报 `model_not_found`。）
- 默认回归线是 **mock**，不花钱、不碰真实流量：`scripts/capability-e2e.sh` / `scripts/protocol-e2e.sh` / `scripts/mock-e2e.sh`。
- 要对真实上游跑一次，显式执行：`scripts/real-upstream-e2e.sh`。它只读 `~/.omp/agent/models.yml` 里的 baseURL 与 key，**key 不落盘、不打印**。

## 凭证

- **不复制用户真实配置进临时目录。** `~/.omp/agent/models.yml` 含各家 provider 的密钥，复制进沙箱等于密钥落盘。
  沙箱只放最小 `models.yml`（只含本地 mock provider）。
- 真实 key **只在运行时读取、只在内存里用**：不写文件、不进命令行参数（会进 shell history）、不打印。

## 只读边界

- 不压缩、不写回、不干预、不注册插件、不主动部署。
- **不主动把真实宿主的流量转发到真实上游**，除非用户显式要求。`ctxpipe --upstream` 存在，但默认路径是 `--mock`。
- 转发时：收到什么转发什么（不改一个字节），只对**录制副本**脱敏，**header 一个字都不落盘**。

## token 口径

- **只认真分词（cl100k_base BPE）。「字符 × 系数 = token」一律禁止。**
- **cl100k_base 是 OpenAI 的词表**，只对 OpenAI 模型精确。真实上游（Claude / Gemini / GLM / Qwen /
  MiniMax / DeepSeek 等）用**自己的分词器**，实测偏差 −20% ~ +30% 且随文本类型变号。
  复算的对象是**我们发出的**上下文，单位是 cl100k token；**上游自记的 `prompt_tokens` 才是权威总量**。
  详见 `docs/design.md`。
- **测分词器口径必须用多样文本**（中文/英文/混排）。用重复填充会得到「差值恒定」的假象——
  重复英文在几乎任何 BPE 下都切得一样，把可变部分测成了 0。

## 测试纪律

- **宿主退出码要断言**，不能 `|| true` 吞掉。宿主崩了或超时了，e2e 必须红。
- **断言目标真的被命中**（「mock 真的被打中」），不能只看「捕获文件存在」。
- 零残留校验用**本次跑动开始时刻的基线标记**，不用「最近 N 分钟」——后者会把上一次跑的残留算到这次头上。
- 零残留扫描要排除 `agent.db*`：那是**跑测试的父会话自己的 session DB**，它在工具执行期间流式落库，mtime 会落进测试窗口。子进程带 `--no-session`，不创建 session DB，排除它不会掩盖真泄漏。
  配套要加**正面证明**：断言子进程的产物确实落在沙箱里（`$SANDBOX_HOME` 非空）——直接证明写去了哪，比反面推断强。
