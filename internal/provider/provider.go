// Package provider 实现一个 OpenAI / Anthropic 兼容的 mock 模型服务。
//
// 定位：它扮演**真正的上游供应商**，不是「返回假字符串的假端点」。
// agent 宿主把 baseURL 指向它，就得到一次完整的模型服务交互：
//
//	GET  /v1/models            模型列表
//	POST /v1/chat/completions  对话补全（非流式 / 流式 / tool_calls）
//	POST /v1/responses         Responses API
//	POST /v1/messages          Anthropic Messages API
//
// 覆盖的能力（对照官方 API 文档）：
//
//   - 多模态输入：图片（image_url / input_image）、音频（input_audio）、文件（file）
//   - prompt caching：prompt_cache_key / prompt_cache_options / prompt_cache_breakpoint
//   - 推理：reasoning_effort 与 reasoning.effort，产出 reasoning_content 与 reasoning_tokens
//   - 工具调用：tool_choice（none/auto/required/指定函数）、parallel_tool_calls
//   - 错误：OpenAI 与 Anthropic 两套错误格式，各自的状态码
//   - 其他参数：n、logprobs/top_logprobs、seed、response_format、service_tier、
//     stop、max_tokens、modalities、verbosity、metadata、temperature 等
//
// 关键点：**usage 里的 token 数是真的**。用 OpenAI 官方的 cl100k_base BPE
// 分词器按 chat 模板规则计算，不是硬编码的 0。这样录制到的响应里
// prompt_tokens / completion_tokens 才是可用的精确值。
//
// 词表不在依赖里：运行时从 openaipublic 拉取并缓存（见 internal/tokenizer）。
package provider

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/chentianxiong123/agent-context-lab/internal/tokenizer"
)

// Model 是 mock 服务对外声明的一个模型。
type Model struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Created int64  `json:"created"`
	OwnedBy string `json:"owned_by"`
}

// Options 配置 mock 供应商的行为。
type Options struct {
	// ModelID 对外声明的模型名。
	ModelID string
	// Text 是纯文本回复的内容。
	Text string
	// ToolName 非空时，每轮返回一个 tool_call，让宿主去执行工具。
	ToolName string
	// ToolTurns 是返回 tool_call 的轮数上限；之后返回纯文本收尾。
	ToolTurns int
	// ToolArgs 是 tool_call 的参数（JSON 字符串）。
	ToolArgs func(round int) string
	// ReasoningText 是 reasoning_effort 生效时输出的推理内容。
	// 为空时按 effort 级别自动生成。
	ReasoningText string
	// ParallelToolCalls 强制覆盖请求里的 parallel_tool_calls。
	// nil 表示沿用请求里的值。
	ParallelToolCalls *bool
	// Models 是对外声明的额外模型列表（除 ModelID 外）。
	Models []string
	// RequireAPIKey 非空时，校验 Authorization 头。
	RequireAPIKey string
}

// Provider 是 mock 模型服务。
type Provider struct {
	opts Options

	mu     sync.Mutex
	rounds int

	cache *cacheState
}

// New 创建 mock 模型服务。
func New(opts Options) *Provider {
	if opts.ModelID == "" {
		opts.ModelID = "ctxpipe-mock"
	}
	if opts.Text == "" {
		opts.Text = "[ctxpipe] 收到"
	}
	return &Provider{opts: opts, cache: newCacheState()}
}

// ---------------------------------------------------------------- 分词

// countTokens 返回文本的 token 数。第二个返回值表示是否是真分词结果。
func countTokens(s string) (int, bool) {
	return tokenizer.Count(s)
}

// PromptTokens 按 OpenAI 的 chat 模板规则计算请求的 prompt token 数。
//
// 委托 internal/tokenizer —— 与分析器 wire 同一套口径，因此
// 「成分 token 之和 == 上游报的 prompt_tokens」是可验证的不变量。
func PromptTokens(body []byte) (int, bool) {
	var req chatRequest
	if json.Unmarshal(body, &req) != nil {
		return 0, false
	}
	msgs := messagesForTokenizer(req.Messages)
	return tokenizer.PromptTokens(msgs, toolsJSONOf(req))
}

// Breakdown 是请求的 prompt token 分项。
func Breakdown(body []byte) (tokenizer.Breakdown, bool) {
	var req chatRequest
	if json.Unmarshal(body, &req) != nil {
		return tokenizer.Breakdown{}, false
	}
	msgs := messagesForTokenizer(req.Messages)
	return tokenizer.BreakdownOf(msgs, toolsJSONOf(req)), true
}

// AnthropicPromptTokens 按 Anthropic Messages API 的口径计算 prompt token。
//
// 与 Chat Completions 的差别：
//   - system 是独立的顶层字段，算一条消息
//   - 工具用 input_schema，不是 function.parameters
//   - 图片按 Anthropic 的公式（28px patch：ceil(w/28)×ceil(h/28)）
//     而不是 OpenAI 的 tile 规则
func AnthropicPromptTokens(body []byte) (int, bool) {
	var req anthropicRequest
	if json.Unmarshal(body, &req) != nil {
		return 0, false
	}
	msgs := anthropicMessagesForTokenizer(req)
	toolsJSON := anthropicToolsJSON(req.Tools)
	b := tokenizer.BreakdownOf(msgs, toolsJSON)
	return b.Total, b.Exact
}

