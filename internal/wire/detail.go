package wire

import (
	"encoding/json"
	"sort"
	"strings"

	"github.com/chentianxiong123/agent-context-lab/internal/tokenizer"
)

// MessageDetail 是上下文里一条消息的明细。
//
// 这是「点开看每条消息」的基础数据：谁发的、什么类型、多大、说了什么。
type MessageDetail struct {
	Index       int    `json:"index"`
	Role        string `json:"role"`
	Kind        string `json:"kind"` // text | reasoning | tool_call | tool_result
	Chars       int    `json:"chars"`
	Tokens      int    `json:"tokens"`
	ToolName    string `json:"toolName,omitempty"`
	ToolCallID  string `json:"toolCallId,omitempty"`
	Preview     string `json:"preview,omitempty"`
	HasContent  bool   `json:"hasContent"`
	Truncated   bool   `json:"truncated,omitempty"`
	PreviewSize int    `json:"-"`
}

// ToolEvent 是请求里的一次工具调用。
type ToolEvent struct {
	Tool       string `json:"tool"`
	ArgsChars  int    `json:"argsChars"`
	ArgsTokens int    `json:"argsTokens"`
	CallID     string `json:"callId,omitempty"`
}

// ToolUsage 是跨请求的工具统计。
type ToolUsage struct {
	Tool       string `json:"tool"`
	Calls      int    `json:"calls"`
	ArgsChars  int    `json:"argsChars"`
	ArgsTokens int    `json:"argsTokens"`
}

// previewLimit 是明细预览的最大字符数。
const previewLimit = 160

// buildDetails 从请求体拆出消息级明细。
//
// 与 analyze 用同一套切分逻辑，保证成分表与明细表口径一致。
func buildDetails(c Capture) ([]MessageDetail, []ToolEvent) {
	var body map[string]any
	if err := json.Unmarshal(c.Request, &body); err != nil {
		return nil, nil
	}
	msgs, _ := body["messages"].([]any)
	var out []MessageDetail
	var events []ToolEvent

	idx := 0
	for _, m := range msgs {
		mm, _ := m.(map[string]any)
		role, _ := mm["role"].(string)

		switch role {
		case "system":
			out = append(out, makeDetail(idx, role, "text", contentString(mm["content"]), "", ""))
		case "developer":
			out = append(out, makeDetail(idx, role, "text", contentString(mm["content"]), "", ""))
		case "user":
			out = append(out, makeDetail(idx, role, "text", contentString(mm["content"]), "", ""))
		case "tool":
			tcID, _ := mm["tool_call_id"].(string)
			out = append(out, makeDetail(idx, role, "tool_result", contentString(mm["content"]), "", tcID))
		case "assistant":
			// 文本内容
			if s, ok := mm["content"].(string); ok && s != "" {
				out = append(out, makeDetail(idx, role, "text", s, "", ""))
			}
			for _, blk := range blocks(mm["content"]) {
				switch blk["type"] {
				case "text":
					out = append(out, makeDetail(idx, role, "text", str(blk["text"]), "", ""))
				case "thinking", "reasoning":
					txt := str(blk["thinking"]) + str(blk["text"])
					out = append(out, makeDetail(idx, role, "reasoning", txt, "", ""))
				}
			}
			// 顶层 reasoning_content / reasoning
			if s, ok := mm["reasoning_content"].(string); ok && s != "" {
				out = append(out, makeDetail(idx, role, "reasoning", s, "", ""))
			}
			if s, ok := mm["reasoning"].(string); ok && s != "" {
				out = append(out, makeDetail(idx, role, "reasoning", s, "", ""))
			}
			// 工具调用
			if tcs, ok := mm["tool_calls"].([]any); ok {
				for _, t := range tcs {
					tm, _ := t.(map[string]any)
					fn, _ := tm["function"].(map[string]any)
					args, _ := fn["arguments"].(string)
					name, _ := fn["name"].(string)
					callID, _ := tm["id"].(string)
					out = append(out, makeDetail(idx, role, "tool_call", args, name, callID))
					events = append(events, ToolEvent{
						Tool:       name,
						ArgsChars:  len(args),
						ArgsTokens: countOrZero(args),
						CallID:     callID,
					})
				}
			}
		default:
			out = append(out, makeDetail(idx, role, "text", contentString(mm["content"]), "", ""))
		}
		idx++
	}
	return out, events
}

func makeDetail(index int, role, kind, content, toolName, toolCallID string) MessageDetail {
	d := MessageDetail{
		Index:      index,
		Role:       role,
		Kind:       kind,
		Chars:      len(content),
		Tokens:     countOrZero(content),
		ToolName:   toolName,
		ToolCallID: toolCallID,
		HasContent: content != "",
	}
	if len(content) > previewLimit {
		d.Preview = content[:previewLimit]
		d.Truncated = true
	} else {
		d.Preview = content
	}
	return d
}

func countOrZero(s string) int {
	n, _ := tokenizer.Count(s)
	return n
}

// summarizeTools 汇总工具使用统计，按参数字节从大到小排。
func summarizeTools(events []ToolEvent) []ToolUsage {
	agg := map[string]*ToolUsage{}
	for _, e := range events {
		u, ok := agg[e.Tool]
		if !ok {
			u = &ToolUsage{Tool: e.Tool}
			agg[e.Tool] = u
		}
		u.Calls++
		u.ArgsChars += e.ArgsChars
		u.ArgsTokens += e.ArgsTokens
	}
	out := make([]ToolUsage, 0, len(agg))
	for _, u := range agg {
		out = append(out, *u)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ArgsChars != out[j].ArgsChars {
			return out[i].ArgsChars > out[j].ArgsChars
		}
		return out[i].Tool < out[j].Tool
	})
	return out
}

