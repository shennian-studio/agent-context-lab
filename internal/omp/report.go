package omp

import (
	"sort"
	"time"

	"github.com/chentianxiong123/agent-context-lab/internal/report"
)

// BuildReport 从上下文路径构建可视化报告。
//
// 计量原则：
//   - prompt / 消息 / 工具schema / 输出 / 缓存 / 成本 —— 全部取 omp 自记真值
//   - 成分内部的 token 拆分 —— 按字符占比等比折算，标记为估算
//
// 两个作用域：
//   - 路径累计（History）：树上从根到活动叶子的全部条目，含已被压缩掉的旧消息
//   - 活跃上下文（Composition）：最后一次压缩之后仍在窗口里的部分，
//     即 firstKeptEntryId 及其之后的条目，加上压缩摘要本身
//
// 折算比例必须用活跃上下文算：最后一轮的 MessageTokens 只对应活跃段，
// 拿它去除以全路径字符数会严重低估（实测偏差 4 倍以上）。
func BuildReport(s *Session) *report.Report {
	path := s.ContextPath()

	r := &report.Report{
		Agent:       "omp",
		SessionID:   s.SessionID(),
		Source:      s.Path,
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		Entries:     len(path),
	}

	// ---- 找活跃段起点：最后一次压缩的 firstKeptEntryId ----
	// 消息从 firstKeptEntryId 起算；压缩摘要本身也在活跃上下文里，
	// 所以摘要单独按「最后一次压缩」计入。
	liveFrom := 0
	compIdx := -1
	var lastComp *Entry
	for i := range path {
		if path[i].Type == "compaction" {
			lastComp = &path[i]
			compIdx = i
		}
	}
	if lastComp != nil {
		liveFrom = len(path) // 默认：压缩点之后
		if lastComp.FirstKeptEntry != "" {
			for i := range path {
				if path[i].ID == lastComp.FirstKeptEntry {
					liveFrom = i
					break
				}
			}
		}
		r.Live = report.LiveScope{
			AfterCompaction: true,
			CompactionID:    lastComp.ID,
			FirstKeptID:     lastComp.FirstKeptEntry,
			CompactionTS:    lastComp.Timestamp,
		}
	}

	// ---- 单遍统计 ----
	liveChars := map[report.Kind]int{}
	liveCount := map[report.Kind]int{}
	histChars := map[report.Kind]int{}
	histCount := map[report.Kind]int{}
	toolArgChars := map[string]int{}
	toolCalls := map[string]int{}
	liveToolArgChars := map[string]int{}
	liveToolCalls := map[string]int{}

	var turns []report.Turn
	var prunedLive, prunedHist int
	turnIdx := 0
	lastEpoch := 0

	for i, e := range path {
		inLive := i >= liveFrom
		hc, hn := histChars, histCount
		lc, ln := liveChars, liveCount
		if !inLive {
			// 路径累计口径下，压缩前的消息仍计入历史
			lc, ln = nil, nil
		}

		switch e.Type {
		case "message":
			m := e.Message
			if m == nil {
				continue
			}
			var msgToolCalls, msgToolResults int
			for _, p := range m.Parts() {
				switch {
				case p.Type == "text":
					var kind report.Kind
					switch m.Role {
					case "user":
						kind = report.KindUser
					case "assistant":
						kind = report.KindAssistant
					case "developer":
						kind = report.KindDeveloper
					case "toolResult":
						kind = report.KindToolResult
						msgToolResults++
						if m.PrunedAt != nil {
							prunedHist++
							if inLive {
								prunedLive++
							}
						}
					default:
						continue
					}
					hc[kind] += len(p.Text)
					hn[kind]++
					if lc != nil {
						lc[kind] += len(p.Text)
						ln[kind]++
					}
				case p.Type == "thinking":
					hc[report.KindReasoning] += len(p.Thinking)
					hn[report.KindReasoning]++
					if lc != nil {
						lc[report.KindReasoning] += len(p.Thinking)
						ln[report.KindReasoning]++
					}
				case p.Type == "toolCall":
					name := p.Name
					if name == "" {
						name = p.ToolName
					}
					n := len(p.Arguments)
					if n == 0 && len(p.Text) > 0 {
						n = len(p.Text)
					}
					hc[report.KindToolCall] += n
					hn[report.KindToolCall]++
					if lc != nil {
						lc[report.KindToolCall] += n
						ln[report.KindToolCall]++
					}
					toolArgChars[name] += n
					toolCalls[name]++
					msgToolCalls++
					if lc != nil {
						liveToolArgChars[name] += n
						liveToolCalls[name]++
					}
				}
			}

			if m.Usage != nil || m.Snapshot != nil {
				turnIdx++
				t := report.Turn{Index: turnIdx, Timestamp: FormatTS(m.Timestamp)}
				t.ToolCalls = msgToolCalls
				t.ToolResults = msgToolResults
				if m.Snapshot != nil {
					t.PromptTokens = m.Snapshot.PromptTokens
					t.NonMessage = m.Snapshot.NonMessageTokens
					t.ToolSchema = m.Snapshot.ToolSchemaTokens
					t.MessageTokens = m.Snapshot.PromptTokens - m.Snapshot.NonMessageTokens
					t.CompactionEpoch = m.Snapshot.CompactionEpoch
					if t.CompactionEpoch > lastEpoch {
						lastEpoch = t.CompactionEpoch
					}
				}
				if m.Usage != nil {
					t.Output = m.Usage.Output
					t.Reasoning = m.Usage.ReasoningTokens
					t.CacheRead = m.Usage.CacheRead
					t.CacheWrite = m.Usage.CacheWrite
					t.TotalTokens = m.Usage.TotalTokens
					if m.Usage.Cost != nil {
						t.Cost = m.Usage.Cost.Total
					}
					if t.PromptTokens == 0 {
						t.PromptTokens = m.Usage.Input
					}
				}
				turns = append(turns, t)
			}

		case "custom":
			if c, ok := e.CustomPayload(); ok {
				switch c.CustomType {
				case "system-prompt-digest":
					hn[report.KindSystemPrompt]++
					if lc != nil {
						ln[report.KindSystemPrompt]++
					}
				case "ttsr_injection":
					hn[report.KindInjection]++
					if lc != nil {
						ln[report.KindInjection]++
					}
				}
			}

		case "compaction":
			// 压缩摘要本身进入活跃上下文（只有最后一次压缩的摘要在活跃窗口里）
			hc[report.KindSummary] += len(e.Summary)
			hn[report.KindSummary]++
			if i == compIdx && lc != nil {
				lc[report.KindSummary] += len(e.Summary)
				ln[report.KindSummary]++
			}
		}
	}

	r.Turns = turns
	r.Live.Entries = len(path) - liveFrom
	if compIdx >= 0 {
		r.Live.Entries++ // 加上压缩摘要所在条目
	}
	for _, v := range liveChars {
		r.Live.Chars += v
	}

	// ---- 汇总 ----
	r.Summary = report.Summary{
		Turns:           len(turns),
		TotalOutput:     sum(turns, func(t report.Turn) int { return t.Output }),
		TotalCacheRead:  sum(turns, func(t report.Turn) int { return t.CacheRead }),
		TotalCacheWrite: sum(turns, func(t report.Turn) int { return t.CacheWrite }),
		TotalCost:       sumF(turns, func(t report.Turn) float64 { return t.Cost }),
		CompactionEpoch: lastEpoch,
		PrunedMessages:  prunedLive,
	}
	for _, t := range turns {
		r.Summary.TotalPromptTokens += t.PromptTokens
		if t.PromptTokens > r.Summary.PeakPromptTokens {
			r.Summary.PeakPromptTokens = t.PromptTokens
			r.Summary.PeakAt = t.Index
		}
	}
	// 工具调用/结果按活跃段成分计数（toolResult 不带 usage，不会成为独立轮次）
	r.Summary.ToolCalls = liveCount[report.KindToolCall]
	r.Summary.ToolResults = liveCount[report.KindToolResult]
	r.Summary.PrunedMessages = prunedLive
	r.Summary.PrunedTotal = prunedHist

	// ---- 压缩事件 ----
	for _, c := range Compactions(path) {
		ratio := 0.0
		if c.TokensBefore > 0 {
			ratio = float64(c.TokensAfter) / float64(c.TokensBefore)
		}
		r.Compactions = append(r.Compactions, report.Compaction{
			Timestamp:     c.Timestamp,
			Method:        c.Method,
			TokensBefore:  c.TokensBefore,
			TokensAfter:   c.TokensAfter,
			Ratio:         ratio,
			SummaryLength: c.SummaryLength,
			ReadFiles:     c.ReadFiles,
			ModifiedFiles: c.ModifiedFiles,
		})
	}
	r.Summary.Compactions = len(r.Compactions)

	// ---- 工具聚合 ----
	// r.Tools = 当前活跃上下文内；r.ToolsHistory = 路径累计。
	r.Tools = aggregateTools(liveToolArgChars, liveToolCalls)
	r.ToolsHistory = aggregateTools(toolArgChars, toolCalls)

	// ---- 成分表 ----
	//
	// 精确项：tool_def 与 system_prompt 直接取 omp 自记的 token 数。
	// 其余按字符占比等比折算 token，标记为估算。
	exactToolSchema, exactSystem, msgTokens := 0, 0, 0
	if len(turns) > 0 {
		last := turns[len(turns)-1]
		exactToolSchema = last.ToolSchema
		exactSystem = last.NonMessage - last.ToolSchema
		msgTokens = last.MessageTokens
	}

	ratio := 0.0
	if liveMsgChars := msgCharsOf(liveChars); liveMsgChars > 0 && msgTokens > 0 {
		ratio = float64(msgTokens) / float64(liveMsgChars)
	}

	// 工具聚合的 token 折算也用同一个比例，避免两套口径
	for i := range r.Tools {
		r.Tools[i].ArgTokens = int(float64(r.Tools[i].ArgChars) * ratio)
	}
	for i := range r.ToolsHistory {
		r.ToolsHistory[i].ArgTokens = int(float64(r.ToolsHistory[i].ArgChars) * ratio)
	}

	r.Composition = buildComposition(liveChars, liveCount, ratio, exactToolSchema, exactSystem)
	r.History = buildComposition(histChars, histCount, ratio, exactToolSchema, exactSystem)
	report.SortComposition(r.Composition)
	report.SortComposition(r.History)
	return r
}

