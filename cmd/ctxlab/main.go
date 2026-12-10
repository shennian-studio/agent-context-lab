// ctxlab —— 上下文可视化工具台（P0）
//
// 用法：
//
//	ctxlab omp <session.jsonl...> [--json out.json] [--last N]
//
// 只读。不写回、不修改任何宿主状态。
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/chentianxiong123/agent-context-lab/internal/omp"
	"github.com/chentianxiong123/agent-context-lab/internal/pi"
	"github.com/chentianxiong123/agent-context-lab/internal/report"
	"github.com/chentianxiong123/agent-context-lab/internal/wire"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "omp":
		runOmp(os.Args[2:])
	case "pi":
		runPi(os.Args[2:])
	case "wire":
		runWire(os.Args[2:])
	case "-h", "--help", "help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "未知子命令 %q\n\n", os.Args[1])
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `ctxlab —— 上下文可视化工具台

用法:
  ctxlab omp  <session.jsonl...> [--json <out.json>] [--last <N>]
  ctxlab pi   <session.jsonl...> [--json <out.json>] [--last <N>]
  ctxlab wire <capture.jsonl...> [--json <out.json>]

子命令:
  omp     解析 omp agent 会话 JSONL，输出上下文构成、水位演进、压缩事件
  pi      解析 pi agent 会话 JSONL（按官方三段式管线重建）
  wire    解析 ctxpipe 录下的线上请求体 —— 真值，无需重建

选项:
  --json <路径>   同时输出 JSON（供 Web 面板消费）
  --last <N>      终端只显示最后 N 轮水位（默认全量）

只读工具：不会写入或修改任何宿主状态。
`)
}

// runWire 解析 ctxpipe 录制文件。
//
// 这是「线格式」路径：看到的是真正发出去的请求体，不做重建推测。
func runWire(args []string) {
	fs := flag.NewFlagSet("wire", flag.ExitOnError)
	jsonOut := fs.String("json", "", "输出 JSON 到指定路径")

	var files, flags []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			flags = append(flags, a)
			if a == "--json" && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
		} else {
			files = append(files, a)
		}
	}
	_ = fs.Parse(flags)

	if len(files) == 0 {
		files = discoverCaptures()
	}
	if len(files) == 0 {
		fmt.Fprintln(os.Stderr, "没有可分析的录制文件。用法：ctxlab wire <capture.jsonl>")
		os.Exit(2)
	}

	var all []wire.Capture
	for _, f := range files {
		cs, err := wire.ParseCaptures(f)
		if err != nil {
			fmt.Fprintf(os.Stderr, "读取 %s 失败: %v\n", f, err)
			os.Exit(1)
		}
		all = append(all, cs...)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Seq < all[j].Seq })

	rep := wire.BuildReport(all, strings.Join(files, ", "))
	renderWire(rep)

	if *jsonOut != "" {
		b, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "编码 JSON 失败: %v\n", err)
			os.Exit(1)
		}
		if err := os.WriteFile(*jsonOut, append(b, '\n'), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "写 JSON 失败: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("\nJSON 已写入 %s\n", *jsonOut)
	}
}

func discoverCaptures() []string {
	var out []string
	for _, root := range []string{os.Getenv("HOME") + "/.ctxlab/captures", "/root/.ctxlab/captures"} {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".jsonl") {
				out = append(out, filepath.Join(root, e.Name()))
			}
		}
	}
	sort.Strings(out)
	return out
}

