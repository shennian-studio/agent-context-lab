package proxy

import (
	"encoding/json"
	"fmt"
	"strings"

	anthropic "github.com/anthropics/anthropic-sdk-go"
	openai "github.com/openai/openai-go"
	"github.com/openai/openai-go/responses"
	"github.com/openai/openai-go/shared"
)

// 本文件用**协议官方 SDK** 做反序列化。
//
// 为什么必须用官方 SDK：手搓的 JSON 结构只是「我们以为的协议」，
// 官方 SDK 的类型定义是「协议实际的形状」。两者会差在：
//   - 联合类型（union）的实际字段组合
//   - 字段的 omitempty / required 规则
//   - 多模态块的嵌套结构
//
// 这些差一处，切出来的上下文构成就跟着错。
//
// 注意：SDK 只用于**读**。转发走原始字节——
// 往返序列化会重排键、可能丢未知字段，那是改变请求，不是观测。

// ── Anthropic ──────────────────────────────────────────────────

// AnthropicDecoder 用官方 SDK 反序列化 Anthropic Messages 请求。
type AnthropicDecoder struct{}

// Protocol 返回协议。
func (AnthropicDecoder) Protocol() Protocol { return ProtocolAnthropic }

// Decode 反序列化 Anthropic 请求。
func (AnthropicDecoder) Decode(body []byte) (any, error) {
	var p anthropic.MessageNewParams
	if err := p.UnmarshalJSON(body); err != nil {
		return nil, err
	}
	return p, nil
}

// AnthropicEncoder 用官方 SDK 序列化 Anthropic 请求。
type AnthropicEncoder struct{}

// Encode 序列化 Anthropic 请求。
func (AnthropicEncoder) Encode(req any) ([]byte, error) {
	p, ok := req.(anthropic.MessageNewParams)
	if !ok {
		return nil, fmt.Errorf("不是 Anthropic 请求：%T", req)
	}
	return p.MarshalJSON()
}

// AnalyzeAnthropic 分析 Anthropic 请求携带的上下文。
//
// 逐条读 SDK 的结构——不猜字段位置。
func AnalyzeAnthropic(req any) (*ContextSummary, error) {
	p, ok := req.(anthropic.MessageNewParams)
	if !ok {
		return nil, fmt.Errorf("不是 Anthropic 请求：%T", req)
	}
	sum := &ContextSummary{
		Protocol:     ProtocolAnthropic,
		Model:        string(p.Model),
		MessageCount: len(p.Messages),
		ToolCount:    len(p.Tools),
	}
	for _, b := range p.System {
		sum.SystemChars += len(b.Text)
	}
	for _, m := range p.Messages {
		text, kind := anthropicBlockText(m.Content)
		switch kind {
		case "tool":
			sum.ToolChars += len(text)
		case "assistant":
			sum.AssistantChars += len(text)
		default:
			sum.UserChars += len(text)
		}
	}
	sum.TotalChars = sum.SystemChars + sum.UserChars + sum.AssistantChars + sum.ToolChars
	return sum, nil
}

// anthropicBlockText 取一条消息里各内容块的文本，并判断块的类型。
//
// Anthropic 的 user 消息可以混装 text 与 tool_result——
// tool_result 要归到工具类，不能算成用户输入。
func anthropicBlockText(blocks []anthropic.ContentBlockParamUnion) (string, string) {
	var sb strings.Builder
	kind := "user"
	for _, b := range blocks {
		switch {
		case b.OfText != nil:
			sb.WriteString(b.OfText.Text)
		case b.OfToolResult != nil:
			kind = "tool"
			for _, c := range b.OfToolResult.Content {
				if c.OfText != nil {
					sb.WriteString(c.OfText.Text)
				}
			}
		case b.OfToolUse != nil:
			kind = "tool"
			sb.WriteString(b.OfToolUse.Name)
			sb.WriteString(anthropicJSONLen(b.OfToolUse.Input))
		case b.OfThinking != nil:
			kind = "assistant"
			sb.WriteString(b.OfThinking.Thinking)
		}
	}
	return sb.String(), kind
}

