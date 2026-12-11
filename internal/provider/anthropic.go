package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/chentianxiong123/agent-context-lab/internal/tokenizer"
)

// anthropicRequest 是 Anthropic Messages API 的请求模型。
//
// 字段集对照 anthropic-sdk-python 的 message_create_params.py。
type anthropicRequest struct {
	Model     string             `json:"model"`
	MaxTokens *int               `json:"max_tokens"`
	Messages  []anthropicMessage `json:"messages"`

	// System 可以是字符串或 content 块数组。
	System json.RawMessage `json:"system"`

	Tools      []json.RawMessage `json:"tools"`
	ToolChoice json.RawMessage   `json:"tool_choice"`

	Temperature   *float64 `json:"temperature"`
	TopP          *float64 `json:"top_p"`
	TopK          *int     `json:"top_k"`
	StopSequences []string `json:"stop_sequences"`

	Stream   bool              `json:"stream"`
	Metadata map[string]string `json:"metadata"`

	Thinking     *anthropicThinking `json:"thinking"`
	OutputConfig json.RawMessage    `json:"output_config"`
	Container    json.RawMessage    `json:"container"`
	ServiceTier  string             `json:"service_tier"`
	Speed        string             `json:"speed"`

	// 顶层 cache_control：自动把断点放到最后一个可缓存块。
	CacheControl json.RawMessage `json:"cache_control"`
}

// anthropicMessage 是一条消息。
type anthropicMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

// anthropicThinking 是扩展思考配置。
type anthropicThinking struct {
	Type         string `json:"type"`
	BudgetTokens *int   `json:"budget_tokens"`
	Display      string `json:"display"`
}

// anthropicTool 是工具定义。
type anthropicTool struct {
	Name         string          `json:"name"`
	Description  string          `json:"description"`
	InputSchema  json.RawMessage `json:"input_schema"`
	Type         string          `json:"type"`
	CacheControl json.RawMessage `json:"cache_control"`
}

// Anthropic 的 API 版本。
//
// 2026-10-21 是当前版本：temperature / top_p / top_k 已被移除，
// 传了返回 400。2023-06-01 是旧版，仍支持这三个采样参数。
const (
	anthropicVersionCurrent = "2026-10-21"
	anthropicVersionLegacy  = "2023-06-01"
)

// apiVersionOf 从请求头取 API 版本。
//
// 缺省时用当前版本——多数 SDK 会带上这个头，但裸 HTTP 调用未必。
func apiVersionOf(r *http.Request) string {
	v := strings.TrimSpace(r.Header.Get("anthropic-version"))
	if v == "" {
		return anthropicVersionCurrent
	}
	return v
}

// anthropicResponse 是 Messages API 的响应。
type anthropicResponse struct {
	ID           string           `json:"id"`
	Type         string           `json:"type"`
	Role         string           `json:"role"`
	Model        string           `json:"model"`
	Content      []anthropicBlock `json:"content"`
	StopReason   string           `json:"stop_reason"`
	StopSequence *string          `json:"stop_sequence"`
	StopDetails  *stopDetails     `json:"stop_details"`
	Usage        anthropicUsage   `json:"usage"`
	Container    json.RawMessage  `json:"container"`
	Diagnostics  json.RawMessage  `json:"diagnostics"`
}

// stopDetails 是拒答时的补充信息。
type stopDetails struct {
	Type        string  `json:"type"`
	Category    *string `json:"category"`
	Explanation *string `json:"explanation"`
}

// anthropicBlock 是响应内容块。type 决定结构。
type anthropicBlock struct {
	Type string `json:"type"`
	// type=text
	Text string `json:"text,omitempty"`
	// type=thinking
	Thinking  string `json:"thinking,omitempty"`
	Signature string `json:"signature,omitempty"`
	// type=redacted_thinking
	Data string `json:"data,omitempty"`
	// type=tool_use
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
	// Input 不能 omitempty——Anthropic 总是带 input 字段，
	// 空对象也要写出来，否则宿主的 tool_use 解析分支拿不到它。
	Input map[string]any `json:"input"`
}

