package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/chentianxiong123/agent-context-lab/internal/tokenizer"
)

// responsesRequest 是 Responses API 的请求模型。
//
// 字段集覆盖 OpenAI 官方 response_create_params.py 的主要部分。
type responsesRequest struct {
	Model        string          `json:"model"`
	Input        json.RawMessage `json:"input"`
	Instructions string          `json:"instructions"`

	Tools             []json.RawMessage `json:"tools"`
	ToolChoice        json.RawMessage   `json:"tool_choice"`
	ParallelToolCalls *bool             `json:"parallel_tool_calls"`
	MaxToolCalls      *int              `json:"max_tool_calls"`

	MaxOutputTokens *int `json:"max_output_tokens"`

	Reasoning *struct {
		Effort  string `json:"effort"`
		Summary string `json:"summary"`
	} `json:"reasoning"`

	Text *struct {
		Format json.RawMessage `json:"format"`
	} `json:"text"`

	Stream             bool              `json:"stream"`
	Store              *bool             `json:"store"`
	Metadata           map[string]string `json:"metadata"`
	ServiceTier        string            `json:"service_tier"`
	Temperature        *float64          `json:"temperature"`
	TopP               *float64          `json:"top_p"`
	Truncation         string            `json:"truncation"`
	User               string            `json:"user"`
	SafetyIdentifier   string            `json:"safety_identifier"`
	Include            []string          `json:"include"`
	Background         *bool             `json:"background"`
	PreviousResponseID string            `json:"previous_response_id"`
	Conversation       json.RawMessage   `json:"conversation"`

	PromptCacheKey       string              `json:"prompt_cache_key"`
	PromptCacheOptions   *promptCacheOptions `json:"prompt_cache_options"`
	PromptCacheRetention string              `json:"prompt_cache_retention"`

	Moderation json.RawMessage `json:"moderation"`
}

// responsesResponse 是 Responses API 的响应。
type responsesResponse struct {
	ID                 string                `json:"id"`
	Object             string                `json:"object"`
	CreatedAt          int64                 `json:"created_at"`
	Status             string                `json:"status"`
	Model              string                `json:"model"`
	Output             []responsesOutputItem `json:"output"`
	OutputText         string                `json:"output_text,omitempty"`
	Usage              responsesUsage        `json:"usage"`
	ParallelToolCalls  bool                  `json:"parallel_tool_calls"`
	ToolChoice         any                   `json:"tool_choice"`
	Tools              []json.RawMessage     `json:"tools,omitempty"`
	Temperature        *float64              `json:"temperature"`
	TopP               *float64              `json:"top_p"`
	Truncation         string                `json:"truncation"`
	Metadata           map[string]string     `json:"metadata"`
	Store              bool                  `json:"store"`
	MaxOutputTokens    *int                  `json:"max_output_tokens"`
	PreviousResponseID string                `json:"previous_response_id"`
	Instructions       *string               `json:"instructions"`
	IncompleteDetails  *incompleteDetails    `json:"incomplete_details,omitempty"`
	ServiceTier        string                `json:"service_tier"`
}

type incompleteDetails struct {
	Reason string `json:"reason"`
}

