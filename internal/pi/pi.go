// Package pi 解析 pi agent 的会话 JSONL，还原上下文路径并统计构成。
//
// 实测依据（2026-12-10，laptop 上 pi 会话）：
//
//	条目 id/parentId 构成树，首行是 session 头（无 parentId）
//	type: session / message / compaction / context_edit / model_change / thinking_level_change
//	角色: system / user / assistant / toolResult
//	content part: text / thinking / toolCall / image
//	剪枝: 独立的 context_edit 条目（targetId 指向被编辑的条目，replacement 为 null）
//	压缩: compaction{summary, firstKeptEntryId, tokensBefore, details, usage, systemMessage}
//	系统提示: system message 的 sections{preamble,tools,rules,docs,project_context,skills,cwd,mcp_servers}
//	工具定义: system message 上的 toolsAdded[] / toolsRemoved[] 增量
//
// 计量口径与 omp **不同**，不能照搬：
//
//	omp: usage.input == promptTotal，cacheRead 是其子集
//	pi:  usage.input **不含** cacheRead，promptTotal = input + cacheRead
//	    （实测 totalTokens = input + output + cacheRead）
//
//	omp: 有 contextSnapshot{nonMessageTokens,toolSchemaTokens}，非消息部分是精确值
//	pi:  **没有** contextSnapshot。工具定义与系统提示只能重建后估算。
package pi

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
	ID        string `json:"id"`
	ParentID  string `json:"parentId"`
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	Message   *Message
	// pi 的 version 是数字（3），omp 的 runtime.version 是字符串（"18.11.3"），
	// 所以这里不能声明成 string，否则整行 unmarshal 失败会被丢掉。
	Version json.RawMessage `json:"version"`
	CWD     string          `json:"cwd"`

	// compaction
	Summary        string   `json:"summary"`
	FirstKeptEntry string   `json:"firstKeptEntryId"`
	TokensBefore   *int     `json:"tokensBefore"`
	Details        *Details `json:"details"`
	Usage          *Usage   `json:"usage"`
	SystemMessage  *Message `json:"systemMessage"`
	FromHook       bool     `json:"fromHook"`

	// context_edit
	TargetID    string          `json:"targetId"`
	Replacement json.RawMessage `json:"replacement"`
}

// Details 是压缩事件里记录的文件访问清单。
type Details struct {
	ReadFiles     []string `json:"readFiles"`
	ModifiedFiles []string `json:"modifiedFiles"`
}

// Message 是 type=="message" 条目的载荷。
type Message struct {
	Role         string                     `json:"role"`
	Content      json.RawMessage            `json:"content"`
	Usage        *Usage                     `json:"usage"`
	Sections     map[string]json.RawMessage `json:"sections"`
	ToolsAdded   []ToolDef                  `json:"toolsAdded"`
	ToolsRemoved []ToolName                 `json:"toolsRemoved"`

	ToolCallID string `json:"toolCallId"`
	ToolName   string `json:"toolName"`
	IsError    bool   `json:"isError"`
	Timestamp  int64  `json:"timestamp"`

	Model        string `json:"model"`
	Provider     string `json:"provider"`
	API          string `json:"api"`
	StopReason   string `json:"stopReason"`
	ErrorMessage string `json:"errorMessage"`
}

// ToolDef 是一个工具的完整定义。
type ToolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
	Extra       json.RawMessage `json:"-"`
}

// ToolName 是 toolsRemoved 里只有名字的条目。
type ToolName struct {
	Name string `json:"name"`
}

// Usage 是 pi 记录的计费口径。
//
// 注意：input **不含** cacheRead。promptTotal = input + cacheRead。
type Usage struct {
	Input       int   `json:"input"`
	Output      int   `json:"output"`
	CacheRead   int   `json:"cacheRead"`
	CacheWrite  int   `json:"cacheWrite"`
	Reasoning   int   `json:"reasoning"`
	TotalTokens int   `json:"totalTokens"`
	Cost        *Cost `json:"cost"`
}

