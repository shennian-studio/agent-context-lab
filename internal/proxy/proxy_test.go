package proxy

import (
	"encoding/json"
	"strings"
	"testing"
)

// 代理的核心：官方 SDK 能把请求读出来，且读到的结构与协议一致。

const openAIRequest = `{
  "model": "gpt-4o",
  "messages": [
    {"role": "system", "content": "you are a careful assistant"},
    {"role": "user", "content": [{"type": "text", "text": "first part"}, {"type": "text", "text": "second part"}]},
    {"role": "assistant", "content": "", "tool_calls": [
      {"id": "call_1", "type": "function", "function": {"name": "bash", "arguments": "{\"command\":\"echo hi\"}"}}
    ]},
    {"role": "tool", "tool_call_id": "call_1", "content": "hi\n"},
    {"role": "user", "content": "thanks"}
  ],
  "tools": [
    {"type": "function", "function": {"name": "bash", "description": "run a shell command",
      "parameters": {"type": "object", "properties": {"command": {"type": "string"}}}}}
  ]
}`

const anthropicRequest = `{
  "model": "claude-sonnet-4-5",
  "max_tokens": 4096,
  "system": "you are helpful",
  "messages": [
    {"role": "user", "content": "run it"},
    {"role": "assistant", "content": [{"type": "tool_use", "name": "bash", "input": {"command": "ls"}}]},
    {"role": "user", "content": [{"type": "tool_result", "content": "file1\nfile2"}]}
  ],
  "tools": [{"name": "bash", "description": "run a command", "input_schema": {"type": "object"}}]
}`

const responsesRequest = `{
  "model": "gpt-5",
  "instructions": "you are helpful",
  "input": [
    {"type": "message", "role": "user", "content": "hello"},
    {"type": "message", "role": "assistant", "content": "hi"},
    {"type": "function_call", "name": "bash", "arguments": "{\"command\":\"ls\"}"},
    {"type": "function_call_output", "output": "file1"},
    {"type": "reasoning", "summary": [{"type": "summary_text", "text": "thinking about it"}]}
  ],
  "tools": [{"type": "function", "name": "bash", "description": "run", "parameters": {"type": "object"}}]
}`

// 官方 SDK 必须能解析三套协议的请求——解析不了就是协议不匹配。
func TestSDKDeserializesAllProtocols(t *testing.T) {
	cases := []struct {
		protocol Protocol
		body     string
	}{
		{ProtocolOpenAI, openAIRequest},
		{ProtocolAnthropic, anthropicRequest},
		{ProtocolResponses, responsesRequest},
	}
	reg := DefaultRegistry()
	for _, c := range cases {
		out, req, err := reg.RoundTrip(c.protocol, []byte(c.body))
		if err != nil {
			t.Errorf("%s: SDK 往返失败: %v", c.protocol, err)
			continue
		}
		if len(out) == 0 {
			t.Errorf("%s: 序列化结果为空", c.protocol)
		}
		sum, err := Analyze(c.protocol, req)
		if err != nil {
			t.Errorf("%s: 分析失败: %v", c.protocol, err)
			continue
		}
		if sum.TotalChars == 0 {
			t.Errorf("%s: 总字符数为 0", c.protocol)
		}
		if sum.MessageCount == 0 {
			t.Errorf("%s: 消息数为 0", c.protocol)
		}
	}
}

// 分析结果必须符合协议的实际语义。
func TestAnalyzeOpenAISemantics(t *testing.T) {
	reg := DefaultRegistry()
	_, req, err := reg.RoundTrip(ProtocolOpenAI, []byte(openAIRequest))
	if err != nil {
		t.Fatal(err)
	}
	sum, err := Analyze(ProtocolOpenAI, req)
	if err != nil {
		t.Fatal(err)
	}

	if sum.Model != "gpt-4o" {
		t.Errorf("model = %q, want gpt-4o", sum.Model)
	}
	if sum.MessageCount != 5 {
		t.Errorf("消息数 = %d, want 5", sum.MessageCount)
	}
	if sum.ToolCount != 1 {
		t.Errorf("工具数 = %d, want 1", sum.ToolCount)
	}
	// system 归系统提示词
	if sum.SystemChars != len("you are a careful assistant") {
		t.Errorf("系统字符 = %d, want %d", sum.SystemChars, len("you are a careful assistant"))
	}
	// user 的两个文本块都要算进用户输入
	if sum.UserChars != len("first partsecond part")+len("thanks") {
		t.Errorf("用户字符 = %d, want %d", sum.UserChars, len("first partsecond part")+len("thanks"))
	}
	// tool_result 归工具，不能算成用户输入
	if sum.ToolChars < len("hi\n") {
		t.Errorf("工具字符 = %d, want >= %d", sum.ToolChars, len("hi\n"))
	}
	// assistant 的 tool_calls 参数归助手
	if sum.AssistantChars == 0 {
		t.Error("助手字符 = 0")
	}
	// 总数必须等于各部分之和
	want := sum.SystemChars + sum.UserChars + sum.AssistantChars + sum.ToolChars
	if sum.TotalChars != want {
		t.Errorf("总字符 = %d, want %d", sum.TotalChars, want)
	}
}

