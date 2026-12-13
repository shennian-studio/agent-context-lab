package wire

import (
	"bytes"
	"encoding/json"
	"testing"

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

// 多模态不变量：带图片/音频/文件的请求，分析器复算也必须与供应商一致。
//
// 图片 token 按 tile 规则算，音频按字节算——两边必须用同一套解析。
// 只要有一边漏算多模态块，diff 就不为 0。
//
// 音频用的是非 WAV 格式（mp3）：按字节估算，exact=false。
// 早先这个 fixture 用的是一个零长度 data 段的 WAV——时长 0、token 0，
// 根本测不出音频是否真被计入。
const multimodalParityFixture = `{
  "model": "probe",
  "stream": false,
  "messages": [
    {"role": "system", "content": "you are a careful assistant"},
    {"role": "user", "content": [
      {"type": "text", "text": "what is in this image?"},
      {"type": "image_url", "image_url": {"url": "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==", "detail": "high"}}
    ]},
    {"role": "user", "content": [
      {"type": "input_audio", "input_audio": {"data": "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8gISIjJCUmJygpKissLS4vMDEyMzQ1Njc4OTo7PD0+P0BBQkNERUZHSElKS0xNTk9QUVJTVFVWV1hZWltcXV5fYGFiY2RlZmdoaWprbG1ub3BxcnN0dXZ3eHl6e3x9fn+AgYKDhIWGh4iJiouMjY6PkJGSk5SVlpeYmZqbnJ2en6ChoqOkpaanqKmqq6ytrq+wsbKztLW2t7i5uru8vb6/wMHCw8TFxsfIycrLzM3Oz9DR0tPU1dbX2Nna29zd3t/g4eLj5OXm5+jp6uvs7e7v8PHy8/T19vf4+fr7/P3+/wABAgMEBQYHCAkKCwwNDg8QERITFBUWFxgZGhscHR4fICEiIyQlJicoKSorLC0uLzAxMjM0NTY3ODk6Ozw9Pj9AQUJDREVGR0hJSktMTU5PUFFSU1RVVldYWVpbXF1eX2BhYmNkZWZnaGlqa2xtbm9wcXJzdHV2d3h5ent8fX5/gIGCg4SFhoeIiYqLjI2Oj5CRkpOUlZaXmJmam5ydnp+goaKjpKWmp6ipqqusra6vsLGys7S1tre4ubq7vL2+v8DBwsPExcbHyMnKy8zNzs/Q0dLT1NXW19jZ2tvc3d7f4OHi4+Tl5ufo6err7O3u7/Dx8vP09fb3+Pn6+/z9/v8AAQIDBAUGBwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyAhIiMkJSYnKCkqKywtLi8wMTIzNDU2Nzg5Ojs8PT4/QEFCQ0RFRkdISUpLTE1OT1BRUlNUVVZXWFlaW1xdXl9gYWJjZGVmZ2hpamtsbW5vcHFyc3R1dnd4eXp7fH1+fw==", "format": "mp3"}}
    ]},
    {"role": "user", "content": [
      {"type": "file", "file": {"file_data": "aGVsbG8gZmlsZSB3b3JsZA==", "filename": "notes.txt"}}
    ]}
  ],
  "tools": []
}`

// Anthropic 协议的不变量：system 独立成一条，工具用 input_schema。
const anthropicParityFixture = `{
  "model": "claude-mock",
  "max_tokens": 1024,
  "system": "you are a careful assistant",
  "messages": [
    {"role": "user", "content": "hello"},
    {"role": "assistant", "content": [{"type": "text", "text": "hi"}]},
    {"role": "user", "content": [{"type": "tool_result", "tool_use_id": "toolu_1", "content": "result text"}]}
  ],
  "tools": [
    {"name": "bash", "description": "run a shell command",
     "input_schema": {"type": "object", "properties": {"command": {"type": "string"}}}}
  ]
}`

// Responses 协议的不变量：input 是项数组，instructions 是顶层字段，
// 工具是扁平结构（name / parameters）。
const responsesParityFixture = `{
  "model": "gpt-mock",
  "instructions": "you are a careful assistant",
  "input": [
    {"type": "message", "role": "user", "content": [{"type": "input_text", "text": "hello"}]},
    {"type": "message", "role": "assistant", "content": [{"type": "output_text", "text": "hi"}]},
    {"type": "function_call", "call_id": "call_1", "name": "bash", "arguments": "{\"command\":\"echo hi\"}"},
    {"type": "function_call_output", "call_id": "call_1", "output": "result text"},
    {"type": "reasoning", "summary": [{"type": "summary_text", "text": "thinking about it"}]}
  ],
  "tools": [
    {"type": "function", "name": "bash", "description": "run a shell command",
     "parameters": {"type": "object", "properties": {"command": {"type": "string"}}}}
  ]
}`

// 扁平工具格式（Anthropic 的 input_schema、Responses 的 parameters）
// 都要能读出工具名与参数体长度。
func TestFlatToolFormatParsing(t *testing.T) {
	anthropic := BuildReport([]Capture{{
		Seq: 1, Model: "claude-mock", Protocol: "anthropic",
		Request: json.RawMessage(anthropicParityFixture),
	}}, "test")
	ts := anthropic.Requests[0].Tools
	if len(ts) != 1 {
		t.Fatalf("anthropic 工具数 = %d, want 1", len(ts))
	}
	if ts[0].Name != "bash" {
		t.Errorf("anthropic 工具名 = %q, want bash", ts[0].Name)
	}
	if ts[0].Params == 0 {
		t.Error("anthropic input_schema 的参数长度应为 0 以外的值")
	}

	responses := BuildReport([]Capture{{
		Seq: 1, Model: "gpt-mock", Protocol: "responses",
		Request: json.RawMessage(responsesParityFixture),
	}}, "test")
	ts2 := responses.Requests[0].Tools
	if len(ts2) != 1 {
		t.Fatalf("responses 工具数 = %d, want 1", len(ts2))
	}
	if ts2[0].Name != "bash" {
		t.Errorf("responses 工具名 = %q, want bash", ts2[0].Name)
	}
	if ts2[0].Params == 0 {
		t.Error("responses parameters 的参数长度应为 0 以外的值")
	}
}

// Responses 流式的 usage 藏在 chunk.response.usage 里——
// 只看顶层 chunk.usage 会把 codex 这类客户端的上游 token 全读成 0。
//
// 这条 fixture 是实测 codex 走 /responses + SSE 的真实响应形态。
const responsesSSEResponse = `data: {"type":"response.created","response":{"id":"resp_1","object":"response","status":"in_progress","output":[]}}

data: {"type":"response.output_item.added","output_index":0,"item":{"type":"message","id":"msg_1","role":"assistant","status":"in_progress","content":[]}}

data: {"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"hi"}

data: {"type":"response.completed","response":{"id":"resp_1","object":"response","status":"completed","model":"mock-probe","output":[{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"hi","annotations":[]}]}],"usage":{"input_tokens":9002,"input_tokens_details":{"cache_write_tokens":8832,"cached_tokens":0},"output_tokens":5,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":9007}}}

data: [DONE]

`

// Responses 的流式响应：上游 token 必须读得出来。
func TestResponsesSSETokenExtraction(t *testing.T) {
	c := Capture{Request: json.RawMessage(responsesParityFixture), Protocol: "responses"}
	// 响应以 JSON 字符串形式落盘
	resp, _ := json.Marshal(responsesSSEResponse)
	c.Response = resp

	pt, ok := promptTokensFromResponse(c.Response)
	if !ok {
		t.Fatal("Responses 流式响应里读不到 prompt token")
	}
	if pt != 9002 {
		t.Errorf("上游 prompt token = %d, want 9002", pt)
	}
}

// 三套 API 的 usage 位置不同，流式与非流式都要能读。
func TestUsageExtractionAcrossProtocols(t *testing.T) {
	cases := []struct {
		name string
		resp string
		// sse 为 true 时响应以 JSON 字符串落盘（SSE 文本），
		// 否则是原始 JSON 字节（非流式响应体）。
		sse  bool
		want int
	}{
		{
			name: "chat completions non-stream",
			resp: `{"usage":{"prompt_tokens":111,"completion_tokens":5,"total_tokens":116}}`,
			want: 111,
		},
		{
			name: "anthropic non-stream",
			resp: `{"usage":{"input_tokens":222,"output_tokens":5}}`,
			want: 222,
		},
		{
			name: "responses non-stream",
			resp: `{"usage":{"input_tokens":333,"output_tokens":5,"total_tokens":338}}`,
			want: 333,
		},
		{
			name: "chat completions stream",
			resp: "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: {\"usage\":{\"prompt_tokens\":444}}\n\ndata: [DONE]\n\n",
			sse:  true,
			want: 444,
		},
		{
			// input_tokens 在 message_start 的 message.usage 里
			name: "anthropic stream",
			resp: "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":555}}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
			sse:  true,
			want: 555,
		},
		{
			// usage 嵌在 response 里——只看顶层就漏
			name: "responses stream",
			resp: "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":666}}}\n\ndata: [DONE]\n\n",
			sse:  true,
			want: 666,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var resp json.RawMessage
			if c.sse {
				// SSE 文本以 JSON 字符串形式落盘
				b, _ := json.Marshal(c.resp)
				resp = b
			} else {
				resp = json.RawMessage(c.resp)
			}
			pt, ok := promptTokensFromResponse(resp)
			if !ok {
				t.Fatalf("读不到 prompt token：%s", c.resp)
			}
			if pt != c.want {
				t.Errorf("prompt token = %d, want %d", pt, c.want)
			}
		})
	}
}
