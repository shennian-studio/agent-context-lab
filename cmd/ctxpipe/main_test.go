package main

import (
	"strings"
	"testing"
)

// TestOpenaiToolStreamFormat 锁定 mock 供应商的 SSE 分块格式。
//
// 回归背景：omp 用 stream:true 请求。早期实现把整段 JSON 直接写进响应体，
// omp 的流式解析器因此丢掉 tool_calls，表现为上下文里 assistant/tool 角色全丢、
// 只剩 user。修复是改成 data: {...}\n\n 分块。
func TestOpenaiToolStreamFormat(t *testing.T) {
	events := openaiToolStream("probe", "call-1", "bash", `{"command":"echo hi"}`)

	if len(events) == 0 {
		t.Fatal("expected at least one SSE event")
	}

	// 每个事件必须是完整的 SSE 帧：data: 行 + 空行结尾。
	for i, ev := range events {
		if !strings.HasPrefix(ev, "data: ") {
			t.Errorf("event %d must start with \"data: \", got %q", i, ev)
		}
		if !strings.HasSuffix(ev, "\n\n") {
			t.Errorf("event %d must end with blank line, got %q", i, ev)
		}
	}

	joined := strings.Join(events, "")

	// tool_calls 必须在 delta 里，且带 index —— 部分客户端靠 index 归并分片。
	if !strings.Contains(joined, `"tool_calls"`) {
		t.Errorf("stream must carry tool_calls delta, got:\n%s", joined)
	}
	if !strings.Contains(joined, `"index":0`) {
		t.Errorf("tool_calls delta must carry index 0, got:\n%s", joined)
	}
	if !strings.Contains(joined, `"finish_reason":"tool_calls"`) {
		t.Errorf("stream must signal finish_reason=tool_calls, got:\n%s", joined)
	}
	if !strings.Contains(joined, "data: [DONE]") {
		t.Errorf("stream must terminate with [DONE], got:\n%s", joined)
	}

	// 整段响应不能是裸 JSON —— 那正是 omp 丢 tool_calls 的原因。
	if strings.HasPrefix(strings.TrimSpace(joined), "{") {
		t.Errorf("stream must not be a bare JSON body, got:\n%s", joined)
	}
}

// TestAnthropicToolStreamFormat 锁定 Anthropic 协议的 SSE 事件序列。
func TestAnthropicToolStreamFormat(t *testing.T) {
	events := anthropicToolStream("probe", "call-1", "bash", `{"command":"echo hi"}`)
	joined := strings.Join(events, "")

	for _, want := range []string{
		"event: message_start",
		"event: content_block_start",
		"event: content_block_delta",
		"event: content_block_stop",
		"event: message_delta",
		"event: message_stop",
		`"type":"tool_use"`,
		`"stop_reason":"tool_use"`,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("anthropic stream missing %q, got:\n%s", want, joined)
		}
	}
}
