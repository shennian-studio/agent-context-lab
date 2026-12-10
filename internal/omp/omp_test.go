package omp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chentianxiong123/agent-context-lab/internal/report"
)

// 写一条会话条目。
func entry(t *testing.T, f *os.File, e map[string]any) {
	t.Helper()
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(string(b) + "\n"); err != nil {
		t.Fatal(err)
	}
}

func msg(parts string) map[string]any {
	return map[string]any{"role": "assistant", "content": json.RawMessage(parts)}
}

// 构造一份最小会话：主线 A（含压缩） + 旁支 B，
// 验证路径回溯、活跃段边界、成分折算与剪枝计数。
func TestBuildReport(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	// 主线：user -> assistant -> toolCall -> toolResult -> 压缩 -> user -> assistant
	entry(t, f, map[string]any{
		"id": "a1", "parentId": "", "type": "message", "timestamp": "2026-01-01T00:00:00.000Z",
		"message": map[string]any{
			"role": "user", "content": json.RawMessage(`[{"type":"text","text":"你好世界"}]`),
			"usage": map[string]any{"input": 100, "output": 10, "cacheRead": 0, "cacheWrite": 0,
				"totalTokens": 110, "cost": map[string]any{"total": 0.001}},
			"contextSnapshot": map[string]any{"promptTokens": 100, "nonMessageTokens": 30,
				"toolSchemaTokens": 20, "compactionEpoch": 0},
		},
	})
	entry(t, f, map[string]any{
		"id": "a2", "parentId": "a1", "type": "message", "timestamp": "2026-01-01T00:00:01.000Z",
		"message": map[string]any{
			"role":    "assistant",
			"content": json.RawMessage(`[{"type":"thinking","thinking":"想一下"},{"type":"text","text":"好的"},{"type":"toolCall","id":"tc1","name":"bash","arguments":{"command":"ls"}}]`),
			"usage": map[string]any{"input": 200, "output": 20, "cacheRead": 150, "cacheWrite": 0,
				"totalTokens": 220, "cost": map[string]any{"total": 0.002}},
			"contextSnapshot": map[string]any{"promptTokens": 200, "nonMessageTokens": 30,
				"toolSchemaTokens": 20, "compactionEpoch": 0},
		},
	})
	entry(t, f, map[string]any{
		"id": "a3", "parentId": "a2", "type": "message", "timestamp": "2026-01-01T00:00:02.000Z",
		"message": map[string]any{
			"role": "toolResult", "toolCallId": "tc1", "toolName": "bash",
			"content":  json.RawMessage(`[{"type":"text","text":"[shaken ~494 tokens — recover: artifact://1]"}]`),
			"prunedAt": 1796650796219,
		},
	})
	entry(t, f, map[string]any{
		"id": "c1", "parentId": "a3", "type": "compaction", "timestamp": "2026-01-01T00:00:03.000Z",
		"method": "handoff", "summary": "压缩摘要内容", "firstKeptEntryId": "a3",
		"tokensBefore": 500, "tokensAfter": 100,
	})
	entry(t, f, map[string]any{
		"id": "a4", "parentId": "c1", "type": "message", "timestamp": "2026-01-01T00:00:04.000Z",
		"message": map[string]any{
			"role": "user", "content": json.RawMessage(`[{"type":"text","text":"继续"}]`),
			"usage": map[string]any{"input": 120, "output": 5, "cacheRead": 100, "cacheWrite": 0,
				"totalTokens": 125, "cost": map[string]any{"total": 0.0005}},
			"contextSnapshot": map[string]any{"promptTokens": 120, "nonMessageTokens": 30,
				"toolSchemaTokens": 20, "compactionEpoch": 1},
		},
	})
	// 旁支：从 a2 分叉，写完就 abandoned（时间戳早于主线后续）——不应成为当前上下文
	entry(t, f, map[string]any{
		"id": "b1", "parentId": "a2", "type": "message", "timestamp": "2026-01-01T00:00:03.500Z",
		"message": map[string]any{
			"role": "assistant", "content": json.RawMessage(`[{"type":"text","text":"旁支"}]`),
			"usage": map[string]any{"input": 999, "output": 999},
			"contextSnapshot": map[string]any{"promptTokens": 999, "nonMessageTokens": 30,
				"toolSchemaTokens": 20, "compactionEpoch": 0},
		},
	})

	s, err := Parse(path)
	if err != nil {
		t.Fatal(err)
	}

	// --- 路径回溯：旁支是叶子，但活动叶子应是文件中最后一个无子节点的条目 ---
	cp := s.ContextPath()
	var ids []string
	for _, e := range cp {
		ids = append(ids, e.ID)
	}
	got := strings.Join(ids, ",")
	if got != "a1,a2,a3,c1,a4" {
		t.Fatalf("上下文路径 = %s, 期望 a1,a2,a3,c1,a4", got)
	}

	r := BuildReport(s)

	// --- 活跃段边界：压缩后 firstKeptEntryId=a3 ---
	if !r.Live.AfterCompaction {
		t.Fatal("应识别出压缩边界")
	}
	if r.Live.FirstKeptID != "a3" {
		t.Fatalf("firstKeptEntryId = %q, 期望 a3", r.Live.FirstKeptID)
	}

	// --- 剪枝计数：全路径 1 条，活跃段 1 条 ---
	if r.Summary.PrunedTotal != 1 {
		t.Fatalf("全路径剪枝数 = %d, 期望 1", r.Summary.PrunedTotal)
	}
	if r.Summary.PrunedMessages != 1 {
		t.Fatalf("活跃段剪枝数 = %d, 期望 1", r.Summary.PrunedMessages)
	}

	// --- 压缩事件 ---
	if len(r.Compactions) != 1 {
		t.Fatalf("压缩事件数 = %d, 期望 1", len(r.Compactions))
	}
	if r.Compactions[0].TokensBefore != 500 || r.Compactions[0].TokensAfter != 100 {
		t.Fatalf("压缩 token = %d→%d, 期望 500→100",
			r.Compactions[0].TokensBefore, r.Compactions[0].TokensAfter)
	}
	if r.Summary.CompactionEpoch != 1 {
		t.Fatalf("压缩代数 = %d, 期望 1", r.Summary.CompactionEpoch)
	}

	// --- 成分折算必须与 omp 自记的 promptTokens 对得上 ---
	// 活跃段消息：toolResult 文本(52 字符) + 压缩摘要(6 字符) + user "继续"(2 字符)
	// 最后一轮 MessageTokens = 120 - 30 = 90
	var sum int
	for _, c := range r.Composition {
		if c.Exact {
			sum += c.Tokens
			continue
		}
		sum += c.Tokens
	}
	last := r.Turns[len(r.Turns)-1]
	if last.MessageTokens != 90 {
		t.Fatalf("末轮 MessageTokens = %d, 期望 90", last.MessageTokens)
	}
	// 精确项 tool_def(20) + system_prompt(10) 必须原样出现
	var toolDef, sysPrompt int
	for _, c := range r.Composition {
		switch c.Kind {
		case report.KindToolDef:
			toolDef = c.Tokens
		case report.KindSystemPrompt:
			sysPrompt = c.Tokens
		}
	}
	if toolDef != 20 || sysPrompt != 10 {
		t.Fatalf("精确 token 项 = tool_def %d / system %d, 期望 20 / 10", toolDef, sysPrompt)
	}
	// 成分表 token 合计应接近最后一轮的 promptTokens（允许 ±2 的舍入误差）
	if diff := sum - last.PromptTokens; diff > 2 || diff < -2 {
		t.Fatalf("成分 token 合计 %d 与 omp 自记 promptTokens %d 偏差 %d，超出容差", sum, last.PromptTokens, diff)
	}

	// --- 工具聚合 ---
	// 活跃段从 a3 开始，toolCall 在 a2（已被压缩掉），所以活跃段无工具调用；
	// 路径累计里才有 bash×1。
	if len(r.Tools) != 0 {
		t.Fatalf("活跃段工具统计 = %+v, 期望空（toolCall 在压缩前的 a2）", r.Tools)
	}
	if len(r.ToolsHistory) != 1 || r.ToolsHistory[0].Tool != "bash" || r.ToolsHistory[0].Calls != 1 {
		t.Fatalf("路径累计工具统计 = %+v, 期望 bash×1", r.ToolsHistory)
	}

	// --- 压缩摘要必须计入活跃上下文 ---
	var summaryChars int
	for _, c := range r.Composition {
		if c.Kind == report.KindSummary {
			summaryChars = c.Chars
		}
	}
	if summaryChars != len("压缩摘要内容") {
		t.Fatalf("活跃段摘要字符 = %d, 期望 %d", summaryChars, len("压缩摘要内容"))
	}
}
