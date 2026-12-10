// Package report 定义上下文可视化的数据契约与终端渲染。
//
// 这是「渲染层」的中间格式：只保留可视化真正需要的字段。
// 治理相关的语义（可写回性、干预动作）不在此处——那是后续阶段的事。
package report

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
)

// Kind 是上下文成分的分类。
type Kind string

const (
	KindUser         Kind = "user"
	KindAssistant    Kind = "assistant"
	KindReasoning    Kind = "reasoning"
	KindToolCall     Kind = "tool_call"
	KindToolResult   Kind = "tool_result"
	KindDeveloper    Kind = "developer"
	KindSummary      Kind = "summary"
	KindInjection    Kind = "injection"
	KindSystemPrompt Kind = "system_prompt"
	KindToolDef      Kind = "tool_def"
	KindImage        Kind = "image"
)

// Composition 是单类成分的占比。
type Composition struct {
	Kind   Kind    `json:"kind"`
	Count  int     `json:"count"`
	Chars  int     `json:"chars"`
	Tokens int     `json:"tokens"`
	Share  float64 `json:"share"`
	Exact  bool    `json:"exact"`
	Note   string  `json:"note,omitempty"`
}

// Turn 是一轮 assistant 回复的上下文水位。
type Turn struct {
	Index           int     `json:"index"`
	Timestamp       string  `json:"timestamp"`
	PromptTokens    int     `json:"promptTokens"`
	MessageTokens   int     `json:"messageTokens"`
	NonMessage      int     `json:"nonMessageTokens"`
	ToolSchema      int     `json:"toolSchemaTokens"`
	Output          int     `json:"output"`
	Reasoning       int     `json:"reasoningTokens"`
	CacheRead       int     `json:"cacheRead"`
	CacheWrite      int     `json:"cacheWrite"`
	TotalTokens     int     `json:"totalTokens"`
	Cost            float64 `json:"cost"`
	CompactionEpoch int     `json:"compactionEpoch"`
	ToolCalls       int     `json:"toolCalls"`
	ToolResults     int     `json:"toolResults"`
	Pruned          int     `json:"prunedResults"`
	// NonMessageEstimated 为真表示非消息部分（工具定义 + 系统提示）是重建估算，
	// 而非宿主自记。omp 有 contextSnapshot 所以是精确值，pi 没有所以是估算。
	NonMessageEstimated bool `json:"nonMessageEstimated,omitempty"`
}

// Report 是一次会话的完整可视化数据。
type Report struct {
	Agent        string        `json:"agent"`
	SessionID    string        `json:"sessionId,omitempty"`
	Source       string        `json:"source"`
	GeneratedAt  string        `json:"generatedAt"`
	Entries      int           `json:"entries"`
	Turns        []Turn        `json:"turns"`
	Composition  []Composition `json:"composition"`
	History      []Composition `json:"history"`
	Live         LiveScope     `json:"live"`
	Compactions  []Compaction  `json:"compactions"`
	Summary      Summary       `json:"summary"`
	Tools        []ToolStat    `json:"tools"`
	ToolsHistory []ToolStat    `json:"toolsHistory"`
}

// LiveScope 描述当前活跃上下文的边界。
type LiveScope struct {
	AfterCompaction bool   `json:"afterCompaction"`
	CompactionID    string `json:"compactionId,omitempty"`
	FirstKeptID     string `json:"firstKeptEntryId,omitempty"`
	CompactionTS    string `json:"compactionTimestamp,omitempty"`
	Entries         int    `json:"entries"`
	Chars           int    `json:"chars"`
}

// Compaction 是一次压缩事件（可视化层）。
type Compaction struct {
	Timestamp     string   `json:"timestamp"`
	Method        string   `json:"method,omitempty"`
	TokensBefore  int      `json:"tokensBefore"`
	TokensAfter   int      `json:"tokensAfter"`
	Ratio         float64  `json:"ratio"`
	SummaryLength int      `json:"summaryLength"`
	ReadFiles     []string `json:"readFiles,omitempty"`
	ModifiedFiles []string `json:"modifiedFiles,omitempty"`
}

