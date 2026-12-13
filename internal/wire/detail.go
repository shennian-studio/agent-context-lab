package wire

import (
	"encoding/json"
	"sort"
	"strings"
)

// MessageDetail 是上下文里一条消息的明细。
//
// 这是「点开看每条消息」的基础数据：谁发的、什么类型、多大、说了什么。
type MessageDetail struct {
	Index       int    `json:"index"`
	Role        string `json:"role"`
	Kind        string `json:"kind"` // text | reasoning | tool_call | tool_result
	Chars       int    `json:"chars"`
	ToolName    string `json:"toolName,omitempty"`
	ToolCallID  string `json:"toolCallId,omitempty"`
	Preview     string `json:"preview,omitempty"`
	HasContent  bool   `json:"hasContent"`
	Truncated   bool   `json:"truncated,omitempty"`
	PreviewSize int    `json:"-"`
}

// ToolEvent 是请求里的一次工具调用。
type ToolEvent struct {
	Tool      string `json:"tool"`
	ArgsChars int    `json:"argsChars"`
	CallID    string `json:"callId,omitempty"`
}

// ToolUsage 是跨请求的工具统计。
type ToolUsage struct {
	Tool      string `json:"tool"`
	Calls     int    `json:"calls"`
	ArgsChars int    `json:"argsChars"`
}

// previewLimit 是明细预览的最大字符数。
const previewLimit = 160

// buildDetails 从请求体拆出消息级明细。
//
// 与 analyze 用同一套切分逻辑，保证成分表与明细表口径一致。
func buildDetails(c Capture) ([]MessageDetail, []ToolEvent) {
	switch c.Protocol {
	case "responses":
		return responsesDetails(c)
	case "anthropic":
		return anthropicDetails(c)
	default:
		return openaiDetails(c)
	}
}

// openaiDetails 拆 Chat Completions 的消息明细。
func openaiDetails(c Capture) ([]MessageDetail, []ToolEvent) {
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
						Tool:      name,
						ArgsChars: len(args),
						CallID:    callID,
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

// anthropicDetails 拆 Anthropic Messages 的消息明细。
//
// Anthropic 的形态差异：
//   - system 是顶层独立字段
//   - 工具调用是 assistant 消息里的 tool_use 块
//   - 工具结果是 user 消息里的 tool_result 块
func anthropicDetails(c Capture) ([]MessageDetail, []ToolEvent) {
	var body map[string]any
	if err := json.Unmarshal(c.Request, &body); err != nil {
		return nil, nil
	}
	var out []MessageDetail
	var events []ToolEvent
	idx := 0

	if sys, ok := body["system"]; ok {
		out = append(out, makeDetail(idx, "system", "text", contentString(sys), "", ""))
		idx++
	}

	msgs, _ := body["messages"].([]any)
	for _, m := range msgs {
		mm, _ := m.(map[string]any)
		role, _ := mm["role"].(string)
		switch role {
		case "user":
			// tool_result 块单独成条
			hasBlock := false
			for _, blk := range blocks(mm["content"]) {
				if blk["type"] != "tool_result" {
					continue
				}
				hasBlock = true
				tcID, _ := blk["tool_use_id"].(string)
				out = append(out, makeDetail(idx, "tool", "tool_result", contentString(blk["content"]), "", tcID))
				idx++
			}
			if !hasBlock {
				out = append(out, makeDetail(idx, role, "text", contentString(mm["content"]), "", ""))
				idx++
			}
		case "assistant":
			for _, blk := range blocks(mm["content"]) {
				switch blk["type"] {
				case "text":
					out = append(out, makeDetail(idx, role, "text", str(blk["text"]), "", ""))
					idx++
				case "thinking":
					out = append(out, makeDetail(idx, role, "reasoning", str(blk["thinking"]), "", ""))
					idx++
				case "tool_use":
					name, _ := blk["name"].(string)
					tcID, _ := blk["id"].(string)
					args := mustJSON(blk["input"])
					out = append(out, makeDetail(idx, role, "tool_call", args, name, tcID))
					events = append(events, ToolEvent{
						Tool:      name,
						ArgsChars: len(args),
						CallID:    tcID,
					})
					idx++
				}
			}
		default:
			out = append(out, makeDetail(idx, role, "text", contentString(mm["content"]), "", ""))
			idx++
		}
	}
	return out, events
}

// responsesDetails 拆 Responses API 的输入项明细。
//
// input 项有四种：message / function_call / function_call_output / reasoning。
// instructions 是顶层字段，单独成条。
func responsesDetails(c Capture) ([]MessageDetail, []ToolEvent) {
	var body map[string]any
	if err := json.Unmarshal(c.Request, &body); err != nil {
		return nil, nil
	}
	var out []MessageDetail
	var events []ToolEvent
	idx := 0

	if s, ok := body["instructions"].(string); ok && s != "" {
		out = append(out, makeDetail(idx, "system", "text", s, "", ""))
		idx++
	}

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
			out = append(out, makeDetail(idx, role, "text", contentString(im["content"]), "", ""))
			idx++
		case "function_call":
			name, _ := im["name"].(string)
			args, _ := im["arguments"].(string)
			callID, _ := im["call_id"].(string)
			out = append(out, makeDetail(idx, "assistant", "tool_call", args, name, callID))
			events = append(events, ToolEvent{
				Tool:      name,
				ArgsChars: len(args),
				CallID:    callID,
			})
			idx++
		case "function_call_output":
			callID, _ := im["call_id"].(string)
			out = append(out, makeDetail(idx, "tool", "tool_result", contentString(im["output"]), "", callID))
			idx++
		case "reasoning":
			var sb strings.Builder
			for _, s := range blocks(im["summary"]) {
				sb.WriteString(str(s["text"]))
			}
			out = append(out, makeDetail(idx, "assistant", "reasoning", sb.String(), "", ""))
			idx++
		}
	}
	return out, events
}

func makeDetail(index int, role, kind, content, toolName, toolCallID string) MessageDetail {
	d := MessageDetail{
		Index:      index,
		Role:       role,
		Kind:       kind,
		Chars:      len(content),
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
