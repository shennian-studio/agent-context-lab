package provider

import (
	"crypto/sha256"
	"encoding/hex"
	"sync"

	"github.com/chentianxiong123/agent-context-lab/internal/tokenizer"
)

// 缓存断点的语义（OpenAI prompt caching）：
//
//   - 默认 implicit 模式：OpenAI 自动在合适的位置放一个断点
//   - explicit 模式：请求里用 prompt_cache_breakpoint 显式标断点
//   - 每个请求最多写 4 个断点
//   - 匹配时最多看最近的 80 个断点
//
// mock 需要真的模拟「命中」——否则缓存相关字段永远是 0，
// 宿主的缓存分支就不会被执行。
const (
	maxCacheWriteBreakpoints = 4
	cacheLookupWindow        = 80
	// OpenAI 的自动缓存有 1024 token 的下限。
	cacheMinTokens = 1024
	// 缓存按 128 token 的增量读写。
	cacheIncrement = 128
)

// roundToIncrement 把 token 数向下取整到 128 的整数倍。
//
// OpenAI 的缓存按 128 token 的块读写，不是任意粒度。
func roundToIncrement(n int) int {
	if n <= 0 {
		return 0
	}
	return (n / cacheIncrement) * cacheIncrement
}

// cacheState 是 mock 的缓存状态。
//
// 按 prompt_cache_key（没有就用请求内容的哈希）分桶，
// 记录每个桶里已经缓存过的前缀。
type cacheState struct {
	mu sync.Mutex
	// buckets: key → 已缓存的前缀 token 数列表（从大到小）
	buckets map[string][]int
	// order: 记录断点写入顺序，用于实现「最近 N 个断点」的窗口
	order []cacheEntry
}

type cacheEntry struct {
	key    string
	tokens int
}

func newCacheState() *cacheState {
	return &cacheState{buckets: map[string][]int{}}
}

// cacheResult 是一次缓存查询的结果。
type cacheResult struct {
	// CachedTokens 是本次从缓存读到的 token 数。
	CachedTokens int
	// CacheWriteTokens 是本次写入缓存的 token 数。
	CacheWriteTokens int
}

// lookup 模拟缓存匹配。
//
// 逻辑：算出本次可缓存的前缀长度（按断点位置），
// 若同一 key 之前缓存过不小于这个长度的前缀 → 命中，
// 否则写入缓存。
//
// minTokens 是该模型的最小可缓存前缀长度——低于它静默不缓存
// （OpenAI 统一 1024；Anthropic 按模型分 512/1024/2048/4096）。
func (c *cacheState) lookup(key string, prefixTokens int, explicit bool, minTokens int) cacheResult {
	c.mu.Lock()
	defer c.mu.Unlock()

	// implicit 模式下低于最小前缀长度就不缓存
	if !explicit && prefixTokens < minTokens {
		return cacheResult{}
	}
	// 缓存按 128 token 的块读写
	prefixTokens = roundToIncrement(prefixTokens)
	if prefixTokens <= 0 {
		return cacheResult{}
	}

	existing := c.buckets[key]
	for _, cached := range existing {
		if cached >= prefixTokens {
			return cacheResult{CachedTokens: prefixTokens}
		}
	}

	// 未命中 → 写入缓存
	c.buckets[key] = append(existing, prefixTokens)
	c.order = append(c.order, cacheEntry{key: key, tokens: prefixTokens})
	// 只保留最近 cacheLookupWindow 个断点
	if len(c.order) > cacheLookupWindow {
		c.order = c.order[len(c.order)-cacheLookupWindow:]
	}
	return cacheResult{CacheWriteTokens: prefixTokens}
}

// cacheKeyFor 算出缓存分桶键。
//
// OpenAI 用 prompt_cache_key；没有就用请求前缀内容的哈希。
func cacheKeyFor(req chatRequest, prefix string) string {
	if req.PromptCacheKey != "" {
		return req.PromptCacheKey
	}
	sum := sha256.Sum256([]byte(prefix))
	return hex.EncodeToString(sum[:8])
}

// cachePrefixTokens 算出可缓存的前缀 token 数。
//
// explicit 模式：取最后一个显式断点之前的内容 token 数。
// implicit 模式：取整个 prompt 的 token 数（OpenAI 自动找断点）。
func cachePrefixTokens(req chatRequest, messages []tokenizer.Message, explicitBreakpoints []int) int {
	if req.PromptCacheOptions != nil && req.PromptCacheOptions.Mode == "explicit" {
		if len(explicitBreakpoints) == 0 {
			return 0
		}
		// 只取最后 4 个断点
		if len(explicitBreakpoints) > maxCacheWriteBreakpoints {
			explicitBreakpoints = explicitBreakpoints[len(explicitBreakpoints)-maxCacheWriteBreakpoints:]
		}
		return explicitBreakpoints[len(explicitBreakpoints)-1]
	}
	// implicit：整个 prompt 都可能被缓存
	total := tokenizer.BreakdownOf(messages, toolsJSONOf(req))
	return total.Total
}

// findExplicitBreakpoints 找出显式缓存断点的位置。
//
// OpenAI 的 prompt_cache_breakpoint 标在 content 块上；
// Anthropic 的 cache_control 标在 content 块上。
// 两种都扫，返回累计到该断点时的 token 数。
func findExplicitBreakpoints(messages []tokenizer.Message, rawMessages []chatMessage) []int {
	var out []int
	cumulative := 0
	for i, m := range messages {
		cumulative += tokenizer.TokensPerMessage
		cumulative += m.ContentTokens()
		cumulative += m.NameTokens()
		cumulative += m.ToolCallTokens()
		cumulative += m.ToolCallIDTokens()

		// 检查原始 content 块里有没有断点标记
		if i < len(rawMessages) {
			if hasCacheBreakpoint(rawMessages[i].Content) {
				out = append(out, cumulative)
			}
		}
	}
	return out
}

// hasCacheBreakpoint 检查 content 数组里有没有缓存断点标记。
//
// OpenAI：{"prompt_cache_breakpoint":{"mode":"explicit"}}
// Anthropic：{"cache_control":{"type":"ephemeral"}}
func hasCacheBreakpoint(content []byte) bool {
	if len(content) == 0 {
		return false
	}
	var v any
	if jsonUnmarshal(content, &v) != nil {
		return false
	}
	arr, ok := v.([]any)
	if !ok {
		return false
	}
	for _, item := range arr {
		im, _ := item.(map[string]any)
		if im == nil {
			continue
		}
		if _, has := im["prompt_cache_breakpoint"]; has {
			return true
		}
		if _, has := im["cache_control"]; has {
			return true
		}
	}
	return false
}
