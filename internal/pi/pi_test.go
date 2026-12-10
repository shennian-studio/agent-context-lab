package pi

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chentianxiong123/agent-context-lab/internal/report"
)

func writeEntry(t *testing.T, f *os.File, e map[string]any) {
	t.Helper()
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(string(b) + "\n"); err != nil {
		t.Fatal(err)
	}
}

// TestParseKeepsSessionHeader 钉住一个真实踩过的坑：
// pi 的 version 是数字，声明成 string 会让整行 unmarshal 失败，
// 结果 session 头被静默丢掉、上下文路径少一截。
func TestParseKeepsSessionHeader(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	writeEntry(t, f, map[string]any{
		"type": "session", "version": 3, "id": "sess-1",
		"timestamp": "2026-01-01T00:00:00.000Z", "cwd": "/tmp",
	})
	writeEntry(t, f, map[string]any{
		"type": "message", "id": "m1", "parentId": "", "timestamp": "2026-01-01T00:00:01.000Z",
		"message": map[string]any{
			"role":    "assistant",
			"content": json.RawMessage(`[{"type":"text","text":"你好"}]`),
			"usage": map[string]any{"input": 100, "output": 10, "cacheRead": 40,
				"cacheWrite": 0, "reasoning": 5, "totalTokens": 150,
				"cost": map[string]any{"total": 0.001}},
		},
	})

	s, err := Parse(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Entries) != 2 {
		t.Fatalf("解析出 %d 条，期望 2 条（session 头不能被丢掉）", len(s.Entries))
	}
	if s.SessionID() != "sess-1" {
		t.Fatalf("SessionID = %q, 期望 sess-1", s.SessionID())
	}
	if s.CWD() != "/tmp" {
		t.Fatalf("CWD = %q, 期望 /tmp", s.CWD())
	}
}

// TestPromptTotalIncludesCacheRead 钉住 pi 与 omp 最重要的口径差异：
// pi 的 usage.input **不含** cacheRead，prompt = input + cacheRead。
func TestPromptTotalIncludesCacheRead(t *testing.T) {
	u := &Usage{Input: 4820, Output: 100, CacheRead: 228992, TotalTokens: 233912}
	if got := u.PromptTotal(); got != 233812 {
		t.Fatalf("PromptTotal = %d, 期望 233812", got)
	}
}

