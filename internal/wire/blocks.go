package wire

import (
	"encoding/json"
	"strconv"
	"strings"
)

// buildBlocks 从请求体切出构成块。
//
// 与 analyze 用同一套协议切分，但产出的是**语义分类 + 可下钻的块**，
// 而不是一张扁平的成分表。
//
// 分类靠内容特征识别注入/技能（见 classifyText），
// 工具按工具名分块，消息按序号分块。
func buildBlocks(c Capture) []Block {
	var body map[string]any
	if err := json.Unmarshal(c.Request, &body); err != nil {
		return nil
	}
	b := &blockBuilder{}

	// 工具定义：整个 tools 数组一块，每条工具再细分。
	tools := parseTools(body)
	for _, t := range tools {
		raw := toolRawOf(body, t.Name)
		b.add(CatTools, t.Name, "tool:"+t.Name, raw, t.Name)
	}

	switch c.Protocol {
	case "anthropic":
		blocksAnthropic(b, body)
	case "responses":
		blocksResponses(b, body)
	default:
		blocksOpenAI(b, body)
	}
	return b.blocks
}

// toolRawOf 取某个工具定义的原始 JSON。
//
// 点开工具块要看到**真实的 schema**，不是我们统计出来的数字。
func toolRawOf(body map[string]any, name string) string {
	raws, _ := body["tools"].([]any)
	for _, r := range raws {
		rm, _ := r.(map[string]any)
		if rm == nil {
			continue
		}
		if toolNameOfTool(rm) == name {
			return mustJSON(rm)
		}
	}
	return ""
}

// toolNameOfTool 从工具定义里取名字（三套协议的名字位置不同）。
func toolNameOfTool(t map[string]any) string {
	if fn, ok := t["function"].(map[string]any); ok {
		return str(fn["name"])
	}
	return str(t["name"])
}

// blocksOpenAI 切 Chat Completions 的构成块。
func blocksOpenAI(b *blockBuilder, body map[string]any) {
	msgs, _ := body["messages"].([]any)
	for i, m := range msgs {
		mm, _ := m.(map[string]any)
		role, _ := mm["role"].(string)
		switch role {
		case "system":
			b.add(CatSystem, "系统提示词", "sys:"+strconv.Itoa(i), contentString(mm["content"]), "")
		case "developer":
			b.add(CatInject, "开发者指令", "dev:"+strconv.Itoa(i), contentString(mm["content"]), "")
		case "user":
			text := contentString(mm["content"])
			b.add(classifyText(text, CatUser), userLabel(text), "msg:"+strconv.Itoa(i), text, "")
		case "assistant":
			if s, ok := mm["content"].(string); ok && s != "" {
				b.add(CatAssistant, "回复 #"+strconv.Itoa(i), "msg:"+strconv.Itoa(i), s, "")
			}
			for _, blk := range blocks(mm["content"]) {
				switch blk["type"] {
				case "text":
					b.add(CatAssistant, "回复 #"+strconv.Itoa(i), "msg:"+strconv.Itoa(i)+":text", str(blk["text"]), "")
				case "thinking", "reasoning":
					b.add(CatAssistant, "推理 #"+strconv.Itoa(i), "msg:"+strconv.Itoa(i)+":think", str(blk["thinking"])+str(blk["text"]), "")
				}
			}
			if tcs, ok := mm["tool_calls"].([]any); ok {
				for j, t := range tcs {
					tm, _ := t.(map[string]any)
					fn, _ := tm["function"].(map[string]any)
					name := str(fn["name"])
					args := str(fn["arguments"])
					b.add(CatTool, name, "call:"+strconv.Itoa(i)+":"+strconv.Itoa(j),
						args+"\n"+name, name)
				}
			}
		case "tool":
			text := contentString(mm["content"])
			name := str(mm["name"])
			b.add(CatTool, name+" 结果", "result:"+strconv.Itoa(i), text, name)
		}
	}
}

