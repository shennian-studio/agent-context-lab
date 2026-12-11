package provider

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chentianxiong123/agent-context-lab/internal/tokenizer"
)

// postJSON 发一个 JSON 请求，返回响应。
func postJSON(t *testing.T, url string, body any) (*http.Response, []byte) {
	t.Helper()
	var r io.Reader = strings.NewReader("")
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r = strings.NewReader(string(b))
	}
	resp, err := http.Post(url, "application/json", r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, raw
}

// ---------------------------------------------------------------- 基础

func TestModelsList(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe", Models: []string{"probe-mini"}})
	resp, err := http.Get(srv.URL + "/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var out struct {
		Object string  `json:"object"`
		Data   []Model `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out.Object != "list" {
		t.Errorf("object = %q, want list", out.Object)
	}
	if len(out.Data) != 2 {
		t.Fatalf("models = %d, want 2", len(out.Data))
	}
	if out.Data[0].ID != "probe" || out.Data[1].ID != "probe-mini" {
		t.Errorf("ids = %v", []string{out.Data[0].ID, out.Data[1].ID})
	}
}

func TestChatCompletionBasic(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe", Text: "hello world"})
	resp, raw := postJSON(t, srv.URL+"/v1/chat/completions", map[string]any{
		"model":    "probe",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	})
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d body=%s", resp.StatusCode, raw)
	}
	var out chatCompletion
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out.Object != "chat.completion" {
		t.Errorf("object = %q", out.Object)
	}
	if len(out.Choices) != 1 {
		t.Fatalf("choices = %d", len(out.Choices))
	}
	if out.Choices[0].Message.Content == nil || *out.Choices[0].Message.Content != "hello world" {
		t.Errorf("content = %v", out.Choices[0].Message.Content)
	}
	if out.Choices[0].FinishReason != "stop" {
		t.Errorf("finish_reason = %q", out.Choices[0].FinishReason)
	}
	if out.Usage.PromptTokens <= 0 {
		t.Errorf("prompt_tokens = %d, want > 0", out.Usage.PromptTokens)
	}
	if out.Usage.TotalTokens != out.Usage.PromptTokens+out.Usage.CompletionTokens {
		t.Errorf("total mismatch")
	}
}

// usage 的 details 分项必须存在且自洽。
func TestUsageDetailsPresent(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe", Text: "hello"})
	_, raw := postJSON(t, srv.URL+"/v1/chat/completions", map[string]any{
		"model":    "probe",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	})
	var out chatCompletion
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	d := out.Usage.PromptTokensDetails
	if d == nil {
		t.Fatal("prompt_tokens_details 缺失")
	}
	if d.TextTokens <= 0 {
		t.Errorf("text_tokens = %d, want > 0", d.TextTokens)
	}
	if d.CachedTokens != 0 {
		t.Errorf("cached_tokens = %d, want 0", d.CachedTokens)
	}
	cd := out.Usage.CompletionTokensDetails
	if cd == nil {
		t.Fatal("completion_tokens_details 缺失")
	}
	if cd.TextTokens != out.Usage.CompletionTokens {
		t.Errorf("text_tokens = %d, want %d", cd.TextTokens, out.Usage.CompletionTokens)
	}
}

// ---------------------------------------------------------------- 多模态

// 一张 1024×1024 的 PNG（真 PNG 头），detail=high 应该是 765 token。
// 规则：缩到 2048 内 → 最短边 768 → tile = ceil(1024*1.5/512)=3 → 3×3=9 tiles
// → 170×9+85 = 1615。
// 但 1024 最短边已 ≥768 不缩放，tile = 2×2 = 4 → 170×4+85 = 765。
func TestMultimodalImageTokenAccounting(t *testing.T) {
	png := makePNG(1024, 1024)
	dataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)

	srv := newTestServer(t, Options{ModelID: "probe", Text: "ok"})
	_, raw := postJSON(t, srv.URL+"/v1/chat/completions", map[string]any{
		"model": "probe",
		"messages": []any{map[string]any{
			"role": "user",
			"content": []any{
				map[string]any{"type": "text", "text": "看图"},
				map[string]any{"type": "image_url", "image_url": map[string]any{
					"url": dataURL, "detail": "high",
				}},
			},
		}},
	})
	var out chatCompletion
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	d := out.Usage.PromptTokensDetails
	if d == nil {
		t.Fatal("details 缺失")
	}
	if d.ImageTokens != 765 {
		t.Errorf("image_tokens = %d, want 765", d.ImageTokens)
	}
	if d.TextTokens <= 0 {
		t.Errorf("text_tokens = %d, want > 0", d.TextTokens)
	}
	// details 的分项相加应等于 prompt_tokens
	if d.TextTokens+d.ImageTokens+d.AudioTokens != out.Usage.PromptTokens {
		t.Errorf("details 合计 %d != prompt_tokens %d",
			d.TextTokens+d.ImageTokens+d.AudioTokens, out.Usage.PromptTokens)
	}
}

// detail=low 固定 85 token。
func TestMultimodalImageLowDetail(t *testing.T) {
	png := makePNG(2048, 2048)
	dataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)

	srv := newTestServer(t, Options{ModelID: "probe"})
	_, raw := postJSON(t, srv.URL+"/v1/chat/completions", map[string]any{
		"model": "probe",
		"messages": []any{map[string]any{
			"role": "user",
			"content": []any{
				map[string]any{"type": "image_url", "image_url": map[string]any{
					"url": dataURL, "detail": "low",
				}},
			},
		}},
	})
	var out chatCompletion
	json.Unmarshal(raw, &out)
	if out.Usage.PromptTokensDetails.ImageTokens != 85 {
		t.Errorf("image_tokens = %d, want 85", out.Usage.PromptTokensDetails.ImageTokens)
	}
}

// 远程 URL 拿不到尺寸 → 按 low 计算并标注不精确。
func TestMultimodalRemoteImage(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe"})
	_, raw := postJSON(t, srv.URL+"/v1/chat/completions", map[string]any{
		"model": "probe",
		"messages": []any{map[string]any{
			"role": "user",
			"content": []any{
				map[string]any{"type": "image_url", "image_url": map[string]any{
					"url": "https://example.com/a.png",
				}},
			},
		}},
	})
	var out chatCompletion
	json.Unmarshal(raw, &out)
	if out.Usage.PromptTokensDetails.ImageTokens != 85 {
		t.Errorf("image_tokens = %d, want 85", out.Usage.PromptTokensDetails.ImageTokens)
	}
}

// 音频输入：WAV 能从文件头算精确时长。
func TestMultimodalAudio(t *testing.T) {
	wav := makeWAV(16000, 16000, 1) // 1 秒
	data := base64.StdEncoding.EncodeToString(wav)

	srv := newTestServer(t, Options{ModelID: "probe"})
	_, raw := postJSON(t, srv.URL+"/v1/chat/completions", map[string]any{
		"model": "probe",
		"messages": []any{map[string]any{
			"role": "user",
			"content": []any{
				map[string]any{"type": "input_audio", "input_audio": map[string]any{
					"data": data, "format": "wav",
				}},
			},
		}},
	})
	var out chatCompletion
	json.Unmarshal(raw, &out)
	if out.Usage.PromptTokensDetails.AudioTokens != 100 {
		t.Errorf("audio_tokens = %d, want 100", out.Usage.PromptTokensDetails.AudioTokens)
	}
}

// 文件输入：文本文件按分词计。
func TestMultimodalFile(t *testing.T) {
	content := base64.StdEncoding.EncodeToString([]byte("hello file world"))
	srv := newTestServer(t, Options{ModelID: "probe"})
	_, raw := postJSON(t, srv.URL+"/v1/chat/completions", map[string]any{
		"model": "probe",
		"messages": []any{map[string]any{
			"role": "user",
			"content": []any{
				map[string]any{"type": "file", "file": map[string]any{
					"file_data": content, "filename": "notes.txt",
				}},
			},
		}},
	})
	var out chatCompletion
	json.Unmarshal(raw, &out)
	if out.Usage.PromptTokensDetails.TextTokens <= 0 {
		t.Errorf("text_tokens = %d, want > 0", out.Usage.PromptTokensDetails.TextTokens)
	}
}

// ---------------------------------------------------------------- 缓存

// 第二次相同前缀的请求应当命中缓存。
//
// implicit 模式要求前缀 ≥1024 token（OpenAI 的自动缓存下限），
// 且按 128 token 的增量读写。
func TestPromptCacheHit(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe", Text: "ok"})

	body := map[string]any{
		"model":            "probe",
		"messages":         []any{map[string]any{"role": "user", "content": strings.Repeat("cache me ", 600)}},
		"prompt_cache_key": "k1",
	}

	_, raw1 := postJSON(t, srv.URL+"/v1/chat/completions", body)
	var out1 chatCompletion
	json.Unmarshal(raw1, &out1)

	_, raw2 := postJSON(t, srv.URL+"/v1/chat/completions", body)
	var out2 chatCompletion
	json.Unmarshal(raw2, &out2)

	if out1.Usage.PromptTokens < 1024 {
		t.Fatalf("测试前提不成立：prompt_tokens = %d，应 ≥1024", out1.Usage.PromptTokens)
	}
	if out1.Usage.PromptTokensDetails.CacheWriteTokens == 0 {
		t.Errorf("首次请求应有 cache_write_tokens，实际 0")
	}
	if out2.Usage.PromptTokensDetails.CachedTokens == 0 {
		t.Errorf("第二次请求应有 cached_tokens，实际 0")
	}
	if out2.Usage.PromptTokens != out1.Usage.PromptTokens {
		t.Errorf("缓存不改变 prompt_tokens：%d vs %d", out1.Usage.PromptTokens, out2.Usage.PromptTokens)
	}
	// 缓存量按 128 的整数倍
	if got := out2.Usage.PromptTokensDetails.CachedTokens; got%128 != 0 {
		t.Errorf("cached_tokens = %d，应是 128 的整数倍", got)
	}
}

// 显式缓存断点：content 块上的 prompt_cache_breakpoint。
func TestPromptCacheExplicitBreakpoint(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe", Text: "ok"})

	body := map[string]any{
		"model": "probe",
		"messages": []any{map[string]any{
			"role": "user",
			"content": []any{
				map[string]any{
					"type":                    "text",
					"text":                    strings.Repeat("long prefix ", 100),
					"prompt_cache_breakpoint": map[string]any{"mode": "explicit"},
				},
			},
		}},
		"prompt_cache_key":     "explicit-key",
		"prompt_cache_options": map[string]any{"mode": "explicit", "ttl": "30m"},
	}

	_, raw1 := postJSON(t, srv.URL+"/v1/chat/completions", body)
	var out1 chatCompletion
	json.Unmarshal(raw1, &out1)

	_, raw2 := postJSON(t, srv.URL+"/v1/chat/completions", body)
	var out2 chatCompletion
	json.Unmarshal(raw2, &out2)

	if out1.Usage.PromptTokensDetails.CacheWriteTokens == 0 {
		t.Errorf("首次应有 cache_write_tokens")
	}
	if out2.Usage.PromptTokensDetails.CachedTokens == 0 {
		t.Errorf("第二次应有 cached_tokens")
	}
}

// ---------------------------------------------------------------- 推理

func TestReasoningEffort(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe", Text: "answer"})

	_, raw := postJSON(t, srv.URL+"/v1/chat/completions", map[string]any{
		"model":            "probe",
		"messages":         []any{map[string]any{"role": "user", "content": "hi"}},
		"reasoning_effort": "high",
	})
	var out chatCompletion
	json.Unmarshal(raw, &out)

	if out.Choices[0].Message.ReasoningContent == nil {
		t.Fatal("reasoning_content 缺失")
	}
	if *out.Choices[0].Message.ReasoningContent == "" {
		t.Error("reasoning_content 为空")
	}
	if out.Usage.CompletionTokensDetails.ReasoningTokens <= 0 {
		t.Errorf("reasoning_tokens = %d, want > 0", out.Usage.CompletionTokensDetails.ReasoningTokens)
	}
	// completion_tokens = 文本 + 推理
	if out.Usage.CompletionTokens != out.Usage.CompletionTokensDetails.TextTokens+out.Usage.CompletionTokensDetails.ReasoningTokens {
		t.Errorf("completion_tokens 分项不自洽")
	}
}

// reasoning_effort=none 不产出推理。
func TestReasoningEffortNone(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe", Text: "answer"})
	_, raw := postJSON(t, srv.URL+"/v1/chat/completions", map[string]any{
		"model":            "probe",
		"messages":         []any{map[string]any{"role": "user", "content": "hi"}},
		"reasoning_effort": "none",
	})
	var out chatCompletion
	json.Unmarshal(raw, &out)
	if out.Choices[0].Message.ReasoningContent != nil {
		t.Error("effort=none 不应有 reasoning_content")
	}
	if out.Usage.CompletionTokensDetails.ReasoningTokens != 0 {
		t.Errorf("reasoning_tokens = %d, want 0", out.Usage.CompletionTokensDetails.ReasoningTokens)
	}
}

// ---------------------------------------------------------------- 工具调用

func toolDefJSON(name string) map[string]any {
	return map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        name,
			"description": "a tool",
			"parameters":  map[string]any{"type": "object", "properties": map[string]any{}},
		},
	}
}

// tool_choice=none 不调用工具。
func TestToolChoiceNone(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe", Text: "plain", ToolName: "bash", ToolTurns: 3})
	_, raw := postJSON(t, srv.URL+"/v1/chat/completions", map[string]any{
		"model":       "probe",
		"messages":    []any{map[string]any{"role": "user", "content": "go"}},
		"tools":       []any{toolDefJSON("bash")},
		"tool_choice": "none",
	})
	var out chatCompletion
	json.Unmarshal(raw, &out)
	if len(out.Choices[0].Message.ToolCalls) != 0 {
		t.Errorf("tool_choice=none 不应有 tool_calls")
	}
	if out.Choices[0].FinishReason != "stop" {
		t.Errorf("finish_reason = %q, want stop", out.Choices[0].FinishReason)
	}
}

// tool_choice=required 必须调用工具。
func TestToolChoiceRequired(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe", Text: "plain", ToolName: "bash", ToolTurns: 0})
	_, raw := postJSON(t, srv.URL+"/v1/chat/completions", map[string]any{
		"model":       "probe",
		"messages":    []any{map[string]any{"role": "user", "content": "go"}},
		"tools":       []any{toolDefJSON("bash")},
		"tool_choice": "required",
	})
	var out chatCompletion
	json.Unmarshal(raw, &out)
	if len(out.Choices[0].Message.ToolCalls) != 1 {
		t.Fatalf("tool_calls = %d, want 1", len(out.Choices[0].Message.ToolCalls))
	}
	if out.Choices[0].FinishReason != "tool_calls" {
		t.Errorf("finish_reason = %q, want tool_calls", out.Choices[0].FinishReason)
	}
}

// tool_choice 指定函数 → 只调那个函数。
func TestToolChoiceNamed(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe", Text: "plain", ToolName: "bash", ToolTurns: 3})
	_, raw := postJSON(t, srv.URL+"/v1/chat/completions", map[string]any{
		"model":    "probe",
		"messages": []any{map[string]any{"role": "user", "content": "go"}},
		"tools":    []any{toolDefJSON("bash"), toolDefJSON("read")},
		"tool_choice": map[string]any{
			"type": "function", "function": map[string]any{"name": "read"},
		},
	})
	var out chatCompletion
	json.Unmarshal(raw, &out)
	if len(out.Choices[0].Message.ToolCalls) != 1 {
		t.Fatalf("tool_calls = %d, want 1", len(out.Choices[0].Message.ToolCalls))
	}
	if got := out.Choices[0].Message.ToolCalls[0].Function.Name; got != "read" {
		t.Errorf("调用了 %q, want read", got)
	}
}

// parallel_tool_calls=true 时可以一次返回多个 tool_calls。
func TestParallelToolCalls(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe", Text: "plain", ToolTurns: 0})
	_, raw := postJSON(t, srv.URL+"/v1/chat/completions", map[string]any{
		"model":               "probe",
		"messages":            []any{map[string]any{"role": "user", "content": "go"}},
		"tools":               []any{toolDefJSON("bash"), toolDefJSON("read")},
		"tool_choice":         "required",
		"parallel_tool_calls": true,
	})
	var out chatCompletion
	json.Unmarshal(raw, &out)
	if len(out.Choices[0].Message.ToolCalls) != 2 {
		t.Fatalf("tool_calls = %d, want 2", len(out.Choices[0].Message.ToolCalls))
	}
	if out.Choices[0].Message.ToolCalls[0].Function.Name == out.Choices[0].Message.ToolCalls[1].Function.Name {
		t.Error("两个 tool_call 应该是不同的函数")
	}
}

// parallel_tool_calls=false 时只返回一个。
func TestParallelToolCallsDisabled(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe", Text: "plain", ToolTurns: 0})
	_, raw := postJSON(t, srv.URL+"/v1/chat/completions", map[string]any{
		"model":               "probe",
		"messages":            []any{map[string]any{"role": "user", "content": "go"}},
		"tools":               []any{toolDefJSON("bash"), toolDefJSON("read")},
		"tool_choice":         "required",
		"parallel_tool_calls": false,
	})
	var out chatCompletion
	json.Unmarshal(raw, &out)
	if len(out.Choices[0].Message.ToolCalls) != 1 {
		t.Fatalf("tool_calls = %d, want 1", len(out.Choices[0].Message.ToolCalls))
	}
}

// ---------------------------------------------------------------- 其他参数

// n > 1 返回多个 choice。
func TestMultipleChoices(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe", Text: "x"})
	_, raw := postJSON(t, srv.URL+"/v1/chat/completions", map[string]any{
		"model":    "probe",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"n":        3,
	})
	var out chatCompletion
	json.Unmarshal(raw, &out)
	if len(out.Choices) != 3 {
		t.Fatalf("choices = %d, want 3", len(out.Choices))
	}
	for i, c := range out.Choices {
		if c.Index != i {
			t.Errorf("choice[%d].index = %d", i, c.Index)
		}
	}
}

// logprobs 返回逐 token 的对数概率。
func TestLogprobs(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe", Text: "hello world"})
	_, raw := postJSON(t, srv.URL+"/v1/chat/completions", map[string]any{
		"model":        "probe",
		"messages":     []any{map[string]any{"role": "user", "content": "hi"}},
		"logprobs":     true,
		"top_logprobs": 3,
	})
	var out chatCompletion
	json.Unmarshal(raw, &out)
	lp := out.Choices[0].Logprobs
	if lp == nil {
		t.Fatal("logprobs 缺失")
	}
	if len(lp.Content) == 0 {
		t.Fatal("logprobs.content 为空")
	}
	if len(lp.Content[0].TopLogprobs) != 3 {
		t.Errorf("top_logprobs = %d, want 3", len(lp.Content[0].TopLogprobs))
	}
	if lp.Content[0].Token == "" {
		t.Error("token 为空")
	}
}

// seed 相同 → system_fingerprint 相同。
func TestSeedDeterminism(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe", Text: "x"})
	body := map[string]any{
		"model":    "probe",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"seed":     42,
	}
	_, r1 := postJSON(t, srv.URL+"/v1/chat/completions", body)
	_, r2 := postJSON(t, srv.URL+"/v1/chat/completions", body)
	var o1, o2 chatCompletion
	json.Unmarshal(r1, &o1)
	json.Unmarshal(r2, &o2)
	if o1.SystemFingerprint == "" {
		t.Fatal("system_fingerprint 缺失")
	}
	if o1.SystemFingerprint != o2.SystemFingerprint {
		t.Errorf("同 seed 的 fingerprint 不同：%q vs %q", o1.SystemFingerprint, o2.SystemFingerprint)
	}
}

// response_format=json_object 返回合法 JSON。
func TestResponseFormatJSONObject(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe", Text: "hello"})
	_, raw := postJSON(t, srv.URL+"/v1/chat/completions", map[string]any{
		"model":           "probe",
		"messages":        []any{map[string]any{"role": "user", "content": "hi"}},
		"response_format": map[string]any{"type": "json_object"},
	})
	var out chatCompletion
	json.Unmarshal(raw, &out)
	content := *out.Choices[0].Message.Content
	var v any
	if err := json.Unmarshal([]byte(content), &v); err != nil {
		t.Fatalf("输出不是合法 JSON：%q (%v)", content, err)
	}
}

// response_format=json_schema 返回符合 schema 的对象。
func TestResponseFormatJSONSchema(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe", Text: "hello"})
	_, raw := postJSON(t, srv.URL+"/v1/chat/completions", map[string]any{
		"model":    "probe",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"response_format": map[string]any{
			"type": "json_schema",
			"json_schema": map[string]any{
				"name": "result",
				"schema": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"answer": map[string]any{"type": "string"},
						"score":  map[string]any{"type": "integer"},
					},
					"required": []string{"answer", "score"},
				},
				"strict": true,
			},
		},
	})
	var out chatCompletion
	json.Unmarshal(raw, &out)
	content := *out.Choices[0].Message.Content
	var v map[string]any
	if err := json.Unmarshal([]byte(content), &v); err != nil {
		t.Fatalf("输出不是合法 JSON：%q (%v)", content, err)
	}
	if _, ok := v["answer"]; !ok {
		t.Errorf("缺少 required 字段 answer：%v", v)
	}
	if _, ok := v["score"]; !ok {
		t.Errorf("缺少 required 字段 score：%v", v)
	}
}

// stop 序列截断文本。
func TestStopSequences(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe", Text: "before STOP after"})
	_, raw := postJSON(t, srv.URL+"/v1/chat/completions", map[string]any{
		"model":    "probe",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"stop":     []string{"STOP"},
	})
	var out chatCompletion
	json.Unmarshal(raw, &out)
	if got := *out.Choices[0].Message.Content; got != "before " {
		t.Errorf("content = %q, want %q", got, "before ")
	}
}

// max_completion_tokens 截断并把 finish_reason 设为 length。
func TestMaxCompletionTokens(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe", Text: "one two three four five six seven"})
	_, raw := postJSON(t, srv.URL+"/v1/chat/completions", map[string]any{
		"model":                 "probe",
		"messages":              []any{map[string]any{"role": "user", "content": "hi"}},
		"max_completion_tokens": 2,
	})
	var out chatCompletion
	json.Unmarshal(raw, &out)
	if out.Choices[0].FinishReason != "length" {
		t.Errorf("finish_reason = %q, want length", out.Choices[0].FinishReason)
	}
	n, _ := tokenizer.Count(*out.Choices[0].Message.Content)
	if n > 2 {
		t.Errorf("截断后 %d token, want <= 2", n)
	}
}

// service_tier 回显。
func TestServiceTierEcho(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe"})
	_, raw := postJSON(t, srv.URL+"/v1/chat/completions", map[string]any{
		"model":        "probe",
		"messages":     []any{map[string]any{"role": "user", "content": "hi"}},
		"service_tier": "flex",
	})
	var out chatCompletion
	json.Unmarshal(raw, &out)
	if out.ServiceTier != "flex" {
		t.Errorf("service_tier = %q, want flex", out.ServiceTier)
	}
}

// modalities=["audio"] 返回音频。
func TestAudioModality(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe", Text: "spoken"})
	_, raw := postJSON(t, srv.URL+"/v1/chat/completions", map[string]any{
		"model":      "probe",
		"messages":   []any{map[string]any{"role": "user", "content": "say"}},
		"modalities": []string{"text", "audio"},
		"audio":      map[string]any{"voice": "alloy", "format": "wav"},
	})
	var out chatCompletion
	json.Unmarshal(raw, &out)
	a := out.Choices[0].Message.Audio
	if a == nil {
		t.Fatal("audio 缺失")
	}
	if a.Transcript != "spoken" {
		t.Errorf("transcript = %q", a.Transcript)
	}
	if _, err := base64.StdEncoding.DecodeString(a.Data); err != nil {
		t.Errorf("audio.data 不是合法 base64: %v", err)
	}
	if out.Usage.CompletionTokensDetails.AudioTokens <= 0 {
		t.Error("audio_tokens 应 > 0")
	}
}

// ---------------------------------------------------------------- 错误

func TestErrorMissingModel(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe"})
	resp, raw := postJSON(t, srv.URL+"/v1/chat/completions", map[string]any{
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	})
	if resp.StatusCode != 400 {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
	var e errorEnvelope
	json.Unmarshal(raw, &e)
	if e.Error.Type != "invalid_request_error" {
		t.Errorf("type = %q", e.Error.Type)
	}
	if e.Error.Param != "model" {
		t.Errorf("param = %q, want model", e.Error.Param)
	}
	if e.Error.Message == "" {
		t.Error("message 为空")
	}
}

func TestErrorMissingMessages(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe"})
	resp, raw := postJSON(t, srv.URL+"/v1/chat/completions", map[string]any{"model": "probe"})
	if resp.StatusCode != 400 {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
	var e errorEnvelope
	json.Unmarshal(raw, &e)
	if e.Error.Param != "messages" {
		t.Errorf("param = %q, want messages", e.Error.Param)
	}
}

func TestErrorInvalidRole(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe"})
	resp, _ := postJSON(t, srv.URL+"/v1/chat/completions", map[string]any{
		"model":    "probe",
		"messages": []any{map[string]any{"role": "wizard", "content": "hi"}},
	})
	if resp.StatusCode != 400 {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
}

func TestErrorInvalidTemperature(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe"})
	resp, raw := postJSON(t, srv.URL+"/v1/chat/completions", map[string]any{
		"model":       "probe",
		"messages":    []any{map[string]any{"role": "user", "content": "hi"}},
		"temperature": 5.0,
	})
	if resp.StatusCode != 400 {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
	var e errorEnvelope
	json.Unmarshal(raw, &e)
	if e.Error.Param != "temperature" {
		t.Errorf("param = %q, want temperature", e.Error.Param)
	}
}

func TestErrorTopLogprobsWithoutLogprobs(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe"})
	resp, _ := postJSON(t, srv.URL+"/v1/chat/completions", map[string]any{
		"model":        "probe",
		"messages":     []any{map[string]any{"role": "user", "content": "hi"}},
		"top_logprobs": 5,
	})
	if resp.StatusCode != 400 {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
}

func TestErrorTooManyStops(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe"})
	resp, _ := postJSON(t, srv.URL+"/v1/chat/completions", map[string]any{
		"model":    "probe",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"stop":     []string{"a", "b", "c", "d", "e"},
	})
	if resp.StatusCode != 400 {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
}

func TestErrorToolChoiceUnknownFunction(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe"})
	resp, _ := postJSON(t, srv.URL+"/v1/chat/completions", map[string]any{
		"model":    "probe",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"tools":    []any{toolDefJSON("bash")},
		"tool_choice": map[string]any{
			"type": "function", "function": map[string]any{"name": "nope"},
		},
	})
	if resp.StatusCode != 400 {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
}

func TestErrorInvalidJSON(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe"})
	resp, err := http.Post(srv.URL+"/v1/chat/completions", "application/json", strings.NewReader("{not json"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
}

func TestErrorUnknownPath(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe"})
	resp, err := http.Get(srv.URL + "/v1/nope")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
}

// 非法 API key → 401。
func TestErrorInvalidAPIKey(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe", RequireAPIKey: "secret"})
	req, _ := http.NewRequest("POST", srv.URL+"/v1/chat/completions", strings.NewReader(
		`{"model":"probe","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer wrong")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("status = %d, want 401", resp.StatusCode)
	}
}