func aggregateTools(argChars map[string]int, calls map[string]int) []report.ToolStat {
	var total int
	for _, v := range argChars {
		total += v
	}
	names := make([]string, 0, len(argChars))
	for n := range argChars {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool { return argChars[names[i]] > argChars[names[j]] })
	out := make([]report.ToolStat, 0, len(names))
	for _, n := range names {
		share := 0.0
		if total > 0 {
			share = float64(argChars[n]) / float64(total)
		}
		out = append(out, report.ToolStat{
			Tool:        n,
			Calls:       calls[n],
			ArgChars:    argChars[n],
			ShareOfArgs: share,
		})
	}
	return out
}

func msgCharsOf(c map[report.Kind]int) int {
	n := 0
	for k, v := range c {
		switch k {
		case report.KindToolCall, report.KindToolResult, report.KindReasoning,
			report.KindUser, report.KindAssistant, report.KindDeveloper,
			report.KindSummary:
			n += v
		}
	}
	return n
}

func buildComposition(chars map[report.Kind]int, count map[report.Kind]int,
	ratio float64, exactToolSchema, exactSystem int) []report.Composition {

	totalTokens := exactToolSchema + exactSystem
	for k, v := range chars {
		switch k {
		case report.KindToolCall, report.KindToolResult, report.KindReasoning,
			report.KindUser, report.KindAssistant, report.KindDeveloper,
			report.KindSummary:
			totalTokens += int(float64(v) * ratio)
		}
	}

	var out []report.Composition
	add := func(k report.Kind, c, t int, exact bool, note string) {
		if c == 0 && t == 0 {
			return
		}
		share := 0.0
		if totalTokens > 0 {
			share = float64(t) / float64(totalTokens)
		}
		out = append(out, report.Composition{
			Kind: k, Count: count[k], Chars: c, Tokens: t, Share: share, Exact: exact, Note: note,
		})
	}

	add(report.KindUser, chars[report.KindUser], int(float64(chars[report.KindUser])*ratio), false, "字符按 omp 实测比例折算")
	add(report.KindAssistant, chars[report.KindAssistant], int(float64(chars[report.KindAssistant])*ratio), false, "字符按 omp 实测比例折算")
	add(report.KindReasoning, chars[report.KindReasoning], int(float64(chars[report.KindReasoning])*ratio), false, "字符按 omp 实测比例折算")
	add(report.KindToolCall, chars[report.KindToolCall], int(float64(chars[report.KindToolCall])*ratio), false, "字符按 omp 实测比例折算")
	add(report.KindToolResult, chars[report.KindToolResult], int(float64(chars[report.KindToolResult])*ratio), false, "字符按 omp 实测比例折算")
	add(report.KindDeveloper, chars[report.KindDeveloper], int(float64(chars[report.KindDeveloper])*ratio), false, "字符按 omp 实测比例折算")
	add(report.KindSummary, chars[report.KindSummary], int(float64(chars[report.KindSummary])*ratio), false, "字符按 omp 实测比例折算")
	add(report.KindToolDef, 0, exactToolSchema, true, "omp 自记 toolSchemaTokens")
	add(report.KindSystemPrompt, 0, exactSystem, true, "omp 自记 nonMessageTokens-toolSchemaTokens")
	return out
}

func sum[T any](xs []T, f func(T) int) int {
	t := 0
	for _, x := range xs {
		t += f(x)
	}
	return t
}

func sumF[T any](xs []T, f func(T) float64) float64 {
	t := 0.0
	for _, x := range xs {
		t += f(x)
	}
	return t
}
