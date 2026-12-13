package wire

import (
	"strings"
)

// 语义分类——上下文「由什么构成」的分类维度。
//
// 参照 dsh-context 的分类体系（system / tools / user / inject / skill /
// assistant / tool）。它的分类来自宿主内部状态，我们只有 wire，
// 所以 inject / skill 靠**内容特征**识别——
// dsh-context 也是这么干的（foldInjections.ts 认 <skill_content name=...>
// 与 agent 消息前缀），不是靠内部状态。
//
// 分类的用途是**分块归因**：让 treemap 能回答
// 「这一轮上下文里，哪一类东西占地方」。
type Category string

const (
	// CatSystem 是系统提示词（顶层 system / instructions / role=system）。
	CatSystem Category = "system"
	// CatTools 是工具定义（整个 tools 数组）。
	CatTools Category = "tools"
	// CatUser 是用户输入。
	CatUser Category = "user"
	// CatInject 是注入上下文——宿主塞进去、非用户说的话。
	CatInject Category = "inject"
	// CatSkill 是技能注入——带技能标记的内容。
	CatSkill Category = "skill"
	// CatAssistant 是助手的回答正文。
	CatAssistant Category = "assistant"
	// CatTool 是工具调用与工具结果。
	CatTool Category = "tool"
)

// CategoryOrder 是 treemap 的分类顺序。
//
// 顺序有讲究：先「固定开销」（system / tools），再「用户与注入」，
// 最后是对话往来。人在扫一眼时先要看的是「固定的东西占了多少」。
var CategoryOrder = []Category{
	CatSystem,
	CatTools,
	CatUser,
	CatInject,
	CatSkill,
	CatAssistant,
	CatTool,
}

// CategoryLabel 是分类的中文名。
var CategoryLabel = map[Category]string{
	CatSystem:    "系统提示词",
	CatTools:     "工具定义",
	CatUser:      "用户输入",
	CatInject:    "注入上下文",
	CatSkill:     "技能注入",
	CatAssistant: "助手回复",
	CatTool:      "工具调用",
}

// classifyText 判断一段文本属于哪一类。
//
// 判据按可信度从高到低：
//  1. 技能标记（<skill_content name="...">）——明确的技能注入
//  2. agent 消息前缀（"Agent xxx sent a message:"）——子 agent 回传
//  3. 其余按调用点给的默认类
//
// 识别不出来就落回默认类。宁可粗一点，也不要把用户的话算成注入。
func classifyText(text string, fallback Category) Category {
	if text == "" {
		return fallback
	}
	head := text
	if len(head) > 512 {
		head = head[:512]
	}
	switch {
	case strings.Contains(head, "<skill_content"):
		return CatSkill
	case skillNameOf(head) != "":
		return CatSkill
	case isAgentRelay(head):
		return CatInject
	}
	return fallback
}

// skillNameOf 从技能标记里取出技能名。
//
// 格式：<skill_content name="xxx">...</skill_content>
func skillNameOf(text string) string {
	const marker = `<skill_content name="`
	i := strings.Index(text, marker)
	if i < 0 {
		return ""
	}
	rest := text[i+len(marker):]
	j := strings.Index(rest, `"`)
	if j < 0 {
		return ""
	}
	return rest[:j]
}

// isAgentRelay 判断是不是子 agent 回传的消息。
//
// dsh-context 用的两个前缀（foldInjections.ts）：
//
//	"Agent xxx sent a message:"
//	"Background subagent xxx"
//
// 这些是宿主注入的，不是用户说的。
func isAgentRelay(text string) bool {
	return strings.HasPrefix(text, "Agent ") && strings.Contains(text, " sent a message:")
}
