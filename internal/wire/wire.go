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

	"github.com/chentianxiong123/agent-context-lab/internal/tokenizer"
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
//
// Tokens 用 cl100k_base 精确分词得出——不是「字符 × 系数」的折算。
type Component struct {
	Kind   string `json:"kind"`
	Count  int    `json:"count"`
	Chars  int    `json:"chars"`
	Tokens int    `json:"tokens"`
	Exact  bool   `json:"exact"`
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
	Seq             int             `json:"seq"`
	Timestamp       string          `json:"timestamp"`
	Model           string          `json:"model"`
	Protocol        string          `json:"protocol"`
	Stream          bool            `json:"stream"`
	MessageCount    int             `json:"messageCount"`
	ToolCount       int             `json:"toolCount"`
	BodyBytes       int             `json:"bodyBytes"`
	TotalChars      int             `json:"totalChars"`
	PromptTokens    int             `json:"promptTokens"`
	TokensExact     bool            `json:"tokensExact"`
	HasReasoning    bool            `json:"hasReasoning"`
	Components      []Component     `json:"components"`
	ComponentTokens int             `json:"componentTokens"`
	LayoutTokens    int             `json:"layoutTokens"`
	Tools           []ToolSchema    `json:"tools"`
	Messages        []MessageDetail `json:"messages"`
	ToolCalls       []ToolEvent     `json:"toolCalls"`
	DeltaFromPrev   int             `json:"deltaFromPrev"`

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

	// UpstreamGap 是「上游自记」减「我们复算」的 token 差。
	//
	// 正数：上游看到的比我们发出的多——差额是**我们观测不到的服务端开销**
	//       （中转/上游注入的系统提示词、通道模板等）。
	// 负数：我们的模板口径比上游还高——我们的模板假设比该通道严。
	//
	// 实测：同一通道内这个差值是**常数**（agnes 通道 +65 token/请求，
	// 与内容长度无关），所以它能被单独测出来并标出来，
	// 而不是混进「复算不一致」里。
	UpstreamGap int `json:"upstreamGap"`
}

// Report 是一次录制会话的汇总。
type Report struct {
	Source      string    `json:"source"`
	GeneratedAt string    `json:"generatedAt"`
	Tokenizer   string    `json:"tokenizer"`
	Requests    []Request `json:"requests"`
	Summary     Summary   `json:"summary"`
}

// Summary 是跨请求的汇总。
type Summary struct {
	Requests        int         `json:"requests"`
	Models          []string    `json:"models"`
	Protocols       []string    `json:"protocols"`
	FinalChars      int         `json:"finalChars"`
	FinalTokens     int         `json:"finalTokens"`
	TokensExact     bool        `json:"tokensExact"`
	PeakTokens      int         `json:"peakTokens"`
	HasReasoning    bool        `json:"hasReasoning"`
	ReasoningChars  int         `json:"reasoningChars"`
	ToolSchemaChars int         `json:"toolSchemaChars"`
	ToolCount       int         `json:"toolCount"`
	TotalTokens     int         `json:"totalTokens"`
	ToolUsage       []ToolUsage `json:"toolUsage"`

	// 上游计数与我们复算的差。
	//
	// UpstreamGap 是末次请求的「上游自记 − 我们复算」差值。
	// UpstreamGapStable 表示这个差值在全部请求里**是常数**。
	//
	// 实测：真实上游用的不是 cl100k_base，是它自己的分词器，
	// 所以这个差**随文本类型变化且变号**（+28 / +68 / +66 / −18）。
	// 恒定只说明「该组文本类型下差值稳定」，**不说明存在固定前缀**。
	//
	// 差里混着两件事，wire 上分不开：上游的分词器口径差，与上游自己的
	// 模板/注入差。上游自记的 prompt_tokens 才是权威总量。
	UpstreamGap       int  `json:"upstreamGap"`
	UpstreamGapStable bool `json:"upstreamGapStable"`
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
		Tokenizer:   tokenizer.Name,
	}
	models := map[string]bool{}
	protocols := map[string]bool{}
	var allEvents []ToolEvent
	prevChars := 0

	for _, c := range captures {
		if len(c.Request) == 0 {
			continue
		}
		comp, tools, msgs, hasReasoning := analyze(c)
		total := 0
		compTokens := 0
		for _, x := range comp {
			total += x.Chars
			compTokens += x.Tokens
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
			Components:    comp,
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
		// 两套 token 口径：
		//   ComponentTokens —— 内容口径：各成分内容相加，回答「上下文里装了什么」
		//   LayoutTokens    —— 消息模板口径：每条消息固定开销 + 完整 tool_calls
		//                      JSON，与 OpenAI 计费口径一致
		// 两者之差是模板开销（每条消息 3 token + tool_calls 包装结构）。
		req.ComponentTokens = compTokens
		req.LayoutTokens = layoutTokensOf(c)
		// 上游看到的 − 我们复算的差。只在两边都有精确值时才算。
		if req.TokensExact && req.LayoutTokens > 0 {
			req.UpstreamGap = req.PromptTokens - req.LayoutTokens
		}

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
		r.Summary.ToolUsage = summarizeTools(allEvents)
		for _, q := range r.Requests {
			r.Summary.TotalTokens += q.ComponentTokens
		}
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

		// 上游计数 − 我们复算：末次请求的差值，以及它在该组请求内是否恒定。
		r.Summary.UpstreamGap = last.UpstreamGap
		r.Summary.UpstreamGapStable = upstreamGapStable(r.Requests)
	}
	return r
}