func renderWire(rep *wire.Report) {
	fmt.Printf("上下文报告 · 线格式（真值）\n")
	fmt.Printf("来源 %s\n", rep.Source)
	fmt.Printf("请求 %d 次  模型 %s  协议 %s\n",
		rep.Summary.Requests, strings.Join(rep.Summary.Models, ","), strings.Join(rep.Summary.Protocols, ","))
	fmt.Printf("末次请求：%d 字符", rep.Summary.FinalChars)
	if rep.Summary.TokensExact {
		fmt.Printf(" / %d prompt token（上游自记，精确）", rep.Summary.FinalTokens)
	} else {
		fmt.Printf("（无上游 usage，token 未计）")
	}
	fmt.Printf("\n")

	if len(rep.Requests) == 0 {
		return
	}
	last := rep.Requests[len(rep.Requests)-1]
	fmt.Printf("\n【末次请求的上下文组成】\n")
	fmt.Printf("  消息 %d 条，工具 %d 个，thinking 块 %s\n\n",
		last.MessageCount, last.ToolCount, yesNo(last.HasReasoning))

	fmt.Printf("  %-18s %8s %12s %10s\n", "成分", "条目", "字符", "占比")
	var total int
	for _, c := range last.Components {
		total += c.Chars
	}
	for _, c := range last.Components {
		pct := 0.0
		if total > 0 {
			pct = float64(c.Chars) / float64(total) * 100
		}
		fmt.Printf("  %-18s %8d %12d %9.1f%%\n", c.Kind, c.Count, c.Chars, pct)
	}

	if len(last.Tools) > 0 {
		fmt.Printf("\n【实际发出去的工具定义】\n")
		for _, t := range last.Tools {
			fmt.Printf("  %-16s desc=%6d  schema=%7d  合计=%7d\n", t.Name, t.Description, t.Params, t.Total)
		}
	}

	if len(rep.Requests) > 1 {
		fmt.Printf("\n【上下文演进（字符口径）】\n")
		for _, r := range rep.Requests {
			fmt.Printf("  #%-3d %-22s %9d 字符  %+9d  消息 %d\n",
				r.Seq, r.Timestamp[11:19], r.TotalChars, r.DeltaFromPrev, r.MessageCount)
		}
	}
}

func yesNo(b bool) string {
	if b {
		return "有"
	}
	return "无"
}

func runOmp(args []string) {
	fs := flag.NewFlagSet("omp", flag.ExitOnError)
	jsonOut := fs.String("json", "", "输出 JSON 到指定路径")
	last := fs.Int("last", 0, "终端只显示最后 N 轮")

	// Go 的 flag 包遇到第一个非 flag 参数就停止解析，
	// 而这里文件路径通常写在 --last 之前，所以先手工分离。
	var files, flags []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			flags = append(flags, a)
			if (a == "--json" || a == "--last") && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
		} else {
			files = append(files, a)
		}
	}
	_ = fs.Parse(flags)

	if len(files) == 0 {
		files = discover()
	}
	if len(files) == 0 {
		fmt.Fprintln(os.Stderr, "未找到会话文件。用法：ctxlab omp <session.jsonl...>")
		os.Exit(1)
	}

	merged := &report.Report{Agent: "omp", GeneratedAt: nowISO()}

	for _, f := range files {
		s, err := omp.Parse(f)
		if err != nil {
			fmt.Fprintf(os.Stderr, "解析失败 %s: %v\n", f, err)
			continue
		}
		r := omp.BuildReport(s)
		if merged.Source == "" {
			merged.Source = r.Source
			merged.SessionID = r.SessionID
			merged.Entries = r.Entries
			merged.Composition = r.Composition
			merged.History = r.History
			merged.Tools = r.Tools
			merged.ToolsHistory = r.ToolsHistory
			merged.Live = r.Live
		} else {
			merged.Source += "\n" + r.Source
			merged.Entries += r.Entries
			merged.Composition = mergeComposition(merged.Composition, r.Composition)
			merged.History = mergeComposition(merged.History, r.History)
			merged.Tools = mergeTools(merged.Tools, r.Tools)
			merged.ToolsHistory = mergeTools(merged.ToolsHistory, r.ToolsHistory)
			merged.Live.Entries += r.Live.Entries
			merged.Live.Chars += r.Live.Chars
		}
		merged.Turns = append(merged.Turns, r.Turns...)
		merged.Compactions = append(merged.Compactions, r.Compactions...)
		merged.Summary.PrunedMessages += r.Summary.PrunedMessages
		merged.Summary.PrunedTotal += r.Summary.PrunedTotal
	}

	// 跨会话汇总（逐字段赋值，不要整体覆盖——否则会抹掉文件循环里已累加的剪枝数）
	merged.Summary.Turns = len(merged.Turns)
	merged.Summary.Compactions = len(merged.Compactions)
	for _, t := range merged.Turns {
		merged.Summary.TotalPromptTokens += t.PromptTokens
		merged.Summary.TotalOutput += t.Output
		merged.Summary.TotalCacheRead += t.CacheRead
		merged.Summary.TotalCacheWrite += t.CacheWrite
		merged.Summary.TotalCost += t.Cost
		if t.CompactionEpoch > merged.Summary.CompactionEpoch {
			merged.Summary.CompactionEpoch = t.CompactionEpoch
		}
		if t.PromptTokens > merged.Summary.PeakPromptTokens {
			merged.Summary.PeakPromptTokens = t.PromptTokens
			merged.Summary.PeakAt = t.Index
		}
	}
	// 工具调用/结果、剪枝数取活跃段成分计数（toolResult 不带 usage，不会成为独立轮次）
	for _, c := range merged.Composition {
		switch c.Kind {
		case report.KindToolCall:
			merged.Summary.ToolCalls += c.Count
		case report.KindToolResult:
			merged.Summary.ToolResults += c.Count
		}
	}
	report.SortComposition(merged.Composition)
	report.SortComposition(merged.History)
	sort.SliceStable(merged.Tools, func(i, j int) bool { return merged.Tools[i].ArgChars > merged.Tools[j].ArgChars })
	sort.SliceStable(merged.ToolsHistory, func(i, j int) bool { return merged.ToolsHistory[i].ArgChars > merged.ToolsHistory[j].ArgChars })

	if *last > 0 && len(merged.Turns) > *last {
		merged.Turns = merged.Turns[len(merged.Turns)-*last:]
	}

	fmt.Print(merged.Render())

	if *jsonOut != "" {
		if err := merged.WriteJSON(*jsonOut); err != nil {
			fmt.Fprintf(os.Stderr, "写 JSON 失败: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("\nJSON 已写入 %s\n", *jsonOut)
	}
}

// discover 在默认位置查找 omp 会话。
func discover() []string {
	var out []string
	root := os.Getenv("OMP_HOME")
	if root == "" {
		root = filepath.Join(homeDir(), ".omp")
	}
	dir := filepath.Join(root, "agent", "sessions")
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() && strings.HasSuffix(p, ".jsonl") {
			out = append(out, p)
		}
		return nil
	})
	sort.Strings(out)
	return out
}