// PromptTotal 是这一轮真正送进模型的 prompt token 数。
func (u *Usage) PromptTotal() int {
	if u == nil {
		return 0
	}
	return u.Input + u.CacheRead
}

// Cost 是成本明细，四档。
type Cost struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cacheRead"`
	CacheWrite float64 `json:"cacheWrite"`
	Total      float64 `json:"total"`
}

// Part 是消息内容的一个部件。
type Part struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
	Data      string          `json:"data"`
	MimeType  string          `json:"mimeType"`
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

// Parse 读取一个 pi 会话 JSONL 文件。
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
// 活动叶子 = 所有叶子中时间戳最新的那个；上下文路径 = 沿 parentId 回溯到根。
func (s *Session) ContextPath() []Entry {
	hasChild := map[string]bool{}
	for i := range s.Entries {
		if p := s.Entries[i].ParentID; p != "" {
			hasChild[p] = true
		}
	}
	leaf, leafTS := "", ""
	for i := range s.Entries {
		e := &s.Entries[i]
		if e.ID == "" || hasChild[e.ID] {
			continue
		}
		if leaf == "" || e.Timestamp >= leafTS {
			leaf, leafTS = e.ID, e.Timestamp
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

// SessionID 返回会话 id（type=="session" 条目）。
func (s *Session) SessionID() string {
	for i := range s.Entries {
		if s.Entries[i].Type == "session" && s.Entries[i].ID != "" {
			return s.Entries[i].ID
		}
	}
	return ""
}

// CWD 返回会话工作目录。
func (s *Session) CWD() string {
	for i := range s.Entries {
		if s.Entries[i].CWD != "" {
			return s.Entries[i].CWD
		}
	}
	return ""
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

// SectionsText 返回 system message 各 section 的文本长度与拼接内容。
func (m *Message) SectionsText() (chars int, text string) {
	if m == nil {
		return 0, ""
	}
	keys := make([]string, 0, len(m.Sections))
	for k := range m.Sections {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		var s string
		if err := json.Unmarshal(m.Sections[k], &s); err == nil {
			chars += len(s)
			text += s
			continue
		}
		chars += len(m.Sections[k])
		text += string(m.Sections[k])
	}
	return chars, text
}

// FormatTS 把毫秒时间戳格式化为 RFC3339。
func FormatTS(ms int64) string {
	if ms == 0 {
		return ""
	}
	return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05Z")
}

// Compactions 返回上下文路径上的压缩事件。
func Compactions(path []Entry) []Compaction {
	var out []Compaction
	for _, e := range path {
		if e.Type != "compaction" {
			continue
		}
		c := Compaction{
			EntryID:       e.ID,
			Timestamp:     e.Timestamp,
			SummaryLength: len(e.Summary),
			Summary:       e.Summary,
			FirstKeptID:   e.FirstKeptEntry,
		}
		if e.TokensBefore != nil {
			c.TokensBefore = *e.TokensBefore
		}
		if e.Usage != nil {
			c.TokensAfter = e.Usage.PromptTotal()
			c.UsageAfter = e.Usage.Input
			c.CacheReadAfter = e.Usage.CacheRead
		}
		if e.Details != nil {
			c.ReadFiles = e.Details.ReadFiles
			c.ModifiedFiles = e.Details.ModifiedFiles
		}
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Timestamp < out[j].Timestamp })
	return out
}

// Compaction 是一次压缩事件。
type Compaction struct {
	EntryID        string   `json:"entryId"`
	Timestamp      string   `json:"timestamp"`
	TokensBefore   int      `json:"tokensBefore"`
	TokensAfter    int      `json:"tokensAfter"`
	UsageAfter     int      `json:"usageAfter"`
	CacheReadAfter int      `json:"cacheReadAfter"`
	SummaryLength  int      `json:"summaryLength"`
	Summary        string   `json:"summary,omitempty"`
	FirstKeptID    string   `json:"firstKeptEntryId,omitempty"`
	ReadFiles      []string `json:"readFiles,omitempty"`
	ModifiedFiles  []string `json:"modifiedFiles,omitempty"`
}