// upstreamGapStable 判断「上游自记 − 我们复算」在全部请求里是不是常数。
//
// 至少要有两次带精确值的请求才谈得上「稳定」——
// 一次只能说明那一次的差是多少，说不了它稳不稳。
func upstreamGapStable(reqs []Request) bool {
	first := 0
	n := 0
	for _, q := range reqs {
		if !q.TokensExact || q.LayoutTokens == 0 {
			continue
		}
		if n == 0 {
			first = q.UpstreamGap
		} else if q.UpstreamGap != first {
			return false
		}
		n++
	}
	return n >= 2
}

// analyze 按协议拆解一次请求。
func analyze(c Capture) ([]Component, []ToolSchema, int, bool) {
	var body map[string]any
	if err := json.Unmarshal(c.Request, &body); err != nil {
		return nil, nil, 0, false
	}
	acc := newAcc()
	tools := parseTools(body)
	acc.addText("tool_def", toolsJSONOf(c))

	msgs, _ := body["messages"].([]any)
	switch c.Protocol {
	case "anthropic":
		acc.addText("system_prompt", textOf(body["system"]))
		acc.addMedia("image", tokenizer.MediaPartsOf(body["system"]))
		acc.addMedia("audio", tokenizer.MediaPartsOf(body["system"]))
		acc.addMedia("file", tokenizer.MediaPartsOf(body["system"]))
		for _, m := range msgs {
			mm, _ := m.(map[string]any)
			role, _ := mm["role"].(string)
			switch role {
			case "user":
				acc.addText("user", contentString(mm["content"]))
				acc.addMedia("image", tokenizer.MediaPartsOf(mm["content"]))
				acc.addMedia("audio", tokenizer.MediaPartsOf(mm["content"]))
				acc.addMedia("file", tokenizer.MediaPartsOf(mm["content"]))
			case "assistant":
				for _, blk := range blocks(mm["content"]) {
					switch blk["type"] {
					case "text":
						acc.addText("assistant", str(blk["text"]))
					case "thinking":
						acc.addText("reasoning", str(blk["thinking"]))
					case "tool_use":
						acc.addText("tool_call", mustJSON(blk["input"]))
					default:
						acc.addText("assistant", mustJSON(blk))
					}
				}
			}
			// Anthropic 的工具结果在 user 消息里，用 tool_result 块承载。
			for _, blk := range blocks(mm["content"]) {
				if blk["type"] != "tool_result" {
					continue
				}
				acc.addText("tool_result", contentString(blk["content"]))
			}
		}
	case "responses":
		acc.addText("system_prompt", str(body["instructions"]))
		items, _ := body["input"].([]any)
		for _, item := range items {
			im, _ := item.(map[string]any)
			typ, _ := im["type"].(string)
			switch typ {
			case "", "message":
				role, _ := im["role"].(string)
				if role == "" {
					role = "user"
				}
				switch role {
				case "system", "developer":
					acc.addText("system_prompt", contentString(im["content"]))
				case "user":
					acc.addText("user", contentString(im["content"]))
				case "assistant":
					acc.addText("assistant", contentString(im["content"]))
				default:
					acc.addText(role, contentString(im["content"]))
				}
				acc.addMedia("image", tokenizer.MediaPartsOf(im["content"]))
				acc.addMedia("audio", tokenizer.MediaPartsOf(im["content"]))
				acc.addMedia("file", tokenizer.MediaPartsOf(im["content"]))
			case "function_call":
				name, _ := im["name"].(string)
				args, _ := im["arguments"].(string)
				acc.addText("tool_call", args+name)
			case "function_call_output":
				acc.addText("tool_result", contentString(im["output"]))
			case "reasoning":
				var sb strings.Builder
				for _, s := range blocks(im["summary"]) {
					sb.WriteString(str(s["text"]))
				}
				acc.addText("reasoning", sb.String())
			}
		}
	default:
		for _, m := range msgs {
			mm, _ := m.(map[string]any)
			role, _ := mm["role"].(string)
			switch role {
			case "system":
				acc.addText("system_prompt", contentString(mm["content"]))
			case "developer":
				acc.addText("developer", contentString(mm["content"]))
			case "user":
				acc.addText("user", contentString(mm["content"]))
			case "assistant":
				if s, ok := mm["content"].(string); ok && s != "" {
					acc.addText("assistant", s)
				}
				for _, blk := range blocks(mm["content"]) {
					switch blk["type"] {
					case "text":
						acc.addText("assistant", str(blk["text"]))
					case "thinking", "reasoning":
						acc.addText("reasoning", str(blk["thinking"])+str(blk["text"]))
					}
				}
				// 部分 provider 把推理放在顶层 reasoning_content
				if s, ok := mm["reasoning_content"].(string); ok && s != "" {
					acc.addText("reasoning", s)
				}
				if s, ok := mm["reasoning"].(string); ok && s != "" {
					acc.addText("reasoning", s)
				}
				if tcs, ok := mm["tool_calls"].([]any); ok {
					for _, t := range tcs {
						tm, _ := t.(map[string]any)
						fn, _ := tm["function"].(map[string]any)
						args, _ := fn["arguments"].(string)
						name, _ := fn["name"].(string)
						acc.addText("tool_call", args+name)
					}
				}
			case "tool":
				acc.addText("tool_result", contentString(mm["content"]))
			}
			// 多模态：图片 / 音频 / 文件各自成一项
			acc.addMedia("image", tokenizer.MediaPartsOf(mm["content"]))
			acc.addMedia("audio", tokenizer.MediaPartsOf(mm["content"]))
			acc.addMedia("file", tokenizer.MediaPartsOf(mm["content"]))
		}
	}

	hasReasoning := acc.chars["reasoning"] > 0
	// 消息条数按协议取：Responses 没有 messages 数组，数的是 input 项。
	msgCount := len(msgs)
	if c.Protocol == "responses" {
		items, _ := body["input"].([]any)
		msgCount = len(items)
	}
	return acc.list(), tools, msgCount, hasReasoning
}