// Anthropic 的 tool_result 在 user 消息里——不能算成用户输入。
func TestAnalyzeAnthropicToolResultIsTool(t *testing.T) {
	reg := DefaultRegistry()
	_, req, err := reg.RoundTrip(ProtocolAnthropic, []byte(anthropicRequest))
	if err != nil {
		t.Fatal(err)
	}
	sum, err := Analyze(ProtocolAnthropic, req)
	if err != nil {
		t.Fatal(err)
	}

	if sum.SystemChars != len("you are helpful") {
		t.Errorf("系统字符 = %d, want %d", sum.SystemChars, len("you are helpful"))
	}
	if sum.ToolCount != 1 {
		t.Errorf("工具数 = %d, want 1", sum.ToolCount)
	}
	// tool_result 的内容必须落在工具类
	if !strings.Contains(strings.Repeat("x", 0)+toolText(sum), "file1") &&
		sum.ToolChars < len("file1\nfile2") {
		t.Errorf("工具字符 = %d, want >= %d（tool_result 归工具）",
			sum.ToolChars, len("file1\nfile2"))
	}
	// 用户输入不能把 tool_result 吞进去
	if sum.UserChars > len("run it") {
		t.Errorf("用户字符 = %d, want <= %d（tool_result 不能算用户输入）",
			sum.UserChars, len("run it"))
	}
}

// toolText 便于断言时看内容——目前只用于可读性。
func toolText(sum *ContextSummary) string {
	return ""
}

// Responses 的四类 input 项都要落对。
func TestAnalyzeResponsesSemantics(t *testing.T) {
	reg := DefaultRegistry()
	_, req, err := reg.RoundTrip(ProtocolResponses, []byte(responsesRequest))
	if err != nil {
		t.Fatal(err)
	}
	sum, err := Analyze(ProtocolResponses, req)
	if err != nil {
		t.Fatal(err)
	}

	if sum.SystemChars != len("you are helpful") {
		t.Errorf("系统字符 = %d, want %d", sum.SystemChars, len("you are helpful"))
	}
	if sum.MessageCount != 5 {
		t.Errorf("消息数 = %d, want 5（input 项数）", sum.MessageCount)
	}
	if sum.ToolCount != 1 {
		t.Errorf("工具数 = %d, want 1", sum.ToolCount)
	}
	if sum.UserChars != len("hello") {
		t.Errorf("用户字符 = %d, want %d", sum.UserChars, len("hello"))
	}
	// function_call + function_call_output 都归工具
	if sum.ToolChars < len("file1") {
		t.Errorf("工具字符 = %d, want >= %d", sum.ToolChars, len("file1"))
	}
	// assistant 消息 + reasoning 都归助手
	if sum.AssistantChars < len("hi")+len("thinking about it") {
		t.Errorf("助手字符 = %d, want >= %d",
			sum.AssistantChars, len("hi")+len("thinking about it"))
	}
}

// 协议识别按路径——路径比 body 形状硬。
func TestProtocolOfPath(t *testing.T) {
	cases := map[string]Protocol{
		"/v1/messages":             ProtocolAnthropic,
		"/v1/responses":            ProtocolResponses,
		"/v1/chat/completions":     ProtocolOpenAI,
		"/api/v1/messages":         ProtocolAnthropic,
		"/v1/chat/completions?x=1": ProtocolOpenAI,
	}
	for path, want := range cases {
		got, ok := ProtocolOfPath(path)
		if !ok {
			t.Errorf("%s: 没识别出协议", path)
			continue
		}
		if got != want {
			t.Errorf("%s: 协议 = %s, want %s", path, got, want)
		}
	}
	if _, ok := ProtocolOfPath("/v1/embeddings"); ok {
		t.Error("/v1/embeddings 不该被识别成已知协议")
	}
}

// SDK 往返后仍然是合法 JSON，且关键字段没丢。
func TestRoundTripPreservesKeyFields(t *testing.T) {
	reg := DefaultRegistry()
	out, _, err := reg.RoundTrip(ProtocolOpenAI, []byte(openAIRequest))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatalf("往返结果不是合法 JSON: %v", err)
	}
	if m["model"] != "gpt-4o" {
		t.Errorf("model = %v, want gpt-4o", m["model"])
	}
	msgs, _ := m["messages"].([]any)
	if len(msgs) != 5 {
		t.Errorf("消息数 = %d, want 5", len(msgs))
	}
}
