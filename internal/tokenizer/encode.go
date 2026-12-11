package tokenizer

import (
	"encoding/json"
	"strings"
)

// Encode 把文本切成 token 字符串。
//
// 用于 logprobs 结构与 max_tokens 截断——按真分词切，
// 不是按字符猜。
func Encode(s string) ([]string, bool) {
	if s == "" {
		return nil, true
	}
	e, ok := load()
	if !ok {
		return nil, false
	}
	ids := e.Encode(s, nil, nil)
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		dec := e.Decode([]int{id})
		out = append(out, string(dec))
	}
	return out, true
}

// ToolsJSON 把 tools 的原始片段拼成一段 JSON 文本，供分词使用。
//
// provider 与分析器必须用同一个函数——否则两边的 tools 字节不同，
// 分词结果就不同，「上游记账 == 分析器复算」这条不变量会断。
//
// 走 json.RawMessage 原样保留：每个元素只做空白压缩，键序不变。
// 经 map 往返会重排键，字节一变分词就变。
func ToolsJSON(raws []json.RawMessage) string {
	if len(raws) == 0 {
		return ""
	}
	var arr []json.RawMessage
	arr = append(arr, raws...)
	b, err := json.Marshal(arr)
	if err != nil {
		return ""
	}
	return string(b)
}

// Decode 把 token 字符串拼回文本。
func Decode(tokens []string) string {
	var sb strings.Builder
	for _, t := range tokens {
		sb.WriteString(t)
	}
	return sb.String()
}

// ContentTokens 返回消息内容的 token 数。
func (m contentMessage) ContentTokens() int {
	if m.Content == "" {
		return 0
	}
	n, _ := Count(m.Content)
	return n
}

// NameTokens 返回消息 name 的 token 数（含固定的 1 token 开销）。
func (m contentMessage) NameTokens() int {
	if m.Name == "" {
		return 0
	}
	n, _ := Count(m.Name)
	return n + TokensPerName
}

// ToolCallTokens 返回 tool_calls 的 token 数。
func (m contentMessage) ToolCallTokens() int {
	if len(m.ToolCalls) == 0 {
		return 0
	}
	n, _ := Count(string(m.ToolCalls))
	return n
}

// ToolCallIDTokens 返回 tool_call_id 的 token 数。
func (m contentMessage) ToolCallIDTokens() int {
	if m.ToolCallID == "" {
		return 0
	}
	n, _ := Count(m.ToolCallID)
	return n
}
