package wire

import (
	"encoding/json"
	"testing"
)

// 构成块的语义分类——treemap 的数据源。
//
// 这里测的是**分类正确性与可下钻性**：
//   - 每类东西落到正确的分类
//   - 注入/技能靠内容特征识别（不看宿主内部状态）
//   - 块能点开看到真实内容
//   - 三套协议切分一致

// blocksOfFixture 跑一次报告，切出构成块。
func blocksOfFixture(t *testing.T, protocol, fixture string) []Block {
	t.Helper()
	rep := BuildReport([]Capture{{
		Seq:      1,
		Model:    "probe",
		Protocol: protocol,
		Request:  json.RawMessage(fixture),
	}}, "test")
	if len(rep.Requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(rep.Requests))
	}
	var out []Block
	for _, g := range rep.Requests[0].Categories {
		out = append(out, g.Blocks...)
	}
	return out
}

// blockByCategory 取出某分类下的所有块。
func blockByCategory(blocks []Block, cat Category) []Block {
	var out []Block
	for _, b := range blocks {
		if b.Category == cat {
			out = append(out, b)
		}
	}
	return out
}

// 注入与技能必须被识别出来——它们是 agent 上下文的真实构成，
// 认不出来 treemap 就退化成「一大坨 user」。
const injectionFixture = `{
  "model": "probe",
  "messages": [
    {"role": "system", "content": "you are helpful"},
    {"role": "user", "content": "plain user question"},
    {"role": "user", "content": "<skill_content name=\"pdf-reader\">Read PDF files</skill_content>"},
    {"role": "user", "content": "Agent build-bot sent a message: artifact is ready"},
    {"role": "assistant", "content": "noted"}
  ]
}`

func TestInjectionAndSkillAreRecognizedByContent(t *testing.T) {
	blocks := blocksOfFixture(t, "openai", injectionFixture)

	if got := len(blockByCategory(blocks, CatSkill)); got != 1 {
		t.Errorf("技能块 = %d, want 1（<skill_content> 应归入技能注入）", got)
	}
	if got := len(blockByCategory(blocks, CatInject)); got != 1 {
		t.Errorf("注入块 = %d, want 1（agent 回传应归入注入上下文）", got)
	}
	if got := len(blockByCategory(blocks, CatUser)); got != 1 {
		t.Errorf("用户块 = %d, want 1（只有真人输入算用户）", got)
	}
	if got := len(blockByCategory(blocks, CatSystem)); got != 1 {
		t.Errorf("系统块 = %d, want 1", got)
	}
	if got := len(blockByCategory(blocks, CatAssistant)); got != 1 {
		t.Errorf("助手块 = %d, want 1", got)
	}
}

func TestSkillBlockCarriesSkillName(t *testing.T) {
	blocks := blocksOfFixture(t, "openai", injectionFixture)
	skills := blockByCategory(blocks, CatSkill)
	if len(skills) != 1 {
		t.Fatalf("技能块 = %d, want 1", len(skills))
	}
	if name := skillNameOf(skills[0].Content); name != "pdf-reader" {
		t.Errorf("技能名 = %q, want %q", name, "pdf-reader")
	}
}

// 每块必须能点开看到**真实内容**——这是可视化理解上下文与
// 计量的根本差别：前者要看东西本身。
func TestBlocksCarryRealContent(t *testing.T) {
	blocks := blocksOfFixture(t, "openai", injectionFixture)

	for _, b := range blocks {
		if b.Content == "" {
			t.Errorf("块 %q 没有内容——点开是空的", b.Label)
		}
		if b.Preview == "" {
			t.Errorf("块 %q 没有预览", b.Label)
		}
		if b.Size != len(b.Content) {
			t.Errorf("块 %q 的大小 = %d, want %d（应等于真实字符数）", b.Label, b.Size, len(b.Content))
		}
	}

	users := blockByCategory(blocks, CatUser)
	if len(users) != 1 {
		t.Fatalf("用户块 = %d, want 1", len(users))
	}
	if users[0].Content != "plain user question" {
		t.Errorf("用户块内容 = %q, want %q", users[0].Content, "plain user question")
	}
}

// 工具定义必须按工具名分块，且块里是真实的 schema。
const toolFixture = `{
  "model": "probe",
  "messages": [{"role": "user", "content": "hi"}],
  "tools": [
    {"type": "function", "function": {"name": "bash", "description": "run a shell command",
      "parameters": {"type": "object", "properties": {"command": {"type": "string"}}}}},
    {"type": "function", "function": {"name": "read", "description": "read a file",
      "parameters": {"type": "object", "properties": {"path": {"type": "string"}}}}}
  ]
}`