func homeDir() string {
	if h, err := os.UserHomeDir(); err == nil {
		return h
	}
	return os.Getenv("HOME")
}

func nowISO() string { return time.Now().UTC().Format(time.RFC3339) }

// runPi 解析 pi 会话并输出报告。
func runPi(args []string) {
	fs := flag.NewFlagSet("pi", flag.ExitOnError)
	jsonOut := fs.String("json", "", "输出 JSON 到指定路径")
	last := fs.Int("last", 0, "终端只显示最后 N 轮")

	var files, flags []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			flags = append(flags, a)
			if (a == "--json" || a == "--last") && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
		} else {
			files = append(files, a)
		}
	}
	_ = fs.Parse(flags)

	if len(files) == 0 {
		files = discoverPi()
	}
	if len(files) == 0 {
		fmt.Fprintln(os.Stderr, "未找到会话文件。用法：ctxlab pi <session.jsonl...>")
		os.Exit(1)
	}

	merged := &report.Report{Agent: "pi", GeneratedAt: nowISO()}
	for _, f := range files {
		s, err := pi.Parse(f)
		if err != nil {
			fmt.Fprintf(os.Stderr, "解析失败 %s: %v\n", f, err)
			continue
		}
		r := pi.BuildReport(s)
		if merged.Source == "" {
			merged.Source = r.Source
			merged.SessionID = r.SessionID
			merged.Entries = r.Entries
			merged.Composition = r.Composition
			merged.History = r.History
			merged.Tools = r.Tools
			merged.ToolsHistory = r.ToolsHistory
			merged.Live = r.Live
		} else {
			merged.Source += "\n" + r.Source
			merged.Entries += r.Entries
			merged.Composition = mergeComposition(merged.Composition, r.Composition)
			merged.History = mergeComposition(merged.History, r.History)
			merged.Tools = mergeTools(merged.Tools, r.Tools)
			merged.ToolsHistory = mergeTools(merged.ToolsHistory, r.ToolsHistory)
			merged.Live.Entries += r.Live.Entries
			merged.Live.Chars += r.Live.Chars
		}
		merged.Turns = append(merged.Turns, r.Turns...)
		merged.Compactions = append(merged.Compactions, r.Compactions...)
		merged.Summary.PrunedMessages += r.Summary.PrunedMessages
		merged.Summary.PrunedTotal += r.Summary.PrunedTotal
	}

	merged.Summary.Turns = len(merged.Turns)
	merged.Summary.Compactions = len(merged.Compactions)
	for _, t := range merged.Turns {
		merged.Summary.TotalPromptTokens += t.PromptTokens
		merged.Summary.TotalOutput += t.Output
		merged.Summary.TotalCacheRead += t.CacheRead
		merged.Summary.TotalCacheWrite += t.CacheWrite
		merged.Summary.TotalCost += t.Cost
		if t.CompactionEpoch > merged.Summary.CompactionEpoch {
			merged.Summary.CompactionEpoch = t.CompactionEpoch
		}
		if t.PromptTokens > merged.Summary.PeakPromptTokens {
			merged.Summary.PeakPromptTokens = t.PromptTokens
			merged.Summary.PeakAt = t.Index
		}
	}
	for _, c := range merged.Composition {
		switch c.Kind {
		case report.KindToolCall:
			merged.Summary.ToolCalls += c.Count
		case report.KindToolResult:
			merged.Summary.ToolResults += c.Count
		}
	}
	report.SortComposition(merged.Composition)
	report.SortComposition(merged.History)
	sort.SliceStable(merged.Tools, func(i, j int) bool { return merged.Tools[i].ArgChars > merged.Tools[j].ArgChars })
	sort.SliceStable(merged.ToolsHistory, func(i, j int) bool { return merged.ToolsHistory[i].ArgChars > merged.ToolsHistory[j].ArgChars })

	if *last > 0 && len(merged.Turns) > *last {
		merged.Turns = merged.Turns[len(merged.Turns)-*last:]
	}

	fmt.Print(merged.Render())
	if *jsonOut != "" {
		if err := merged.WriteJSON(*jsonOut); err != nil {
			fmt.Fprintf(os.Stderr, "写 JSON 失败: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("\nJSON 已写入 %s\n", *jsonOut)
	}
}

// discoverPi 在默认位置查找 pi 会话。
func discoverPi() []string {
	var out []string
	root := os.Getenv("PI_HOME")
	if root == "" {
		root = filepath.Join(homeDir(), ".pi")
	}
	dir := filepath.Join(root, "agent", "sessions")
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() && strings.HasSuffix(p, ".jsonl") {
			out = append(out, p)
		}
		return nil
	})
	sort.Strings(out)
	return out
}

