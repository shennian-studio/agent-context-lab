// Package tokenizer 提供上下文计量用的分词器。
//
// 抽成独立包是为了让**分析器与 mock 供应商用同一套口径**：
// wire 算出来的成分 token 之和，应当等于 provider 报出的 prompt_tokens。
// 这是一条可验证的不变量——两边算法一致，差额只能是分词边界或模板细节。
//
// 用的是 OpenAI 官方的 cl100k_base BPE。词表内嵌在依赖里，无需联网。
package tokenizer

import (
	"encoding/json"
	"strings"
	"sync"

	"github.com/pkoukk/tiktoken-go"
)

// Name 是本包使用的分词器名。
const Name = "cl100k_base"

var (
	encOnce sync.Once
	enc     *tiktoken.Tiktoken
	encOK   bool
)

func load() (*tiktoken.Tiktoken, bool) {
	encOnce.Do(func() {
		e, err := tiktoken.GetEncoding(Name)
		if err != nil {
			return
		}
		enc = e
		encOK = true
	})
	return enc, encOK
}

// Available 报告分词器是否可用。不可用时 Count 会退化为字符估算，
// 调用方应据此把结果标为非精确。
func Available() bool {
	_, ok := load()
	return ok
}

// Count 返回文本的 token 数。
// 分词器不可用时退化为「4 字符 ≈ 1 token」的经验估算，并返回 false。
func Count(s string) (int, bool) {
	if s == "" {
		return 0, true
	}
	e, ok := load()
	if !ok {
		return len(s)/4 + 1, false
	}
	return len(e.Encode(s, nil, nil)), true
}

// Chat 模板的每条消息固定开销（OpenAI cookbook 的经验值）。
const (
	TokensPerMessage = 3
	TokensPerName    = 1
	AssistantPriming = 3
)

// Message 是参与 prompt token 计算的一条消息。
type Message struct {
	Role       string
	Content    string
	Name       string
	ToolCallID string
	ToolCalls  json.RawMessage
}

// PromptTokens 按 OpenAI 的 chat 模板规则计算请求的 prompt token 数：
// 每条消息 3 token 固定开销 + 内容分词 + 名字 1 token，加上 assistant priming；
// 工具定义整段计入。
//
// exact 为 false 表示分词器不可用、用了字符估算。
func PromptTokens(messages []Message, toolsJSON string) (int, bool) {
	total := 0
	exact := true

	for _, m := range messages {
		total += TokensPerMessage
		if m.Content != "" {
			n, ok := Count(m.Content)
			if !ok {
				exact = false
			}
			total += n
		}
		if m.Name != "" {
			total += TokensPerName
			n, ok := Count(m.Name)
			if !ok {
				exact = false
			}
			total += n
		}
		if len(m.ToolCalls) > 0 {
			n, ok := Count(string(m.ToolCalls))
			if !ok {
				exact = false
			}
			total += n
		}
		if m.ToolCallID != "" {
			n, ok := Count(m.ToolCallID)
			if !ok {
				exact = false
			}
			total += n
		}
	}
	total += AssistantPriming

	if toolsJSON != "" {
		n, ok := Count(toolsJSON)
		if !ok {
			exact = false
		}
		total += n
	}
	return total, exact
}

// ContentText 提取消息里可分词的文本。
//
// 统一口径的关键：provider（算上游 usage）与 wire（算成分 token）必须用
// 同一个函数，否则两边算出的 token 对不上，就没法互相校验。
//
// 数组形态按 "\n" 连接各文本块——与 OpenAI 的多模态 content 语义一致。
func ContentText(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []any:
		var parts []string
		for _, item := range t {
			im, _ := item.(map[string]any)
			switch im["type"] {
			case "text", "input_text":
				parts = append(parts, toString(im["text"]))
			case "thinking":
				parts = append(parts, toString(im["thinking"]))
			case "tool_result":
				parts = append(parts, ContentText(im["content"]))
			}
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}

func toString(v any) string {
	s, _ := v.(string)
	return s
}