type acc struct {
	chars  map[string]int
	tokens map[string]int
	count  map[string]int
	exact  bool
}

func newAcc() *acc {
	return &acc{chars: map[string]int{}, tokens: map[string]int{}, count: map[string]int{}, exact: true}
}

// add 记录一段内容：字符数与精确分词后的 token 数。
func (a *acc) add(kind string, n int) {
	if n <= 0 {
		return
	}
	a.chars[kind] += n
	a.count[kind]++
}

// addText 记录一段文本，同时累加 token 数。
func (a *acc) addText(kind, text string) {
	if text == "" {
		return
	}
	t, ok := tokenizer.Count(text)
	if !ok {
		a.exact = false
	}
	a.add(kind, len(text))
	a.tokens[kind] += t
}

// addMedia 记录一块多模态输入（图片/音频/文件）。
//
// 多模态块的 token 数按各自的规则算（图片按 tile、音频按秒），
// 不走文本分词。字符数记 0——图片没有「字符」这个概念，
// 填个估计值只会污染成分表。
func (a *acc) addMedia(kind string, parts []tokenizer.MediaPart) {
	for _, p := range parts {
		if p.Tokens <= 0 {
			continue
		}
		if !p.Exact {
			a.exact = false
		}
		a.count[kind]++
		a.tokens[kind] += p.Tokens
	}
}

func (a *acc) list() []Component {
	order := []string{"system_prompt", "tool_def", "developer", "user", "assistant", "reasoning", "tool_call", "tool_result", "image", "audio", "file", "summary"}
	out := []Component{}
	for _, k := range order {
		if a.count[k] > 0 {
			out = append(out, Component{Kind: k, Count: a.count[k], Chars: a.chars[k], Tokens: a.tokens[k], Exact: a.exact})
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
		out = append(out, Component{Kind: k, Count: a.count[k], Chars: a.chars[k], Tokens: a.tokens[k], Exact: a.exact})
	}
	return out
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

// contentString 取消息内容文本，供分词与预览使用。
//
// 口径与 mock 供应商共用 tokenizer.ContentText —— 两边算法必须一致，
// 否则「上游记账 == 分析器复算」这条不变量就断了。
func contentString(v any) string {
	return tokenizer.ContentText(v)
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
