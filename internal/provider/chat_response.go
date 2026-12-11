package provider

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/chentianxiong123/agent-context-lab/internal/tokenizer"
)

// usage 是 OpenAI 的 usage 结构。
//
// details 字段是 OpenAI 2024 年后新增的分项计量——真实响应里都有，
// 缺了它们就无法区分「缓存命中」「图片占多少」「推理占多少」。
type usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`

	PromptTokensDetails     *promptTokensDetails     `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails *completionTokensDetails `json:"completion_tokens_details,omitempty"`
}

type promptTokensDetails struct {
	AudioTokens      int `json:"audio_tokens"`
	CacheWriteTokens int `json:"cache_write_tokens"`
	CachedTokens     int `json:"cached_tokens"`
	ImageTokens      int `json:"image_tokens"`
	TextTokens       int `json:"text_tokens"`
}

type completionTokensDetails struct {
	AcceptedPredictionTokens int `json:"accepted_prediction_tokens"`
	AudioTokens              int `json:"audio_tokens"`
	ReasoningTokens          int `json:"reasoning_tokens"`
	RejectedPredictionTokens int `json:"rejected_prediction_tokens"`
	TextTokens               int `json:"text_tokens"`
}

// buildUsage 组装 usage。
//
// cachedTokens 是缓存命中的部分（仍计入 prompt_tokens）；
// cacheWriteTokens 是本次写入缓存的部分。
func buildUsage(b tokenizer.Breakdown, completionTokens int, reasoningTokens, cachedTokens, cacheWriteTokens, audioOutTokens int) usage {
	u := usage{
		PromptTokens:     b.Total,
		CompletionTokens: completionTokens,
		TotalTokens:      b.Total + completionTokens,
		PromptTokensDetails: &promptTokensDetails{
			AudioTokens:      b.Audio,
			CacheWriteTokens: cacheWriteTokens,
			CachedTokens:     cachedTokens,
			ImageTokens:      b.Image,
			// 文件类输入 OpenAI 没有单独字段，并入文本
			TextTokens: b.Text + b.File,
		},
		CompletionTokensDetails: &completionTokensDetails{
			AudioTokens:     audioOutTokens,
			ReasoningTokens: reasoningTokens,
			TextTokens:      completionTokens - reasoningTokens - audioOutTokens,
		},
	}
	if u.CompletionTokensDetails.TextTokens < 0 {
		u.CompletionTokensDetails.TextTokens = 0
	}
	return u
}

// chatCompletion 是非流式的 chat.completion 响应。
type chatCompletion struct {
	ID      string   `json:"id"`
	Object  string   `json:"object"`
	Created int64    `json:"created"`
	Model   string   `json:"model"`
	Choices []choice `json:"choices"`
	Usage   usage    `json:"usage"`
	// OpenAI 在部分模型上返回这些字段
	ServiceTier       string `json:"service_tier,omitempty"`
	SystemFingerprint string `json:"system_fingerprint,omitempty"`
}

type choice struct {
	Index        int             `json:"index"`
	Message      *chatRespMsg    `json:"message"`
	Logprobs     *choiceLogprobs `json:"logprobs"`
	FinishReason string          `json:"finish_reason"`
}

type chatRespMsg struct {
	Role             string        `json:"role"`
	Content          *string       `json:"content"`
	Refusal          *string       `json:"refusal,omitempty"`
	ToolCalls        []toolCall    `json:"tool_calls,omitempty"`
	FunctionCall     *functionCall `json:"function_call,omitempty"`
	Annotations      []any         `json:"annotations,omitempty"`
	Audio            *audioResp    `json:"audio,omitempty"`
	ReasoningContent *string       `json:"reasoning_content,omitempty"`
}

type toolCall struct {
	Index    *int         `json:"index,omitempty"`
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function functionCall `json:"function"`
}

type functionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type audioResp struct {
	ID         string `json:"id"`
	Data       string `json:"data"`
	ExpiresAt  int64  `json:"expires_at"`
	Transcript string `json:"transcript"`
}

type choiceLogprobs struct {
	Content []tokenLogprob `json:"content"`
}

type tokenLogprob struct {
	Token       string       `json:"token"`
	Bytes       []int        `json:"bytes"`
	Logprob     float64      `json:"logprob"`
	TopLogprobs []topLogprob `json:"top_logprobs"`
}