// ResponsesPromptTokens 按 Responses API 的口径计算 prompt token。
//
// 与 Chat Completions 的差别：
//   - 输入是 input 项数组（message / function_call / function_call_output / reasoning）
//   - instructions 是独立的顶层字段，算一条 system 消息
//   - 工具是扁平结构（name / parameters），不是嵌套的 function
func ResponsesPromptTokens(body []byte) (int, bool) {
	var req responsesRequest
	if json.Unmarshal(body, &req) != nil {
		return 0, false
	}
	msgs := responsesMessages(req)
	b := tokenizer.BreakdownOf(msgs, responsesToolsJSON(req.Tools))
	return b.Total, b.Exact
}

// messagesForTokenizer 把请求消息转成 tokenizer 的输入形态。
//
// 多模态块必须一并带过去——图片/音频/文件有各自的 token 规则。
func messagesForTokenizer(messages []chatMessage) []tokenizer.Message {
	out := make([]tokenizer.Message, 0, len(messages))
	for _, m := range messages {
		text, media := tokenizer.ContentParts(m.contentValue())
		out = append(out, tokenizer.Message{
			Role:       m.Role,
			Content:    text,
			Name:       m.Name,
			ToolCallID: m.ToolCallID,
			ToolCalls:  m.ToolCalls,
			Media:      media,
		})
	}
	return out
}

// ---------------------------------------------------------------- HTTP

// ServeHTTP 实现 OpenAI / Anthropic 兼容的路由。
func (p *Provider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && (r.URL.Path == "/v1/models" || r.URL.Path == "/models"):
		p.listModels(w)
	case r.Method == http.MethodPost && (r.URL.Path == "/v1/chat/completions" || r.URL.Path == "/chat/completions"):
		p.chatCompletions(w, r)
	case r.Method == http.MethodPost && (r.URL.Path == "/v1/responses" || r.URL.Path == "/responses"):
		p.responses(w, r)
	case r.Method == http.MethodPost && (r.URL.Path == "/v1/messages" || r.URL.Path == "/messages"):
		p.anthropicMessages(w, r)
	case r.Method == http.MethodPost && (r.URL.Path == "/v1/messages/count_tokens" || r.URL.Path == "/messages/count_tokens"):
		p.anthropicCountTokens(w, r)
	default:
		writeError(w, http.StatusNotFound,
			fmt.Sprintf("mock provider: 不支持的路径 %s %s", r.Method, r.URL.Path),
			"invalid_request_error", "", "unknown_path")
	}
}