// ---------------------------------------------------------------- Responses API

func TestResponsesBasic(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe", Text: "resp answer"})
	_, raw := postJSON(t, srv.URL+"/v1/responses", map[string]any{
		"model": "probe",
		"input": "hello",
	})
	var out responsesResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out.Object != "response" {
		t.Errorf("object = %q", out.Object)
	}
	if out.Status != "completed" {
		t.Errorf("status = %q", out.Status)
	}
	if out.OutputText != "resp answer" {
		t.Errorf("output_text = %q", out.OutputText)
	}
	if out.Usage.InputTokens <= 0 {
		t.Errorf("input_tokens = %d", out.Usage.InputTokens)
	}
	if out.Usage.TotalTokens != out.Usage.InputTokens+out.Usage.OutputTokens {
		t.Error("total_tokens 不自洽")
	}
	if len(out.Output) != 1 || out.Output[0].Type != "message" {
		t.Fatalf("output = %+v", out.Output)
	}
	if out.Output[0].Content[0].Type != "output_text" {
		t.Errorf("content type = %q", out.Output[0].Content[0].Type)
	}
}

// Responses 的多模态输入。
func TestResponsesMultimodal(t *testing.T) {
	png := makePNG(1024, 1024)
	dataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)

	srv := newTestServer(t, Options{ModelID: "probe", Text: "ok"})
	_, raw := postJSON(t, srv.URL+"/v1/responses", map[string]any{
		"model": "probe",
		"input": []any{map[string]any{
			"type": "message", "role": "user",
			"content": []any{
				map[string]any{"type": "input_text", "text": "看图"},
				map[string]any{"type": "input_image", "image_url": dataURL, "detail": "high"},
			},
		}},
	})
	var out responsesResponse
	json.Unmarshal(raw, &out)
	if out.Usage.InputTokens <= 0 {
		t.Errorf("input_tokens = %d", out.Usage.InputTokens)
	}
	// 图片必须占 token：纯文本 "看图" 远小于这个数
	textOnly, _ := tokenizer.Count("看图")
	if out.Usage.InputTokens < textOnly+700 {
		t.Errorf("input_tokens = %d，未体现图片开销", out.Usage.InputTokens)
	}
}

