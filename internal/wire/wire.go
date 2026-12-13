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

// ToolSchema 是实际发出去的工具定义。
type ToolSchema struct {
	Name        string `json:"name"`
	Description int    `json:"descriptionChars"`
	Params      int    `json:"paramsChars"`
	Total       int    `json:"totalChars"`
}

// Request 是一次请求的上下文构成。
type Request struct {
	Seq           int             `json:"seq"`
	Timestamp     string          `json:"timestamp"`
	Model         string          `json:"model"`
	Protocol      string          `json:"protocol"`
	Stream        bool            `json:"stream"`
	MessageCount  int             `json:"messageCount"`
	ToolCount     int             `json:"toolCount"`
	BodyBytes     int             `json:"bodyBytes"`
	TotalChars    int             `json:"totalChars"`
	HasReasoning  bool            `json:"hasReasoning"`
	Tools         []ToolSchema    `json:"tools"`
	Messages      []MessageDetail `json:"messages"`
	ToolCalls     []ToolEvent     `json:"toolCalls"`
	DeltaFromPrev int             `json:"deltaFromPrev"`

	// Categories 是构成块的分类视图——treemap 的数据源。
	//
	// 这是「可视化理解上下文」的主数据：语义分类（system / tools / user /
	// inject / skill / assistant / tool）+ 每块可下钻看真实内容。
	// Size 用字符数：精确、provider 无关、线格式上直接就有。
	Categories []CategoryGroup `json:"categories"`

	// PromptTokens 是上游自记的总量——唯一可信的 token 数。
	// 成分不做 token 折算：各家词表不同，维护映射表追不上。
	PromptTokens int `json:"promptTokens,omitempty"`
	// TokensExact 表示上游有没有报 usage。
	TokensExact bool `json:"tokensExact"`

	// 上游 usage 里的分项计量。
	// 这些是供应商自己记的账——分析器不推算，只如实搬运。
	CachedTokens     int `json:"cachedTokens"`
	CacheWriteTokens int `json:"cacheWriteTokens"`
	ImageTokens      int `json:"imageTokens"`
	AudioTokens      int `json:"audioTokens"`
	ReasoningTokens  int `json:"reasoningTokens"`

	// TotalInputTokens 是这次调用的总输入量，按协议口径统一。
	// OpenAI 的 prompt_tokens 已含缓存；Anthropic 的 input_tokens 不含，
	// 已在 usageDetails 里按协议对齐——直接拿 prompt_tokens 当分母会算错命中率。
	TotalInputTokens int `json:"totalInputTokens"`
}

// Report 是一次录制会话的汇总。
type Report struct {
	Source      string    `json:"source"`
	GeneratedAt string    `json:"generatedAt"`
	Requests    []Request `json:"requests"`
	Summary     Summary   `json:"summary"`
}

// Summary 是跨请求的汇总。
//
// 汇总的是**构成**，不是计量：末轮的分类分布、各分类大小、条数。
// token 只有一个数——上游自记的总量，如实搬运，不复算。
type Summary struct {
	Requests  int      `json:"requests"`
	Models    []string `json:"models"`
	Protocols []string `json:"protocols"`
	// FinalChars 是末轮上下文的字符总量。
	FinalChars int `json:"finalChars"`
	// FinalTokens 是末轮上游自记的输入 token 总数（如上游报了）。
	FinalTokens int  `json:"finalTokens"`
	TokensExact bool `json:"tokensExact"`
	// PeakTokens 是所有轮次里上游自记的最大值。
	PeakTokens int `json:"peakTokens"`
	// HasReasoning 说明上下文里出现过推理内容。
	HasReasoning bool `json:"hasReasoning"`
	// ToolCount 是末轮带的工具定义数。
	ToolCount int `json:"toolCount"`
	// Categories 是末轮的分类构成——treemap 的第一层。
	Categories []CategoryGroup `json:"categories"`
	// ToolUsage 是跨请求的工具使用统计。
	ToolUsage []ToolUsage `json:"toolUsage"`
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
	var allEvents []ToolEvent
	prevChars := 0

	for _, c := range captures {
		if len(c.Request) == 0 {
			continue
		}
		tools, msgs, hasReasoning, blocks := analyze(c)
		cats := groupBy(blocks)
		total := 0
		for _, g := range cats {
			total += g.Size
		}
		details, events := buildDetails(c)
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
			Categories:    cats,
			Tools:         tools,
			Messages:      details,
			ToolCalls:     events,
			HasReasoning:  hasReasoning,
			DeltaFromPrev: total - prevChars,
		}
		prevChars = total

		// 响应里的 usage 是上游自己记的账 —— prompt token 总数是精确值
		if pt, ok := promptTokensFromResponse(c.Response); ok {
			req.PromptTokens = pt
			req.TokensExact = true
		}
		// usage 的分项：缓存命中、图片、音频、推理。
		// 如实搬运上游记的账，分析器不推算。
		ub := usageDetails(c.Response, c.Protocol)
		req.CachedTokens = ub.CachedTokens
		req.CacheWriteTokens = ub.CacheWriteTokens
		req.ImageTokens = ub.ImageTokens
		req.AudioTokens = ub.AudioTokens
		req.ReasoningTokens = ub.ReasoningTokens
		req.TotalInputTokens = ub.TotalInputTokens

		allEvents = append(allEvents, events...)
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
		r.Summary.Categories = last.Categories
		r.Summary.ToolUsage = summarizeTools(allEvents)
		for _, q := range r.Requests {
			if q.PromptTokens > r.Summary.PeakTokens {
				r.Summary.PeakTokens = q.PromptTokens
			}
		}
	}
	return r
}

