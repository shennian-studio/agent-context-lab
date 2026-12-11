package provider

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/chentianxiong123/agent-context-lab/internal/tokenizer"
)

// chatRequest 是 Chat Completions 的完整请求模型。
//
// 字段集覆盖 OpenAI 官方 API 表面（completion_create_params.py）里
// 除已废弃的 functions/function_call 之外的全部参数。
//
// 未知参数一律忽略——真实 API 也这样（它只认自己认识的字段）。
type chatRequest struct {
	Model    string        `json:"model"`
	Messages []chatMessage `json:"messages"`

	// 采样参数
	Temperature      *float64       `json:"temperature"`
	TopP             *float64       `json:"top_p"`
	N                *int           `json:"n"`
	Stop             *stopSeq       `json:"stop"`
	PresencePenalty  *float64       `json:"presence_penalty"`
	FrequencyPenalty *float64       `json:"frequency_penalty"`
	LogitBias        map[string]int `json:"logit_bias"`
	Seed             *int64         `json:"seed"`
	User             string         `json:"user"`
	SafetyIdentifier string         `json:"safety_identifier"`

	// 输出长度控制
	MaxTokens           *int `json:"max_tokens"`
	MaxCompletionTokens *int `json:"max_completion_tokens"`

	// 工具
	Tools             []json.RawMessage `json:"tools"`
	ToolChoice        json.RawMessage   `json:"tool_choice"`
	ParallelToolCalls *bool             `json:"parallel_tool_calls"`
	Functions         []json.RawMessage `json:"functions"`
	FunctionCall      json.RawMessage   `json:"function_call"`

	// 输出格式与模态
	ResponseFormat *responseFormat `json:"response_format"`
	Modalities     []string        `json:"modalities"`
	Audio          *audioParam     `json:"audio"`
	Prediction     *prediction     `json:"prediction"`

	// 推理
	ReasoningEffort string `json:"reasoning_effort"`
	Reasoning       *struct {
		Effort  string `json:"effort"`
		Summary string `json:"summary"`
	} `json:"reasoning"`

	// 采样返回
	Logprobs    *bool `json:"logprobs"`
	TopLogprobs *int  `json:"top_logprobs"`

	// 缓存
	PromptCacheKey       string              `json:"prompt_cache_key"`
	PromptCacheRetention string              `json:"prompt_cache_retention"`
	PromptCacheOptions   *promptCacheOptions `json:"prompt_cache_options"`

	// 元数据与计费
	Metadata    map[string]string `json:"metadata"`
	ServiceTier string            `json:"service_tier"`
	Store       *bool             `json:"store"`
	Verbosity   string            `json:"verbosity"`
	Moderation  json.RawMessage   `json:"moderation"`

	// 联网搜索
	WebSearchOptions json.RawMessage `json:"web_search_options"`

	// 流式
	Stream        bool           `json:"stream"`
	StreamOptions *streamOptions `json:"stream_options"`
}

type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type promptCacheOptions struct {
	Mode string `json:"mode"`
	TTL  string `json:"ttl"`
}

type responseFormat struct {
	Type       string `json:"type"`
	JSONSchema *struct {
		Name   string          `json:"name"`
		Schema json.RawMessage `json:"schema"`
		Strict *bool           `json:"strict"`
	} `json:"json_schema"`
}

type audioParam struct {
	Voice  string `json:"voice"`
	Format string `json:"format"`
}

type prediction struct {
	Type    string          `json:"type"`
	Content json.RawMessage `json:"content"`
}

// stopSeq 兼容 stop 字段的两种形态：字符串或字符串数组。
type stopSeq struct {
	Values []string
}

func (s *stopSeq) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		s.Values = []string{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err == nil {
		s.Values = many
		return nil
	}
	return fmt.Errorf("stop 必须是字符串或字符串数组")
}

// chatMessage 是一条消息。
//
// Content 保留原始字节：多模态 content 是数组，必须逐块解析，
// 且经 map 往返会重排键，扰动字节。
type chatMessage struct {
	Role         string          `json:"role"`
	Content      json.RawMessage `json:"content"`
	Name         string          `json:"name"`
	ToolCallID   string          `json:"tool_call_id"`
	ToolCalls    json.RawMessage `json:"tool_calls"`
	FunctionCall json.RawMessage `json:"function_call"`
	Refusal      string          `json:"refusal"`
}