// Responses 的工具调用。
func TestResponsesToolCall(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe", Text: "x", ToolName: "bash", ToolTurns: 3})
	_, raw := postJSON(t, srv.URL+"/v1/responses", map[string]any{
		"model":       "probe",
		"input":       "run it",
		"tools":       []any{toolDefJSON("bash")},
		"tool_choice": "required",
	})
	var out responsesResponse
	json.Unmarshal(raw, &out)
	found := false
	for _, item := range out.Output {
		if item.Type == "function_call" {
			found = true
			if item.Name != "bash" {
				t.Errorf("name = %q, want bash", item.Name)
			}
			if item.CallID == "" {
				t.Error("call_id 缺失")
			}
			if item.Arguments == "" {
				t.Error("arguments 缺失")
			}
		}
	}
	if !found {
		t.Fatal("没有 function_call 输出项")
	}
}

// Responses 的推理项。
func TestResponsesReasoning(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe", Text: "answer"})
	_, raw := postJSON(t, srv.URL+"/v1/responses", map[string]any{
		"model":     "probe",
		"input":     "hi",
		"reasoning": map[string]any{"effort": "high", "summary": "auto"},
	})
	var out responsesResponse
	json.Unmarshal(raw, &out)
	found := false
	for _, item := range out.Output {
		if item.Type == "reasoning" {
			found = true
			if len(item.Summary) == 0 {
				t.Error("reasoning.summary 为空")
			}
			if item.Summary[0].Type != "summary_text" {
				t.Errorf("summary type = %q", item.Summary[0].Type)
			}
		}
	}
	if !found {
		t.Fatal("没有 reasoning 输出项")
	}
	if out.Usage.OutputTokensDetails == nil || out.Usage.OutputTokensDetails.ReasoningTokens <= 0 {
		t.Error("reasoning_tokens 应 > 0")
	}
}

