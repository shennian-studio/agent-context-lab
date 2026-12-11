// Package wire 解析 ctxpipe 录下的线上请求体。
//
// 直接读**真正发出去的请求体**（真值）。不需要猜宿主怎么组装上下文。
package wire

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
)

// Capture 是 ctxpipe 落盘的一条录制记录。
type Capture struct {
	Seq       int             `json:"seq"`
	Timestamp string          `json:"timestamp"`
	Method    string          `json:"method"`
	Path      string          `json:"path"`
	Model     string          `json:"model"`
	Protocol  string          `json:"protocol"`
	Stream    bool            `json:"stream"`
	Messages  int             `json:"messages"`
	Tools     int             `json:"tools"`
	BodyBytes int             `json:"bodyBytes"`
	Request   json.RawMessage `json:"request"`
	Status    int             `json:"status"`
	Response  json.RawMessage `json:"response,omitempty"`
}

// Component 是上下文的一个成分，按线上请求体逐段切分。
type Component struct {
	Kind  string `json:"kind"`
	Count int    `json:"count"`
	Chars int    `json:"chars"`
	Exact bool   `json:"exact"`
}

// ToolSchema 是实际发出去的工具定义。
type ToolSchema struct {
	Name        string `json:"name"`
	Description int    `json:"descriptionChars"`
	Params      int    `json:"paramsChars"`
	Total       int    `json:"totalChars"`
}

// Request 是一次请求的上下文构成。
type Request struct {
	Seq           int          `json:"seq"`
	Timestamp     string       `json:"timestamp"`
	Model         string       `json:"model"`
	Protocol      string       `json:"protocol"`
	Stream        bool         `json:"stream"`
	MessageCount  int          `json:"messageCount"`
	ToolCount     int          `json:"toolCount"`
	BodyBytes     int          `json:"bodyBytes"`
	TotalChars    int          `json:"totalChars"`
	PromptTokens  int          `json:"promptTokens"`
	TokensExact   bool         `json:"tokensExact"`
	HasReasoning  bool         `json:"hasReasoning"`
	Components    []Component  `json:"components"`
	Tools         []ToolSchema `json:"tools"`
	DeltaFromPrev int          `json:"deltaFromPrev"`
}

// Report 是一次录制会话的汇总。
type Report struct {
	Source      string    `json:"source"`
	GeneratedAt string    `json:"generatedAt"`
	Requests    []Request `json:"requests"`
	Summary     Summary   `json:"summary"`
}

// Summary 是跨请求的汇总。
type Summary struct {
	Requests        int      `json:"requests"`
	Models          []string `json:"models"`
	Protocols       []string `json:"protocols"`
	FinalChars      int      `json:"finalChars"`
	FinalTokens     int      `json:"finalTokens"`
	TokensExact     bool     `json:"tokensExact"`
	PeakTokens      int      `json:"peakTokens"`
	HasReasoning    bool     `json:"hasReasoning"`
	ReasoningChars  int      `json:"reasoningChars"`
	ToolSchemaChars int      `json:"toolSchemaChars"`
	ToolCount       int      `json:"toolCount"`
}

// ParseCaptures 读取 ctxpipe 录制的 JSONL。
func ParseCaptures(path string) ([]Capture, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Capture
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var c Capture
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			continue
		}
		out = append(out, c)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out, nil
}