// mergeTools 按工具名合并工具统计。
func mergeTools(a, b []report.ToolStat) []report.ToolStat {
	idx := map[string]int{}
	out := append([]report.ToolStat{}, a...)
	for i, t := range out {
		idx[t.Tool] = i
	}
	for _, t := range b {
		if i, ok := idx[t.Tool]; ok {
			out[i].Calls += t.Calls
			out[i].ArgChars += t.ArgChars
			continue
		}
		idx[t.Tool] = len(out)
		out = append(out, t)
	}
	total := 0
	for _, t := range out {
		total += t.ArgChars
	}
	for i := range out {
		if total > 0 {
			out[i].ShareOfArgs = float64(out[i].ArgChars) / float64(total)
		}
	}
	return out
}

// mergeComposition 按成分类型合并两个成分表。
func mergeComposition(a, b []report.Composition) []report.Composition {
	idx := map[report.Kind]int{}
	out := append([]report.Composition{}, a...)
	for i, c := range out {
		idx[c.Kind] = i
	}
	for _, c := range b {
		if i, ok := idx[c.Kind]; ok {
			out[i].Count += c.Count
			out[i].Chars += c.Chars
			out[i].Tokens += c.Tokens
			continue
		}
		idx[c.Kind] = len(out)
		out = append(out, c)
	}
	// 占比按合并后的 token 重算
	total := 0
	for _, c := range out {
		total += c.Tokens
	}
	for i := range out {
		if total > 0 {
			out[i].Share = float64(out[i].Tokens) / float64(total)
		}
	}
	return out
}
