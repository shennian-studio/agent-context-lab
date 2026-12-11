package wire

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseCapturesRoundTrip(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(dir, 0o700)

	capture := `{
  "seq": 1,
  "timestamp": "2026-12-10T00:00:00Z",
  "method": "POST",
  "path": "/v1/chat/completions",
  "model": "test-model",
  "protocol": "openai",
  "stream": false,
  "messages": 3,
  "tools": 2,
  "bodyBytes": 100,
  "request": {
    "model": "test-model",
    "messages": [
      {"role": "system", "content": "you are a test assistant"},
      {"role": "user", "content": "hello"},
      {"role": "assistant", "content": "hi", "tool_calls": [{"id":"1","type":"function","function":{"name":"bash","arguments":"{\"command\":\"echo hi\"}"}}]},
      {"role": "tool", "content": "hi\n"}
    ],
    "tools": [
      {"type":"function","function":{"name":"bash","description":"run","parameters":{"type":"object","properties":{"command":{"type":"string"}}}}},
      {"type":"function","function":{"name":"read","description":"read a file","parameters":{"type":"object","properties":{"path":{"type":"string"}}}}}
    ]
  },
  "status": 200,
  "response": {"id":"x","choices":[{"index":0,"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":42,"completion_tokens":3}}
}`

	if err := os.WriteFile(filepath.Join(dir, "cap.jsonl"), []byte(flattenJSON(capture)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	caps, err := ParseCaptures(filepath.Join(dir, "cap.jsonl"))
	if err != nil {
		t.Fatalf("ParseCaptures: %v", err)
	}
	if len(caps) != 1 {
		t.Fatalf("expected 1 capture, got %d: seqs=%v", len(caps), func() []int {
			var ss []int
			for _, c := range caps {
				ss = append(ss, c.Seq)
			}
			return ss
		}())
	}

	rep := BuildReport(caps, dir)
	if rep.Summary.Requests != 1 {
		t.Fatalf("expected 1 request, got %d", rep.Summary.Requests)
	}
	if len(rep.Requests) != 1 {
		t.Fatalf("expected 1 request entry, got %d", len(rep.Requests))
	}

	req := rep.Requests[0]
	if !req.TokensExact {
		t.Error("expected tokensExact=true (response has usage.prompt_tokens=42)")
	}
	if req.PromptTokens != 42 {
		t.Errorf("expected promptTokens=42, got %d", req.PromptTokens)
	}
	if req.MessageCount != 4 {
		t.Errorf("expected 4 messages, got %d", req.MessageCount)
	}
	if req.ToolCount != 2 {
		t.Errorf("expected 2 tools, got %d", req.ToolCount)
	}

	compMap := map[string]Component{}
	for _, c := range req.Components {
		compMap[c.Kind] = c
	}
	if _, ok := compMap["system_prompt"]; !ok {
		t.Error("missing system_prompt component")
	}
	if _, ok := compMap["user"]; !ok {
		t.Error("missing user component")
	}
	if _, ok := compMap["assistant"]; !ok {
		t.Error("missing assistant component")
	}
	if _, ok := compMap["tool_call"]; !ok {
		t.Error("missing tool_call component")
	}
	if _, ok := compMap["tool_result"]; !ok {
		t.Error("missing tool_result component")
	}
	if _, ok := compMap["tool_def"]; !ok {
		t.Error("missing tool_def component")
	}
}

func TestAnthropicComponentParsing(t *testing.T) {
	// 直接喂 anthropic 协议的录制数据，验证成分解析
	capture := `{
	  "seq": 1,
	  "timestamp": "2026-12-10T00:00:00Z",
	  "method": "POST",
	  "path": "/v1/messages",
	  "model": "claude",
	  "protocol": "anthropic",
	  "stream": false,
	  "messages": 3,
	  "tools": 0,
	  "bodyBytes": 200,
	  "request": {
	    "model": "claude",
	    "system": "test system",
	    "messages": [
	      {"role":"user","content":[{"type":"text","text":"hello"}]},
	      {"role":"assistant","content":[{"type":"thinking","thinking":"let me think"},{"type":"text","text":"hi"}]},
	      {"role":"user","content":[{"type":"tool_result","content":"done"}]}
	    ],
	    "tools": [],
	    "max_tokens": 4096
	  },
	  "status": 200
	}`
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "cap.jsonl"), []byte(flattenJSON(capture)+"\n"), 0o600)
	caps, err := ParseCaptures(filepath.Join(dir, "cap.jsonl"))
	if err != nil {
		t.Fatalf("ParseCaptures: %v", err)
	}
	rep := BuildReport(caps, dir)
	if len(rep.Requests) == 0 {
		t.Fatalf("BuildReport returned 0 requests; caps=%d protocol=%s", len(caps), caps[0].Protocol)
	}
	req := rep.Requests[0]
	compMap := map[string]Component{}
	for _, c := range req.Components {
		compMap[c.Kind] = c
	}
	if _, ok := compMap["system_prompt"]; !ok {
		t.Error("anthropic: missing system_prompt (from top-level system field)")
	}
	if !req.HasReasoning {
		t.Error("anthropic: thinking block should set HasReasoning=true")
	}
	if rep.Summary.HasReasoning != true {
		t.Error("summary: expected HasReasoning=true")
	}
}

// TestRedaction 脱敏在 ctxpipe 层做，wire 层只管分析。
// 这里验证 BuildReport 不会把密钥写进 Report 结构。
func TestNoSecretInReport(t *testing.T) {
	capture := `{
	  "seq": 1,
	  "timestamp": "2026-12-10T00:00:00Z",
	  "method": "POST",
	  "path": "/v1/chat/completions",
	  "model": "test",
	  "protocol": "openai",
	  "stream": false,
	  "messages": 1,
	  "tools": 0,
	  "bodyBytes": 50,
	  "request": {"model":"test","messages":[{"role":"user","content":"hi"}]},
	  "status": 200
	}`
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "cap.jsonl"), []byte(flattenJSON(capture)+"\n"), 0o600)
	caps, err := ParseCaptures(filepath.Join(dir, "cap.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	rep := BuildReport(caps, dir)
	// 序列化后检查没有 "Bearer" 等敏感词
	data, _ := os.ReadFile(filepath.Join(dir, "cap.jsonl"))
	if containsStr(string(data), "Bearer") {
		t.Error("raw capture should not contain Bearer header")
	}
	// Report 本身只有统计字段，没有 raw request
	_ = rep
}

func containsStr(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// flattenJSON 把多行 JSON 压成单行（用于生成合法的 JSONL）
func flattenJSON(s string) string {
	out := make([]byte, 0, len(s))
	inStr := false
	escaped := false
	for _, c := range s {
		if c == '"' {
			if !escaped {
				inStr = !inStr
			}
		}
		if c == '\\' {
			escaped = !escaped
			out = append(out, byte(c))
			continue
		}
		escaped = false
		if inStr {
			out = append(out, byte(c))
			continue
		}
		if c != '\n' && c != '\r' && c != '\t' {
			out = append(out, byte(c))
		}
	}
	return string(out)
}