// toolsJSONOf 取出请求体里 tools 数组的原始 JSON，供分词使用。
//
// 必须保留原始字节：经 map 往返会重排键顺序，字节变了分词结果就变了，
// 与上游自记的 prompt_tokens 就对不上。
func toolsJSONOf(c Capture) string {
	var rb struct {
		Tools json.RawMessage `json:"tools"`
	}
	if json.Unmarshal(c.Request, &rb) != nil || len(rb.Tools) == 0 {
		return ""
	}
	var arr []json.RawMessage
	if json.Unmarshal(rb.Tools, &arr) != nil || len(arr) == 0 {
		return ""
	}
	// 与 provider 共用同一个函数——两边的 tools 字节必须一致，
	// 否则分词结果不同，「上游记账 == 分析器复算」会断。
	return tokenizer.ToolsJSON(arr)
}

// messagesForTokenizer 把请求体的消息转成 tokenizer 的输入形态。
//
// 用 RawMessage 逐条解析：tool_calls 必须保留原始字节。经 map 往返会重排键，
// 字节一变分词结果就变，就对不上上游自记的 prompt_tokens 了。
func messagesForTokenizer(c Capture) []tokenizer.Message {
	var rb struct {
		Messages []json.RawMessage `json:"messages"`
	}
	if json.Unmarshal(c.Request, &rb) != nil {
		return nil
	}
	out := make([]tokenizer.Message, 0, len(rb.Messages))
	for _, raw := range rb.Messages {
		var mr struct {
			Role       string          `json:"role"`
			Content    json.RawMessage `json:"content"`
			Name       string          `json:"name"`
			ToolCallID string          `json:"tool_call_id"`
			ToolCalls  json.RawMessage `json:"tool_calls"`
		}
		if json.Unmarshal(raw, &mr) != nil {
			continue
		}
		var cv any
		if len(mr.Content) > 0 {
			_ = json.Unmarshal(mr.Content, &cv)
		}
		// 多模态块必须一并带过去——图片/音频/文件有各自的 token 规则。
		// 与 provider 共用 tokenizer.ContentParts，解析口径一致。
		text, media := tokenizer.ContentParts(cv)
		out = append(out, tokenizer.Message{
			Role:       mr.Role,
			Content:    text,
			Name:       mr.Name,
			ToolCallID: mr.ToolCallID,
			ToolCalls:  mr.ToolCalls,
			Media:      media,
		})
	}
	return out
}

// normalizeContent 把多模态 content 压成纯文本，用于分词与预览。
func normalizeContent(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []any:
		var sb strings.Builder
		for _, item := range t {
			im, _ := item.(map[string]any)
			switch im["type"] {
			case "text":
				sb.WriteString(str(im["text"]))
			case "input_text":
				sb.WriteString(str(im["text"]))
			case "thinking":
				sb.WriteString(str(im["thinking"]))
			}
		}
		return sb.String()
	default:
		return ""
	}
}

// layoutTokensOf 按 OpenAI 的 chat 模板规则算整次请求的 prompt token 数。
//
// 与 mock 供应商用的是同一套算法（internal/tokenizer），因此结果应当与上游
// 自记的 prompt_tokens 一致——这让「上游记账 == 分析器复算」成为可验证的不变量。
func layoutTokensOf(c Capture) int {
	var body map[string]any
	if err := json.Unmarshal(c.Request, &body); err != nil {
		return 0
	}
	n, _ := tokenizer.PromptTokens(messagesForTokenizer(c), toolsJSONOf(c))
	return n
}

// anthropicLayoutTokensOf 按 Anthropic Messages API 的口径算 prompt token。
//
// 与 OpenAI 的差别：system 是顶层独立字段（算一条消息），
// 工具用 input_schema，图片按 Anthropic 的公式而不是 OpenAI 的 tile 规则。
//
// 与 mock 供应商共用 internal/tokenizer 的同一套算法，
// 因此结果应当与上游自记的 input_tokens 一致。
func anthropicLayoutTokensOf(c Capture) int {
	var req struct {
		System   json.RawMessage   `json:"system"`
		Messages []json.RawMessage `json:"messages"`
		Tools    []json.RawMessage `json:"tools"`
	}
	if json.Unmarshal(c.Request, &req) != nil {
		return 0
	}

	var msgs []tokenizer.Message
	if len(req.System) > 0 {
		var v any
		if json.Unmarshal(req.System, &v) == nil {
			text, media := tokenizer.ContentParts(v)
			msgs = append(msgs, tokenizer.Message{Role: "system", Content: text, Media: media})
		}
	}
	for _, raw := range req.Messages {
		var mr struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(raw, &mr) != nil {
			continue
		}
		var cv any
		if len(mr.Content) > 0 {
			_ = json.Unmarshal(mr.Content, &cv)
		}
		text, media := tokenizer.ContentParts(cv)
		msgs = append(msgs, tokenizer.Message{Role: mr.Role, Content: text, Media: media})
	}

	n, _ := tokenizer.PromptTokens(msgs, tokenizer.ToolsJSON(req.Tools))
	return n
}
