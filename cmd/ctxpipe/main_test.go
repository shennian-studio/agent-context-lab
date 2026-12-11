package main

import (
	"strings"
	"testing"
)

// 协议识别必须可靠——分析器按 protocol 分派到不同的切分与分词口径，
// 认错协议就会用错口径，token 复算直接偏掉。
func TestInspectProtocol(t *testing.T) {
	cases := []struct {
		name     string
		path     string
		body     string
		wantProt string
		wantMsg  int
		wantTool int
	}{
		{
			name:     "chat completions",
			path:     "/v1/chat/completions",
			body:     `{"model":"gpt","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"bash"}}]}`,
			wantProt: "openai",
			wantMsg:  1,
			wantTool: 1,
		},
		{
			name:     "anthropic messages",
			path:     "/v1/messages",
			body:     `{"model":"claude","max_tokens":100,"system":"s","messages":[{"role":"user","content":"hi"}]}`,
			wantProt: "anthropic",
			wantMsg:  1,
		},
		{
			name:     "anthropic count_tokens",
			path:     "/v1/messages/count_tokens",
			body:     `{"model":"claude","messages":[{"role":"user","content":"hi"}]}`,
			wantProt: "anthropic",
			wantMsg:  1,
		},
		{
			name:     "responses with input items",
			path:     "/v1/responses",
			body:     `{"model":"gpt","instructions":"be nice","input":[{"type":"message","role":"user","content":"hi"}],"tools":[{"type":"function","name":"bash"}]}`,
			wantProt: "responses",
			wantMsg:  1,
			wantTool: 1,
		},
		{
			// body 里没有任何能区分 Responses 的特征——只能靠路径。
			name:     "responses with plain string input",
			path:     "/v1/responses",
			body:     `{"model":"gpt","input":"hello"}`,
			wantProt: "responses",
		},
		{
			name:     "anthropic detected by path only",
			path:     "/v1/messages",
			body:     `{"model":"claude","messages":[{"role":"user","content":"hi"}]}`,
			wantProt: "anthropic",
			wantMsg:  1,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			prot, model, _, nMsg, nTools := inspect(c.path, []byte(c.body))
			if prot != c.wantProt {
				t.Errorf("protocol = %q, want %q", prot, c.wantProt)
			}
			if model == "" {
				t.Error("model 为空")
			}
			if nMsg != c.wantMsg {
				t.Errorf("nMsg = %d, want %d", nMsg, c.wantMsg)
			}
			if nTools != c.wantTool {
				t.Errorf("nTools = %d, want %d", nTools, c.wantTool)
			}
		})
	}
}

// 流式标记要从 body 里读出来。
func TestInspectStreamFlag(t *testing.T) {
	_, _, stream, _, _ := inspect("/v1/chat/completions", []byte(`{"model":"gpt","stream":true}`))
	if !stream {
		t.Error("stream 应为 true")
	}
}

// body 不是合法 JSON 时不能崩——按路径给协议。
func TestInspectInvalidBody(t *testing.T) {
	prot, _, _, _, _ := inspect("/v1/responses", []byte("not json"))
	if prot != "responses" {
		t.Errorf("protocol = %q, want responses", prot)
	}
}

// 路径末尾带斜杠也要认出来。
func TestProtocolOfPathVariants(t *testing.T) {
	cases := map[string]string{
		"/v1/messages":              "anthropic",
		"/v1/messages/count_tokens": "anthropic",
		"/messages":                 "anthropic",
		"/v1/responses":             "responses",
		"/responses":                "responses",
		"/v1/chat/completions":      "openai",
		"/chat/completions":         "openai",
		"/v1/models":                "unknown",
	}
	for path, want := range cases {
		if got := protocolOfPath(path); got != want {
			t.Errorf("protocolOfPath(%q) = %q, want %q", path, got, want)
		}
	}
}

// 未知路径不该硬猜成某个协议。
func TestProtocolOfPathUnknown(t *testing.T) {
	got := protocolOfPath("/some/other/path")
	if got != "unknown" {
		t.Errorf("protocolOfPath = %q, want unknown", got)
	}
	if strings.Contains(got, "openai") {
		t.Error("未知路径不应猜成 openai")
	}
}
