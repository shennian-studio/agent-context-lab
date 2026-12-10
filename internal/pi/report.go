package pi

import (
	"sort"
	"time"

	"github.com/chentianxiong123/agent-context-lab/internal/report"
)

// BuildReport 从上下文路径构建可视化报告。
//
// 计量原则（与 omp 的关键差异）：
//   - prompt tokens = usage.input + usage.cacheRead（pi 的 input 不含缓存）
//   - pi **没有** contextSnapshot，工具定义与系统提示无法取到精确 token，
//     只能从 toolsAdded/toolsRemoved 增量与 sections 重建后估算
//   - 折算比例用闭式解 r = prompt / (消息字符 + 工具字符 + 系统字符)，
//     这样成分表 token 合计恒等于 prompt，与 omp 的做法同构但基准不同
//
// 两个作用域：
//   - 路径累计（History）：树上从根到活动叶子的全部条目
//   - 活跃上下文（Composition）：最后一次压缩的 firstKeptEntryId 及其之后，
//     加上那次压缩的摘要与新系统消息
func BuildReport(s *Session) *report.Report {
	path := s.ContextPath()

	r := &report.Report{
		Agent:       "pi",
		SessionID:   s.SessionID(),
		Source:      s.Path,
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		Entries:     len(path),
	}
	if cwd := s.CWD(); cwd != "" {
		r.Source = s.Path + "  (cwd=" + cwd + ")"
	}

	// ---- 活跃段边界：最后一次压缩的 firstKeptEntryId ----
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
		liveFrom = len(path)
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

	liveChars := map[report.Kind]int{}
	liveCount := map[report.Kind]int{}
	histChars := map[report.Kind]int{}
	histCount := map[report.Kind]int{}
	toolArgChars := map[string]int{}
	toolCalls := map[string]int{}
	liveToolArgChars := map[string]int{}
	liveToolCalls := map[string]int{}

	// 工具集与系统提示的演进
	activeTools := map[string]ToolDef{}
	toolChars := 0
	systemChars := 0
	liveToolChars := 0
	liveSystemChars := 0

	var turns []report.Turn
	var turnToolChars, turnSystemChars []int
	var editsLive, editsTotal int
	turnIdx := 0
	compactionsSoFar := 0

	for i, e := range path {
		inLive := i >= liveFrom
		hc, hn := histChars, histCount
		lc, ln := liveChars, liveCount
		if !inLive {
			lc, ln = nil, nil
		}

		switch e.Type {
		case "message":
			m := e.Message
			if m == nil {
				continue
			}

			// 工具定义增量（挂在 system message 上）
			if len(m.ToolsAdded) > 0 || len(m.ToolsRemoved) > 0 {
				for _, t := range m.ToolsAdded {
					activeTools[t.Name] = t
					toolChars += defChars(t)
				}
				for _, t := range m.ToolsRemoved {
					if d, ok := activeTools[t.Name]; ok {
						toolChars -= defChars(d)
						delete(activeTools, t.Name)
					}
				}
			}
			// 系统提示：pi 把系统提示放在 system message 的 sections 里，
			// content 字段多为空串。这里以「最新一条 system message」为准重建，
			// 不把 system message 的 content part 单独计一次（否则与 sections 重复）。
			if m.Role == "system" {
				c, _ := m.SectionsText()
				for _, p := range m.Parts() {
					if p.Type == "text" {
						c += len(p.Text)
					}
				}
				if c > 0 {
					systemChars = c
				}
				continue
			}

			var msgToolCalls, msgToolResults int
			for _, p := range m.Parts() {
				switch p.Type {
				case "text":
					var kind report.Kind
					switch m.Role {
					case "user":
						kind = report.KindUser
					case "assistant":
						kind = report.KindAssistant
					case "toolResult":
						kind = report.KindToolResult
						msgToolResults++
					default:
						continue
					}
					hc[kind] += len(p.Text)
					hn[kind]++
					if lc != nil {
						lc[kind] += len(p.Text)
						ln[kind]++
					}
				case "thinking":
					hc[report.KindReasoning] += len(p.Thinking)
					hn[report.KindReasoning]++
					if lc != nil {
						lc[report.KindReasoning] += len(p.Thinking)
						ln[report.KindReasoning]++
					}
				case "toolCall":
					name := p.Name
					if name == "" {
						name = m.ToolName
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
				case "image":
					// 图片 token 取决于模型目录的图像规则，会话文件不存尺寸，
					// 这里只按 base64 载荷字符数计入，token 由统一比例折算。
					n := len(p.Data)
					hc[report.KindImage] += n
					hn[report.KindImage]++
					if lc != nil {
						lc[report.KindImage] += n
						ln[report.KindImage]++
					}
				}
			}

			if m.Usage != nil {
				turnIdx++
				t := report.Turn{
					Index:           turnIdx,
					Timestamp:       FormatTS(m.Timestamp),
					PromptTokens:    m.Usage.PromptTotal(),
					Output:          m.Usage.Output,
					Reasoning:       m.Usage.Reasoning,
					CacheRead:       m.Usage.CacheRead,
					CacheWrite:      m.Usage.CacheWrite,
					TotalTokens:     m.Usage.TotalTokens,
					CompactionEpoch: compactionsSoFar,
					ToolCalls:       msgToolCalls,
					ToolResults:     msgToolResults,
				}
				if m.Usage.Cost != nil {
					t.Cost = m.Usage.Cost.Total
				}
				// 工具定义与系统提示是重建估算，不是宿主自记。
				// 具体 token 在算出全局折算比例后统一回填（见下方两遍处理）。
				t.NonMessageEstimated = true
				turns = append(turns, t)
				turnToolChars = append(turnToolChars, toolChars)
				turnSystemChars = append(turnSystemChars, systemChars)
			}

		case "compaction":
			compactionsSoFar++
			hc[report.KindSummary] += len(e.Summary)
			hn[report.KindSummary]++
			if i == compIdx && lc != nil {
				lc[report.KindSummary] += len(e.Summary)
				ln[report.KindSummary]++
			}
			// 压缩会换掉系统提示与工具集
			if e.SystemMessage != nil {
				if c, _ := e.SystemMessage.SectionsText(); c > 0 {
					systemChars = c
				}
			}

		case "context_edit":
			editsTotal++
			if inLive {
				editsLive++
			}
		}

		if inLive {
			liveToolChars = toolChars
			liveSystemChars = systemChars
		}
	}

	r.Turns = turns
	r.Live.Entries = len(path) - liveFrom
	if compIdx >= 0 {
		r.Live.Entries++
	}
	for _, v := range liveChars {
		r.Live.Chars += v
	}
	r.Live.Chars += liveToolChars + liveSystemChars

	// ---- 汇总 ----
	r.Summary = report.Summary{
		Turns:           len(turns),
		TotalOutput:     sum(turns, func(t report.Turn) int { return t.Output }),
		TotalCacheRead:  sum(turns, func(t report.Turn) int { return t.CacheRead }),
		TotalCacheWrite: sum(turns, func(t report.Turn) int { return t.CacheWrite }),
		TotalCost:       sumF(turns, func(t report.Turn) float64 { return t.Cost }),
		CompactionEpoch: compactionsSoFar,
		PrunedMessages:  editsLive,
		PrunedTotal:     editsTotal,
	}
	for _, t := range turns {
		r.Summary.TotalPromptTokens += t.PromptTokens
		if t.PromptTokens > r.Summary.PeakPromptTokens {
			r.Summary.PeakPromptTokens = t.PromptTokens
			r.Summary.PeakAt = t.Index
		}
	}
	r.Summary.ToolCalls = liveCount[report.KindToolCall]
	r.Summary.ToolResults = liveCount[report.KindToolResult]

	// ---- 压缩事件 ----
	for _, c := range Compactions(path) {
		ratio := 0.0
		if c.TokensBefore > 0 {
			ratio = float64(c.TokensAfter) / float64(c.TokensBefore)
		}
		r.Compactions = append(r.Compactions, report.Compaction{
			Timestamp:     c.Timestamp,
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
	r.Tools = aggregateTools(liveToolArgChars, liveToolCalls)
	r.ToolsHistory = aggregateTools(toolArgChars, toolCalls)

	// ---- 成分表 ----
	//
	// pi 没有 contextSnapshot，所以 tool_def / system_prompt 只能是重建估算。
	// 折算比例用闭式解，保证成分表合计恒等于宿主自记的 prompt tokens。
	msgChars := msgCharsOf(liveChars)
	nonMsgChars := liveToolChars + liveSystemChars
	prompt := 0
	if len(turns) > 0 {
		prompt = turns[len(turns)-1].PromptTokens
	}
	ratio := 0.0
	if total := msgChars + nonMsgChars; total > 0 && prompt > 0 {
		ratio = float64(prompt) / float64(total)
	}
	for i := range r.Tools {
		r.Tools[i].ArgTokens = int(float64(r.Tools[i].ArgChars) * ratio)
	}
	for i := range r.ToolsHistory {
		r.ToolsHistory[i].ArgTokens = int(float64(r.ToolsHistory[i].ArgChars) * ratio)
	}

	// 回填逐轮的非消息部分估算（用同一个全局比例，不用初值）
	for i := range turns {
		ts := int(float64(turnToolChars[i]) * ratio)
		ns := int(float64(turnSystemChars[i]) * ratio)
		turns[i].ToolSchema = ts
		turns[i].NonMessage = ts + ns
		turns[i].MessageTokens = turns[i].PromptTokens - turns[i].NonMessage
		if turns[i].MessageTokens < 0 {
			turns[i].MessageTokens = 0
		}
	}

	r.Composition = buildComposition(liveChars, liveCount, ratio, liveToolChars, liveSystemChars)
	r.History = buildComposition(histChars, histCount, ratio, toolChars, systemChars)
	report.SortComposition(r.Composition)
	report.SortComposition(r.History)
	return r
}

// defChars 是一个工具定义的字符体积。
func defChars(t ToolDef) int {
	n := len(t.Name) + len(t.Description) + len(t.Parameters)
	return n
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
			report.KindUser, report.KindAssistant,
			report.KindSummary, report.KindImage:
			n += v
		}
	}
	return n
}

func buildComposition(chars map[report.Kind]int, count map[report.Kind]int,
	ratio float64, toolChars, systemChars int) []report.Composition {

	totalTokens := int(float64(toolChars+systemChars) * ratio)
	for k, v := range chars {
		switch k {
		case report.KindToolCall, report.KindToolResult, report.KindReasoning,
			report.KindUser, report.KindAssistant,
			report.KindSummary, report.KindImage:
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

	add(report.KindUser, chars[report.KindUser], int(float64(chars[report.KindUser])*ratio), false, "字符按统一比例折算")
	add(report.KindAssistant, chars[report.KindAssistant], int(float64(chars[report.KindAssistant])*ratio), false, "字符按统一比例折算")
	add(report.KindReasoning, chars[report.KindReasoning], int(float64(chars[report.KindReasoning])*ratio), false, "字符按统一比例折算")
	add(report.KindToolCall, chars[report.KindToolCall], int(float64(chars[report.KindToolCall])*ratio), false, "字符按统一比例折算")
	add(report.KindToolResult, chars[report.KindToolResult], int(float64(chars[report.KindToolResult])*ratio), false, "字符按统一比例折算")
	add(report.KindSummary, chars[report.KindSummary], int(float64(chars[report.KindSummary])*ratio), false, "字符按统一比例折算")
	add(report.KindImage, chars[report.KindImage], int(float64(chars[report.KindImage])*ratio), false, "图片按 base64 载荷折算")
	add(report.KindToolDef, toolChars, int(float64(toolChars)*ratio), false, "pi 无 contextSnapshot，由 toolsAdded 增量重建后折算")
	add(report.KindSystemPrompt, systemChars, int(float64(systemChars)*ratio), false, "pi 无 contextSnapshot，由 sections 重建后折算")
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
