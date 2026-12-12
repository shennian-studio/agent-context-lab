// ctxlab —— 上下文可视化工具台。
//
// 用法:
//
//	ctxlab wire <capture.jsonl...> [--json out.json]
//
// 线格式路径：读 ctxpipe 录下的线上请求体 —— 真值，无需重建推测。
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

	"github.com/chentianxiong123/agent-context-lab/internal/web"
	"github.com/chentianxiong123/agent-context-lab/internal/wire"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "wire":
		runWire(os.Args[2:])
	case "web":
		runWeb(os.Args[2:])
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
  ctxlab wire <capture.jsonl...> [--json <out.json>]
  ctxlab web  <capture.jsonl...> [--out <out.html>]

子命令:
  wire    解析 ctxpipe 录下的线上请求体 —— 真值，无需重建
  web     生成自包含的 HTML 面板（数据、样式、脚本全内嵌，浏览器直接打开）

选项:
  --json <路径>   同时输出 JSON（供 Web 面板消费）
  --out  <路径>   HTML 输出路径（默认 stdout）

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
	// 显式索引循环：需要在循环体内推进 i，range 版本每次迭代会重置 i。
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

// runWeb 生成自包含的 HTML 面板。
//
// 单文件产出：数据、样式、脚本全内嵌，浏览器直接打开即可，不需要服务器。
func runWeb(args []string) {
	fs := flag.NewFlagSet("web", flag.ExitOnError)
	out := fs.String("out", "", "HTML 输出路径（默认 stdout）")

	var files, flags []string
	// 显式索引循环：需要在循环体内推进 i，range 版本每次迭代会重置 i。
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			flags = append(flags, a)
			if a == "--out" && i+1 < len(args) {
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
		fmt.Fprintln(os.Stderr, "没有可分析的录制文件。用法：ctxlab web <capture.jsonl>")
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
	html, err := web.Render(rep)
	if err != nil {
		fmt.Fprintf(os.Stderr, "生成面板失败: %v\n", err)
		os.Exit(1)
	}

	if *out == "" {
		os.Stdout.Write(html)
		return
	}
	if err := os.WriteFile(*out, html, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "写 HTML 失败: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("HTML 面板已写入 %s\n", *out)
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

	fmt.Printf("  %-18s %8s %12s %10s %10s\n", "成分", "条目", "字符", "字符占比", "token")
	var total int
	for _, c := range last.Components {
		total += c.Chars
	}
	for _, c := range last.Components {
		pct := 0.0
		if total > 0 {
			pct = float64(c.Chars) / float64(total) * 100
		}
		fmt.Printf("  %-18s %8d %12d %9.1f%% %10d\n", c.Kind, c.Count, c.Chars, pct, c.Tokens)
	}

	fmt.Printf("\n  分词器 %s（OpenAI 词表，对 OpenAI 模型精确；其他模型有偏差）\n", rep.Tokenizer)
	fmt.Printf("  内容口径合计 %d token   消息模板口径 %d token   模板开销 %d\n",
		last.ComponentTokens, last.LayoutTokens, last.LayoutTokens-last.ComponentTokens)
	if last.TokensExact {
		fmt.Printf("  上游自记 prompt token %d —— 与复算%s\n",
			last.PromptTokens, agreeText(last.LayoutTokens, last.PromptTokens))
		if last.UpstreamGap != 0 {
			fmt.Printf("  %s %+d token%s\n",
				gapLabel(last.UpstreamGap), last.UpstreamGap,
				gapNote(last.UpstreamGap, rep.Summary.UpstreamGapStable))
		}
	}

	if len(last.Tools) > 0 {
		fmt.Printf("\n【实际发出去的工具定义】\n")
		for _, t := range last.Tools {
			fmt.Printf("  %-16s desc=%6d  schema=%7d  合计=%7d\n", t.Name, t.Description, t.Params, t.Total)
		}
	}

	if len(rep.Summary.ToolUsage) > 0 {
		fmt.Printf("\n【工具调用统计（跨请求）】\n")
		fmt.Printf("  %-16s %8s %14s %12s\n", "工具", "次数", "参数字符", "参数token")
		for _, u := range rep.Summary.ToolUsage {
			fmt.Printf("  %-16s %8d %14d %12d\n", u.Tool, u.Calls, u.ArgsChars, u.ArgsTokens)
		}
	}

	if len(rep.Requests) > 1 {
		fmt.Printf("\n【上下文演进】\n")
		for _, r := range rep.Requests {
			fmt.Printf("  #%-3d %-22s %9d 字符  %+9d  消息 %d",
				r.Seq, r.Timestamp[11:19], r.TotalChars, r.DeltaFromPrev, r.MessageCount)
			if r.TokensExact {
				fmt.Printf("  %6d token", r.PromptTokens)
			}
			fmt.Printf("\n")
		}
	}
}

func yesNo(b bool) string {
	if b {
		return "有"
	}
	return "无"
}

// agreeText 说明复算结果与上游自记的差。
//
// 口径统一为「上游 − 我们」：正数是上游看到的更多。
func agreeText(ours, upstream int) string {
	if ours == upstream {
		return "完全一致"
	}
	diff := upstream - ours
	if upstream == 0 {
		return fmt.Sprintf("上游自记 %d，我们复算 %d", upstream, ours)
	}
	pct := float64(diff) / float64(upstream) * 100
	if diff > 0 {
		return fmt.Sprintf("上游比我们复算多 %d token（%+.2f%%）", diff, pct)
	}
	return fmt.Sprintf("上游比我们复算少 %d token（%+.2f%%）", -diff, pct)
}

// gapNote 解释「上游计数 − 我们复算」这个差怎么来的。
func gapNote(gap int, stable bool) string {
	if gap <= 0 {
		return "（负值：上游用的分词器比我们省，中文尤其明显）"
	}
	if stable {
		return "（该组文本下稳定；差的主因仍是上游的分词器与我们不同）"
	}
	return "（逐请求波动：分词器口径差 + 上游模板/注入差，wire 上无法分开）"
}

// gapLabel 按差值正负给一个不误导的标签。
func gapLabel(gap int) string {
	if gap > 0 {
		return "上游比 cl100k 多"
	}
	return "上游比 cl100k 少"
}
