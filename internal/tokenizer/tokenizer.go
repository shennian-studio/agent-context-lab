// Package tokenizer 提供上下文计量用的分词器。
//
// 抽成独立包是为了让**分析器与 mock 供应商用同一套口径**：
// wire 算出来的成分 token 之和，应当等于 provider 报出的 prompt_tokens。
// 这是一条可验证的不变量——两边算法一致，差额只能是分词边界或模板细节。
//
// 用的是 OpenAI 官方的 cl100k_base BPE。
//
// **词表内嵌在二进制里**（data/cl100k_base.tiktoken，OpenAI 官方文件，
// sha256 223921b7...2a7）。不联网、不写缓存、不依赖外部 loader——
// 装上就能用，断网也能用，同一份词表在每台机器上结果一致。
//
// 因此 Count **没有降级路径**：词表是编译期常量，拿不到就是二进制损坏
// （构建问题，不是运行时状态），此时直接 panic。
// 绝不退化成「字符 ÷ 4」的估算——折算不是计量，见 AGENTS.md。
package tokenizer

import (
	_ "embed"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/pkoukk/tiktoken-go"
)

// Name 是本包使用的分词器名。
const Name = "cl100k_base"

// cl100kVocab 是 OpenAI 官方的 cl100k_base 词表。
//
// 来源：https://openaipublic.blob.core.windows.net/encodings/cl100k_base.tiktoken
// sha256: 223921b76ee99bde995b7ff738513eef100fb51d18c93597a113bcffe865b2a7
// 行数：100256
//
//go:embed data/cl100k_base.tiktoken
var cl100kVocab []byte

var (
	encOnce sync.Once
	enc     *tiktoken.Tiktoken
)

// load 返回内嵌词表构造的 cl100k 编码器。
//
// 词表通过 tiktoken-go 的 loader 钩子注入，pattern 与特殊 token 仍走上游
// 实现——不复制、不重写 BPE 规则，只换掉「词表从哪来」这一件事。
func load() *tiktoken.Tiktoken {
	encOnce.Do(func() {
		// SetBpeLoader 是包级全局钩子，只在初始化时设置一次。
		tiktoken.SetBpeLoader(embeddedLoader{})
		e, err := tiktoken.GetEncoding(Name)
		if err != nil {
			panic(fmt.Sprintf("tokenizer: 构造 %s 失败: %v", Name, err))
		}
		enc = e
	})
	return enc
}

// embeddedLoader 从内嵌词表提供 BPE ranks，取代默认的联网下载。
type embeddedLoader struct{}

// LoadTiktokenBpe 实现 tiktoken.BpeLoader。
//
// 只认 cl100k_base——本包只声明这一个编码器。
func (embeddedLoader) LoadTiktokenBpe(file string) (map[string]int, error) {
	if !strings.HasSuffix(file, "/"+Name+".tiktoken") {
		return nil, fmt.Errorf("tokenizer: 未内嵌词表 %s", file)
	}
	return parseRanks(cl100kVocab)
}

// parseRanks 解析 .tiktoken 词表文件。
//
// 每行是「base64 编码的 token 字节 + 空格 + rank」。
func parseRanks(data []byte) (map[string]int, error) {
	lines := strings.Split(string(data), "\n")
	ranks := make(map[string]int, 100256)
	for i, line := range lines {
		if line == "" {
			continue
		}
		b64, rankStr, ok := strings.Cut(line, " ")
		if !ok {
			return nil, fmt.Errorf("第 %d 行格式不对", i+1)
		}
		token, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			return nil, fmt.Errorf("第 %d 行 base64 解码失败: %w", i+1, err)
		}
		rank, err := strconv.Atoi(rankStr)
		if err != nil {
			return nil, fmt.Errorf("第 %d 行 rank 解析失败: %w", i+1, err)
		}
		ranks[string(token)] = rank
	}
	return ranks, nil
}

// Available 报告分词器是否可用。
//
// 词表已内嵌，所以这里永远为 true——保留这个函数是为了让调用方
// 的「精确 / 非精确」分支保持可读，且未来若换词表不用改调用点。
func Available() bool {
	return true
}

// Count 返回文本的 token 数。
//
// 走 cl100k_base 真分词，不做任何字符折算。
// 第二个返回值恒为 true；它保留是为了让多模态那侧的
// 「精确 / 估算」标记能沿同一条链路传上去。
func Count(s string) (int, bool) {
	if s == "" {
		return 0, true
	}
	return len(load().Encode(s, nil, nil)), true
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
// exact 为 false 表示其中有多模态块是按字节估算的（音频非 WAV、文件非文本）。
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
