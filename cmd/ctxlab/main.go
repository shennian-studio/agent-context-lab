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
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/chentianxiong123/agent-context-lab/internal/proxy"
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
	case "proxy":
		runProxy(os.Args[2:])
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
  ctxlab proxy [--listen <addr>] [--upstream <baseURL>] [--rewrite]

子命令:
  wire    解析 ctxpipe 录下的线上请求体 —— 真值，无需重建
  web     生成自包含的 HTML 面板（数据、样式、脚本全内嵌，浏览器直接打开）
  proxy   中间代理：进来 → 反序列化 → 分析 → 序列化 → 发上游

选项:
  --json <路径>       同时输出 JSON（供 Web 面板消费）
  --out  <路径>       HTML 输出路径（默认 stdout）
  --listen <地址>     代理监听地址（默认 127.0.0.1:8787）
  --upstream <URL>    上游 baseURL；不设则只分析不转发
  --rewrite           转发 SDK 往返序列化后的字节（默认转原始字节）

只读工具：不会写入或修改任何宿主状态。
`)
}

// runProxy 起中间代理。
//
// 代理站在宿主与上游之间：拿到请求、用协议官方 SDK 反序列化、
// 分析上下文构成、再发给上游。
//
// 默认转发**原始字节**——SDK 那条路用来读结构，不是用来改请求。
func runProxy(args []string) {
	fs := flag.NewFlagSet("proxy", flag.ExitOnError)
	listen := fs.String("listen", "127.0.0.1:8787", "监听地址")
	upstream := fs.String("upstream", "", "上游 baseURL；不设则只分析不转发")
	rewrite := fs.Bool("rewrite", false, "转发 SDK 往返序列化后的字节")
	fs.Parse(args)

	srv := proxy.NewServer(proxy.Options{
		Upstream: *upstream,
		Rewrite:  *rewrite,
	})
	if *upstream == "" {
		fmt.Fprintf(os.Stderr, "ctxlab proxy：未设 --upstream，只分析不转发\n")
	} else {
		fmt.Fprintf(os.Stderr, "ctxlab proxy：转发到 %s\n", *upstream)
	}
	fmt.Fprintf(os.Stderr, "ctxlab proxy：监听 %s\n", *listen)
	fmt.Fprintf(os.Stderr, "ctxlab proxy：构成摘要接口 GET /__ctxlab/summaries\n")

	if err := http.ListenAndServe(*listen, srv.Handler()); err != nil {
		fmt.Fprintf(os.Stderr, "ctxlab proxy：%v\n", err)
		os.Exit(1)
	}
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

	fmt.Printf("  %-14s %8s %12s %10s\n", "分类", "条目", "字符", "占比")
	var total int
	for _, g := range last.Categories {
		total += g.Size
	}
	for _, g := range last.Categories {
		pct := 0.0
		if total > 0 {
			pct = float64(g.Size) / float64(total) * 100
		}
		fmt.Printf("  %-14s %8d %12d %9.1f%%\n", g.Label, g.Count, g.Size, pct)
	}

	fmt.Printf("\n  每一类下面是什么：\n")
	for _, g := range last.Categories {
		for _, b := range g.Blocks {
			fmt.Printf("    [%s] %-24s %10d 字符  %s\n",
				g.Label, truncate(b.Label, 24), b.Size, truncate(b.Preview, 60))
		}
	}

	fmt.Printf("  占比按字符算——与上游用什么分词器无关。\n")
	if last.CachedTokens > 0 && last.TotalInputTokens > 0 {
		fmt.Printf("  缓存命中 %d token（%.1f%%）——命中部分仍然被携带，只是不再重新计费。\n",
			last.CachedTokens, float64(last.CachedTokens)/float64(last.TotalInputTokens)*100)
	}

	if len(last.Tools) > 0 {
		fmt.Printf("\n【实际发出去的工具定义】\n")
		for _, t := range last.Tools {
			fmt.Printf("  %-16s desc=%6d  schema=%7d  合计=%7d\n", t.Name, t.Description, t.Params, t.Total)
		}
	}

	if len(rep.Summary.ToolUsage) > 0 {
		fmt.Printf("\n【工具调用统计（跨请求）】\n")
		fmt.Printf("  %-16s %8s %14s\n", "工具", "次数", "参数字符")
		for _, u := range rep.Summary.ToolUsage {
			fmt.Printf("  %-16s %8d %14d\n", u.Tool, u.Calls, u.ArgsChars)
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

// truncate 截断字符串到指定字符数，超出加省略号。
func truncate(s string, limit int) string {
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit]) + "…"
}

func yesNo(b bool) string {
	if b {
		return "有"
	}
	return "无"
}