// Responses 的流式事件。
func TestResponsesStreaming(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe", Text: "streamed"})
	resp, err := http.Post(srv.URL+"/v1/responses", "application/json", strings.NewReader(
		`{"model":"probe","input":"hi","stream":true}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	s := string(raw)
	for _, ev := range []string{
		"event: response.created",
		"event: response.in_progress",
		"event: response.output_item.added",
		"event: response.output_text.delta",
		"event: response.output_item.done",
		"event: response.completed",
	} {
		if !strings.Contains(s, ev) {
			t.Errorf("缺少事件 %q", ev)
		}
	}
}

// Responses 缺少 input → 400。
func TestResponsesMissingInput(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe"})
	resp, raw := postJSON(t, srv.URL+"/v1/responses", map[string]any{"model": "probe"})
	if resp.StatusCode != 400 {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
	var e errorEnvelope
	json.Unmarshal(raw, &e)
	if e.Error.Param != "input" {
		t.Errorf("param = %q, want input", e.Error.Param)
	}
}

// ---------------------------------------------------------------- Anthropic API

func TestAnthropicMessagesBasic(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "claude-mock", Text: "hi from claude"})
	_, raw := postJSON(t, srv.URL+"/v1/messages", map[string]any{
		"model":      "claude-mock",
		"max_tokens": 1024,
		"messages":   []any{map[string]any{"role": "user", "content": "hello"}},
	})
	var out anthropicResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out.Type != "message" {
		t.Errorf("type = %q", out.Type)
	}
	if out.Role != "assistant" {
		t.Errorf("role = %q", out.Role)
	}
	if len(out.Content) != 1 || out.Content[0].Type != "text" {
		t.Fatalf("content = %+v", out.Content)
	}
	if out.Content[0].Text != "hi from claude" {
		t.Errorf("text = %q", out.Content[0].Text)
	}
	if out.StopReason != "end_turn" {
		t.Errorf("stop_reason = %q", out.StopReason)
	}
	if out.Usage.InputTokens <= 0 || out.Usage.OutputTokens <= 0 {
		t.Errorf("usage = %+v", out.Usage)
	}
}

// Anthropic 的 system 是独立前缀。
func TestAnthropicSystemPrompt(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "claude-mock", Text: "ok"})
	_, raw := postJSON(t, srv.URL+"/v1/messages", map[string]any{
		"model":      "claude-mock",
		"max_tokens": 100,
		"system":     "you are a helpful assistant",
		"messages":   []any{map[string]any{"role": "user", "content": "hi"}},
	})
	var out anthropicResponse
	json.Unmarshal(raw, &out)
	withoutSystem, _ := tokenizer.Count("you are a helpful assistant")
	if out.Usage.InputTokens < withoutSystem {
		t.Errorf("input_tokens = %d，未计入 system", out.Usage.InputTokens)
	}
}

// Anthropic 的 tool_use 块。
func TestAnthropicToolUse(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "claude-mock", Text: "x", ToolName: "bash", ToolTurns: 3})
	_, raw := postJSON(t, srv.URL+"/v1/messages", map[string]any{
		"model":      "claude-mock",
		"max_tokens": 1024,
		"messages":   []any{map[string]any{"role": "user", "content": "run"}},
		"tools": []any{map[string]any{
			"name":         "bash",
			"description":  "run a command",
			"input_schema": map[string]any{"type": "object", "properties": map[string]any{}},
		}},
		"tool_choice": map[string]any{"type": "any"},
	})
	var out anthropicResponse
	json.Unmarshal(raw, &out)
	if out.StopReason != "tool_use" {
		t.Errorf("stop_reason = %q, want tool_use", out.StopReason)
	}
	if len(out.Content) != 1 || out.Content[0].Type != "tool_use" {
		t.Fatalf("content = %+v", out.Content)
	}
	if out.Content[0].Name != "bash" {
		t.Errorf("name = %q", out.Content[0].Name)
	}
	if out.Content[0].ID == "" {
		t.Error("tool_use.id 缺失")
	}
	if out.Content[0].Input == nil {
		t.Error("tool_use.input 缺失")
	}
}

// Anthropic 的 thinking 块。
func TestAnthropicThinking(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "claude-mock", Text: "answer"})
	_, raw := postJSON(t, srv.URL+"/v1/messages", map[string]any{
		"model":      "claude-mock",
		"max_tokens": 2048,
		"messages":   []any{map[string]any{"role": "user", "content": "think"}},
		"thinking":   map[string]any{"type": "enabled", "budget_tokens": 1024},
	})
	var out anthropicResponse
	json.Unmarshal(raw, &out)
	if len(out.Content) != 2 {
		t.Fatalf("content = %+v", out.Content)
	}
	if out.Content[0].Type != "thinking" {
		t.Errorf("第一个块 type = %q, want thinking", out.Content[0].Type)
	}
	if out.Content[0].Thinking == "" {
		t.Error("thinking 为空")
	}
	if out.Content[0].Signature == "" {
		t.Error("signature 缺失")
	}
}

// Anthropic 的图片输入按 Anthropic 规则算 token。
func TestAnthropicImageInput(t *testing.T) {
	png := makePNG(1000, 1000)
	data := base64.StdEncoding.EncodeToString(png)

	srv := newTestServer(t, Options{ModelID: "claude-mock", Text: "ok"})
	_, raw := postJSON(t, srv.URL+"/v1/messages", map[string]any{
		"model":      "claude-mock",
		"max_tokens": 100,
		"messages": []any{map[string]any{
			"role": "user",
			"content": []any{map[string]any{
				"type": "image",
				"source": map[string]any{
					"type": "base64", "media_type": "image/png", "data": data,
				},
			}},
		}},
	})
	var out anthropicResponse
	json.Unmarshal(raw, &out)
	// Anthropic: ceil(1000/28) × ceil(1000/28) = 36 × 36 = 1296
	if out.Usage.InputTokens < 1296 {
		t.Errorf("input_tokens = %d，未体现图片 token（应 ≥1296）", out.Usage.InputTokens)
	}
}

// Anthropic 的缓存：cache_control 断点。
func TestAnthropicCacheControl(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "claude-mock", Text: "ok"})

	body := map[string]any{
		"model":      "claude-mock",
		"max_tokens": 100,
		"messages": []any{map[string]any{
			"role": "user",
			"content": []any{map[string]any{
				"type":          "text",
				"text":          strings.Repeat("prefix ", 600),
				"cache_control": map[string]any{"type": "ephemeral"},
			}},
		}},
	}

	_, raw1 := postJSON(t, srv.URL+"/v1/messages", body)
	var o1 anthropicResponse
	json.Unmarshal(raw1, &o1)

	_, raw2 := postJSON(t, srv.URL+"/v1/messages", body)
	var o2 anthropicResponse
	json.Unmarshal(raw2, &o2)

	if o1.Usage.CacheCreationInputTokens == 0 {
		t.Errorf("首次应有 cache_creation_input_tokens，实际 %d", o1.Usage.CacheCreationInputTokens)
	}
	if o2.Usage.CacheReadInputTokens == 0 {
		t.Errorf("第二次应有 cache_read_input_tokens，实际 %d", o2.Usage.CacheReadInputTokens)
	}
}

// Anthropic 的错误格式与状态码。
func TestAnthropicErrors(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "claude-mock"})

	// 缺 max_tokens
	resp, raw := postJSON(t, srv.URL+"/v1/messages", map[string]any{
		"model":    "claude-mock",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	})
	if resp.StatusCode != 400 {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
	var e anthropicErrorEnvelope
	json.Unmarshal(raw, &e)
	if e.Type != "error" {
		t.Errorf("type = %q, want error", e.Type)
	}
	if e.Error.Type != "invalid_request_error" {
		t.Errorf("error.type = %q", e.Error.Type)
	}
	if e.Error.Message == "" {
		t.Error("message 为空")
	}
}

// 当前 API 版本（2026-10-21）已移除 temperature/top_p/top_k，传入即 400。
func TestAnthropicCurrentVersionRejectsSamplingParams(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "claude-mock", Text: "ok"})

	for _, field := range []string{"temperature", "top_p", "top_k"} {
		body := map[string]any{
			"model":      "claude-mock",
			"max_tokens": 100,
			"messages":   []any{map[string]any{"role": "user", "content": "hi"}},
			field:        0.5,
		}
		if field == "top_k" {
			body[field] = 5
		}
		req, _ := http.NewRequest("POST", srv.URL+"/v1/messages", strings.NewReader(mustJSON(body)))
		req.Header.Set("anthropic-version", "2026-10-21")
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 400 {
			t.Errorf("%s 在 2026-10-21 下应返回 400，实际 %d：%s", field, resp.StatusCode, raw)
		}
	}
}

// 旧版本（2023-06-01）仍接受 temperature。
func TestAnthropicLegacyVersionAcceptsTemperature(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "claude-mock", Text: "ok"})

	body := map[string]any{
		"model":       "claude-mock",
		"max_tokens":  100,
		"messages":    []any{map[string]any{"role": "user", "content": "hi"}},
		"temperature": 0.7,
	}
	req, _ := http.NewRequest("POST", srv.URL+"/v1/messages", strings.NewReader(mustJSON(body)))
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Errorf("旧版本应接受 temperature，实际 %d：%s", resp.StatusCode, raw)
	}
}

// count_tokens 端点：返回与 usage 一致的输入 token 数。
func TestAnthropicCountTokens(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "claude-mock", Text: "ok"})

	body := map[string]any{
		"model":      "claude-mock",
		"max_tokens": 100,
		"messages":   []any{map[string]any{"role": "user", "content": "hello world"}},
	}
	_, raw := postJSON(t, srv.URL+"/v1/messages/count_tokens", body)
	var out struct {
		InputTokens int `json:"input_tokens"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out.InputTokens <= 0 {
		t.Errorf("input_tokens = %d, want > 0", out.InputTokens)
	}

	// 与实际请求的 input_tokens 一致
	_, raw2 := postJSON(t, srv.URL+"/v1/messages", body)
	var msg anthropicResponse
	json.Unmarshal(raw2, &msg)
	if msg.Usage.InputTokens != out.InputTokens {
		t.Errorf("count_tokens = %d, usage.input_tokens = %d，应一致", out.InputTokens, msg.Usage.InputTokens)
	}
}

// max_tokens=0 只预热缓存：不生成内容。
func TestAnthropicPrewarmCache(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "claude-mock", Text: "should not appear"})

	_, raw := postJSON(t, srv.URL+"/v1/messages", map[string]any{
		"model":      "claude-mock",
		"max_tokens": 0,
		"messages":   []any{map[string]any{"role": "user", "content": strings.Repeat("warm ", 500)}},
	})
	var out anthropicResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Content) != 0 {
		t.Errorf("预热请求不应返回内容，实际 %d 块", len(out.Content))
	}
	if out.StopReason != "max_tokens" {
		t.Errorf("stop_reason = %q, want max_tokens", out.StopReason)
	}
	if out.Usage.OutputTokens != 0 {
		t.Errorf("output_tokens = %d, want 0", out.Usage.OutputTokens)
	}
}