type topLogprob struct {
	Token   string  `json:"token"`
	Bytes   []int   `json:"bytes"`
	Logprob float64 `json:"logprob"`
}

// completionChunk 是流式的 chat.completion.chunk。
type completionChunk struct {
	ID      string        `json:"id"`
	Object  string        `json:"object"`
	Created int64         `json:"created"`
	Model   string        `json:"model"`
	Choices []chunkChoice `json:"choices"`
	Usage   *usage        `json:"usage,omitempty"`
}

type chunkChoice struct {
	Index        int             `json:"index"`
	Delta        *chunkDelta     `json:"delta"`
	Logprobs     *choiceLogprobs `json:"logprobs"`
	FinishReason *string         `json:"finish_reason"`
}

type chunkDelta struct {
	Role             string        `json:"role,omitempty"`
	Content          *string       `json:"content,omitempty"`
	Refusal          *string       `json:"refusal,omitempty"`
	ToolCalls        []toolCall    `json:"tool_calls,omitempty"`
	FunctionCall     *functionCall `json:"function_call,omitempty"`
	ReasoningContent *string       `json:"reasoning_content,omitempty"`
	Audio            *audioResp    `json:"audio,omitempty"`
}

// ---------------------------------------------------------------- 生成响应内容

// generation 是 mock 生成的这一轮内容。
type generation struct {
	Text         string
	Reasoning    string
	ToolCalls    []toolCall
	FinishReason string
	Refusal      string
	// AudioData 是音频输出的 base64 数据（modalities 含 audio 时才有）。
	AudioData string
	// AcceptedPrediction / RejectedPrediction 是预测输出的命中统计。
	AcceptedPrediction int
	RejectedPrediction int
}

// decideGeneration 按请求语义决定这一轮返回什么。
//
// tool_choice 的四种语义必须真的生效——宿主靠它驱动不同行为。
func (p *Provider) decideGeneration(req chatRequest, round int) generation {
	tools := parseTools(req)
	tc, err := parseToolChoice(req.ToolChoice, req.FunctionCall)
	if err != nil {
		tc = toolChoice{Kind: toolChoiceAuto}
	}

	g := generation{Text: p.opts.Text}

	// tool_choice=none：不调用任何工具
	if tc.Kind == toolChoiceNone {
		g.FinishReason = "stop"
		return g
	}

	// 有工具且语义要求调用 → 生成 tool_calls
	//
	// required / 指定函数 是请求的硬约束，不受 mock 的轮数限制——
	// 「必须调用工具」就得调用，否则宿主会一直等。
	if len(tools) > 0 && tc.Kind != toolChoiceAuto {
		g.ToolCalls = p.buildToolCalls(tools, tc, round, req.parallelToolCalls())
		g.FinishReason = "tool_calls"
		g.Text = ""
		return g
	}

	// auto：宿主配了工具名且还在工具轮次内 → 调用工具
	if len(tools) > 0 && p.opts.ToolName != "" && round < p.opts.ToolTurns {
		want := p.opts.ToolName
		// tool_choice 指定了函数就用它
		if tc.Kind == toolChoiceNamed {
			want = tc.Name
		}
		g.ToolCalls = p.buildToolCalls(tools, toolChoice{Kind: toolChoiceNamed, Name: want}, round, req.parallelToolCalls())
		g.FinishReason = "tool_calls"
		g.Text = ""
		return g
	}

	g.FinishReason = "stop"
	return g
}

// parallelToolCalls 归一化 parallel_tool_calls。
//
// 请求里的值优先；请求没给时用 Options 的覆盖值；都没有则默认 true
// （OpenAI 的默认行为）。
func (req chatRequest) parallelToolCalls() bool {
	if req.ParallelToolCalls != nil {
		return *req.ParallelToolCalls
	}
	return true
}