// analyze 按协议拆解一次请求。
//
// 返回：工具定义、消息数、是否有推理、构成块。
//
// 构成块是**语义分类 + 可下钻**的（见 block.go）——
// 分类回答「哪类东西占地方」，块回答「具体是哪一块」。
func analyze(c Capture) ([]ToolSchema, int, bool, []Block) {
	var body map[string]any
	if err := json.Unmarshal(c.Request, &body); err != nil {
		return nil, 0, false, nil
	}
	tools := parseTools(body)
	blocks := buildBlocks(c)

	msgs, _ := body["messages"].([]any)
	msgCount := len(msgs)
	if c.Protocol == "responses" {
		items, _ := body["input"].([]any)
		msgCount = len(items)
	}

	hasReasoning := false
	for _, b := range blocks {
		if strings.Contains(b.Label, "推理") {
			hasReasoning = true
			break
		}
	}
	return tools, msgCount, hasReasoning, blocks
}

// parseTools 解析工具定义。
//
// 三套协议的工具形态不同：
//
//	Chat Completions  {"type":"function","function":{"name","description","parameters"}}
//	Responses        {"type":"function","name","description","parameters"}
//	Anthropic        {"name","description","input_schema"}
//
// 都要能读出工具名、描述长度与参数体长度——
// 分析器的「工具定义逐个体积」视图不区分协议。
func parseTools(body map[string]any) []ToolSchema {
	raw, _ := body["tools"].([]any)
	out := make([]ToolSchema, 0, len(raw))
	for _, t := range raw {
		tm, _ := t.(map[string]any)
		// 嵌套形态（Chat Completions）
		fn, _ := tm["function"].(map[string]any)
		// 扁平形态（Responses / Anthropic）
		if fn == nil {
			fn = tm
		}
		name, _ := fn["name"].(string)
		if name == "" {
			name, _ = tm["name"].(string)
		}
		desc, _ := fn["description"].(string)
		if desc == "" {
			desc, _ = tm["description"].(string)
		}
		params := 0
		// parameters（OpenAI）/ input_schema（Anthropic）
		for _, key := range []string{"parameters", "input_schema"} {
			if p, ok := fn[key]; ok {
				params += len(mustJSON(p))
			}
			if p, ok := tm[key]; ok {
				params += len(mustJSON(p))
			}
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

// contentString 取消息内容文本。
//
// 数组形态按 "\n" 连接各文本块——与 OpenAI 的多模态 content 语义一致。
// 多模态块本身不进文本：图片/音频/文件不是「字符」。
//
// 分析侧只看字符，不分词，所以这个函数只处理文本抽取，
// 不依赖 tokenizer 包。
func contentString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []any:
		var sb strings.Builder
		for _, item := range t {
			im, _ := item.(map[string]any)
			switch im["type"] {
			case "text", "input_text", "output_text":
				sb.WriteString(str(im["text"]))
			case "thinking", "reasoning":
				sb.WriteString(str(im["thinking"]))
			}
		}
		return sb.String()
	default:
		return ""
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

// usageBreakdown 是从上游响应里读到的分项计量。
type usageBreakdown struct {
	CachedTokens     int
	CacheWriteTokens int
	ImageTokens      int
	AudioTokens      int
	ReasoningTokens  int

	// TotalInputTokens 是「这次调用的总输入量」，按协议口径算。
	//
	// 两套协议的口径不一样，不统一就会算出错的命中率：
	//   - OpenAI Chat / Responses：prompt_tokens / input_tokens 已经含缓存部分，
	//     总输入就是它本身。
	//   - Anthropic：input_tokens 只算「没命中缓存的增量」，
	//     缓存读与缓存写都要另加。
	TotalInputTokens int
}

// usageDetails 从响应里提取分项计量。
//
// 三种 usage 形态都要认：
//   - OpenAI Chat Completions：prompt_tokens_details / completion_tokens_details
//   - OpenAI Responses：input_tokens_details / output_tokens_details
//   - Anthropic：cache_read_input_tokens / cache_creation_input_tokens
//
// 找不到就是零值——上游没报的东西，分析器不编。
func usageDetails(resp json.RawMessage, protocol string) usageBreakdown {
	var out usageBreakdown
	if len(resp) == 0 {
		return out
	}

	var usage any
	var r map[string]any
	if json.Unmarshal(resp, &r) == nil {
		usage = r["usage"]
	}
	if usage == nil {
		// 流式：SSE 文本
		var s string
		if json.Unmarshal(resp, &s) != nil {
			return out
		}
		for _, chunk := range sseChunks(s) {
			var cm map[string]any
			if json.Unmarshal([]byte(chunk), &cm) != nil {
				continue
			}
			if u := usageOfChunk(cm); u != nil {
				usage = u
			}
		}
	}
	if usage == nil {
		return out
	}

	m, ok := usage.(map[string]any)
	if !ok {
		return out
	}

	// OpenAI Chat Completions
	if d, ok := m["prompt_tokens_details"].(map[string]any); ok {
		out.CachedTokens = intOf(d["cached_tokens"])
		out.CacheWriteTokens = intOf(d["cache_write_tokens"])
		out.ImageTokens = intOf(d["image_tokens"])
		out.AudioTokens = intOf(d["audio_tokens"])
	}
	if d, ok := m["completion_tokens_details"].(map[string]any); ok {
		out.ReasoningTokens = intOf(d["reasoning_tokens"])
	}

	// OpenAI Responses
	if d, ok := m["input_tokens_details"].(map[string]any); ok {
		out.CachedTokens = intOf(d["cached_tokens"])
		out.CacheWriteTokens = intOf(d["cache_write_tokens"])
	}

	// Anthropic
	out.CachedTokens = maxInt(out.CachedTokens, intOf(m["cache_read_input_tokens"]))
	out.CacheWriteTokens = maxInt(out.CacheWriteTokens, intOf(m["cache_creation_input_tokens"]))

	// 总输入量按协议口径算——两套协议对 input_tokens 的定义不同。
	it, _ := usagePromptTokens(m)
	if protocol == "anthropic" {
		// Anthropic 的 input_tokens 不含缓存部分，要自己加回去。
		out.TotalInputTokens = it + out.CachedTokens + out.CacheWriteTokens
	} else {
		out.TotalInputTokens = it
	}

	return out
}

// intOf 从 any 里取整数。
func intOf(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	}
	return 0
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// sseChunks 拆出 SSE 里的每个 data 块。
func sseChunks(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		out = append(out, data)
	}
	return out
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
		if pt, ok := usagePromptTokens(usageOfChunk(chunk)); ok {
			return pt, true
		}
	}
	return 0, false
}

// usageOfChunk 从一个 SSE 分块里取出 usage 对象。
//
// 三套 API 的 SSE 放 usage 的位置不一样：
//
//	Chat Completions  chunk.usage
//	Anthropic         chunk.usage（message_delta）
//	                 chunk.message.usage（message_start —— input_tokens 在这）
//	Responses         chunk.response.usage —— 嵌在 response 里！
//
// 只看顶层会漏掉两类客户端的上游 token：
//   - Anthropic 流式（input_tokens 在 message_start.message.usage）
//   - Responses 流式（usage 嵌在 response 里）
//
// 实测 codex 走 Responses + SSE、claude 走 Anthropic 流式，两边的上游 token
// 全读成 0。
func usageOfChunk(chunk map[string]any) any {
	if u, ok := chunk["usage"]; ok && u != nil {
		return u
	}
	for _, key := range []string{"response", "message"} {
		if inner, ok := chunk[key].(map[string]any); ok {
			if u, ok := inner["usage"]; ok && u != nil {
				return u
			}
		}
	}
	return nil
}

// Errorf 便于上层统一包装。
func Errorf(format string, args ...any) error { return fmt.Errorf(format, args...) }