// responsesOutputItem 是输出项。type 决定具体结构。
type responsesOutputItem struct {
	ID     string `json:"id,omitempty"`
	Type   string `json:"type"`
	Role   string `json:"role,omitempty"`
	Status string `json:"status,omitempty"`

	// type=message
	Content []responsesContent `json:"content,omitempty"`

	// type=reasoning
	Summary []responsesSummary `json:"summary,omitempty"`

	// type=function_call
	CallID    string `json:"call_id,omitempty"`
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

type responsesContent struct {
	Type        string `json:"type"`
	Text        string `json:"text,omitempty"`
	Annotations []any  `json:"annotations,omitempty"`
}

type responsesSummary struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// responsesUsage 是 Responses API 的 usage 结构。
//
// 注意字段名与 Chat Completions 不同：input_tokens / output_tokens。
type responsesUsage struct {
	InputTokens        int `json:"input_tokens"`
	InputTokensDetails *struct {
		CacheWriteTokens int `json:"cache_write_tokens"`
		CachedTokens     int `json:"cached_tokens"`
	} `json:"input_tokens_details,omitempty"`
	OutputTokens        int `json:"output_tokens"`
	OutputTokensDetails *struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"output_tokens_details,omitempty"`
	TotalTokens int `json:"total_tokens"`
}

// responses 处理 POST /v1/responses。
func (p *Provider) responses(w http.ResponseWriter, r *http.Request) {
	body := readBody(r)

	var req responsesRequest
	if json.Unmarshal(body, &req) != nil {
		badRequest(w, "请求体不是合法 JSON。", "", "invalid_json")
		return
	}
	if req.Model == "" {
		req.Model = p.opts.ModelID
	}
	if len(req.Input) == 0 {
		badRequest(w, "缺少必填参数：'input'。", "input", "missing_required_parameter")
		return
	}
	if e := req.validate(); e != nil {
		writeError(w, statusForError(e), e.Message, e.Type, e.Param, e.Code)
		return
	}

	// 把 input 归一成消息列表
	msgs := responsesInputMessages(req)
	toolsJSON := responsesToolsJSON(req.Tools)
	bd := tokenizer.BreakdownOf(msgs, toolsJSON)

	// 缓存
	explicit := findExplicitBreakpoints(msgs, nil)
	prefixTokens := bd.Total
	if req.PromptCacheOptions != nil && req.PromptCacheOptions.Mode == "explicit" && len(explicit) > 0 {
		prefixTokens = explicit[len(explicit)-1]
	}
	cr := p.cache.lookup(cacheKeyForResponses(req, req.Input), prefixTokens, len(explicit) > 0, cacheMinTokens)

	p.mu.Lock()
	round := p.rounds
	p.rounds++
	p.mu.Unlock()

	g := p.decideResponsesGeneration(req, round)

	reasoningTokens := 0
	if req.Reasoning != nil && req.Reasoning.Effort != "" && req.Reasoning.Effort != "none" {
		g.Reasoning = p.reasoningFor(req.Reasoning.Effort)
		reasoningTokens, _ = countTokens(g.Reasoning)
	}

	if req.MaxOutputTokens != nil && *req.MaxOutputTokens > 0 && g.Text != "" {
		if truncated, hit := applyMaxTokens(g.Text, *req.MaxOutputTokens); hit {
			g.Text = truncated
		}
	}

	outputTokens, _ := countTokens(g.Text)
	if len(g.ToolCalls) > 0 {
		for _, tc := range g.ToolCalls {
			n, _ := countTokens(tc.Function.Arguments)
			outputTokens += n
		}
	}
	outputTokens += reasoningTokens

	resp := buildResponsesResponse(req, g, bd, cr, outputTokens, reasoningTokens)

	if req.Stream {
		streamResponses(w, resp, req)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// validate 校验 Responses 请求。
func (req *responsesRequest) validate() *apiError {
	if req.MaxOutputTokens != nil && *req.MaxOutputTokens < 1 {
		return &apiError{Message: "max_output_tokens 必须大于等于 1。", Type: "invalid_request_error", Param: "max_output_tokens", Code: "invalid_value"}
	}
	if req.Temperature != nil && (*req.Temperature < 0 || *req.Temperature > 2) {
		return &apiError{Message: "temperature 必须在 0 到 2 之间。", Type: "invalid_request_error", Param: "temperature", Code: "invalid_value"}
	}
	if req.TopP != nil && (*req.TopP < 0 || *req.TopP > 1) {
		return &apiError{Message: "top_p 必须在 0 到 1 之间。", Type: "invalid_request_error", Param: "top_p", Code: "invalid_value"}
	}
	if req.Truncation != "" {
		switch req.Truncation {
		case "auto", "disabled":
		default:
			return &apiError{Message: "truncation 非法，允许 auto/disabled。", Type: "invalid_request_error", Param: "truncation", Code: "invalid_value"}
		}
	}
	if req.Reasoning != nil && req.Reasoning.Effort != "" {
		switch req.Reasoning.Effort {
		case "none", "minimal", "low", "medium", "high", "xhigh", "max":
		default:
			return &apiError{Message: "reasoning.effort 非法。", Type: "invalid_request_error", Param: "reasoning.effort", Code: "invalid_value"}
		}
	}
	return nil
}

// responsesInputMessages 把 Responses 的 input 归一成消息列表。
//
// input 可以是：
//   - 纯字符串
//   - 消息数组（EasyInputMessageParam：role + content）
//   - 输入项数组（带 type 的 item：message / function_call / function_call_output 等）
func responsesInputMessages(req responsesRequest) []tokenizer.Message {
	var items []any
	if json.Unmarshal(req.Input, &items) != nil {
		// 纯字符串
		var s string
		if json.Unmarshal(req.Input, &s) == nil {
			items = []any{map[string]any{"role": "user", "content": s}}
		}
	}

	var out []tokenizer.Message
	for _, item := range items {
		im, _ := item.(map[string]any)
		if im == nil {
			continue
		}
		typ, _ := im["type"].(string)
		switch typ {
		case "", "message":
			role, _ := im["role"].(string)
			if role == "" {
				role = "user"
			}
			text, media := tokenizer.ContentParts(im["content"])
			out = append(out, tokenizer.Message{
				Role:    role,
				Content: text,
				Media:   media,
			})
		case "function_call":
			// 之前轮次的工具调用：计入上下文
			name, _ := im["name"].(string)
			args, _ := im["arguments"].(string)
			raw, _ := json.Marshal(map[string]any{
				"id": im["call_id"], "type": "function",
				"function": map[string]any{"name": name, "arguments": args},
			})
			out = append(out, tokenizer.Message{
				Role:      "assistant",
				ToolCalls: raw,
			})
		case "function_call_output":
			out = append(out, tokenizer.Message{
				Role:    "tool",
				Content: fmt.Sprintf("%v", im["output"]),
			})
		case "reasoning":
			// 之前轮次的推理：summary 计入上下文
			var sb strings.Builder
			if summaries, ok := im["summary"].([]any); ok {
				for _, s := range summaries {
					sm, _ := s.(map[string]any)
					t, _ := sm["text"].(string)
					sb.WriteString(t)
				}
			}
			out = append(out, tokenizer.Message{
				Role:    "assistant",
				Content: sb.String(),
			})
		}
	}
	return out
}

// responsesToolsJSON 复现 tools 的原始字节。
func responsesToolsJSON(tools []json.RawMessage) string {
	if len(tools) == 0 {
		return ""
	}
	var parts []string
	for _, t := range tools {
		parts = append(parts, string(t))
	}
	return "[" + strings.Join(parts, ",") + "]"
}

// decideResponsesGeneration 按 Responses 的语义决定输出。
func (p *Provider) decideResponsesGeneration(req responsesRequest, round int) generation {
	g := generation{Text: p.opts.Text}

	if len(req.Tools) == 0 {
		g.FinishReason = "stop"
		return g
	}

	tc := parseResponsesToolChoice(req.ToolChoice)
	if tc.Kind == toolChoiceNone {
		g.FinishReason = "stop"
		return g
	}

	// 解析工具名
	var names []string
	for _, raw := range req.Tools {
		var t toolDef
		if json.Unmarshal(raw, &t) != nil {
			continue
		}
		names = append(names, t.name())
	}
	if len(names) == 0 {
		g.FinishReason = "stop"
		return g
	}

	target := ""
	if tc.Kind == toolChoiceNamed {
		// 指定函数 → 必须调用，不受 mock 轮数限制
		target = tc.Name
	} else if tc.Kind == toolChoiceRequired {
		// required → 必须调用。宿主配了工具名就用它，否则取第一个。
		target = p.opts.ToolName
		if target == "" {
			target = names[0]
		}
	} else if p.opts.ToolName != "" && round < p.opts.ToolTurns {
		target = p.opts.ToolName
	}
	if target == "" {
		g.FinishReason = "stop"
		return g
	}

	args := p.opts.ToolArgs
	if args == nil {
		args = func(int) string { return "{}" }
	}
	g.ToolCalls = []toolCall{{
		ID:   fmt.Sprintf("call_%s_%d", target, round+1),
		Type: "function",
		Function: functionCall{
			Name:      target,
			Arguments: args(round),
		},
	}}
	g.Text = ""
	g.FinishReason = "tool_calls"
	return g
}

// parseResponsesToolChoice 解析 Responses 的 tool_choice。
func parseResponsesToolChoice(raw json.RawMessage) toolChoice {
	if len(raw) == 0 {
		return toolChoice{Kind: toolChoiceAuto}
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		switch s {
		case "none":
			return toolChoice{Kind: toolChoiceNone}
		case "required":
			return toolChoice{Kind: toolChoiceRequired}
		default:
			return toolChoice{Kind: toolChoiceAuto}
		}
	}
	var obj struct {
		Type     string `json:"type"`
		Name     string `json:"name"`
		Function *struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if json.Unmarshal(raw, &obj) != nil {
		return toolChoice{Kind: toolChoiceAuto}
	}
	if obj.Type == "function" && obj.Function != nil && obj.Function.Name != "" {
		return toolChoice{Kind: toolChoiceNamed, Name: obj.Function.Name}
	}
	if obj.Name != "" {
		return toolChoice{Kind: toolChoiceNamed, Name: obj.Name}
	}
	return toolChoice{Kind: toolChoiceAuto}
}

// buildResponsesResponse 组装响应。
func buildResponsesResponse(req responsesRequest, g generation, bd tokenizer.Breakdown, cr cacheResult, outputTokens, reasoningTokens int) responsesResponse {
	resp := responsesResponse{
		ID:                 fmt.Sprintf("resp_%s", randomID()),
		Object:             "response",
		CreatedAt:          time.Now().Unix(),
		Status:             "completed",
		Model:              req.Model,
		Output:             []responsesOutputItem{},
		ParallelToolCalls:  req.ParallelToolCalls == nil || *req.ParallelToolCalls,
		Truncation:         req.Truncation,
		Metadata:           req.Metadata,
		Store:              req.Store == nil || *req.Store,
		MaxOutputTokens:    req.MaxOutputTokens,
		PreviousResponseID: req.PreviousResponseID,
		Temperature:        req.Temperature,
		TopP:               req.TopP,
		Tools:              req.Tools,
		ServiceTier:        req.ServiceTier,
	}
	if resp.ServiceTier == "" {
		resp.ServiceTier = "default"
	}
	if resp.Truncation == "" {
		resp.Truncation = "disabled"
	}
	if req.Instructions != "" {
		inst := req.Instructions
		resp.Instructions = &inst
	}
	if len(req.ToolChoice) > 0 {
		resp.ToolChoice = rawOrNil(req.ToolChoice)
	} else {
		resp.ToolChoice = "auto"
	}

	// 推理项在前，消息项在后——与真实 Responses 输出一致
	if g.Reasoning != "" {
		resp.Output = append(resp.Output, responsesOutputItem{
			ID:     "rs_" + randomID(),
			Type:   "reasoning",
			Status: "completed",
			Summary: []responsesSummary{
				{Type: "summary_text", Text: g.Reasoning},
			},
		})
	}
	if g.Text != "" {
		resp.Output = append(resp.Output, responsesOutputItem{
			ID:     "msg_" + randomID(),
			Type:   "message",
			Role:   "assistant",
			Status: "completed",
			Content: []responsesContent{
				{Type: "output_text", Text: g.Text, Annotations: []any{}},
			},
		})
		resp.OutputText = g.Text
	}
	for _, tc := range g.ToolCalls {
		resp.Output = append(resp.Output, responsesOutputItem{
			ID:        "fc_" + randomID(),
			Type:      "function_call",
			Status:    "completed",
			CallID:    tc.ID,
			Name:      tc.Function.Name,
			Arguments: tc.Function.Arguments,
		})
	}

	resp.Usage = responsesUsage{
		InputTokens:  bd.Total,
		OutputTokens: outputTokens,
		TotalTokens:  bd.Total + outputTokens,
		InputTokensDetails: &struct {
			CacheWriteTokens int `json:"cache_write_tokens"`
			CachedTokens     int `json:"cached_tokens"`
		}{CacheWriteTokens: cr.CacheWriteTokens, CachedTokens: cr.CachedTokens},
		OutputTokensDetails: &struct {
			ReasoningTokens int `json:"reasoning_tokens"`
		}{ReasoningTokens: reasoningTokens},
	}
	return resp
}

// rawOrNil 把 RawMessage 解成 any（用于原样透传 tool_choice）。
func rawOrNil(raw json.RawMessage) any {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	return v
}

// streamResponses 以 SSE 形式返回 Responses 响应。
//
// 事件名（Responses API 特有）：
//
//	response.created
//	response.in_progress
//	response.output_item.added
//	response.content_part.added
//	response.output_text.delta
//	response.output_text.done
//	response.content_part.done
//	response.output_item.done
//	response.completed
func streamResponses(w http.ResponseWriter, resp responsesResponse, req responsesRequest) {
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

	base := map[string]any{
		"id": resp.ID, "object": "response", "created_at": resp.CreatedAt,
		"model": resp.Model, "status": "in_progress",
	}

	emit("response.created", map[string]any{"type": "response.created", "response": base})
	emit("response.in_progress", map[string]any{"type": "response.in_progress", "response": base})

	outputIndex := 0
	for _, item := range resp.Output {
		itemPayload := map[string]any{
			"type":         "response.output_item.added",
			"output_index": outputIndex,
			"item":         item,
		}
		emit("response.output_item.added", itemPayload)

		switch item.Type {
		case "message":
			for ci, content := range item.Content {
				emit("response.content_part.added", map[string]any{
					"type":          "response.content_part.added",
					"item_id":       item.ID,
					"output_index":  outputIndex,
					"content_index": ci,
					"part":          content,
				})
				emit("response.output_text.delta", map[string]any{
					"type":          "response.output_text.delta",
					"item_id":       item.ID,
					"output_index":  outputIndex,
					"content_index": ci,
					"delta":         content.Text,
				})
				emit("response.output_text.done", map[string]any{
					"type":          "response.output_text.done",
					"item_id":       item.ID,
					"output_index":  outputIndex,
					"content_index": ci,
					"text":          content.Text,
				})
				emit("response.content_part.done", map[string]any{
					"type":          "response.content_part.done",
					"item_id":       item.ID,
					"output_index":  outputIndex,
					"content_index": ci,
					"part":          content,
				})
			}
		case "function_call":
			emit("response.function_call_arguments.delta", map[string]any{
				"type":         "response.function_call_arguments.delta",
				"item_id":      item.ID,
				"output_index": outputIndex,
				"delta":        item.Arguments,
			})
			emit("response.function_call_arguments.done", map[string]any{
				"type":         "response.function_call_arguments.done",
				"item_id":      item.ID,
				"output_index": outputIndex,
				"arguments":    item.Arguments,
			})
		}

		emit("response.output_item.done", map[string]any{
			"type":         "response.output_item.done",
			"output_index": outputIndex,
			"item":         item,
		})
		outputIndex++
	}

	final := resp
	final.Status = "completed"
	emit("response.completed", map[string]any{"type": "response.completed", "response": final})

	fmt.Fprint(sw.w, "data: [DONE]\n\n")
	if sw.flusher != nil {
		sw.flusher.Flush()
	}
}

// cacheKeyForResponses 算出 Responses 的缓存分桶键。
func cacheKeyForResponses(req responsesRequest, input json.RawMessage) string {
	if req.PromptCacheKey != "" {
		return req.PromptCacheKey
	}
	return cacheKeyFor(chatRequest{}, string(input))
}