// blocksResponses 切 Responses API 的构成块。
func blocksResponses(b *blockBuilder, body map[string]any) {
	if inst := str(body["instructions"]); inst != "" {
		b.add(CatSystem, "系统提示词", "sys:instructions", inst, "")
	}
	items, _ := body["input"].([]any)
	for i, item := range items {
		im, _ := item.(map[string]any)
		typ, _ := im["type"].(string)
		switch typ {
		case "", "message":
			role, _ := im["role"].(string)
			if role == "" {
				role = "user"
			}
			text := contentString(im["content"])
			switch role {
			case "system", "developer":
				b.add(CatSystem, "系统提示词", "sys:"+strconv.Itoa(i), text, "")
			case "user":
				b.add(classifyText(text, CatUser), userLabel(text), "msg:"+strconv.Itoa(i), text, "")
			case "assistant":
				b.add(CatAssistant, "回复 #"+strconv.Itoa(i), "msg:"+strconv.Itoa(i), text, "")
			default:
				b.add(classifyText(text, CatInject), role, "msg:"+strconv.Itoa(i), text, "")
			}
		case "function_call":
			name, _ := im["name"].(string)
			args, _ := im["arguments"].(string)
			b.add(CatTool, name, "call:"+strconv.Itoa(i), args+"\n"+name, name)
		case "function_call_output":
			b.add(CatTool, "工具结果", "result:"+strconv.Itoa(i), contentString(im["output"]), "")
		case "reasoning":
			var sb strings.Builder
			for _, s := range blocks(im["summary"]) {
				sb.WriteString(str(s["text"]))
			}
			b.add(CatAssistant, "推理 #"+strconv.Itoa(i), "msg:"+strconv.Itoa(i)+":think", sb.String(), "")
		}
	}
}

// blocksAnthropic 切 Anthropic Messages 的构成块。
func blocksAnthropic(b *blockBuilder, body map[string]any) {
	if sys := contentString(body["system"]); sys != "" {
		b.add(CatSystem, "系统提示词", "sys:system", sys, "")
	}
	msgs, _ := body["messages"].([]any)
	for i, m := range msgs {
		mm, _ := m.(map[string]any)
		role, _ := mm["role"].(string)
		switch role {
		case "user":
			for _, blk := range blocks(mm["content"]) {
				switch blk["type"] {
				case "text":
					text := str(blk["text"])
					b.add(classifyText(text, CatUser), userLabel(text), "msg:"+strconv.Itoa(i), text, "")
				case "tool_result":
					b.add(CatTool, "工具结果", "result:"+strconv.Itoa(i), contentString(blk["content"]), "")
				}
			}
			if s, ok := mm["content"].(string); ok && s != "" {
				b.add(classifyText(s, CatUser), userLabel(s), "msg:"+strconv.Itoa(i), s, "")
			}
		case "assistant":
			for _, blk := range blocks(mm["content"]) {
				switch blk["type"] {
				case "text":
					b.add(CatAssistant, "回复 #"+strconv.Itoa(i), "msg:"+strconv.Itoa(i), str(blk["text"]), "")
				case "thinking":
					b.add(CatAssistant, "推理 #"+strconv.Itoa(i), "msg:"+strconv.Itoa(i)+":think", str(blk["thinking"]), "")
				case "tool_use":
					name := str(blk["name"])
					b.add(CatTool, name, "call:"+strconv.Itoa(i), mustJSON(blk["input"])+"\n"+name, name)
				}
			}
		}
	}
}

// userLabel 给用户输入块起名字。
//
// 注入与技能按**来源**命名——「这是谁塞进来的」比「第几条」有用得多：
// 看到「pdf-reader」就知道是哪个技能，「helper-bot」就知道是哪个 agent。
func userLabel(text string) string {
	if text == "" {
		return "用户输入"
	}
	if name := skillNameOf(text); name != "" {
		return "技能 " + name
	}
	if name := agentNameOf(text); name != "" {
		return "来自 " + name
	}
	return "用户输入"
}

// agentNameOf 从 agent 回传消息里取出 agent 名。
//
// 格式："Agent xxx sent a message:" —— 宿主注入，不是用户说的。
func agentNameOf(text string) string {
	const marker = "Agent "
	const tail = " sent a message:"
	i := strings.Index(text, marker)
	if i < 0 {
		return ""
	}
	rest := text[i+len(marker):]
	j := strings.Index(rest, tail)
	if j <= 0 {
		return ""
	}
	return rest[:j]
}