// BuildReport 把录制记录解析成上下文构成报告。
func BuildReport(captures []Capture, source string) *Report {
	r := &Report{
		Source:      source,
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
	}
	models := map[string]bool{}
	protocols := map[string]bool{}
	prevChars := 0

	for _, c := range captures {
		if len(c.Request) == 0 {
			continue
		}
		comp, tools, msgs, hasReasoning := analyze(c)
		total := 0
		for _, x := range comp {
			total += x.Chars
		}
		req := Request{
			Seq:           c.Seq,
			Timestamp:     c.Timestamp,
			Model:         c.Model,
			Protocol:      c.Protocol,
			Stream:        c.Stream,
			MessageCount:  msgs,
			ToolCount:     len(tools),
			BodyBytes:     c.BodyBytes,
			TotalChars:    total,
			Components:    comp,
			Tools:         tools,
			HasReasoning:  hasReasoning,
			DeltaFromPrev: total - prevChars,
		}
		prevChars = total

		// 响应里的 usage 是上游自己记的账 —— prompt token 总数是精确值
		if pt, ok := promptTokensFromResponse(c.Response); ok {
			req.PromptTokens = pt
			req.TokensExact = true
		}

		models[c.Model] = true
		protocols[c.Protocol] = true
		r.Requests = append(r.Requests, req)
	}

	for m := range models {
		r.Summary.Models = append(r.Summary.Models, m)
	}
	for p := range protocols {
		r.Summary.Protocols = append(r.Summary.Protocols, p)
	}
	sort.Strings(r.Summary.Models)
	sort.Strings(r.Summary.Protocols)

	r.Summary.Requests = len(r.Requests)
	if len(r.Requests) > 0 {
		last := r.Requests[len(r.Requests)-1]
		r.Summary.FinalChars = last.TotalChars
		r.Summary.FinalTokens = last.PromptTokens
		r.Summary.TokensExact = last.TokensExact
		r.Summary.HasReasoning = last.HasReasoning
		r.Summary.ToolCount = last.ToolCount
		for _, x := range last.Components {
			switch x.Kind {
			case "reasoning":
				r.Summary.ReasoningChars = x.Chars
			case "tool_def":
				r.Summary.ToolSchemaChars = x.Chars
			}
		}
		for _, q := range r.Requests {
			if q.PromptTokens > r.Summary.PeakTokens {
				r.Summary.PeakTokens = q.PromptTokens
			}
		}
	}
	return r
}

// analyze 按协议拆解一次请求。
func analyze(c Capture) ([]Component, []ToolSchema, int, bool) {
	var body map[string]any
	if err := json.Unmarshal(c.Request, &body); err != nil {
		return nil, nil, 0, false
	}
	acc := newAcc()
	tools := parseTools(body)
	acc.add("tool_def", toolsTotal(tools))

	msgs, _ := body["messages"].([]any)
	if c.Protocol == "anthropic" {
		if sys, ok := body["system"]; ok {
			acc.add("system_prompt", len(textOf(sys)))
		}
		for _, m := range msgs {
			mm, _ := m.(map[string]any)
			role, _ := mm["role"].(string)
			switch role {
			case "user":
				acc.add("user", contentText(mm["content"]))
			case "assistant":
				for _, blk := range blocks(mm["content"]) {
					switch blk["type"] {
					case "text":
						acc.add("assistant", len(str(blk["text"])))
					case "thinking":
						acc.add("reasoning", len(str(blk["thinking"])))
					case "tool_use":
						acc.add("tool_call", len(mustJSON(blk["input"])))
					default:
						acc.add("assistant", len(mustJSON(blk)))
					}
				}
			}
		}
	} else {
		for _, m := range msgs {
			mm, _ := m.(map[string]any)
			role, _ := mm["role"].(string)
			switch role {
			case "system":
				acc.add("system_prompt", contentText(mm["content"]))
			case "developer":
				acc.add("developer", contentText(mm["content"]))
			case "user":
				acc.add("user", contentText(mm["content"]))
			case "assistant":
				if s, ok := mm["content"].(string); ok && s != "" {
					acc.add("assistant", len(s))
				}
				for _, blk := range blocks(mm["content"]) {
					switch blk["type"] {
					case "text":
						acc.add("assistant", len(str(blk["text"])))
					case "thinking", "reasoning":
						acc.add("reasoning", len(str(blk["thinking"]))+len(str(blk["text"])))
					}
				}
				// 部分 provider 把推理放在顶层 reasoning_content
				if s, ok := mm["reasoning_content"].(string); ok && s != "" {
					acc.add("reasoning", len(s))
				}
				if s, ok := mm["reasoning"].(string); ok && s != "" {
					acc.add("reasoning", len(s))
				}
				if tcs, ok := mm["tool_calls"].([]any); ok {
					for _, t := range tcs {
						tm, _ := t.(map[string]any)
						fn, _ := tm["function"].(map[string]any)
						args, _ := fn["arguments"].(string)
						name, _ := fn["name"].(string)
						acc.add("tool_call", len(args)+len(name))
					}
				}
			case "tool":
				acc.add("tool_result", contentText(mm["content"]))
			}
		}
	}

	hasReasoning := acc.chars["reasoning"] > 0
	return acc.list(), tools, len(msgs), hasReasoning
}

type acc struct {
	chars map[string]int
	count map[string]int
}

func newAcc() *acc { return &acc{chars: map[string]int{}, count: map[string]int{}} }
func (a *acc) add(kind string, n int) {
	if n <= 0 {
		return
	}
	a.chars[kind] += n
	a.count[kind]++
}

