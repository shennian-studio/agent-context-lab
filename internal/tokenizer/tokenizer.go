// Package tokenizer 提供上下文计量用的分词器。
//
// 抽成独立包是为了让**分析器与 mock 供应商用同一套口径**：
// wire 算出来的成分 token 之和，应当等于 provider 报出的 prompt_tokens。
// 这是一条可验证的不变量——两边算法一致，差额只能是分词边界或模板细节。
//
// 用的是 OpenAI 官方的 cl100k_base BPE。
//
// 词表**不是**内嵌在依赖里的：tiktoken-go 运行时从
// openaipublic.blob.core.windows.net 拉取 cl100k_base.tiktoken，
// 缓存在 /tmp/data-gym-cache。要完全离线，得另外引入 tiktoken-go-loader
// 把词表打进二进制。
//
// 词表拿不到时 Count 退化为字符估算并返回 false——调用方据此标非精确。
package tokenizer

import (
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
//
// 定义在 content.go —— 与多模态解析放在一起，因为两者必须同步演进。
type Message = contentMessage

// PromptTokens 按 OpenAI 的 chat 模板规则计算请求的 prompt token 数：
// 每条消息 3 token 固定开销 + 内容分词 + 名字 1 token，加上 assistant priming；
// 工具定义整段计入。多模态块（图片/音频/文件）按各自规则计入。
//
// exact 为 false 表示分词器不可用、用了字符估算。
func PromptTokens(messages []Message, toolsJSON string) (int, bool) {
	b := BreakdownOf(messages, toolsJSON)
	return b.Total, b.Exact
}

// ContentText 提取消息里可分词的文本。
//
// 统一口径的关键：provider（算上游 usage）与 wire（算成分 token）必须用
// 同一个函数，否则两边算出的 token 对不上，就没法互相校验。
//
// 数组形态按 "\n" 连接各文本块——与 OpenAI 的多模态 content 语义一致。
//
// 多模态块本身不进文本（图片/音频/文件有各自的 token 规则），
// 但它们的解析入口与 ContentParts 共用，见 ContentParts。
func ContentText(v any) string {
	text, _ := ContentParts(v)
	return text
}

func toString(v any) string {
	s, _ := v.(string)
	return s
}
