// Package provider 实现一个 OpenAI 兼容的 mock 模型服务。
//
// 定位：它扮演**真正的上游供应商**，不是「返回假字符串的假端点」。
// agent 宿主把 baseURL 指向它，就得到一次完整的模型服务交互：
//
//   - GET  /v1/models            模型列表
//   - POST /v1/chat/completions  对话补全（非流式 / 流式 / tool_calls）
//
// 关键点：**usage 里的 token 数是真的**。用 OpenAI 官方的 cl100k_base BPE
// 分词器按 chat 模板规则计算，不是硬编码的 0。这样录制到的响应里
// prompt_tokens / completion_tokens 才是可用的精确值。
//
// 无需网络：BPE 词表内嵌在依赖里。
package provider

import (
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
}

// Provider 是 mock 模型服务。
type Provider struct {
	opts Options

	mu     sync.Mutex
	rounds int
}

// New 创建 mock 模型服务。
func New(opts Options) *Provider {
	if opts.ModelID == "" {
		opts.ModelID = "ctxpipe-mock"
	}
	if opts.Text == "" {
		opts.Text = "[ctxpipe] 收到"
	}
	return &Provider{opts: opts}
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
	msgs := make([]tokenizer.Message, 0, len(req.Messages))
	for _, m := range req.Messages {
		msgs = append(msgs, tokenizer.Message{
			Role:       m.Role,
			Content:    m.contentText(),
			Name:       m.Name,
			ToolCallID: m.ToolCallID,
			ToolCalls:  m.ToolCalls,
		})
	}
	toolsJSON := ""
	if len(req.Tools) > 0 {
		b, _ := json.Marshal(req.Tools)
		toolsJSON = string(b)
	}
	return tokenizer.PromptTokens(msgs, toolsJSON)
}

// ---------------------------------------------------------------- 请求模型

type chatRequest struct {
	Model         string            `json:"model"`
	Messages      []chatMessage     `json:"messages"`
	Tools         []json.RawMessage `json:"tools"`
	Stream        bool              `json:"stream"`
	StreamOptions *struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options"`
}

type chatMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	Name       string          `json:"name"`
	ToolCallID string          `json:"tool_call_id"`
	ToolCalls  json.RawMessage `json:"tool_calls"`
}

// contentText 提取消息的可分词文本。口径与 wire 分析器共用 tokenizer.ContentText。
func (m chatMessage) contentText() string {
	if len(m.Content) == 0 {
		return ""
	}
	var v any
	if json.Unmarshal(m.Content, &v) != nil {
		return ""
	}
	return tokenizer.ContentText(v)
}

type usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// ---------------------------------------------------------------- HTTP

// ServeHTTP 实现 OpenAI 兼容的路由。
func (p *Provider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && (r.URL.Path == "/v1/models" || r.URL.Path == "/models"):
		p.listModels(w)
	case r.Method == http.MethodPost && (r.URL.Path == "/v1/chat/completions" || r.URL.Path == "/chat/completions"):
		p.chatCompletions(w, r)
	default:
		writeJSON(w, http.StatusNotFound, map[string]any{
			"error": map[string]any{
				"message": fmt.Sprintf("mock provider: 不支持的路径 %s %s", r.Method, r.URL.Path),
				"type":    "invalid_request_error",
				"code":    "unknown_path",
			},
		})
	}
}

func (p *Provider) listModels(w http.ResponseWriter) {
	writeJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"data": []Model{{
			ID:      p.opts.ModelID,
			Object:  "model",
			Created: time.Now().Unix(),
			OwnedBy: "ctxpipe",
		}},
	})
}

func (p *Provider) chatCompletions(w http.ResponseWriter, r *http.Request) {
	body := readBody(r)

	var req chatRequest
	if json.Unmarshal(body, &req) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": map[string]any{
				"message": "mock provider: 请求体不是合法 JSON",
				"type":    "invalid_request_error",
			},
		})
		return
	}
	if req.Model == "" {
		req.Model = p.opts.ModelID
	}

	promptTokens, exact := PromptTokens(body)

	// 决定这一轮是返回 tool_call 还是纯文本
	p.mu.Lock()
	round := p.rounds
	p.rounds++
	toolRound := p.opts.ToolName != "" && round < p.opts.ToolTurns
	p.mu.Unlock()

	if toolRound {
		p.serveToolCall(w, req, round, promptTokens, exact)
		return
	}
	p.serveText(w, req, promptTokens, exact)
}