// Anthropic 的流式事件序列。
func TestAnthropicStreaming(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "claude-mock", Text: "streamed"})
	resp, err := http.Post(srv.URL+"/v1/messages", "application/json", strings.NewReader(
		`{"model":"claude-mock","max_tokens":100,"messages":[{"role":"user","content":"hi"}],"stream":true}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	s := string(raw)
	for _, ev := range []string{
		"event: message_start",
		"event: content_block_start",
		"event: content_block_delta",
		"event: content_block_stop",
		"event: message_delta",
		"event: message_stop",
	} {
		if !strings.Contains(s, ev) {
			t.Errorf("缺少事件 %q", ev)
		}
	}
}

// ---------------------------------------------------------------- 工具

// makePNG 生成一张指定尺寸的合法 PNG（只需要头是对的）。
func makePNG(w, h int) []byte {
	buf := make([]byte, 0, 64)
	buf = append(buf, 0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A)
	// IHDR
	buf = append(buf, 0, 0, 0, 13)
	buf = append(buf, 'I', 'H', 'D', 'R')
	buf = append(buf, byte(w>>24), byte(w>>16), byte(w>>8), byte(w))
	buf = append(buf, byte(h>>24), byte(h>>16), byte(h>>8), byte(h))
	buf = append(buf, 8, 6, 0, 0, 0) // bit depth, color type, ...
	buf = append(buf, 0, 0, 0, 0)    // CRC placeholder
	return buf
}

// makeWAV 生成指定采样率的单声道 WAV。
func makeWAV(sampleRate int, samples int, seconds int) []byte {
	dataLen := samples * 2
	buf := make([]byte, 0, 44+dataLen)
	buf = append(buf, "RIFF"...)
	buf = appendUint32(buf, uint32(36+dataLen))
	buf = append(buf, "WAVE"...)
	buf = append(buf, "fmt "...)
	buf = appendUint32(buf, 16)
	buf = appendUint16(buf, 1)
	buf = appendUint16(buf, 1)
	buf = appendUint32(buf, uint32(sampleRate))
	buf = appendUint32(buf, uint32(sampleRate*2))
	buf = appendUint16(buf, 2)
	buf = appendUint16(buf, 16)
	buf = append(buf, "data"...)
	buf = appendUint32(buf, uint32(dataLen))
	buf = append(buf, make([]byte, dataLen)...)
	return buf
}

// 确认测试用的 PNG 真的能被 tokenizer 解析出尺寸。
func TestMakePNGIsParseable(t *testing.T) {
	png := makePNG(1234, 567)
	info := tokenizer.ParseImageURL("data:image/png;base64," + base64.StdEncoding.EncodeToString(png))
	if info.Width != 1234 || info.Height != 567 {
		t.Errorf("parsed = %dx%d, want 1234x567", info.Width, info.Height)
	}
}

// 确认 mock 生成的 WAV 能被解析时长。
func TestMakeWAVIsParseable(t *testing.T) {
	wav := makeWAV(16000, 16000, 1)
	n, exact := tokenizer.AudioTokens(wav, "wav")
	if !exact {
		t.Error("WAV 应当是精确的")
	}
	if n != 100 {
		t.Errorf("tokens = %d, want 100", n)
	}
}

var _ = os.Getenv
var _ = filepath.Join

// mustJSON 把任意值转成 JSON 字符串。
func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// Anthropic 错误体必须带 request_id。
func TestAnthropicErrorHasRequestID(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "claude-mock", Text: "ok"})

	// 缺 max_tokens → 400
	_, raw := postJSON(t, srv.URL+"/v1/messages", map[string]any{
		"model":    "claude-mock",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	})
	var env anthropicErrorEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatal(err)
	}
	if env.Type != "error" {
		t.Errorf("type = %q, want error", env.Type)
	}
	if env.Error.Type != "invalid_request_error" {
		t.Errorf("error.type = %q, want invalid_request_error", env.Error.Type)
	}
	if env.RequestID == "" {
		t.Error("错误体缺 request_id")
	}
}

// tool_choice=required 必须调用工具，不受 mock 自身轮数限制。
func TestToolChoiceRequiredAlwaysCalls(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "probe", Text: "no tool", ToolTurns: 0})

	tools := []any{map[string]any{"type": "function", "function": map[string]any{
		"name": "alpha", "parameters": map[string]any{"type": "object", "properties": map[string]any{}}}}}

	// 连发 5 次，每次都必须有 tool_calls
	for i := range 5 {
		_, raw := postJSON(t, srv.URL+"/v1/chat/completions", map[string]any{
			"model": "probe", "messages": []any{map[string]any{"role": "user", "content": "go"}},
			"tools": tools, "tool_choice": "required",
		})
		var out chatCompletion
		json.Unmarshal(raw, &out)
		if len(out.Choices) == 0 || len(out.Choices[0].Message.ToolCalls) == 0 {
			t.Fatalf("第 %d 次 required 未产出 tool_calls：%s", i+1, raw)
		}
	}
}

// Anthropic 最小可缓存前缀按模型分档。
func TestAnthropicCacheMinimumByModel(t *testing.T) {
	cases := []struct {
		model string
		want  int
	}{
		{"claude-opus-5-5", 512},
		{"claude-sonnet-5-5", 512},
		{"claude-haiku-5-5", 512},
		{"claude-opus-4-8", 1024},
		{"claude-sonnet-4-5", 1024},
		{"claude-opus-4-7", 2048},
		{"claude-haiku-3-5", 2048},
		{"claude-opus-4-5", 4096},
		{"claude-haiku-4-5", 4096},
		{"claude-unknown", 1024},
	}
	for _, c := range cases {
		if got := anthropicCacheMinTokens(c.model); got != c.want {
			t.Errorf("anthropicCacheMinTokens(%q) = %d, want %d", c.model, got, c.want)
		}
	}
}

// 低于模型最小前缀时静默不缓存（不报错、写入量为 0）。
func TestAnthropicCacheBelowMinimum(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "claude-opus-4-5", Text: "ok"})

	// 4096 下限模型：约 200 token 的前缀不该被缓存
	_, raw := postJSON(t, srv.URL+"/v1/messages", map[string]any{
		"model":      "claude-opus-4-5",
		"max_tokens": 100,
		"messages":   []any{map[string]any{"role": "user", "content": strings.Repeat("x ", 200)}},
	})
	var out anthropicResponse
	json.Unmarshal(raw, &out)
	if out.Usage.CacheCreationInputTokens != 0 {
		t.Errorf("低于最小前缀不应写缓存，实际 cache_creation=%d", out.Usage.CacheCreationInputTokens)
	}
}

// 真实客户端的两种 thinking 形态（实测 dsh / claude CLI）：
//
//   - {"type":"enabled"} 不带 budget_tokens
//   - {"type":"adaptive","display":"updates"} —— updates 是 beta 值，
//     官方 SDK 的稳定枚举里没有，但 claude CLI 真在发
//
// mock 比真 API 还严会把客户端挡在门外——请求一 400，这一轮上下文就录不下来。
func TestAnthropicAcceptsRealClientThinkingShapes(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "claude-mock", Text: "ok"})

	cases := []struct {
		name     string
		thinking map[string]any
	}{
		{"enabled without budget_tokens", map[string]any{"type": "enabled"}},
		{"adaptive with updates display", map[string]any{"type": "adaptive", "display": "updates"}},
		{"enabled with valid budget", map[string]any{"type": "enabled", "budget_tokens": 2048}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, raw := postJSON(t, srv.URL+"/v1/messages", map[string]any{
				"model":      "claude-mock",
				"max_tokens": 32000,
				"messages":   []any{map[string]any{"role": "user", "content": "hi"}},
				"thinking":   c.thinking,
			})
			var env anthropicErrorEnvelope
			if json.Unmarshal(raw, &env) == nil && env.Type == "error" {
				t.Fatalf("被拒绝了：%s", env.Error.Message)
			}
			var out anthropicResponse
			if err := json.Unmarshal(raw, &out); err != nil {
				t.Fatal(err)
			}
			if out.Type != "message" {
				t.Errorf("type = %q, want message", out.Type)
			}
		})
	}
}

// thinking.budget_tokens 给了就要校验范围——超了得报错。
func TestAnthropicRejectsBudgetOutOfRange(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "claude-mock", Text: "ok"})

	// 低于 1024
	_, raw := postJSON(t, srv.URL+"/v1/messages", map[string]any{
		"model":      "claude-mock",
		"max_tokens": 32000,
		"messages":   []any{map[string]any{"role": "user", "content": "hi"}},
		"thinking":   map[string]any{"type": "enabled", "budget_tokens": 512},
	})
	var env anthropicErrorEnvelope
	json.Unmarshal(raw, &env)
	if env.Type != "error" {
		t.Errorf("budget_tokens=512 应报错，实际 %s", raw)
	}

	// 不小于 max_tokens
	_, raw = postJSON(t, srv.URL+"/v1/messages", map[string]any{
		"model":      "claude-mock",
		"max_tokens": 2048,
		"messages":   []any{map[string]any{"role": "user", "content": "hi"}},
		"thinking":   map[string]any{"type": "enabled", "budget_tokens": 4096},
	})
	json.Unmarshal(raw, &env)
	if env.Type != "error" {
		t.Errorf("budget_tokens >= max_tokens 应报错，实际 %s", raw)
	}
}

// 思考 token 不能超过 budget_tokens。
func TestAnthropicThinkingRespectsBudget(t *testing.T) {
	srv := newTestServer(t, Options{ModelID: "claude-mock", Text: "ok"})

	_, raw := postJSON(t, srv.URL+"/v1/messages", map[string]any{
		"model":      "claude-mock",
		"max_tokens": 32000,
		"messages":   []any{map[string]any{"role": "user", "content": "hi"}},
		"thinking":   map[string]any{"type": "enabled", "budget_tokens": 1024},
	})
	var out anthropicResponse
	json.Unmarshal(raw, &out)
	if out.Usage.OutputTokensDetails == nil {
		t.Fatal("缺 output_tokens_details")
	}
	if out.Usage.OutputTokensDetails.ThinkingTokens > 1024 {
		t.Errorf("thinking_tokens = %d，超出 budget_tokens=1024",
			out.Usage.OutputTokensDetails.ThinkingTokens)
	}
}
