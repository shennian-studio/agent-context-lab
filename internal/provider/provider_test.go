package provider

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newTestServer(t *testing.T, opts Options) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(New(opts))
	t.Cleanup(srv.Close)
	return srv
}

// TestListModels 验证 /v1/models 是合法的 OpenAI 模型列表。
func TestListModels(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe"})

	resp, err := http.Get(srv.URL + "/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var out struct {
		Object string `json:"object"`
		Data   []struct {
			ID     string `json:"id"`
			Object string `json:"object"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.Object != "list" {
		t.Errorf("object = %q, want \"list\"", out.Object)
	}
	if len(out.Data) != 1 || out.Data[0].ID != "probe" {
		t.Fatalf("data = %+v, want one model \"probe\"", out.Data)
	}
}

// TestChatCompletionUsageIsReal 验证 usage 里的 token 是真实分词结果，不是 0。
func TestChatCompletionUsageIsReal(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe", Text: "hello world"})

	body := `{"model":"probe","messages":[
		{"role":"system","content":"you are a helpful assistant"},
		{"role":"user","content":"hello world"}],
		"tools":[{"type":"function","function":{"name":"bash","description":"run a shell command",
		"parameters":{"type":"object","properties":{"command":{"type":"string"}}}}}]}`

	resp, err := http.Post(srv.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	var out struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage usage `json:"usage"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}

	if out.Usage.PromptTokens <= 0 {
		t.Errorf("prompt_tokens = %d, want > 0 (real tokenization)", out.Usage.PromptTokens)
	}
	if out.Usage.CompletionTokens <= 0 {
		t.Errorf("completion_tokens = %d, want > 0", out.Usage.CompletionTokens)
	}
	if out.Usage.TotalTokens != out.Usage.PromptTokens+out.Usage.CompletionTokens {
		t.Errorf("total_tokens = %d, want %d",
			out.Usage.TotalTokens, out.Usage.PromptTokens+out.Usage.CompletionTokens)
	}
	if len(out.Choices) != 1 || out.Choices[0].FinishReason != "stop" {
		t.Fatalf("choices = %+v, want one stop choice", out.Choices)
	}
}

// TestPromptTokensGrowsWithContent 验证 mock 上游报的 prompt token
// 随内容增长——
// 这是「真分词」与「硬编码 0」最直接的区别。
//
// mock 上游必须像真上游一样报 usage：分析侧会把它当作唯一的
// token 权威来源，自己不复算。
func TestPromptTokensGrowsWithContent(t *testing.T) {
	shortTokens := usageOf(t, `{"model":"probe","messages":[{"role":"user","content":"hi"}]}`)
	longTokens := usageOf(t, `{"model":"probe","messages":[{"role":"user","content":"`+strings.Repeat("上下文分析 ", 200)+`"}]}`)

	if longTokens <= shortTokens {
		t.Errorf("long prompt (%d tokens) must exceed short (%d tokens)", longTokens, shortTokens)
	}
}

// usageOf 跑一次 mock 上游，取它报的 prompt token。
func usageOf(t *testing.T, body string) int {
	t.Helper()
	srv := newTestServer(t, Options{ModelID: "probe", Text: "ok"})
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	var out struct {
		Usage struct {
			PromptTokens int `json:"prompt_tokens"`
		} `json:"usage"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Usage.PromptTokens <= 0 {
		t.Fatalf("prompt_tokens = %d, want > 0", out.Usage.PromptTokens)
	}
	return out.Usage.PromptTokens
}

// TestStreamingToolCallFormat 锁定流式 tool_call 的 SSE 帧格式。
//
// 回归背景：omp 用 stream:true 请求。早期实现把整段 JSON 直接写进响应体，
// omp 的流式解析器因此丢掉 tool_calls，表现为上下文里 assistant/tool 角色全丢、
// 只剩 user。修复是改成 data: {...}\n\n 分块。
func TestStreamingToolCallFormat(t *testing.T) {
	srv := newTestServer(t, Options{
		ModelID:   "probe",
		ToolName:  "bash",
		ToolTurns: 3,
		ToolArgs:  func(round int) string { return `{"command":"echo hi"}` },
	})

	body := `{"model":"probe","messages":[{"role":"user","content":"run"}],
		"tools":[{"type":"function","function":{"name":"bash","description":"run",
		"parameters":{"type":"object","properties":{"command":{"type":"string"}}}}}],
		"stream":true}`

	resp, err := http.Post(srv.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Errorf("content-type = %q, want text/event-stream", ct)
	}

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)

	// 每个事件必须是完整的 SSE 帧：data: 行 + 空行结尾。
	for _, ev := range strings.Split(strings.TrimSpace(s), "\n\n") {
		if ev == "" {
			continue
		}
		if !strings.HasPrefix(ev, "data: ") {
			t.Errorf("event must start with \"data: \", got %q", ev)
		}
	}

	if !strings.Contains(s, `"tool_calls"`) {
		t.Errorf("stream must carry tool_calls delta, got:\n%s", s)
	}
	if !strings.Contains(s, `"index":0`) {
		t.Errorf("tool_calls delta must carry index 0, got:\n%s", s)
	}
	if !strings.Contains(s, `"finish_reason":"tool_calls"`) {
		t.Errorf("stream must signal finish_reason=tool_calls, got:\n%s", s)
	}
	if !strings.Contains(s, "data: [DONE]") {
		t.Errorf("stream must terminate with [DONE], got:\n%s", s)
	}
	// 整段响应不能是裸 JSON —— 那正是 omp 丢 tool_calls 的原因。
	if strings.HasPrefix(strings.TrimSpace(s), "{") {
		t.Errorf("stream must not be a bare JSON body, got:\n%s", s)
	}
}

// TestStreamingUsageChunk 验证流式响应里带 usage 分块 ——
// wire 分析器要能从 SSE 里读出精确 token。
func TestStreamingUsageChunk(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe", Text: "hello"})

	body := `{"model":"probe","messages":[{"role":"user","content":"hello"}],"stream":true}`
	resp, err := http.Post(srv.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)

	if !strings.Contains(s, `"usage"`) {
		t.Fatalf("stream must carry a usage chunk, got:\n%s", s)
	}
	if !strings.Contains(s, `"prompt_tokens"`) {
		t.Fatalf("usage chunk must carry prompt_tokens, got:\n%s", s)
	}
}

// TestToolCallRoundLimit 验证 tool_call 只在指定的轮数内返回，之后收尾。
func TestToolCallRoundLimit(t *testing.T) {
	srv := newTestServer(t, Options{
		ModelID:   "probe",
		Text:      "done",
		ToolName:  "bash",
		ToolTurns: 2,
		ToolArgs:  func(round int) string { return `{"command":"echo hi"}` },
	})

	for i := range 3 {
		body := `{"model":"probe","messages":[{"role":"user","content":"run"}],
			"tools":[{"type":"function","function":{"name":"bash","description":"run",
			"parameters":{"type":"object","properties":{"command":{"type":"string"}}}}}],
			"stream":false}`

		resp, err := http.Post(srv.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Choices []struct {
				FinishReason string `json:"finish_reason"`
				Message      struct {
					ToolCalls []json.RawMessage `json:"tool_calls"`
				} `json:"message"`
			} `json:"choices"`
		}
		json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()

		wantTool := i < 2
		gotTool := len(out.Choices) > 0 && len(out.Choices[0].Message.ToolCalls) > 0
		if gotTool != wantTool {
			t.Errorf("round %d: tool_call present = %v, want %v", i+1, gotTool, wantTool)
		}
	}
}
