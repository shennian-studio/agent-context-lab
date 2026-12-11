package wire

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/chentianxiong123/agent-context-lab/internal/provider"
	"github.com/chentianxiong123/agent-context-lab/internal/redact"
)

// parityFixture 覆盖分析器要处理的全部消息形态：
// 字符串 content、多模态数组 content、assistant 的 tool_calls、tool 结果、工具定义。
const parityFixture = `{
  "model": "probe",
  "stream": true,
  "messages": [
    {"role": "system", "content": "you are a careful assistant"},
    {"role": "user", "content": [{"type": "text", "text": "first part"}, {"type": "text", "text": "second part"}]},
    {"role": "assistant", "content": "", "tool_calls": [
      {"id": "call_1", "type": "function", "function": {"name": "bash", "arguments": "{\"command\":\"echo hi\"}"}}
    ]},
    {"role": "tool", "tool_call_id": "call_1", "content": "hi\n"},
    {"role": "assistant", "content": "done"},
    {"role": "user", "content": "thanks"}
  ],
  "tools": [
    {"type": "function", "function": {"name": "bash", "description": "run a shell command",
      "parameters": {"type": "object", "properties": {"command": {"type": "string"}}}}}
  ]
}`

// TestLayoutTokensMatchProvider 锁定不变量：
// **分析器独立复算的 prompt token 必须等于 mock 供应商上报的 prompt token。**
//
// 这条不变量一旦成立，说明：
//   - 分析器的 chat 模板算法与供应商一致
//   - 录制到磁盘的请求体没有被脱敏扰动字节
//   - 工具定义的 JSON 字节序在两边保持一致
//
// 任何一处退化都会让 diff ≠ 0。
func TestLayoutTokensMatchProvider(t *testing.T) {
	c := Capture{Request: json.RawMessage(parityFixture)}

	upstream, ok := provider.PromptTokens(c.Request)
	if !ok {
		t.Fatal("tokenizer unavailable")
	}
	ours := layoutTokensOf(c)

	if ours != upstream {
		t.Errorf("layout tokens = %d, provider = %d, want equal (diff %d)",
			ours, upstream, ours-upstream)
	}
	if upstream <= 0 {
		t.Errorf("prompt tokens = %d, want > 0", upstream)
	}
}

// TestComponentTokensBelowLayout 锁定两套口径的关系：
// 内容口径（成分相加）必然不超过模板口径——模板口径多出每条消息的固定开销
// 与 tool_calls 的包装结构。
func TestComponentTokensBelowLayout(t *testing.T) {
	c := Capture{Request: json.RawMessage(parityFixture)}
	comp, _, _, _ := analyze(c)

	compTokens := 0
	for _, x := range comp {
		compTokens += x.Tokens
	}
	layout := layoutTokensOf(c)

	if compTokens > layout {
		t.Errorf("component tokens (%d) must not exceed layout tokens (%d)", compTokens, layout)
	}
	if compTokens == layout {
		t.Log("template overhead is zero for this fixture — acceptable")
	}
}

// TestRedactionPreservesBytes 锁定脱敏的关键性质：
// 非密钥内容的字节必须原样保留，否则分析出的 token 会偏离上游真值。
func TestRedactionPreservesBytes(t *testing.T) {
	body := []byte(`{"model":"probe","api_key":"sk-secret-value","messages":[{"role":"user","content":"hello"}]}`)
	redacted := redact.Body(body)

	if containsSecret(redacted, "sk-secret-value") {
		t.Fatalf("secret leaked: %s", redacted)
	}
	if !containsSecret(redacted, "hello") {
		t.Errorf("non-secret content must survive redaction: %s", redacted)
	}
	// 键顺序必须保持
	if idx(redacted, `"model"`) > idx(redacted, `"api_key"`) {
		t.Errorf("key order must be preserved: %s", redacted)
	}
}

func containsSecret(haystack []byte, needle string) bool {
	return bytes.Contains(haystack, []byte(needle))
}

func idx(haystack []byte, needle string) int {
	return bytes.Index(haystack, []byte(needle))
}