// ToolStat 是按工具聚合的调用参数体积。
type ToolStat struct {
	Tool        string  `json:"tool"`
	Calls       int     `json:"calls"`
	ArgChars    int     `json:"argChars"`
	ArgTokens   int     `json:"argTokens"`
	ShareOfArgs float64 `json:"shareOfArgs"`
}

// Summary 是全局汇总。
type Summary struct {
	Turns             int     `json:"turns"`
	PeakPromptTokens  int     `json:"peakPromptTokens"`
	PeakAt            int     `json:"peakAtTurn"`
	TotalPromptTokens int     `json:"totalPromptTokens"`
	TotalOutput       int     `json:"totalOutput"`
	TotalCacheRead    int     `json:"totalCacheRead"`
	TotalCacheWrite   int     `json:"totalCacheWrite"`
	TotalCost         float64 `json:"totalCost"`
	Compactions       int     `json:"compactions"`
	PrunedMessages    int     `json:"prunedMessages"`
	PrunedTotal       int     `json:"prunedTotal"`
	CompactionEpoch   int     `json:"compactionEpoch"`
	ToolCalls         int     `json:"toolCalls"`
	ToolResults       int     `json:"toolResults"`
}

// WriteJSON 输出 JSON（供面板消费）。
func (r *Report) WriteJSON(path string) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