func TestToolsAreSplitByNameWithRealSchema(t *testing.T) {
	blocks := blocksOfFixture(t, "openai", toolFixture)

	tools := blockByCategory(blocks, CatTools)
	if len(tools) != 2 {
		t.Fatalf("工具块 = %d, want 2（每个工具一块）", len(tools))
	}
	names := map[string]bool{}
	for _, b := range tools {
		names[b.ToolName] = true
		if b.Content == "" {
			t.Errorf("工具块 %q 没有 schema 内容", b.Label)
		}
	}
	if !names["bash"] || !names["read"] {
		t.Errorf("工具名集合 = %v, want bash 与 read", names)
	}
}

// 分类的顺序：固定开销（system / tools）在前——
// 扫一眼时先要看「固定的东西占了多少」。
func TestCategoryOrderPutsFixedOverheadFirst(t *testing.T) {
	rep := BuildReport([]Capture{{
		Seq:     1,
		Model:   "probe",
		Request: json.RawMessage(toolFixture),
	}}, "test")
	cats := rep.Requests[0].Categories
	if len(cats) < 2 {
		t.Fatalf("分类数 = %d, want >= 2", len(cats))
	}
	if cats[0].Category != CatTools {
		t.Errorf("首个分类 = %s, want %s（固定开销应排在前面）", cats[0].Category, CatTools)
	}
}

// Anthropic 的工具结果在 user 消息的 tool_result 块里——
// 必须归到工具分类，不能混进用户输入。
const anthropicFixture = `{
  "model": "claude-probe",
  "system": "you are helpful",
  "messages": [
    {"role": "user", "content": "run it"},
    {"role": "assistant", "content": [{"type": "tool_use", "name": "bash", "input": {"command": "ls"}}]},
    {"role": "user", "content": [{"type": "tool_result", "content": "file1\nfile2"}]}
  ],
  "tools": [{"name": "bash", "description": "run a command", "input_schema": {"type": "object"}}]
}`

func TestAnthropicToolResultIsNotUserInput(t *testing.T) {
	blocks := blocksOfFixture(t, "anthropic", anthropicFixture)

	results := blockByCategory(blocks, CatTool)
	if len(results) == 0 {
		t.Fatal("没有工具分类的块——tool_result 丢了")
	}
	found := false
	for _, b := range results {
		if b.Content == "file1\nfile2" {
			found = true
		}
	}
	if !found {
		t.Errorf("工具结果内容没落到工具分类：%+v", results)
	}

	// 用户输入不能把工具结果吞进去。
	for _, b := range blockByCategory(blocks, CatUser) {
		if b.Content == "file1\nfile2" {
			t.Error("工具结果被归进了用户输入")
		}
	}
}

// Responses 的四类 input 项都要落到正确的分类。
const responsesFixture = `{
  "model": "gpt-probe",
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

func TestResponsesItemsMapToCategories(t *testing.T) {
	blocks := blocksOfFixture(t, "responses", responsesFixture)

	if len(blockByCategory(blocks, CatSystem)) != 1 {
		t.Errorf("系统块 = %d, want 1（instructions）", len(blockByCategory(blocks, CatSystem)))
	}
	if len(blockByCategory(blocks, CatUser)) != 1 {
		t.Errorf("用户块 = %d, want 1", len(blockByCategory(blocks, CatUser)))
	}
	// 推理归入助手分类——与 dsh-context 一致（reasoning 是 assistant 的子属性，
	// 不是独立分类）。
	if len(blockByCategory(blocks, CatAssistant)) != 2 {
		t.Errorf("助手块 = %d, want 2（回复 + 推理）", len(blockByCategory(blocks, CatAssistant)))
	}
	if len(blockByCategory(blocks, CatTool)) != 2 {
		t.Errorf("工具块 = %d, want 2（调用 + 结果）", len(blockByCategory(blocks, CatTool)))
	}
}

// 分类汇总的条数与大小必须跟块对得上——
// treemap 的面积和图例都从这里来，对不上图就骗人。
func TestCategoryTotalsMatchBlocks(t *testing.T) {
	rep := BuildReport([]Capture{{
		Seq:     1,
		Model:   "probe",
		Request: json.RawMessage(injectionFixture),
	}}, "test")
	req := rep.Requests[0]

	totalBlocks := 0
	totalSize := 0
	for _, g := range req.Categories {
		sum := 0
		for _, b := range g.Blocks {
			sum += b.Size
		}
		if sum != g.Size {
			t.Errorf("分类 %s 的大小 = %d, want %d（应等于块之和）", g.Category, g.Size, sum)
		}
		totalBlocks += len(g.Blocks)
		totalSize += g.Size
	}
	if totalBlocks == 0 {
		t.Fatal("没有块")
	}
	if totalSize != req.TotalChars {
		t.Errorf("总大小 = %d, want %d（应等于 TotalChars）", totalSize, req.TotalChars)
	}
}