func (p *Provider) listModels(w http.ResponseWriter) {
	models := []Model{{
		ID:      p.opts.ModelID,
		Object:  "model",
		Created: time.Now().Unix(),
		OwnedBy: "ctxpipe",
	}}
	for _, id := range p.opts.Models {
		models = append(models, Model{
			ID:      id,
			Object:  "model",
			Created: time.Now().Unix(),
			OwnedBy: "ctxpipe",
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"data":   models,
	})
}

// chatCompletions 处理 POST /v1/chat/completions。
func (p *Provider) chatCompletions(w http.ResponseWriter, r *http.Request) {
	body := readBody(r)

	var req chatRequest
	if json.Unmarshal(body, &req) != nil {
		badRequest(w, "请求体不是合法 JSON。", "", "invalid_json")
		return
	}
	// model 是必填参数。真实 API 缺失时报错，不静默填默认值——
	// 静默兜底会掩盖宿主发请求时的真实问题。
	if e := req.validate(r); e != nil {
		writeError(w, statusForError(e), e.Message, e.Type, e.Param, e.Code)
		return
	}
	if e := p.checkAuth(r); e != nil {
		writeError(w, e.Status, e.Message, e.Type, e.Param, e.Code)
		return
	}

	// 这一轮是第几轮
	p.mu.Lock()
	round := p.rounds
	p.rounds++
	p.mu.Unlock()

	msgs := messagesForTokenizer(req.Messages)
	bd := tokenizer.BreakdownOf(msgs, toolsJSONOf(req))

	// 缓存：算前缀、查命中
	explicit := findExplicitBreakpoints(msgs, req.Messages)
	prefixTokens := cachePrefixTokens(req, msgs, explicit)
	cacheKey := cacheKeyFor(req, prefixText(req.Messages))
	cr := p.cache.lookup(cacheKey, prefixTokens, len(explicit) > 0, cacheMinTokens)

	g := p.decideGeneration(req, round)

	// reasoning_effort → 推理内容与推理 token
	reasoningTokens := 0
	if effort := req.effectiveReasoningEffort(); effort != "" && effort != "none" {
		g.Reasoning = p.reasoningFor(effort)
		reasoningTokens, _ = countTokens(g.Reasoning)
	}

	// response_format 决定输出形态
	if g.Text != "" {
		g.Text = formatJSONOutput(req, g.Text)
	}
	// stop 序列截断
	if g.Text != "" {
		if stopped, hit, _ := applyStopSequences(g.Text, req.stopSequences()); hit {
			g.Text = stopped
			g.FinishReason = "stop"
		}
	}
	// max_tokens / max_completion_tokens 截断
	limit := 0
	if req.MaxCompletionTokens != nil {
		limit = *req.MaxCompletionTokens
	} else if req.MaxTokens != nil {
		limit = *req.MaxTokens
	}
	if g.Text != "" && limit > 0 {
		if truncated, hit := applyMaxTokens(g.Text, limit); hit {
			g.Text = truncated
			g.FinishReason = "length"
		}
	}

	// 音频输出
	audioOutTokens := 0
	if req.wantsAudio() {
		g.AudioData = mockAudioBase64()
		audioOutTokens = 100
	}

	completionTokens, _ := countTokens(g.Text)
	if len(g.ToolCalls) > 0 {
		for _, tc := range g.ToolCalls {
			n, _ := countTokens(tc.Function.Arguments)
			completionTokens += n
		}
	}
	completionTokens += reasoningTokens + audioOutTokens

	u := buildUsage(bd, completionTokens, reasoningTokens, cr.CachedTokens, cr.CacheWriteTokens, audioOutTokens)
	id := completionID(req.Model)

	if req.Stream {
		streamChatResponse(w, id, req.Model, req, g, u)
		return
	}
	writeJSON(w, http.StatusOK, buildChatResponse(id, req.Model, req, g, u))
}

// checkAuth 校验 API Key。
func (p *Provider) checkAuth(r *http.Request) *apiError {
	if p.opts.RequireAPIKey == "" {
		return nil
	}
	got := strings.TrimSpace(r.Header.Get("Authorization"))
	got = strings.TrimPrefix(got, "Bearer ")
	if got != p.opts.RequireAPIKey {
		return &apiError{
			Message: "无效的 API key。",
			Type:    "invalid_request_error",
			Param:   "api_key",
			Code:    "invalid_api_key",
			Status:  http.StatusUnauthorized,
		}
	}
	return nil
}

// statusForError 把错误映射到 HTTP 状态码。
func statusForError(e *apiError) int {
	if e.Status != 0 {
		return e.Status
	}
	switch e.Code {
	case "invalid_api_key":
		return http.StatusUnauthorized
	case "model_not_found":
		return http.StatusNotFound
	case "rate_limit_exceeded":
		return http.StatusTooManyRequests
	default:
		return http.StatusBadRequest
	}
}

// reasoningFor 按 effort 生成推理内容。
//
// 不同 effort 产出不同长度的推理——这样宿主能观察到 reasoning_tokens
// 随 effort 变化，而不是恒定值。
func (p *Provider) reasoningFor(effort string) string {
	if p.opts.ReasoningText != "" {
		return p.opts.ReasoningText
	}
	switch effort {
	case "minimal":
		return "简短推理：确认任务。"
	case "low":
		return "推理：识别任务类型，准备调用工具。"
	case "medium":
		return "推理：分析上下文构成，定位需要的信息，准备执行工具调用。"
	case "high":
		return "推理：分析上下文构成，定位需要的信息，考虑多种方案，准备执行工具调用并核对结果。"
	case "xhigh":
		return "推理：分析上下文构成，定位需要的信息，列举候选方案并逐一排除不可行项，准备执行工具调用，随后核对返回结果与预期是否一致。"
	case "max":
		return "推理：分析上下文构成，定位需要的信息，列举候选方案并逐一排除不可行项，考虑边界条件与失败回退路径，准备执行工具调用，随后核对返回结果与预期是否一致，必要时迭代。"
	default:
		return ""
	}
}

// prefixText 拼出用于缓存分桶的前缀文本。
func prefixText(messages []chatMessage) string {
	var sb strings.Builder
	for _, m := range messages {
		sb.WriteString(m.Role)
		sb.WriteByte('\n')
		sb.Write(m.Content)
		sb.WriteByte('\n')
	}
	return sb.String()
}

// ---------------------------------------------------------------- 辅助

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func sseChunk(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "data: {}\n\n"
	}
	return "data: " + string(b) + "\n\n"
}

func completionID(model string) string {
	return fmt.Sprintf("chatcmpl-%s", strings.ReplaceAll(model, "/", "-"))
}

func readBody(r *http.Request) []byte {
	if r.Body == nil {
		return nil
	}
	defer r.Body.Close()
	buf := make([]byte, 0, 4096)
	tmp := make([]byte, 4096)
	for {
		n, err := r.Body.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil {
			break
		}
		if len(buf) > 32*1024*1024 {
			break
		}
	}
	return buf
}

// jsonUnmarshal 是 json.Unmarshal 的薄封装，便于在无 import 冲突处调用。
func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

// randomID 生成一个随机 ID 后缀。
func randomID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "00000000"
	}
	return hex.EncodeToString(b[:])
}