// buildToolCalls 生成 tool_calls。
//
// parallel_tool_calls=true 时可以一次返回多个；false 时只返回一个。
// tool_choice 指定函数时只返回那个函数。
//
// opts.ToolName（宿主配置的工具名）只在「auto」语义下用来挑工具——
// tool_choice=required 时由请求自己决定调哪些，mock 不该越俎代庖。
func (p *Provider) buildToolCalls(tools []toolDef, tc toolChoice, round int, parallel bool) []toolCall {
	args := p.opts.ToolArgs
	if args == nil {
		args = func(int) string { return "{}" }
	}

	var chosen []toolDef
	if tc.Kind == toolChoiceNamed {
		for _, t := range tools {
			if t.name() == tc.Name {
				chosen = append(chosen, t)
			}
		}
	} else {
		chosen = tools
	}
	if len(chosen) == 0 {
		return nil
	}

	// auto 语义：宿主指定了工具名就用它（mock 的默认行为）
	if tc.Kind == toolChoiceAuto && p.opts.ToolName != "" {
		for _, t := range chosen {
			if t.name() == p.opts.ToolName {
				chosen = []toolDef{t}
				break
			}
		}
	}

	// parallel_tool_calls=false → 只调一个
	if !parallel && len(chosen) > 1 {
		chosen = chosen[:1]
	}

	out := make([]toolCall, 0, len(chosen))
	for i, t := range chosen {
		idx := i
		out = append(out, toolCall{
			Index: &idx,
			ID:    fmt.Sprintf("ctxpipe-tool-%d-%d", round+1, i+1),
			Type:  "function",
			Function: functionCall{
				Name:      t.name(),
				Arguments: args(round),
			},
		})
	}
	return out
}

// applyStopSequences 按 stop 序列截断文本。
//
// 返回截断后的文本、是否命中、以及命中的那条序列。
// 命中的序列本身不计入输出（官方语义）。
func applyStopSequences(text string, stops []string) (string, bool, string) {
	for _, s := range stops {
		if s == "" {
			continue
		}
		if idx := strings.Index(text, s); idx >= 0 {
			return text[:idx], true, s
		}
	}
	return text, false, ""
}

// applyMaxTokens 按 token 上限截断文本。
//
// 真分词后按 token 数截断，再解码回文本——不是按字符猜。
func applyMaxTokens(text string, maxTokens int) (string, bool) {
	if maxTokens <= 0 {
		return text, false
	}
	tokens, ok := tokenizer.Encode(text)
	if !ok {
		return text, false
	}
	if len(tokens) <= maxTokens {
		return text, false
	}
	return tokenizer.Decode(tokens[:maxTokens]), true
}

// buildLogprobs 为 token 生成 logprobs 结构。
//
// 真实供应商返回每个 token 的对数概率；mock 没有模型，
// 但结构必须完全一致——否则宿主解析 logprobs 的分支不会被执行。
func buildLogprobs(text string, topLogprobs int) *choiceLogprobs {
	tokens, ok := tokenizer.Encode(text)
	if !ok {
		return nil
	}
	out := &choiceLogprobs{Content: make([]tokenLogprob, 0, len(tokens))}
	for i, tok := range tokens {
		lp := tokenLogprob{
			Token:   tok,
			Bytes:   tokenBytes(tok),
			Logprob: -float64(i%7) * 0.1,
		}
		if topLogprobs > 0 {
			lp.TopLogprobs = make([]topLogprob, 0, topLogprobs)
			for j := 0; j < topLogprobs; j++ {
				lp.TopLogprobs = append(lp.TopLogprobs, topLogprob{
					Token:   tok,
					Bytes:   tokenBytes(tok),
					Logprob: lp.Logprob - float64(j)*0.5,
				})
			}
		}
		out.Content = append(out.Content, lp)
	}
	return out
}

// tokenBytes 把 token 文本转成字节数组。
func tokenBytes(tok string) []int {
	b := []byte(tok)
	out := make([]int, len(b))
	for i, c := range b {
		out[i] = int(c)
	}
	return out
}

// formatJSONOutput 按 response_format 产出格式化文本。
//
// json_object / json_schema 都要真的返回合法 JSON——
// 宿主会直接 parse，返回非 JSON 会让宿主的解析分支炸掉。
func formatJSONOutput(req chatRequest, text string) string {
	if req.ResponseFormat == nil {
		return text
	}
	switch req.ResponseFormat.Type {
	case "json_object":
		return fmt.Sprintf(`{"content":%s}`, jsonString(text))
	case "json_schema":
		if req.ResponseFormat.JSONSchema == nil || len(req.ResponseFormat.JSONSchema.Schema) == 0 {
			return fmt.Sprintf(`{"content":%s}`, jsonString(text))
		}
		// 按 schema 的 required 字段造一个最小合法对象
		var schema map[string]any
		if json.Unmarshal(req.ResponseFormat.JSONSchema.Schema, &schema) != nil {
			return fmt.Sprintf(`{"content":%s}`, jsonString(text))
		}
		return buildFromSchema(schema, text)
	default:
		return text
	}
}