// TestBuildReport 覆盖：路径回溯、活跃段边界、压缩保留率、
// context_edit 剪枝计数，以及成分表与宿主自记 prompt 的对账。
func TestBuildReport(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	// system 头：工具定义 + 系统提示
	writeEntry(t, f, map[string]any{
		"type": "message", "id": "sys-1", "parentId": "", "timestamp": "2026-01-01T00:00:00.000Z",
		"message": map[string]any{
			"role": "system", "content": "",
			"sections": map[string]any{"preamble": "You are pi.", "tools": "<tools>read bash</tools>"},
			"toolsAdded": []map[string]any{
				{"name": "read", "description": "Read a file from disk."},
				{"name": "bash", "description": "Execute a shell command."},
			},
		},
	})
	// assistant 一轮：带 usage
	writeEntry(t, f, map[string]any{
		"type": "message", "id": "m1", "parentId": "sys-1", "timestamp": "2026-01-01T00:00:01.000Z",
		"message": map[string]any{
			"role":    "assistant",
			"content": json.RawMessage(`[{"type":"thinking","thinking":"想"},{"type":"text","text":"好的"},{"type":"toolCall","id":"tc1","name":"bash","arguments":{"command":"ls"}}]`),
			"usage": map[string]any{"input": 100, "output": 20, "cacheRead": 0,
				"cacheWrite": 0, "reasoning": 8, "totalTokens": 120,
				"cost": map[string]any{"total": 0.002}},
		},
	})
	// toolResult
	writeEntry(t, f, map[string]any{
		"type": "message", "id": "m2", "parentId": "m1", "timestamp": "2026-01-01T00:00:02.000Z",
		"message": map[string]any{
			"role": "toolResult", "toolCallId": "tc1", "toolName": "bash",
			"content": json.RawMessage(`[{"type":"text","text":"file1 file2"}]`),
		},
	})
	// 压缩：firstKept 指向压缩前保留的第一条
	writeEntry(t, f, map[string]any{
		"type": "compaction", "id": "c1", "parentId": "m2", "timestamp": "2026-01-01T00:00:03.000Z",
		"summary":          "压缩摘要内容",
		"firstKeptEntryId": "m2",
		"tokensBefore":     9000,
		"usage":            map[string]any{"input": 300, "output": 10, "cacheRead": 200, "totalTokens": 510},
		"systemMessage": map[string]any{
			"role": "system", "content": "",
			"sections": map[string]any{"preamble": "You are pi.", "tools": "<tools>read bash</tools>"},
		},
	})
	// 压缩后的一轮
	writeEntry(t, f, map[string]any{
		"type": "message", "id": "m3", "parentId": "c1", "timestamp": "2026-01-01T00:00:04.000Z",
		"message": map[string]any{
			"role":    "assistant",
			"content": json.RawMessage(`[{"type":"text","text":"继续"}]`),
			"usage": map[string]any{"input": 60, "output": 5, "cacheRead": 140,
				"cacheWrite": 0, "reasoning": 0, "totalTokens": 205,
				"cost": map[string]any{"total": 0.0005}},
		},
	})
	// 废弃分支：错误消息 + 重试的 user 消息，时间戳早于主线后续
	writeEntry(t, f, map[string]any{
		"type": "message", "id": "e2", "parentId": "m3", "timestamp": "2026-01-01T00:00:04.600Z",
		"message": map[string]any{
			"role": "assistant", "content": json.RawMessage(`[]`),
			"stopReason": "error", "errorMessage": "503 no auth",
			"usage": map[string]any{"input": 888, "output": 0, "cacheRead": 0, "totalTokens": 888},
		},
	})
	writeEntry(t, f, map[string]any{
		"type": "message", "id": "u2", "parentId": "e2", "timestamp": "2026-01-01T00:00:04.700Z",
		"message": map[string]any{"role": "user", "content": json.RawMessage(`[{"type":"text","text":"重试"}]`)},
	})
	// 主流：失败消息 → context_edit 标记 → 后续正常一轮
	writeEntry(t, f, map[string]any{
		"type": "message", "id": "e1", "parentId": "m3", "timestamp": "2026-01-01T00:00:05.000Z",
		"message": map[string]any{
			"role": "assistant", "content": json.RawMessage(`[]`),
			"stopReason": "error", "errorMessage": "429 rate limited",
			"usage": map[string]any{"input": 777, "output": 0, "cacheRead": 0, "totalTokens": 777},
		},
	})
	writeEntry(t, f, map[string]any{
		"type": "context_edit", "id": "ce1", "parentId": "e1", "timestamp": "2026-01-01T00:00:05.100Z",
		"targetId": "e1", "replacement": nil,
	})
	writeEntry(t, f, map[string]any{
		"type": "message", "id": "m4", "parentId": "ce1", "timestamp": "2026-01-01T00:00:06.000Z",
		"message": map[string]any{
			"role":    "assistant",
			"content": json.RawMessage(`[{"type":"text","text":"好了"}]`),
			"usage": map[string]any{"input": 80, "output": 5, "cacheRead": 220,
				"cacheWrite": 0, "reasoning": 0, "totalTokens": 305,
				"cost": map[string]any{"total": 0.0003}},
		},
	})

	s, err := Parse(path)
	if err != nil {
		t.Fatal(err)
	}

	// --- 路径回溯：废弃分支不应进入上下文 ---
	cp := s.ContextPath()
	var ids []string
	for _, e := range cp {
		ids = append(ids, e.ID)
	}
	got := strings.Join(ids, ",")
	if got != "sys-1,m1,m2,c1,m3,e1,ce1,m4" {
		t.Fatalf("上下文路径 = %s, 期望 sys-1,m1,m2,c1,m3,e1,ce1,m4", got)
	}

	r := BuildReport(s)

	// --- 活跃段边界：压缩的 firstKeptEntryId=m2 ---
	if !r.Live.AfterCompaction || r.Live.FirstKeptID != "m2" {
		t.Fatalf("活跃段边界 = %+v, 期望 firstKept=m2", r.Live)
	}

	// --- 压缩保留率 = 压缩后 prompt / tokensBefore ---
	if len(r.Compactions) != 1 {
		t.Fatalf("压缩事件数 = %d, 期望 1", len(r.Compactions))
	}
	c := r.Compactions[0]
	if c.TokensBefore != 9000 || c.TokensAfter != 500 {
		t.Fatalf("压缩 token = %d→%d, 期望 9000→500 (input 300 + cacheRead 200)",
			c.TokensBefore, c.TokensAfter)
	}
	if d := c.Ratio - 500.0/9000.0; d > 1e-9 || d < -1e-9 {
		t.Fatalf("保留率 = %v, 期望 %v", c.Ratio, 500.0/9000.0)
	}

	// --- context_edit 计入剪枝 ---
	if r.Summary.PrunedTotal != 1 {
		t.Fatalf("全路径剪枝数 = %d, 期望 1", r.Summary.PrunedTotal)
	}

	// --- 末轮 prompt = input + cacheRead ---
	last := r.Turns[len(r.Turns)-1]
	if last.PromptTokens != 300 {
		t.Fatalf("末轮 prompt = %d, 期望 300 (input 80 + cacheRead 220)", last.PromptTokens)
	}

	// --- 成分表 token 合计应与宿主自记的 prompt 对得上 ---
	sum := 0
	for _, c := range r.Composition {
		sum += c.Tokens
	}
	// 成分表按字符×比例折算后各自向下取整，K 个成分合计最多偏 K-1
	if d := sum - last.PromptTokens; d > 8 || d < -8 {
		t.Fatalf("成分 token 合计 %d 与 pi 自记 prompt %d 偏差 %d，超出容差", sum, last.PromptTokens, d)
	}

	// --- pi 没有 contextSnapshot，所以非消息部分必须是估算 ---
	var toolDef, sysPrompt int
	for _, c := range r.Composition {
		switch c.Kind {
		case report.KindToolDef:
			toolDef = c.Tokens
		case report.KindSystemPrompt:
			sysPrompt = c.Tokens
		}
	}
	if toolDef <= 0 || sysPrompt <= 0 {
		t.Fatalf("工具定义 / 系统提示估算 = %d / %d, 期望都 > 0", toolDef, sysPrompt)
	}
	if !last.NonMessageEstimated {
		t.Fatal("pi 的非消息部分必须标记为估算")
	}
}
