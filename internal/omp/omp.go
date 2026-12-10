// Package omp 解析 omp 的 agent 会话 JSONL，还原上下文路径并统计构成。
//
// 实测依据（2026-12-10）：
//   - 条目以 id/parentId 构成树，追加顺序不等于上下文顺序
//   - 计量真值来自 message.contextSnapshot 与 message.usage，均由 omp 自身记录
//   - tool_call 以 content part {type:"toolCall"} 存储
//   - content part 类型：text / thinking / toolCall
package omp

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"sort"
	"strings"
	"time"
)

// Entry 是会话 JSONL 的一行。
type Entry struct {
	ID        string          `json:"id"`
	ParentID  string          `json:"parentId"`
	Type      string          `json:"type"`
	Timestamp string          `json:"timestamp"`
	Message   *Message        `json:"message,omitempty"`
	CustomTyp string          `json:"customType,omitempty"`
	Data      json.RawMessage `json:"data,omitempty"`

	Summary        string          `json:"summary,omitempty"`
	ShortSummary   string          `json:"shortSummary,omitempty"`
	FirstKeptEntry string          `json:"firstKeptEntryId,omitempty"`
	TokensBefore   *int            `json:"tokensBefore,omitempty"`
	TokensAfter    *int            `json:"tokensAfter,omitempty"`
	Method         string          `json:"method,omitempty"`
	Details        json.RawMessage `json:"details,omitempty"`
	Runtime        json.RawMessage `json:"runtime,omitempty"`
}

// Message 是 type=="message" 条目的载荷。
type Message struct {
	Role      string          `json:"role"`
	Content   json.RawMessage `json:"content"`
	Usage     *Usage          `json:"usage,omitempty"`
	Snapshot  *Snapshot       `json:"contextSnapshot,omitempty"`
	ToolCall  string          `json:"toolCallId,omitempty"`
	ToolName  string          `json:"toolName,omitempty"`
	IsError   bool            `json:"isError,omitempty"`
	PrunedAt  *int64          `json:"prunedAt,omitempty"`
	Details   json.RawMessage `json:"details,omitempty"`
	Timestamp int64           `json:"timestamp,omitempty"`
}

// Usage 是 omp 记录的计费口径。
type Usage struct {
	Input           int   `json:"input"`
	Output          int   `json:"output"`
	CacheRead       int   `json:"cacheRead"`
	CacheWrite      int   `json:"cacheWrite"`
	TotalTokens     int   `json:"totalTokens"`
	ReasoningTokens int   `json:"reasoningTokens"`
	Cost            *Cost `json:"cost,omitempty"`
}

// Cost 是成本明细，四档价格（hit/miss/write/out 的等价物）。
type Cost struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cacheRead"`
	CacheWrite float64 `json:"cacheWrite"`
	Total      float64 `json:"total"`
}

// Snapshot 是 omp 自记的上下文水位。
type Snapshot struct {
	PromptTokens     int `json:"promptTokens"`
	NonMessageTokens int `json:"nonMessageTokens"`
	ToolSchemaTokens int `json:"toolSchemaTokens"`
	CompactionEpoch  int `json:"compactionEpoch"`
}