// buildFromSchema 按 JSON Schema 造一个满足约束的对象。
//
// 只支持工具场景常见的子集：object/string/number/integer/boolean/array/enum。
func buildFromSchema(schema map[string]any, text string) string {
	obj := map[string]any{}
	props, _ := schema["properties"].(map[string]any)
	required := map[string]bool{}
	if reqs, ok := schema["required"].([]any); ok {
		for _, r := range reqs {
			if s, ok := r.(string); ok {
				required[s] = true
			}
		}
	}
	for name, raw := range props {
		ps, _ := raw.(map[string]any)
		if !required[name] && len(required) > 0 {
			continue
		}
		obj[name] = valueForSchema(ps, text)
	}
	if len(obj) == 0 {
		obj["content"] = text
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return fmt.Sprintf(`{"content":%s}`, jsonString(text))
	}
	return string(b)
}

func valueForSchema(s map[string]any, text string) any {
	if enum, ok := s["enum"].([]any); ok && len(enum) > 0 {
		return enum[0]
	}
	switch s["type"] {
	case "string":
		return text
	case "number":
		return 0.0
	case "integer":
		return 0
	case "boolean":
		return false
	case "array":
		return []any{}
	case "object":
		obj := map[string]any{}
		props, _ := s["properties"].(map[string]any)
		for name, raw := range props {
			ps, _ := raw.(map[string]any)
			obj[name] = valueForSchema(ps, text)
		}
		return obj
	default:
		return text
	}
}

func jsonString(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		return `""`
	}
	return string(b)
}

// systemFingerprintFor 由 seed 派生一个稳定的指纹。
//
// OpenAI 的 system_fingerprint 用来监测后端变更；mock 里按 seed
// 派生，保证同 seed 同结果——这样宿主的确定性分支可测。
func systemFingerprintFor(seed *int64) string {
	if seed == nil {
		return ""
	}
	h := uint64(1469598103934665603)
	for i := 0; i < 8; i++ {
		h ^= uint64((*seed >> (i * 8)) & 0xFF)
		h *= 1099511628211
	}
	return fmt.Sprintf("fp_mock_%08x", h&0xFFFFFFFF)
}

// ---------------------------------------------------------------- 响应构造

// buildChatResponse 构造非流式响应。
func buildChatResponse(id string, model string, req chatRequest, g generation, u usage) chatCompletion {
	resp := chatCompletion{
		ID:      id,
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   model,
		Choices: make([]choice, 0, 1),
		Usage:   u,
	}
	if req.ServiceTier != "" {
		resp.ServiceTier = req.ServiceTier
	} else {
		resp.ServiceTier = "default"
	}
	resp.SystemFingerprint = systemFingerprintFor(req.Seed)

	n := 1
	if req.N != nil && *req.N > 0 {
		n = *req.N
	}
	for i := 0; i < n; i++ {
		msg := &chatRespMsg{Role: "assistant"}
		text := g.Text
		if text != "" {
			t := text
			msg.Content = &t
		}
		if g.Refusal != "" {
			r := g.Refusal
			msg.Refusal = &r
		}
		if len(g.ToolCalls) > 0 {
			msg.ToolCalls = g.ToolCalls
		}
		if g.Reasoning != "" {
			r := g.Reasoning
			msg.ReasoningContent = &r
		}
		if g.AudioData != "" {
			msg.Audio = &audioResp{
				ID:         "ctxpipe-audio-" + id,
				Data:       g.AudioData,
				ExpiresAt:  time.Now().Add(60 * time.Minute).Unix(),
				Transcript: text,
			}
		}
		ch := choice{
			Index:        i,
			Message:      msg,
			FinishReason: g.FinishReason,
		}
		if req.Logprobs != nil && *req.Logprobs {
			top := 0
			if req.TopLogprobs != nil {
				top = *req.TopLogprobs
			}
			ch.Logprobs = buildLogprobs(text, top)
		}
		resp.Choices = append(resp.Choices, ch)
	}
	return resp
}

// streamingWriter 统一 SSE 写出。
type streamingWriter struct {
	w       http.ResponseWriter
	flusher http.Flusher
}

func newStreamingWriter(w http.ResponseWriter) *streamingWriter {
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	return &streamingWriter{w: w, flusher: flusher}
}