func (p *Provider) serveText(w http.ResponseWriter, req chatRequest, promptTokens int, exact bool) {
	text := p.opts.Text
	completionTokens, _ := countTokens(text)
	usage := usage{
		PromptTokens:     promptTokens,
		CompletionTokens: completionTokens,
		TotalTokens:      promptTokens + completionTokens,
	}
	id := completionID(req.Model)

	if req.Stream {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)

		write := func(s string) {
			fmt.Fprint(w, s)
			if flusher != nil {
				flusher.Flush()
			}
		}

		created := time.Now().Unix()
		write(sseChunk(map[string]any{
			"id": id, "object": "chat.completion.chunk", "created": created, "model": req.Model,
			"choices": []any{map[string]any{
				"index": 0, "delta": map[string]any{"role": "assistant", "content": ""}, "finish_reason": nil,
			}},
		}))
		write(sseChunk(map[string]any{
			"id": id, "object": "chat.completion.chunk", "created": created, "model": req.Model,
			"choices": []any{map[string]any{
				"index": 0, "delta": map[string]any{"content": text}, "finish_reason": nil,
			}},
		}))
		write(sseChunk(map[string]any{
			"id": id, "object": "chat.completion.chunk", "created": created, "model": req.Model,
			"choices": []any{map[string]any{
				"index": 0, "delta": map[string]any{}, "finish_reason": "stop",
			}},
		}))
		// usage chunk：mock 总是带上，这样录制到的响应里就有精确 token。
		write(sseChunk(map[string]any{
			"id": id, "object": "chat.completion.chunk", "created": created, "model": req.Model,
			"choices": []any{},
			"usage":   usage,
		}))
		write("data: [DONE]\n\n")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"id": id, "object": "chat.completion", "created": time.Now().Unix(), "model": req.Model,
		"choices": []any{map[string]any{
			"index":         0,
			"message":       map[string]any{"role": "assistant", "content": text},
			"finish_reason": "stop",
		}},
		"usage": usage,
	})
}

func (p *Provider) serveToolCall(w http.ResponseWriter, req chatRequest, round, promptTokens int, exact bool) {
	toolName := p.opts.ToolName
	toolArgs := `{"command":"echo round-1"}`
	if p.opts.ToolArgs != nil {
		toolArgs = p.opts.ToolArgs(round)
	}
	toolID := fmt.Sprintf("ctxpipe-tool-%d", round+1)

	completionTokens, _ := countTokens(toolArgs)
	usage := usage{
		PromptTokens:     promptTokens,
		CompletionTokens: completionTokens,
		TotalTokens:      promptTokens + completionTokens,
	}
	id := completionID(req.Model)

	toolCalls := []any{map[string]any{
		"index": 0,
		"id":    toolID,
		"type":  "function",
		"function": map[string]any{
			"name":      toolName,
			"arguments": toolArgs,
		},
	}}

	if req.Stream {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		write := func(s string) {
			fmt.Fprint(w, s)
			if flusher != nil {
				flusher.Flush()
			}
		}
		created := time.Now().Unix()

		write(sseChunk(map[string]any{
			"id": id, "object": "chat.completion.chunk", "created": created, "model": req.Model,
			"choices": []any{map[string]any{
				"index": 0, "delta": map[string]any{"role": "assistant", "content": nil}, "finish_reason": nil,
			}},
		}))
		write(sseChunk(map[string]any{
			"id": id, "object": "chat.completion.chunk", "created": created, "model": req.Model,
			"choices": []any{map[string]any{
				"index": 0, "delta": map[string]any{"tool_calls": toolCalls}, "finish_reason": nil,
			}},
		}))
		write(sseChunk(map[string]any{
			"id": id, "object": "chat.completion.chunk", "created": created, "model": req.Model,
			"choices": []any{map[string]any{
				"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls",
			}},
		}))
		write(sseChunk(map[string]any{
			"id": id, "object": "chat.completion.chunk", "created": created, "model": req.Model,
			"choices": []any{},
			"usage":   usage,
		}))
		write("data: [DONE]\n\n")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"id": id, "object": "chat.completion", "created": time.Now().Unix(), "model": req.Model,
		"choices": []any{map[string]any{
			"index": 0,
			"message": map[string]any{
				"role": "assistant", "content": nil, "tool_calls": toolCalls,
			},
			"finish_reason": "tool_calls",
		}},
		"usage": usage,
	})
}

// ---------------------------------------------------------------- 辅助

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func sseChunk(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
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
	}
	return buf
}
