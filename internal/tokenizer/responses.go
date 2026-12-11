package tokenizer

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Responses API 的 input 归一。
//
// 这是 provider 与分析器共用的唯一入口——两边必须用同一套解析，
// 否则 Responses 请求的 token 复算就会对不上。
//
// input 可以是：
//   - 纯字符串
//   - 消息数组（EasyInputMessageParam：role + content）
//   - 输入项数组（带 type 的 item：message / function_call /
//     function_call_output / reasoning）
//
// 另有一处易错：function_call 项是**扁平**结构（name / arguments），
// 而 Chat Completions 的 tool_calls 是**嵌套**结构（function.name /
// function.arguments）。归一时要转成 chat 模板认的嵌套形态，
// 否则两套协议的 token 口径会错位。
func ResponsesInput(raw json.RawMessage) []Message {
	var items []any
	if json.Unmarshal(raw, &items) != nil {
		// 纯字符串
		var s string
		if json.Unmarshal(raw, &s) == nil {
			items = []any{map[string]any{"role": "user", "content": s}}
		}
	}

	out := make([]Message, 0, len(items))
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
			text, media := ContentParts(im["content"])
			out = append(out, Message{
				Role:    role,
				Content: text,
				Media:   media,
			})
		case "function_call":
			// 之前轮次的工具调用：计入上下文
			name, _ := im["name"].(string)
			args, _ := im["arguments"].(string)
			out = append(out, Message{
				Role:      "assistant",
				ToolCalls: responsesToolCalls(im["call_id"], name, args),
			})
		case "function_call_output":
			out = append(out, Message{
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
			out = append(out, Message{
				Role:    "assistant",
				Content: sb.String(),
			})
		}
	}
	return out
}

// responsesToolCalls 把 Responses 的扁平 function_call 项转成
// Chat Completions 的嵌套 tool_calls 形态。
//
// 键顺序固定为 id / type / function，function 内是 name / arguments——
// 与 chat 模板的分词口径一致。
func responsesToolCalls(callID any, name, args string) json.RawMessage {
	var sb strings.Builder
	sb.WriteString(`[{"id":`)
	sb.WriteString(jsonString(fmt.Sprintf("%v", callID)))
	sb.WriteString(`,"type":"function","function":{"name":`)
	sb.WriteString(jsonString(name))
	sb.WriteString(`,"arguments":`)
	sb.WriteString(jsonString(args))
	sb.WriteString(`}}]`)
	return json.RawMessage(sb.String())
}

// jsonString 把字符串转成 JSON 字面量（含引号与转义）。
func jsonString(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		return `""`
	}
	return string(b)
}