func (s *streamingWriter) write(v any) {
	fmt.Fprint(s.w, sseChunk(v))
	if s.flusher != nil {
		s.flusher.Flush()
	}
}

func (s *streamingWriter) done() {
	fmt.Fprint(s.w, "data: [DONE]\n\n")
	if s.flusher != nil {
		s.flusher.Flush()
	}
}

// streamChatResponse 以 SSE 形式返回响应。
//
// 流式事件序列与 OpenAI 一致：
//
//  1. 首块：delta.role = "assistant"
//  2. 内容块：delta.content
//  3. 结束块：finish_reason
//  4. usage 块（仅当 stream_options.include_usage=true）
//  5. data: [DONE]
func streamChatResponse(w http.ResponseWriter, id, model string, req chatRequest, g generation, u usage) {
	sw := newStreamingWriter(w)
	created := time.Now().Unix()

	role := "assistant"
	sw.write(completionChunk{
		ID: id, Object: "chat.completion.chunk", Created: created, Model: model,
		Choices: []chunkChoice{{Index: 0, Delta: &chunkDelta{Role: role}}},
	})

	if g.Reasoning != "" {
		r := g.Reasoning
		sw.write(completionChunk{
			ID: id, Object: "chat.completion.chunk", Created: created, Model: model,
			Choices: []chunkChoice{{Index: 0, Delta: &chunkDelta{ReasoningContent: &r}}},
		})
	}

	if g.Text != "" {
		t := g.Text
		sw.write(completionChunk{
			ID: id, Object: "chat.completion.chunk", Created: created, Model: model,
			Choices: []chunkChoice{{Index: 0, Delta: &chunkDelta{Content: &t}}},
		})
	}

	if len(g.ToolCalls) > 0 {
		for i, tc := range g.ToolCalls {
			idx := i
			sw.write(completionChunk{
				ID: id, Object: "chat.completion.chunk", Created: created, Model: model,
				Choices: []chunkChoice{{Index: 0, Delta: &chunkDelta{ToolCalls: []toolCall{{
					Index: &idx, ID: tc.ID, Type: tc.Type, Function: tc.Function,
				}}}}},
			})
		}
	}

	finish := g.FinishReason
	sw.write(completionChunk{
		ID: id, Object: "chat.completion.chunk", Created: created, Model: model,
		Choices: []chunkChoice{{Index: 0, Delta: &chunkDelta{}, FinishReason: &finish}},
	})

	// usage 块：OpenAI 只在 include_usage=true 时发。
	// 但 mock 默认发——录制的用途就是要拿到精确 token。
	if req.StreamOptions == nil || req.StreamOptions.IncludeUsage {
		sw.write(completionChunk{
			ID: id, Object: "chat.completion.chunk", Created: created, Model: model,
			Choices: nil, Usage: &u,
		})
	}
	sw.done()
}

// mockAudioBase64 生成一段极短的 WAV 的 base64。
//
// 音频输出走 modalities=["audio"]。宿主多半只关心 audio.transcript，
// 但 data 字段必须是合法的 base64——否则宿主的解码分支会炸。
func mockAudioBase64() string {
	// 16-bit PCM 单声道，8000Hz，20ms 静音
	const sampleRate = 8000
	const samples = 160
	dataLen := samples * 2

	buf := make([]byte, 0, 44+dataLen)
	// RIFF header
	buf = append(buf, "RIFF"...)
	buf = appendUint32(buf, uint32(36+dataLen))
	buf = append(buf, "WAVE"...)
	buf = append(buf, "fmt "...)
	buf = appendUint32(buf, 16)
	buf = appendUint16(buf, 1) // PCM
	buf = appendUint16(buf, 1) // mono
	buf = appendUint32(buf, sampleRate)
	buf = appendUint32(buf, sampleRate*2) // byte rate
	buf = appendUint16(buf, 2)            // block align
	buf = appendUint16(buf, 16)           // bits per sample
	buf = append(buf, "data"...)
	buf = appendUint32(buf, uint32(dataLen))
	buf = append(buf, make([]byte, dataLen)...)
	return base64.StdEncoding.EncodeToString(buf)
}

func appendUint32(b []byte, v uint32) []byte {
	return append(b, byte(v), byte(v>>8), byte(v>>16), byte(v>>24))
}

func appendUint16(b []byte, v uint16) []byte {
	return append(b, byte(v), byte(v>>8))
}