// contentValue 把 content 解成 any（字符串或数组）。
func (m chatMessage) contentValue() any {
	if len(m.Content) == 0 {
		return nil
	}
	var v any
	if json.Unmarshal(m.Content, &v) != nil {
		return nil
	}
	return v
}

// chatMessage 的合法角色（OpenAI 官方定义）。
var validRoles = map[string]bool{
	"developer": true,
	"system":    true,
	"user":      true,
	"assistant": true,
	"tool":      true,
	"function":  true,
}

// toolChoice 解析后的语义。
type toolChoiceKind int

const (
	toolChoiceNone toolChoiceKind = iota
	toolChoiceAuto
	toolChoiceRequired
	toolChoiceNamed
)

type toolChoice struct {
	Kind toolChoiceKind
	Name string
}

// parseToolChoice 解析 tool_choice（以及废弃的 function_call）。
//
// 三种形态：
//   - 字符串："none" / "auto" / "required"
//   - {"type":"function","function":{"name":"x"}}
//   - 废弃形态：{"name":"x"}（function_call）
func parseToolChoice(raw json.RawMessage, deprecatedRaw json.RawMessage) (toolChoice, error) {
	if len(deprecatedRaw) > 0 {
		var fc struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(deprecatedRaw, &fc) == nil && fc.Name != "" {
			return toolChoice{Kind: toolChoiceNamed, Name: fc.Name}, nil
		}
	}
	if len(raw) == 0 {
		return toolChoice{Kind: toolChoiceAuto}, nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		switch s {
		case "none":
			return toolChoice{Kind: toolChoiceNone}, nil
		case "auto":
			return toolChoice{Kind: toolChoiceAuto}, nil
		case "required":
			return toolChoice{Kind: toolChoiceRequired}, nil
		default:
			return toolChoice{}, fmt.Errorf("tool_choice 只能是 none/auto/required 或指定函数")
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
		return toolChoice{}, fmt.Errorf("tool_choice 格式非法")
	}
	if obj.Type == "function" && obj.Function != nil && obj.Function.Name != "" {
		return toolChoice{Kind: toolChoiceNamed, Name: obj.Function.Name}, nil
	}
	if obj.Type == "" && obj.Name != "" {
		return toolChoice{Kind: toolChoiceNamed, Name: obj.Name}, nil
	}
	return toolChoice{}, fmt.Errorf("tool_choice 格式非法")
}

// toolDef 是一个工具定义。
type toolDef struct {
	Type     string `json:"type"`
	Function *struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"function"`
	// 自定义工具（custom tool）没有 function 包装
	Name string `json:"name"`
}

// name 返回工具名。
func (t toolDef) name() string {
	if t.Function != nil && t.Function.Name != "" {
		return t.Function.Name
	}
	return t.Name
}

// parseTools 解析 tools（以及废弃的 functions）。
func parseTools(req chatRequest) []toolDef {
	var out []toolDef
	for _, raw := range req.Tools {
		var t toolDef
		if json.Unmarshal(raw, &t) != nil {
			continue
		}
		out = append(out, t)
	}
	// 废弃的 functions 转成 tool
	for _, raw := range req.Functions {
		var f struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Parameters  json.RawMessage `json:"parameters"`
		}
		if json.Unmarshal(raw, &f) != nil {
			continue
		}
		out = append(out, toolDef{
			Type: "function",
			Function: &struct {
				Name        string          `json:"name"`
				Description string          `json:"description"`
				Parameters  json.RawMessage `json:"parameters"`
			}{Name: f.Name, Description: f.Description, Parameters: f.Parameters},
		})
	}
	return out
}

// validate 校验请求，返回 OpenAI 风格的错误。
func (req *chatRequest) validate(r *http.Request) *apiError {
	if req.Model == "" {
		return &apiError{Message: "缺少必填参数：'model'。", Type: "invalid_request_error", Param: "model", Code: "missing_required_parameter"}
	}
	if len(req.Messages) == 0 {
		return &apiError{Message: "缺少必填参数：'messages'。至少需要一条消息。", Type: "invalid_request_error", Param: "messages", Code: "missing_required_parameter"}
	}
	for i, m := range req.Messages {
		if !validRoles[m.Role] {
			return &apiError{
				Message: fmt.Sprintf("messages[%d].role 非法：'%s'。允许 developer/system/user/assistant/tool/function。", i, m.Role),
				Type:    "invalid_request_error", Param: fmt.Sprintf("messages[%d].role", i), Code: "invalid_value",
			}
		}
		if m.Role == "tool" && m.ToolCallID == "" {
			return &apiError{
				Message: fmt.Sprintf("messages[%d] 是 tool 消息，缺少 'tool_call_id'。", i),
				Type:    "invalid_request_error", Param: fmt.Sprintf("messages[%d].tool_call_id", i), Code: "missing_required_parameter",
			}
		}
	}
	if req.Temperature != nil && (*req.Temperature < 0 || *req.Temperature > 2) {
		return &apiError{Message: "temperature 必须在 0 到 2 之间。", Type: "invalid_request_error", Param: "temperature", Code: "invalid_value"}
	}
	if req.TopP != nil && (*req.TopP < 0 || *req.TopP > 1) {
		return &apiError{Message: "top_p 必须在 0 到 1 之间。", Type: "invalid_request_error", Param: "top_p", Code: "invalid_value"}
	}
	if req.PresencePenalty != nil && (*req.PresencePenalty < -2 || *req.PresencePenalty > 2) {
		return &apiError{Message: "presence_penalty 必须在 -2 到 2 之间。", Type: "invalid_request_error", Param: "presence_penalty", Code: "invalid_value"}
	}
	if req.FrequencyPenalty != nil && (*req.FrequencyPenalty < -2 || *req.FrequencyPenalty > 2) {
		return &apiError{Message: "frequency_penalty 必须在 -2 到 2 之间。", Type: "invalid_request_error", Param: "frequency_penalty", Code: "invalid_value"}
	}
	if req.N != nil && *req.N < 1 {
		return &apiError{Message: "n 必须大于等于 1。", Type: "invalid_request_error", Param: "n", Code: "invalid_value"}
	}
	if req.TopLogprobs != nil {
		if *req.TopLogprobs < 0 || *req.TopLogprobs > 20 {
			return &apiError{Message: "top_logprobs 必须在 0 到 20 之间。", Type: "invalid_request_error", Param: "top_logprobs", Code: "invalid_value"}
		}
		if req.Logprobs == nil || !*req.Logprobs {
			return &apiError{Message: "top_logprobs 需要同时设置 logprobs=true。", Type: "invalid_request_error", Param: "top_logprobs", Code: "invalid_request"}
		}
	}
	if req.MaxTokens != nil && *req.MaxTokens < 1 {
		return &apiError{Message: "max_tokens 必须大于等于 1。", Type: "invalid_request_error", Param: "max_tokens", Code: "invalid_value"}
	}
	if req.MaxCompletionTokens != nil && *req.MaxCompletionTokens < 1 {
		return &apiError{Message: "max_completion_tokens 必须大于等于 1。", Type: "invalid_request_error", Param: "max_completion_tokens", Code: "invalid_value"}
	}
	if req.Stop != nil && len(req.Stop.Values) > 4 {
		return &apiError{Message: "stop 最多支持 4 个序列。", Type: "invalid_request_error", Param: "stop", Code: "invalid_value"}
	}
	if req.ResponseFormat != nil {
		switch req.ResponseFormat.Type {
		case "text", "json_object", "json_schema":
		default:
			return &apiError{Message: "response_format.type 非法，允许 text/json_object/json_schema。", Type: "invalid_request_error", Param: "response_format.type", Code: "invalid_value"}
		}
	}
	if req.ReasoningEffort != "" {
		switch req.ReasoningEffort {
		case "none", "minimal", "low", "medium", "high", "xhigh", "max":
		default:
			return &apiError{Message: "reasoning_effort 非法，允许 none/minimal/low/medium/high/xhigh/max。", Type: "invalid_request_error", Param: "reasoning_effort", Code: "invalid_value"}
		}
	}
	if req.ServiceTier != "" {
		switch req.ServiceTier {
		case "auto", "default", "flex", "scale", "priority", "fast":
		default:
			return &apiError{Message: "service_tier 非法。", Type: "invalid_request_error", Param: "service_tier", Code: "invalid_value"}
		}
	}
	if req.Verbosity != "" {
		switch req.Verbosity {
		case "low", "medium", "high":
		default:
			return &apiError{Message: "verbosity 非法，允许 low/medium/high。", Type: "invalid_request_error", Param: "verbosity", Code: "invalid_value"}
		}
	}
	if len(req.Modalities) > 0 {
		for _, m := range req.Modalities {
			if m != "text" && m != "audio" {
				return &apiError{Message: "modalities 只允许 text 与 audio。", Type: "invalid_request_error", Param: "modalities", Code: "invalid_value"}
			}
		}
	}
	if req.PromptCacheRetention != "" {
		switch req.PromptCacheRetention {
		case "in_memory", "24h":
		default:
			return &apiError{Message: "prompt_cache_retention 非法，允许 in_memory/24h。", Type: "invalid_request_error", Param: "prompt_cache_retention", Code: "invalid_value"}
		}
	}
	if req.PromptCacheOptions != nil {
		switch req.PromptCacheOptions.Mode {
		case "", "implicit", "explicit":
		default:
			return &apiError{Message: "prompt_cache_options.mode 非法，允许 implicit/explicit。", Type: "invalid_request_error", Param: "prompt_cache_options.mode", Code: "invalid_value"}
		}
		switch req.PromptCacheOptions.TTL {
		case "", "30m", "12h":
		default:
			return &apiError{Message: "prompt_cache_options.ttl 非法，允许 30m/12h。", Type: "invalid_request_error", Param: "prompt_cache_options.ttl", Code: "invalid_value"}
		}
	}
	// 工具相关的交叉校验
	tools := parseTools(*req)
	if len(tools) == 0 {
		if req.ToolChoice != nil {
			var s string
			if json.Unmarshal(req.ToolChoice, &s) == nil && s == "required" {
				return &apiError{Message: "tool_choice='required' 但请求里没有 tools。", Type: "invalid_request_error", Param: "tool_choice", Code: "invalid_request"}
			}
		}
	} else {
		tc, err := parseToolChoice(req.ToolChoice, req.FunctionCall)
		if err != nil {
			return &apiError{Message: err.Error(), Type: "invalid_request_error", Param: "tool_choice", Code: "invalid_value"}
		}
		if tc.Kind == toolChoiceNamed {
			found := false
			for _, t := range tools {
				if t.name() == tc.Name {
					found = true
					break
				}
			}
			if !found {
				return &apiError{
					Message: fmt.Sprintf("tool_choice 指定了函数 '%s'，但请求的 tools 里没有这个函数。", tc.Name),
					Type:    "invalid_request_error", Param: "tool_choice.function.name", Code: "invalid_value",
				}
			}
		}
	}
	return nil
}

// wantsAudio 判断请求是否要音频输出。
func (req chatRequest) wantsAudio() bool {
	for _, m := range req.Modalities {
		if m == "audio" {
			return true
		}
	}
	return false
}

// effectiveReasoningEffort 归一化推理强度。
//
// reasoning_effort 与 reasoning.effort 两个入口都支持，后者优先。
func (req chatRequest) effectiveReasoningEffort() string {
	if req.Reasoning != nil && req.Reasoning.Effort != "" {
		return req.Reasoning.Effort
	}
	return req.ReasoningEffort
}

// stopSequences 返回 stop 序列列表。
func (req chatRequest) stopSequences() []string {
	if req.Stop == nil {
		return nil
	}
	return req.Stop.Values
}

// toolNames 列出工具名。
func toolNames(tools []toolDef) []string {
	out := make([]string, 0, len(tools))
	for _, t := range tools {
		out = append(out, t.name())
	}
	return out
}

// toolsJSON 复现请求里的 tools 字节。
//
// 走 RawMessage 原样保留——重排键会扰动分词结果，
// 让「上游记账 == 分析器复算」这条不变量失效。
func toolsJSONOf(req chatRequest) string {
	return tokenizer.ToolsJSON(req.Tools)
}
