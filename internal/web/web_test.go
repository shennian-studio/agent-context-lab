package web

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/chentianxiong123/agent-context-lab/internal/wire"
)

func fixtureReport() *wire.Report {
	body := `{"model":"probe","stream":true,"messages":[
		{"role":"system","content":"you are a careful assistant"},
		{"role":"user","content":[{"type":"text","text":"first"},{"type":"text","text":"second"}]},
		{"role":"assistant","content":"","tool_calls":[
			{"id":"call_1","type":"function","function":{"name":"bash","arguments":"{\"command\":\"echo hi\"}"}}]},
		{"role":"tool","tool_call_id":"call_1","content":"hi\n"}
	],"tools":[{"type":"function","function":{"name":"bash","description":"run",
		"parameters":{"type":"object","properties":{"command":{"type":"string"}}}}}]}`

	caps := []wire.Capture{{
		Seq: 1, Timestamp: "2026-12-11T10:00:00Z", Model: "probe", Protocol: "openai", Stream: true,
		BodyBytes: len(body),
		Request:   json.RawMessage(body),
		Response:  json.RawMessage(`{"usage":{"prompt_tokens":123,"completion_tokens":4,"total_tokens":127}}`),
	}}
	return wire.BuildReport(caps, "test.jsonl")
}

// TestRenderProducesCompletePanel 面板必须包含四个视图的全部结构。
func TestRenderProducesCompletePanel(t *testing.T) {
	html, err := Render(fixtureReport())
	if err != nil {
		t.Fatal(err)
	}
	s := string(html)

	for _, want := range []string{
		"<!DOCTYPE html>",
		`id="panel-composition"`,
		`id="panel-evolution"`,
		`id="panel-messages"`,
		`id="panel-tools"`,
		"const REPORT =",
		// 布局在 Go 侧算好，面板只画——所以内嵌数据里必须有布局。
		`"layouts"`,
		"renderComposition",
		"renderEvolution",
		"renderMessages",
		"renderTools",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("panel missing %q", want)
		}
	}

	// 浏览器侧不该再有布局算法——两份实现迟早会走偏。
	for _, gone := range []string{"function squarify", "function layoutTree"} {
		if strings.Contains(s, gone) {
			t.Errorf("panel 里不该再有 %q——布局已经挪到 Go 侧", gone)
		}
	}
}

// TestRenderEmbedsData 报告数据必须内嵌进 HTML——面板不能依赖外部文件。
func TestRenderEmbedsData(t *testing.T) {
	rep := fixtureReport()
	html, err := Render(rep)
	if err != nil {
		t.Fatal(err)
	}
	s := string(html)

	if !strings.Contains(s, `"categories"`) {
		t.Error("report data not embedded")
	}
	if !strings.Contains(s, `"promptTokens":123`) {
		t.Error("upstream prompt tokens not embedded")
	}
	// 不能引用外部资源
	for _, bad := range []string{"<script src=", "<link rel=\"stylesheet\"", "fetch("} {
		if strings.Contains(s, bad) {
			t.Errorf("panel must be self-contained, found %q", bad)
		}
	}
}

// TestRenderEscapesScriptInjection 数据里的 </script> 不能逃出脚本块。
func TestRenderEscapesScriptInjection(t *testing.T) {
	body := `{"model":"probe","messages":[{"role":"user","content":"</script><script>alert(1)</script>"}]}`
	caps := []wire.Capture{{
		Seq: 1, Model: "probe", Protocol: "openai",
		Request: json.RawMessage(body),
	}}
	html, err := Render(wire.BuildReport(caps, "x.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(html)

	if strings.Contains(s, "</script><script>alert(1)") {
		t.Error("script injection not escaped")
	}
	// 闭合标签必须被转义成 < 形式
	if !strings.Contains(s, `\u003c/script`) {
		t.Error("closing tag must be escaped as \\u003c")
	}
}

// TestRenderNoUnreplacedTemplate 模板变量必须全部替换。
func TestRenderNoUnreplacedTemplate(t *testing.T) {
	html, err := Render(fixtureReport())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(html), "{{") {
		t.Error("unreplaced template variable remains")
	}
}

// TestRenderHTMLTagsBalanced 关键标签必须配平——否则浏览器会吞掉内容。
func TestRenderHTMLTagsBalanced(t *testing.T) {
	html, err := Render(fixtureReport())
	if err != nil {
		t.Fatal(err)
	}
	s := string(html)

	for _, tag := range []string{"html", "head", "body", "style", "script", "table", "div"} {
		open := len(regexp.MustCompile(`<`+tag+`[\s>]`).FindAllString(s, -1))
		close := len(regexp.MustCompile(`</`+tag+`>`).FindAllString(s, -1))
		if open != close {
			t.Errorf("tag <%s> unbalanced: %d open, %d close", tag, open, close)
		}
	}
}