// anthropicJSONLen 把任意值序列化成 JSON 并返回其字符数。
//
// tool_use 的 input 是 any（任意 JSON 对象），SDK 没给统一类型——
// 只能序列化后数长度。
func anthropicJSONLen(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

// ── OpenAI Chat Completions ────────────────────────────────────

// OpenAIDecoder 用官方 SDK 反序列化 Chat Completions 请求。
type OpenAIDecoder struct{}

// Protocol 返回协议。
func (OpenAIDecoder) Protocol() Protocol { return ProtocolOpenAI }

// Decode 反序列化 Chat Completions 请求。
func (OpenAIDecoder) Decode(body []byte) (any, error) {
	var p openai.ChatCompletionNewParams
	if err := p.UnmarshalJSON(body); err != nil {
		return nil, err
	}
	return p, nil
}

// OpenAIEncoder 用官方 SDK 序列化 Chat Completions 请求。
type OpenAIEncoder struct{}

// Encode 序列化 Chat Completions 请求。
func (OpenAIEncoder) Encode(req any) ([]byte, error) {
	p, ok := req.(openai.ChatCompletionNewParams)
	if !ok {
		return nil, fmt.Errorf("不是 OpenAI 请求：%T", req)
	}
	return p.MarshalJSON()
}

// AnalyzeOpenAI 分析 Chat Completions 请求携带的上下文。
func AnalyzeOpenAI(req any) (*ContextSummary, error) {
	p, ok := req.(openai.ChatCompletionNewParams)
	if !ok {
		return nil, fmt.Errorf("不是 OpenAI 请求：%T", req)
	}
	sum := &ContextSummary{
		Protocol:     ProtocolOpenAI,
		Model:        string(p.Model),
		MessageCount: len(p.Messages),
		ToolCount:    len(p.Tools),
	}
	for _, m := range p.Messages {
		text, role := openaiMessageText(m)
		switch role {
		case "assistant":
			sum.AssistantChars += len(text)
		case "tool":
			sum.ToolChars += len(text)
		case "system":
			sum.SystemChars += len(text)
		default:
			sum.UserChars += len(text)
		}
	}
	sum.TotalChars = sum.SystemChars + sum.UserChars + sum.AssistantChars + sum.ToolChars
	return sum, nil
}

// openaiMessageText 取一条消息的文本与角色。
func openaiMessageText(m openai.ChatCompletionMessageParamUnion) (string, string) {
	switch {
	case m.OfDeveloper != nil:
		return openaiTextParts(m.OfDeveloper.Content.OfString.Value,
			openaiFlatTexts(m.OfDeveloper.Content.OfArrayOfContentParts)), "system"
	case m.OfSystem != nil:
		return openaiTextParts(m.OfSystem.Content.OfString.Value,
			openaiFlatTexts(m.OfSystem.Content.OfArrayOfContentParts)), "system"
	case m.OfUser != nil:
		return openaiTextParts(m.OfUser.Content.OfString.Value,
			openaiUnionTexts(m.OfUser.Content.OfArrayOfContentParts)), "user"
	case m.OfTool != nil:
		return openaiTextParts(m.OfTool.Content.OfString.Value,
			openaiFlatTexts(m.OfTool.Content.OfArrayOfContentParts)), "tool"
	case m.OfAssistant != nil:
		var sb strings.Builder
		sb.WriteString(openaiTextParts(m.OfAssistant.Content.OfString.Value,
			openaiAssistantTexts(m.OfAssistant.Content.OfArrayOfContentParts)))
		for _, tc := range m.OfAssistant.ToolCalls {
			sb.WriteString(tc.Function.Arguments)
		}
		return sb.String(), "assistant"
	}
	return "", "user"
}

// openaiTextParts 取内容：纯字符串优先，否则拼接文本块。
func openaiTextParts(s string, parts []string) string {
	if s != "" {
		return s
	}
	return strings.Join(parts, "")
}

// openaiFlatTexts 取「只有 text 块」的内容数组。
//
// developer / system / tool 三个角色的内容数组元素类型相同，
// 都是 ChatCompletionContentPartTextParam。
func openaiFlatTexts(parts []openai.ChatCompletionContentPartTextParam) []string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		out = append(out, p.Text)
	}
	return out
}

// openaiUnionTexts 取 user 角色的内容数组。
//
// user 的内容数组元素是联合类型——可能是文本，也可能是图片/音频/文件。
// 非文本的块不计字符（它们不是「字符」）。
func openaiUnionTexts(parts []openai.ChatCompletionContentPartUnionParam) []string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p.OfText != nil {
			out = append(out, p.OfText.Text)
		}
	}
	return out
}

// openaiAssistantTexts 取 assistant 角色的内容数组。
func openaiAssistantTexts(parts []openai.ChatCompletionAssistantMessageParamContentArrayOfContentPartUnion) []string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p.OfText != nil {
			out = append(out, p.OfText.Text)
		}
	}
	return out
}

// ── OpenAI Responses ───────────────────────────────────────────