// Render 渲染终端报告。
func (r *Report) Render() string {
	var b strings.Builder

	fmt.Fprintf(&b, "上下文报告 · %s\n", r.Agent)
	fmt.Fprintf(&b, "会话 %s\n", orDash(r.SessionID))
	fmt.Fprintf(&b, "来源 %s\n", r.Source)
	fmt.Fprintf(&b, "条目 %d 条，assistant 轮次 %d\n\n", r.Entries, r.Summary.Turns)

	// ---- 组成 ----
	b.WriteString("【当前活跃上下文组成】\n")
	if r.Live.AfterCompaction {
		fmt.Fprintf(&b, "  边界：最后一次压缩 %s 之后（firstKept=%s，活跃 %d 条 / %d 字符）\n",
			r.Live.CompactionTS, r.Live.FirstKeptID, r.Live.Entries, r.Live.Chars)
	} else {
		fmt.Fprintf(&b, "  边界：无压缩，全路径 %d 条 / %d 字符\n", r.Live.Entries, r.Live.Chars)
	}
	b.WriteString("\n")
	b.WriteString("  成分                   条目         字符     token       占比 口径\n")
	for _, c := range r.Composition {
		exact := "估算"
		if c.Exact {
			exact = "精确"
		}
		fmt.Fprintf(&b, "  %-14s %8d %10d %9d %7.1f%% %s\n",
			c.Kind, c.Count, c.Chars, c.Tokens, c.Share*100, exact)
	}
	b.WriteString("\n")

	if len(r.History) > 0 {
		b.WriteString("【路径累计组成（含已被压缩的历史）】\n")
		b.WriteString("  成分                   条目         字符     token       占比 口径\n")
		for _, c := range r.History {
			exact := "估算"
			if c.Exact {
				exact = "精确"
			}
			fmt.Fprintf(&b, "  %-14s %8d %10d %9d %7.1f%% %s\n",
				c.Kind, c.Count, c.Chars, c.Tokens, c.Share*100, exact)
		}
		b.WriteString("\n")
	}

	// ---- 工具参数体积 ----
	if len(r.Tools) > 0 {
		b.WriteString("【当前活跃上下文内的工具参数体积】\n")
		fmt.Fprintf(&b, "  %-20s %6s %10s %9s %8s\n", "工具", "次数", "参数字符", "token", "占比")
		for _, t := range r.Tools {
			fmt.Fprintf(&b, "  %-20s %6d %10d %9d %7.1f%%\n",
				t.Tool, t.Calls, t.ArgChars, t.ArgTokens, t.ShareOfArgs*100)
		}
		b.WriteString("\n")
	}
	if len(r.ToolsHistory) > 0 {
		b.WriteString("【路径累计工具参数体积（含已被压缩的历史）】\n")
		fmt.Fprintf(&b, "  %-20s %6s %10s %9s %8s\n", "工具", "次数", "参数字符", "token", "占比")
		for _, t := range r.ToolsHistory {
			fmt.Fprintf(&b, "  %-20s %6d %10d %9d %7.1f%%\n",
				t.Tool, t.Calls, t.ArgChars, t.ArgTokens, t.ShareOfArgs*100)
		}
		b.WriteString("\n")
	}

	// ---- 水位演进 ----
	b.WriteString("【上下文水位演进】\n")
	fmt.Fprintf(&b, "  %5s %-21s %9s %9s %8s %8s %8s %9s\n",
		"轮次", "时间", "prompt", "消息", "工具schema", "输出", "缓存读", "成本")
	limit := len(r.Turns)
	showFrom := 0
	if limit > 20 {
		showFrom = limit - 20
	}
	if showFrom > 0 {
		fmt.Fprintf(&b, "  ... 前 %d 轮省略 ...\n", showFrom)
	}
	for i := showFrom; i < limit; i++ {
		t := r.Turns[i]
		fmt.Fprintf(&b, "  %5d %-21s %9d %9d %8d %8d %8d %11.6f\n",
			t.Index, t.Timestamp, t.PromptTokens, t.MessageTokens, t.ToolSchema,
			t.Output, t.CacheRead, t.Cost)
	}
	b.WriteString("\n")

	// ---- 压缩事件 ----
	if len(r.Compactions) > 0 {
		b.WriteString("【压缩事件】\n")
		fmt.Fprintf(&b, "  %-21s %-12s %9s %9s %8s %s\n", "时间", "方式", "压缩前", "压缩后", "保留率", "摘要字符")
		for _, c := range r.Compactions {
			fmt.Fprintf(&b, "  %-21s %-12s %9d %9d %7.1f%% %d\n",
				c.Timestamp, orDash(c.Method), c.TokensBefore, c.TokensAfter, c.Ratio*100, c.SummaryLength)
		}
		b.WriteString("\n")
	}

	// ---- 汇总 ----
	b.WriteString("【汇总】\n")
	fmt.Fprintf(&b, "  峰值 prompt        %d (第 %d 轮)\n", r.Summary.PeakPromptTokens, r.Summary.PeakAt)
	fmt.Fprintf(&b, "  累计 prompt        %d\n", r.Summary.TotalPromptTokens)
	fmt.Fprintf(&b, "  累计输出           %d\n", r.Summary.TotalOutput)
	fmt.Fprintf(&b, "  缓存读/写          %d / %d\n", r.Summary.TotalCacheRead, r.Summary.TotalCacheWrite)
	fmt.Fprintf(&b, "  累计成本           %.6f\n", r.Summary.TotalCost)
	fmt.Fprintf(&b, "  压缩次数           %d (压缩代数=%d)\n", r.Summary.Compactions, r.Summary.CompactionEpoch)
	fmt.Fprintf(&b, "  被剪枝的 toolResult 活跃 %d / 全路径 %d\n", r.Summary.PrunedMessages, r.Summary.PrunedTotal)
	fmt.Fprintf(&b, "  工具调用/结果      %d / %d\n", r.Summary.ToolCalls, r.Summary.ToolResults)

	return b.String()
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// SortComposition 按 token 数降序。
func SortComposition(c []Composition) {
	sort.SliceStable(c, func(i, j int) bool { return c[i].Tokens > c[j].Tokens })
}