// anthropicUsage 是 Anthropic 的 usage 结构。
//
// 总输入 token = input_tokens + cache_creation_input_tokens + cache_read_input_tokens
// input_tokens 只是「未缓存余量」。
type anthropicUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreation            *struct {
		Ephemeral5mInputTokens int `json:"ephemeral_5m_input_tokens"`
		Ephemeral1hInputTokens int `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
	OutputTokensDetails *struct {
		ThinkingTokens int `json:"thinking_tokens"`
	} `json:"output_tokens_details"`
	ServiceTier string `json:"service_tier"`
	Speed       string `json:"speed"`
}

// anthropicMessages 处理 POST /v1/messages。
func (p *Provider) anthropicMessages(w http.ResponseWriter, r *http.Request) {
	body := readBody(r)
	apiVersion := apiVersionOf(r)

	var req anthropicRequest
	if json.Unmarshal(body, &req) != nil {
		writeAnthropicError(w, http.StatusBadRequest, "请求体不是合法 JSON。", "invalid_request_error")
		return
	}
	if req.Model == "" {
		req.Model = p.opts.ModelID
	}
	if e := req.validate(apiVersion, true); e != "" {
		writeAnthropicError(w, http.StatusBadRequest, e, "invalid_request_error")
		return
	}

	// token 计量
	msgs := anthropicMessagesForTokenizer(req)
	toolsJSON := anthropicToolsJSON(req.Tools)
	bd := tokenizer.BreakdownOf(msgs, toolsJSON)

	// 缓存：Anthropic 用 content 块上的 cache_control 标断点
	explicit := anthropicCacheBreakpoints(req)
	prefixTokens := bd.Total
	if len(explicit) > 0 {
		prefixTokens = explicit[len(explicit)-1]
	}
	cr := p.cache.lookup(anthropicCacheKey(req), prefixTokens, len(explicit) > 0, anthropicCacheMinTokens(req.Model))

	p.mu.Lock()
	round := p.rounds
	p.rounds++
	p.mu.Unlock()

	g := p.decideAnthropicGeneration(req, round)

	// thinking → 思考块
	thinkingTokens := 0
	if req.Thinking != nil && req.Thinking.Type != "disabled" {
		g.Reasoning = p.reasoningFor("medium")
		// 给了 budget_tokens 就按它截——思考 token 计入 max_tokens，
		// 超预算的思考不该出现。
		if req.Thinking.BudgetTokens != nil && *req.Thinking.BudgetTokens > 0 {
			if truncated, hit := applyMaxTokens(g.Reasoning, *req.Thinking.BudgetTokens); hit {
				g.Reasoning = truncated
			}
		}
		thinkingTokens, _ = countTokens(g.Reasoning)
	}

	// stop_sequences 截断，并回填 stop_sequence
	var stopSeqHit string
	if g.Text != "" && len(req.StopSequences) > 0 {
		if text, hit, matched := applyStopSequences(g.Text, req.StopSequences); hit {
			g.Text = text
			g.FinishReason = "stop_sequence"
			stopSeqHit = matched
		}
	}

	// max_tokens 截断（Anthropic 的 max_tokens 必填）
	limit := 0
	if req.MaxTokens != nil {
		limit = *req.MaxTokens
	}
	if g.Text != "" && limit > 0 {
		if truncated, hit := applyMaxTokens(g.Text, limit); hit {
			g.Text = truncated
			g.FinishReason = "max_tokens"
		}
	}

	outputTokens, _ := countTokens(g.Text)
	if len(g.ToolCalls) > 0 {
		for _, tc := range g.ToolCalls {
			n, _ := countTokens(tc.Function.Arguments)
			outputTokens += n
		}
	}
	outputTokens += thinkingTokens

	// max_tokens=0 只预热缓存：不生成内容
	if req.MaxTokens != nil && *req.MaxTokens == 0 {
		g.Text = ""
		g.ToolCalls = nil
		g.Reasoning = ""
		g.FinishReason = "max_tokens"
		outputTokens = 0
		thinkingTokens = 0
	}

	resp := buildAnthropicResponse(req, g, bd, cr, outputTokens, thinkingTokens)
	if stopSeqHit != "" {
		resp.StopSequence = &stopSeqHit
	}

	if req.Stream {
		streamAnthropic(w, resp)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// anthropicCountTokens 处理 POST /v1/messages/count_tokens。
//
// 官方用于精确预检输入 token 数。mock 返回与 usage 一致的值。
func (p *Provider) anthropicCountTokens(w http.ResponseWriter, r *http.Request) {
	body := readBody(r)
	apiVersion := apiVersionOf(r)

	var req anthropicRequest
	if json.Unmarshal(body, &req) != nil {
		writeAnthropicError(w, http.StatusBadRequest, "请求体不是合法 JSON。", "invalid_request_error")
		return
	}
	if req.Model == "" {
		req.Model = p.opts.ModelID
	}
	if e := req.validate(apiVersion, false); e != "" {
		writeAnthropicError(w, http.StatusBadRequest, e, "invalid_request_error")
		return
	}

	msgs := anthropicMessagesForTokenizer(req)
	bd := tokenizer.BreakdownOf(msgs, anthropicToolsJSON(req.Tools))
	writeJSON(w, http.StatusOK, map[string]any{"input_tokens": bd.Total})
}

// validate 校验 Anthropic 请求，返回错误信息（空表示通过）。
//
// apiVersion 决定采样参数的处置：
//   - 2026-10-21（当前）：temperature / top_p / top_k 已移除，出现即 400
//   - 2023-06-01（旧版）：接受，temperature 必须 ∈ [0,1]
//
// requireMaxTokens 为 false 时不检查 max_tokens——
// count_tokens 端点不需要它。
func (req *anthropicRequest) validate(apiVersion string, requireMaxTokens bool) string {
	if req.Model == "" {
		return "缺少必填参数：'model'。"
	}
	if requireMaxTokens && req.MaxTokens == nil {
		return "缺少必填参数：'max_tokens'。"
	}
	if req.MaxTokens != nil && *req.MaxTokens < 0 {
		return "max_tokens 不能为负数。"
	}
	if len(req.Messages) == 0 {
		return "缺少必填参数：'messages'。至少需要一条消息。"
	}
	// 首条消息必须是 user
	if req.Messages[0].Role != "user" {
		return "messages[0].role 必须是 'user'。"
	}
	for i, m := range req.Messages {
		switch m.Role {
		case "user", "assistant":
		case "system":
			// 2026 新增的会话中系统消息：不能作为首条
			if i == 0 {
				return "messages[0].role 不能是 'system'。"
			}
		default:
			return fmt.Sprintf("messages[%d].role 非法：'%s'。允许 user/assistant/system。", i, m.Role)
		}
	}

	// 采样参数按版本分支
	if apiVersion != anthropicVersionLegacy {
		if req.Temperature != nil {
			return "temperature 已被移除。当前 API 版本 " + apiVersion + " 不支持该参数（旧版本 2023-06-01 仍支持）。"
		}
		if req.TopP != nil {
			return "top_p 已被移除。当前 API 版本 " + apiVersion + " 不支持该参数（旧版本 2023-06-01 仍支持）。"
		}
		if req.TopK != nil {
			return "top_k 已被移除。当前 API 版本 " + apiVersion + " 不支持该参数（旧版本 2023-06-01 仍支持）。"
		}
	} else {
		if req.Temperature != nil && (*req.Temperature < 0 || *req.Temperature > 1) {
			return "temperature 必须在 0 到 1 之间。"
		}
		if req.TopP != nil && (*req.TopP < 0 || *req.TopP > 1) {
			return "top_p 必须在 0 到 1 之间。"
		}
		if req.TopK != nil && *req.TopK < 0 {
			return "top_k 不能为负数。"
		}
	}

	if req.Thinking != nil {
		switch req.Thinking.Type {
		case "enabled", "disabled", "adaptive", "between_tools":
		default:
			return "thinking.type 非法，允许 enabled/disabled/adaptive/between_tools。"
		}
		if req.Thinking.Type == "enabled" && req.Thinking.BudgetTokens != nil {
			// 给了 budget_tokens 才校验范围。
			//
			// 不给不报错：官方 SDK 把它标成 Required，但真实客户端
			// （实测 dsh）会发 {"type":"enabled"} 不带 budget_tokens。
			// mock 比真 API 还严会把客户端挡在门外——请求一 400，
			// 这一轮上下文就彻底录不下来了。真值优先于形式严苛。
			if *req.Thinking.BudgetTokens < 1024 {
				return "thinking.budget_tokens 必须大于等于 1024。"
			}
			if req.MaxTokens != nil && *req.Thinking.BudgetTokens >= *req.MaxTokens {
				return "thinking.budget_tokens 必须小于 max_tokens。"
			}
		}
		if req.Thinking.Display != "" {
			switch req.Thinking.Display {
			case "summarized", "omitted", "updates":
				// updates 是 beta 值：官方 SDK 的稳定枚举里没有，
				// 但 claude CLI 真在发（实测）。
			default:
				return "thinking.display 非法，允许 summarized/omitted/updates。"
			}
		}
	}
	// tool_choice 校验
	if len(req.ToolChoice) > 0 {
		var obj struct {
			Type string `json:"type"`
			Name string `json:"name"`
		}
		if json.Unmarshal(req.ToolChoice, &obj) == nil && obj.Type != "" {
			switch obj.Type {
			case "auto", "any", "tool", "none":
			default:
				return "tool_choice.type 非法，允许 auto/any/tool/none。"
			}
			if obj.Type == "tool" {
				found := false
				for _, n := range anthropicToolNames(req.Tools) {
					if n == obj.Name {
						found = true
						break
					}
				}
				if !found {
					return fmt.Sprintf("tool_choice 指定了工具 '%s'，但请求的 tools 里没有这个工具。", obj.Name)
				}
			}
		}
	}
	return ""
}

// anthropicMessagesForTokenizer 把 Anthropic 消息转成 tokenizer 输入。
func anthropicMessagesForTokenizer(req anthropicRequest) []tokenizer.Message {
	var out []tokenizer.Message

	// system 单独算一条（Anthropic 把 system 当独立前缀）
	if len(req.System) > 0 {
		var v any
		if json.Unmarshal(req.System, &v) == nil {
			text, media := tokenizer.ContentParts(v)
			out = append(out, tokenizer.Message{
				Role:    "system",
				Content: text,
				Media:   media,
			})
		}
	}

	for _, m := range req.Messages {
		var v any
		if json.Unmarshal(m.Content, &v) != nil {
			continue
		}
		text, media := tokenizer.ContentParts(v)
		out = append(out, tokenizer.Message{
			Role:    m.Role,
			Content: text,
			Media:   media,
		})
	}
	return out
}

// anthropicToolsJSON 复现 tools 的原始字节。
//
// 走 RawMessage 原样保留——重排键会扰动分词结果，
// 让「上游记账 == 分析器复算」这条不变量失效。
func anthropicToolsJSON(tools []json.RawMessage) string {
	return tokenizer.ToolsJSON(tools)
}

// anthropicToolNames 列出工具名。
func anthropicToolNames(tools []json.RawMessage) []string {
	out := make([]string, 0, len(tools))
	for _, raw := range tools {
		var t anthropicTool
		if json.Unmarshal(raw, &t) != nil {
			continue
		}
		out = append(out, t.Name)
	}
	return out
}

// anthropicCacheMinTokens 给出该模型的最小可缓存前缀长度。
//
// Anthropic 按模型分档，低于下限静默不缓存（不报错，
// cache_creation_input_tokens 为 0）：
//
//	512  Opus 5.5 / Opus 5 / Fable 5.x / Mythos 5.x / Sonnet 5.5 / Haiku 5.5
//	1024 Opus 4.8 / Sonnet 5 / Sonnet 4.6 / Sonnet 4.5 / Opus 4.1 / Opus 4 / Sonnet 4
//	2048 Opus 4.7 / Mythos Preview / Haiku 3.5
//	4096 Opus 4.6 / Opus 4.5 / Haiku 4.5
//
// 不认识的模型按 1024 兜底。
func anthropicCacheMinTokens(model string) int {
	m := strings.ToLower(model)
	switch {
	case strings.Contains(m, "opus-5-5"), strings.Contains(m, "opus-5"),
		strings.Contains(m, "fable-5"), strings.Contains(m, "mythos-5"),
		strings.Contains(m, "sonnet-5-5"), strings.Contains(m, "haiku-5-5"):
		return 512
	case strings.Contains(m, "opus-4-7"), strings.Contains(m, "mythos-preview"),
		strings.Contains(m, "haiku-3-5"):
		return 2048
	case strings.Contains(m, "opus-4-6"), strings.Contains(m, "opus-4-5"),
		strings.Contains(m, "haiku-4-5"):
		return 4096
	default:
		return 1024
	}
}

// anthropicCacheBreakpoints 找出 cache_control 断点位置。
func anthropicCacheBreakpoints(req anthropicRequest) []int {
	var out []int
	cumulative := 0

	// system 也可能带断点
	if len(req.System) > 0 {
		var v any
		if json.Unmarshal(req.System, &v) == nil {
			text, media := tokenizer.ContentParts(v)
			cumulative += tokenizer.TokensPerMessage + textTokens(text) + mediaTokens(media)
			if anthropicHasCacheControl(req.System) {
				out = append(out, cumulative)
			}
		}
	}

	for _, m := range req.Messages {
		var v any
		if json.Unmarshal(m.Content, &v) != nil {
			continue
		}
		text, media := tokenizer.ContentParts(v)
		cumulative += tokenizer.TokensPerMessage + textTokens(text) + mediaTokens(media)
		if anthropicHasCacheControl(m.Content) {
			out = append(out, cumulative)
		}
	}
	return out
}

func anthropicHasCacheControl(content []byte) bool {
	var v any
	if json.Unmarshal(content, &v) != nil {
		return false
	}
	arr, ok := v.([]any)
	if !ok {
		return false
	}
	for _, item := range arr {
		im, _ := item.(map[string]any)
		if im == nil {
			continue
		}
		if _, has := im["cache_control"]; has {
			return true
		}
	}
	return false
}

func textTokens(s string) int {
	if s == "" {
		return 0
	}
	n, _ := tokenizer.Count(s)
	return n
}

func mediaTokens(parts []tokenizer.MediaPart) int {
	total := 0
	for _, p := range parts {
		total += p.Tokens
	}
	return total
}

// anthropicCacheKey 算缓存分桶键。
//
// Anthropic 没有 prompt_cache_key 参数，用请求内容哈希。
func anthropicCacheKey(req anthropicRequest) string {
	var sb strings.Builder
	sb.WriteString(req.Model)
	sb.Write(req.System)
	for _, m := range req.Messages {
		sb.WriteString(m.Role)
		sb.Write(m.Content)
	}
	return cacheKeyFor(chatRequest{}, sb.String())
}

// decideAnthropicGeneration 按 Anthropic 语义决定输出。
func (p *Provider) decideAnthropicGeneration(req anthropicRequest, round int) generation {
	g := generation{Text: p.opts.Text}

	if len(req.Tools) == 0 {
		g.FinishReason = "end_turn"
		return g
	}

	tc := parseAnthropicToolChoice(req.ToolChoice)
	if tc.Kind == toolChoiceNone {
		g.FinishReason = "end_turn"
		return g
	}

	target := ""
	switch tc.Kind {
	case toolChoiceNamed:
		// 指定工具 → 必须调用，不受 mock 轮数限制
		target = tc.Name
	case toolChoiceRequired:
		// any → 必须调用。宿主配了工具名就用它，否则取第一个。
		target = p.opts.ToolName
		if target == "" {
			target = anthropicToolNames(req.Tools)[0]
		}
	default:
		// auto：宿主配了工具名且还在工具轮次内 → 调用工具
		if p.opts.ToolName != "" && round < p.opts.ToolTurns {
			target = p.opts.ToolName
		}
	}
	if target == "" {
		g.FinishReason = "end_turn"
		return g
	}

	args := p.opts.ToolArgs
	if args == nil {
		args = func(int) string { return "{}" }
	}
	g.ToolCalls = []toolCall{{
		ID:   fmt.Sprintf("toolu_%s_%d", target, round+1),
		Type: "function",
		Function: functionCall{
			Name:      target,
			Arguments: args(round),
		},
	}}
	g.Text = ""
	g.FinishReason = "tool_use"
	return g
}

// parseAnthropicToolChoice 解析 Anthropic 的 tool_choice。
func parseAnthropicToolChoice(raw json.RawMessage) toolChoice {
	if len(raw) == 0 {
		return toolChoice{Kind: toolChoiceAuto}
	}
	var obj struct {
		Type string `json:"type"`
		Name string `json:"name"`
	}
	if json.Unmarshal(raw, &obj) != nil {
		return toolChoice{Kind: toolChoiceAuto}
	}
	switch obj.Type {
	case "none":
		return toolChoice{Kind: toolChoiceNone}
	case "any":
		return toolChoice{Kind: toolChoiceRequired}
	case "tool":
		return toolChoice{Kind: toolChoiceNamed, Name: obj.Name}
	default:
		return toolChoice{Kind: toolChoiceAuto}
	}
}

// buildAnthropicResponse 组装响应。
func buildAnthropicResponse(req anthropicRequest, g generation, bd tokenizer.Breakdown, cr cacheResult, outputTokens, reasoningTokens int) anthropicResponse {
	resp := anthropicResponse{
		ID:         fmt.Sprintf("msg_%s", randomID()),
		Type:       "message",
		Role:       "assistant",
		Model:      req.Model,
		Content:    []anthropicBlock{},
		StopReason: g.FinishReason,
	}
	if resp.StopReason == "tool_calls" {
		resp.StopReason = "tool_use"
	}
	if resp.StopReason == "" {
		resp.StopReason = "end_turn"
	}

	// 思考块在前
	if g.Reasoning != "" {
		resp.Content = append(resp.Content, anthropicBlock{
			Type:      "thinking",
			Thinking:  g.Reasoning,
			Signature: "mock-signature-" + randomID()[:8],
		})
	}
	if g.Text != "" {
		resp.Content = append(resp.Content, anthropicBlock{
			Type: "text",
			Text: g.Text,
		})
	}
	for _, tc := range g.ToolCalls {
		input := map[string]any{}
		if err := json.Unmarshal([]byte(tc.Function.Arguments), &input); err != nil || input == nil {
			// 参数不是合法 JSON 对象时保留原文——宿主仍能看到调用参数
			input = map[string]any{"raw": tc.Function.Arguments}
		}
		resp.Content = append(resp.Content, anthropicBlock{
			Type:  "tool_use",
			ID:    tc.ID,
			Name:  tc.Function.Name,
			Input: input,
		})
	}

	// Anthropic 的缓存语义：
	// - cache_read_input_tokens：从缓存读到的部分
	// - cache_creation_input_tokens：本次写入缓存的部分
	// 未命中未写入时，两者都为 0，input_tokens 是全部输入
	resp.Usage = anthropicUsage{
		InputTokens:  bd.Total,
		OutputTokens: outputTokens,
	}
	if cr.CachedTokens > 0 {
		resp.Usage.CacheReadInputTokens = cr.CachedTokens
		resp.Usage.InputTokens = bd.Total - cr.CachedTokens
	} else if cr.CacheWriteTokens > 0 {
		resp.Usage.CacheCreationInputTokens = cr.CacheWriteTokens
		resp.Usage.CacheCreation = &struct {
			Ephemeral5mInputTokens int `json:"ephemeral_5m_input_tokens"`
			Ephemeral1hInputTokens int `json:"ephemeral_1h_input_tokens"`
		}{Ephemeral5mInputTokens: cr.CacheWriteTokens}
	}
	if reasoningTokens > 0 {
		resp.Usage.OutputTokensDetails = &struct {
			ThinkingTokens int `json:"thinking_tokens"`
		}{ThinkingTokens: reasoningTokens}
	}
	if req.ServiceTier != "" {
		resp.Usage.ServiceTier = req.ServiceTier
	}
	if req.Speed != "" {
		resp.Usage.Speed = req.Speed
	}
	return resp
}

// streamAnthropic 以 SSE 形式返回 Anthropic 响应。
//
// 事件序列（Anthropic 官方）：
//
//	message_start
//	（ping 可插入任意位置）
//	content_block_start
//	content_block_delta
//	content_block_stop
//	message_delta
//	message_stop
func streamAnthropic(w http.ResponseWriter, resp anthropicResponse) {
	sw := newStreamingWriter(w)

	emit := func(event string, payload map[string]any) {
		b, err := json.Marshal(payload)
		if err != nil {
			return
		}
		fmt.Fprintf(sw.w, "event: %s\ndata: %s\n\n", event, string(b))
		if sw.flusher != nil {
			sw.flusher.Flush()
		}
	}

	// message_start：带完整 message 但 content 为空
	start := resp
	start.Content = []anthropicBlock{}
	start.StopReason = ""
	start.Usage.OutputTokens = 1
	emit("message_start", map[string]any{
		"type":    "message_start",
		"message": start,
	})

	// ping：Anthropic 允许在任意位置插入心跳事件。
	// 宿主遇到它应当跳过而不是当成内容。
	emit("ping", map[string]any{"type": "ping"})

	for i, block := range resp.Content {
		// content_block_start 要带块的初始形态：
		// text 块初始 text=""；tool_use 块初始含 id/name/input:{}
		start := anthropicBlock{Type: block.Type}
		switch block.Type {
		case "text":
			start.Text = ""
		case "thinking":
			start.Thinking = ""
		case "tool_use":
			start.ID = block.ID
			start.Name = block.Name
			start.Input = map[string]any{}
		}
		emit("content_block_start", map[string]any{
			"type":          "content_block_start",
			"index":         i,
			"content_block": start,
		})

		switch block.Type {
		case "text":
			emit("content_block_delta", map[string]any{
				"type":  "content_block_delta",
				"index": i,
				"delta": map[string]any{"type": "text_delta", "text": block.Text},
			})
		case "thinking":
			emit("content_block_delta", map[string]any{
				"type":  "content_block_delta",
				"index": i,
				"delta": map[string]any{"type": "thinking_delta", "thinking": block.Thinking},
			})
			emit("content_block_delta", map[string]any{
				"type":  "content_block_delta",
				"index": i,
				"delta": map[string]any{"type": "signature_delta", "signature": block.Signature},
			})
		case "redacted_thinking":
			emit("content_block_delta", map[string]any{
				"type":  "content_block_delta",
				"index": i,
				"delta": map[string]any{"type": "redacted_thinking_delta", "data": block.Data},
			})
		case "tool_use":
			// input_json_delta 传的是 JSON 片段字符串，宿主会累积后整体解析
			emit("content_block_delta", map[string]any{
				"type":  "content_block_delta",
				"index": i,
				"delta": map[string]any{"type": "input_json_delta", "partial_json": mustJSONString(block.Input)},
			})
		}

		emit("content_block_stop", map[string]any{
			"type":  "content_block_stop",
			"index": i,
		})
	}

	emit("message_delta", map[string]any{
		"type": "message_delta",
		"delta": map[string]any{
			"stop_reason":   resp.StopReason,
			"stop_sequence": resp.StopSequence,
			"stop_details":  resp.StopDetails,
			"container":     resp.Container,
		},
		"usage": map[string]any{
			"output_tokens":               resp.Usage.OutputTokens,
			"input_tokens":                resp.Usage.InputTokens,
			"cache_creation_input_tokens": resp.Usage.CacheCreationInputTokens,
			"cache_read_input_tokens":     resp.Usage.CacheReadInputTokens,
		},
	})

	emit("message_stop", map[string]any{"type": "message_stop"})
}

// mustJSONString 把任意值转成 JSON 字符串，失败时返回 "{}"。
func mustJSONString(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// anthropicMessageID 生成消息 ID 前缀。
func anthropicMessageID() string {
	return "msg_" + randomID()
}

var _ = time.Now