func (a *acc) list() []Component {
	order := []string{"system_prompt", "tool_def", "developer", "user", "assistant", "reasoning", "tool_call", "tool_result", "summary"}
	out := []Component{}
	for _, k := range order {
		if a.count[k] > 0 {
			out = append(out, Component{Kind: k, Count: a.count[k], Chars: a.chars[k]})
		}
	}
	// 未登记的类别不丢
	seen := map[string]bool{}
	for _, k := range order {
		seen[k] = true
	}
	rest := []string{}
	for k := range a.count {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	for _, k := range rest {
		out = append(out, Component{Kind: k, Count: a.count[k], Chars: a.chars[k]})
	}
	return out
}

func parseTools(body map[string]any) []ToolSchema {
	raw, _ := body["tools"].([]any)
	out := make([]ToolSchema, 0, len(raw))
	for _, t := range raw {
		tm, _ := t.(map[string]any)
		fn, _ := tm["function"].(map[string]any)
		name, _ := fn["name"].(string)
		if name == "" {
			name, _ = tm["name"].(string)
		}
		desc, _ := fn["description"].(string)
		params := 0
		if p, ok := fn["parameters"]; ok {
			params = len(mustJSON(p))
		}
		out = append(out, ToolSchema{
			Name:        name,
			Description: len(desc),
			Params:      params,
			Total:       len(desc) + params + len(name),
		})
	}
	return out
}

func toolsTotal(ts []ToolSchema) int {
	n := 0
	for _, t := range ts {
		n += t.Total
	}
	return n
}

func blocks(v any) []map[string]any {
	arr, _ := v.([]any)
	out := make([]map[string]any, 0, len(arr))
	for _, e := range arr {
		if m, ok := e.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// contentText 取消息内容文本长度：字符串直接取，块数组累加 text/thinking。
func contentText(v any) int {
	switch t := v.(type) {
	case string:
		return len(t)
	case []any:
		n := 0
		for _, blk := range blocks(t) {
			switch blk["type"] {
			case "text":
				n += len(str(blk["text"]))
			case "thinking":
				n += len(str(blk["thinking"]))
			case "tool_result":
				n += contentText(blk["content"])
			default:
				n += len(mustJSON(blk))
			}
		}
		return n
	case nil:
		return 0
	default:
		return len(mustJSON(v))
	}
}

func textOf(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []any:
		var sb strings.Builder
		for _, blk := range blocks(t) {
			switch blk["type"] {
			case "text":
				sb.WriteString(str(blk["text"]))
			case "thinking":
				sb.WriteString(str(blk["thinking"]))
			}
		}
		return sb.String()
	default:
		return ""
	}
}

func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

// promptTokensFromResponse 从上游响应里取 prompt token 总数。
//
// 响应有两种形态：
//   - 非流式：JSON 对象，usage 在顶层
//   - 流式：SSE 文本，usage 在最后一个带 usage 的 data 块里
//
// 两种都要能读——agent 宿主几乎都用 stream:true，只认 JSON 会漏掉全部 token。
func promptTokensFromResponse(resp json.RawMessage) (int, bool) {
	if len(resp) == 0 {
		return 0, false
	}

	// 非流式：JSON 对象
	var r map[string]any
	if json.Unmarshal(resp, &r) == nil {
		if pt, ok := usagePromptTokens(r["usage"]); ok {
			return pt, true
		}
	}

	// 流式：SSE 文本。录制时以 JSON 字符串形式落盘。
	var s string
	if json.Unmarshal(resp, &s) != nil {
		return 0, false
	}
	return promptTokensFromSSE(s)
}

// usagePromptTokens 从 usage 对象里取 prompt token（兼容 OpenAI 与 Anthropic 命名）。
func usagePromptTokens(u any) (int, bool) {
	m, ok := u.(map[string]any)
	if !ok {
		return 0, false
	}
	for _, k := range []string{"prompt_tokens", "input_tokens"} {
		if v, ok := m[k].(float64); ok && v > 0 {
			return int(v), true
		}
	}
	return 0, false
}

// promptTokensFromSSE 扫描 SSE 分块，找带 usage 的那个。
func promptTokensFromSSE(s string) (int, bool) {
	if !strings.Contains(s, "data:") {
		return 0, false
	}
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" || payload == "[DONE]" {
			continue
		}
		var chunk map[string]any
		if json.Unmarshal([]byte(payload), &chunk) != nil {
			continue
		}
		if pt, ok := usagePromptTokens(chunk["usage"]); ok {
			return pt, true
		}
	}
	return 0, false
}

// Errorf 便于上层统一包装。
func Errorf(format string, args ...any) error { return fmt.Errorf(format, args...) }