// ResponsesDecoder 用官方 SDK 反序列化 Responses 请求。
type ResponsesDecoder struct{}

// Protocol 返回协议。
func (ResponsesDecoder) Protocol() Protocol { return ProtocolResponses }

// Decode 反序列化 Responses 请求。
func (ResponsesDecoder) Decode(body []byte) (any, error) {
	var p responses.ResponseNewParams
	if err := p.UnmarshalJSON(body); err != nil {
		return nil, err
	}
	return p, nil
}

// ResponsesEncoder 用官方 SDK 序列化 Responses 请求。
type ResponsesEncoder struct{}

// Encode 序列化 Responses 请求。
func (ResponsesEncoder) Encode(req any) ([]byte, error) {
	p, ok := req.(responses.ResponseNewParams)
	if !ok {
		return nil, fmt.Errorf("不是 Responses 请求：%T", req)
	}
	return p.MarshalJSON()
}

// AnalyzeResponses 分析 Responses 请求携带的上下文。
func AnalyzeResponses(req any) (*ContextSummary, error) {
	p, ok := req.(responses.ResponseNewParams)
	if !ok {
		return nil, fmt.Errorf("不是 Responses 请求：%T", req)
	}
	sum := &ContextSummary{
		Protocol:  ProtocolResponses,
		Model:     string(p.Model),
		ToolCount: len(p.Tools),
	}
	sum.SystemChars = len(p.Instructions.Value)
	for _, item := range p.Input.OfInputItemList {
		sum.MessageCount++
		text, role := responsesItemText(item)
		switch role {
		case "assistant":
			sum.AssistantChars += len(text)
		case "tool":
			sum.ToolChars += len(text)
		case "system":
			sum.SystemChars += len(text)
		default:
			sum.UserChars += len(text)
		}
	}
	sum.TotalChars = sum.SystemChars + sum.UserChars + sum.AssistantChars + sum.ToolChars
	return sum, nil
}

// responsesItemText 取一个 input 项的文本与角色。
func responsesItemText(item responses.ResponseInputItemUnionParam) (string, string) {
	switch {
	case item.OfMessage != nil:
		return responsesEasyText(item.OfMessage.Content), string(item.OfMessage.Role)
	case item.OfInputMessage != nil:
		return responsesListText(item.OfInputMessage.Content), string(item.OfInputMessage.Role)
	case item.OfFunctionCall != nil:
		return item.OfFunctionCall.Arguments, "tool"
	case item.OfFunctionCallOutput != nil:
		return item.OfFunctionCallOutput.Output, "tool"
	case item.OfReasoning != nil:
		var sb strings.Builder
		for _, sm := range item.OfReasoning.Summary {
			sb.WriteString(sm.Text)
		}
		return sb.String(), "assistant"
	}
	return "", "user"
}

// responsesEasyText 取「easy」消息的内容文本。
//
// 内容可能是纯字符串，也可能是内容块列表。
func responsesEasyText(content responses.EasyInputMessageContentUnionParam) string {
	if content.OfString.Value != "" {
		return content.OfString.Value
	}
	return responsesListText(content.OfInputItemContentList)
}

// responsesListText 取内容块列表里的文本。
//
// 非文本的块（图片/文件）不计字符——它们不是「字符」。
func responsesListText(content responses.ResponseInputMessageContentListParam) string {
	var sb strings.Builder
	for _, c := range content {
		if c.OfInputText != nil {
			sb.WriteString(c.OfInputText.Text)
		}
	}
	return sb.String()
}

// ── 登记册 ─────────────────────────────────────────────────────

// DefaultRegistry 建一个装好三套协议官方 SDK 的登记册。
func DefaultRegistry() *Registry {
	r := NewRegistry()
	r.Register(AnthropicDecoder{}, AnthropicEncoder{})
	r.Register(OpenAIDecoder{}, OpenAIEncoder{})
	r.Register(ResponsesDecoder{}, ResponsesEncoder{})
	return r
}

// Analyze 按协议选分析函数。
func Analyze(p Protocol, req any) (*ContextSummary, error) {
	switch p {
	case ProtocolAnthropic:
		return AnalyzeAnthropic(req)
	case ProtocolOpenAI:
		return AnalyzeOpenAI(req)
	case ProtocolResponses:
		return AnalyzeResponses(req)
	}
	return nil, fmt.Errorf("未知协议 %s", p)
}

// sharedModelRef 让 shared 包的引用保持显式——
// SDK 的 Model 字段类型来自 shared，类型变了编译期要能发现。
var sharedModelRef shared.ChatModel