// Part 是消息内容的一个部件。
type Part struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	Thinking  string          `json:"thinking,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	ToolCall  string          `json:"toolCallId,omitempty"`
	ToolName  string          `json:"toolName,omitempty"`
}

// Session 是一次会话的解析结果。
type Session struct {
	Path    string
	Entries []Entry
	byID    map[string]*Entry
	order   []string
	// TypeErrors 是「有字段类型不匹配、但其余字段已解出」的条目数。
	TypeErrors int
}

// Parse 读取一个会话 JSONL 文件。
func Parse(path string) (*Session, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	s := &Session{Path: path, byID: map[string]*Entry{}}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<26)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var e Entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			// 字段类型不匹配时，json 仍会解出其他字段——只有语法错误才整行作废。
			// 静默 continue 会把整条会话记录丢掉，所以这里区分处理。
			var typeErr *json.UnmarshalTypeError
			if !errors.As(err, &typeErr) {
				continue
			}
			if e.ID == "" {
				continue
			}
			s.TypeErrors++
		}
		s.Entries = append(s.Entries, e)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	for i := range s.Entries {
		// 无 id 的条目（如 title 侧信道更新）不属于上下文树，跳过
		if s.Entries[i].ID == "" {
			continue
		}
		s.byID[s.Entries[i].ID] = &s.Entries[i]
		s.order = append(s.order, s.Entries[i].ID)
	}
	return s, nil
}

// ContextPath 返回当前上下文对应的条目链（从根到活动叶子）。
//
// omp 支持 fork，一个会话里会出现多条分支。判定规则：
// 活动叶子 = 所有叶子（没有子条目的条目）中「时间戳最新」的那一个；
// 时间戳相同时取文件里最后出现的那个。
//
// 为什么不直接取文件末尾：分叉出去的支线写完就 abandoned，
// 真正的当前上下文是仍在继续追加的那条支线。
func (s *Session) ContextPath() []Entry {
	hasChild := map[string]bool{}
	for i := range s.Entries {
		if p := s.Entries[i].ParentID; p != "" {
			hasChild[p] = true
		}
	}
	leaf := ""
	leafTS := ""
	for i := range s.Entries {
		e := &s.Entries[i]
		if e.ID == "" || hasChild[e.ID] {
			continue
		}
		if leaf == "" || e.Timestamp >= leafTS {
			leaf = e.ID
			leafTS = e.Timestamp
		}
	}
	if leaf == "" && len(s.order) > 0 {
		leaf = s.order[len(s.order)-1]
	}

	var rev []Entry
	seen := map[string]bool{}
	for id := leaf; id != ""; {
		e, ok := s.byID[id]
		if !ok || seen[id] {
			break
		}
		seen[id] = true
		rev = append(rev, *e)
		id = e.ParentID
	}
	out := make([]Entry, len(rev))
	for i := range rev {
		out[i] = rev[len(rev)-1-i]
	}
	return out
}

// Parts 解析消息内容为部件列表。content 可能是字符串或数组。
func (m *Message) Parts() []Part {
	if m == nil || len(m.Content) == 0 {
		return nil
	}
	var s string
	if err := json.Unmarshal(m.Content, &s); err == nil {
		return []Part{{Type: "text", Text: s}}
	}
	var ps []Part
	if err := json.Unmarshal(m.Content, &ps); err != nil {
		return nil
	}
	return ps
}

// SessionID 返回会话 id（type=="session" 条目）。
func (s *Session) SessionID() string {
	for i := range s.Entries {
		if s.Entries[i].Type != "session" {
			continue
		}
		var hdr struct {
			ID string `json:"id"`
		}
		// session 条目的 id 在顶层，Runtime 里是别的字段，两处都试。
		if err := json.Unmarshal(s.Entries[i].Runtime, &hdr); err == nil && hdr.ID != "" {
			return hdr.ID
		}
		if s.Entries[i].ID != "" {
			return s.Entries[i].ID
		}
	}
	return ""
}

// Compactions 返回上下文路径上的压缩事件，按时间排序。
func Compactions(path []Entry) []Compaction {
	var out []Compaction
	for _, e := range path {
		if e.Type != "compaction" {
			continue
		}
		c := Compaction{
			EntryID:       e.ID,
			Timestamp:     e.Timestamp,
			Method:        e.Method,
			Summary:       e.Summary,
			ShortSummary:  e.ShortSummary,
			FirstKeptID:   e.FirstKeptEntry,
			SummaryLength: len(e.Summary),
		}
		if e.TokensBefore != nil {
			c.TokensBefore = *e.TokensBefore
		}
		if e.TokensAfter != nil {
			c.TokensAfter = *e.TokensAfter
		}
		if len(e.Details) > 0 {
			var d struct {
				ReadFiles     []string `json:"readFiles"`
				ModifiedFiles []string `json:"modifiedFiles"`
			}
			if err := json.Unmarshal(e.Details, &d); err == nil {
				c.ReadFiles = d.ReadFiles
				c.ModifiedFiles = d.ModifiedFiles
			}
		}
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Timestamp < out[j].Timestamp })
	return out
}

// Compaction 是一次压缩事件。
type Compaction struct {
	EntryID       string   `json:"entryId"`
	Timestamp     string   `json:"timestamp"`
	Method        string   `json:"method,omitempty"`
	TokensBefore  int      `json:"tokensBefore"`
	TokensAfter   int      `json:"tokensAfter"`
	SummaryLength int      `json:"summaryLength"`
	Summary       string   `json:"summary,omitempty"`
	ShortSummary  string   `json:"shortSummary,omitempty"`
	FirstKeptID   string   `json:"firstKeptEntryId,omitempty"`
	ReadFiles     []string `json:"readFiles,omitempty"`
	ModifiedFiles []string `json:"modifiedFiles,omitempty"`
}

// CustomEntry 是 type=="custom" 条目的载荷里我们关心的部分。
type CustomEntry struct {
	CustomType string          `json:"customType"`
	ToolCallID string          `json:"toolCallId"`
	ToolName   string          `json:"toolName"`
	Args       json.RawMessage `json:"args"`
	Intent     string          `json:"intent"`
}

// CustomPayload 解析 custom 条目的 data 字段。
func (e Entry) CustomPayload() (CustomEntry, bool) {
	if e.Type != "custom" || len(e.Data) == 0 {
		return CustomEntry{}, false
	}
	var c CustomEntry
	if err := json.Unmarshal(e.Data, &c); err != nil {
		return CustomEntry{}, false
	}
	return c, true
}

// FormatTS 把毫秒时间戳格式化为 RFC3339。
func FormatTS(ms int64) string {
	if ms == 0 {
		return ""
	}
	return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05Z")
}
