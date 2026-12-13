package wire

import (
	"strings"
)

// Block 是上下文构成里的一个块——treemap 的第二层。
//
// 分类（system / tools / user / inject / skill / assistant / tool）是第一层，
// 块是第二层：具体是哪个工具、哪条消息、哪段注入。
//
// 块必须能**点开看内容**——这是「可视化理解上下文」与
// 「计量 token 用量」的根本差别：前者要看到东西本身。
//
// Size 是字符数——精确、provider 无关、线格式上直接就有。
// 不做字符→token 的折算：折算不是计量。
type Block struct {
	// Key 是块在报告里的稳定标识（用于点开时定位）。
	Key string `json:"key"`
	// Category 是所属分类。
	Category Category `json:"category"`
	// Label 是块的标题（如工具名、注入来源、消息序号）。
	Label string `json:"label"`
	// Count 是这一类里有多少条。
	Count int `json:"count"`
	// Size 是字符数。
	Size int `json:"size"`
	// Preview 是内容预览（点开前先看个大概）。
	Preview string `json:"preview,omitempty"`
	// Content 是完整内容——点开看的就是它。
	Content string `json:"content,omitempty"`
	// ToolName 是块对应的工具名（工具分类下才有）。
	ToolName string `json:"toolName,omitempty"`
}

// blockBuilder 收集块。
//
// 同一类里可能有很多条（如 20 条 user 消息），块按「来源」聚合：
// 工具按工具名聚合、消息按序号聚合成一条条、注入按来源聚合。
type blockBuilder struct {
	blocks []Block
}

func (b *blockBuilder) add(cat Category, label, key, content string, toolName string) {
	if content == "" {
		return
	}
	b.blocks = append(b.blocks, Block{
		Key:      key,
		Category: cat,
		Label:    label,
		Count:    1,
		Size:     len(content),
		Preview:  preview(content),
		Content:  content,
		ToolName: toolName,
	})
}

// preview 取内容开头的一段，用于点开前的预览。
func preview(s string) string {
	const limit = 200
	t := strings.Join(strings.Fields(s), " ")
	if len(t) <= limit {
		return t
	}
	// 按 rune 截断，避免切坏 UTF-8。
	r := []rune(t)
	if len(r) <= limit {
		return t
	}
	return string(r[:limit]) + "…"
}

// groupBy 把块按分类聚合，供 treemap 第一层使用。
//
// 分类内部的块按**来源**合并——
// 工具按工具名、注入按来源、技能按技能名。
// 这样 treemap 的第二层是「哪几个来源」，不是「几十条消息」。
// 用户与助手的块不合并：每条消息本身就是一个语义单元。
//
// 返回的顺序跟着 CategoryOrder 走——固定开销在前。
func groupBy(blocks []Block) []CategoryGroup {
	merged := mergeBySource(blocks)
	byCat := map[Category]*CategoryGroup{}
	for _, c := range CategoryOrder {
		byCat[c] = &CategoryGroup{Category: c, Label: CategoryLabel[c]}
	}
	for _, blk := range merged {
		g, ok := byCat[blk.Category]
		if !ok {
			continue
		}
		g.Blocks = append(g.Blocks, blk)
		g.Size += blk.Size
		g.Count += blk.Count
	}
	out := make([]CategoryGroup, 0, len(CategoryOrder))
	for _, c := range CategoryOrder {
		g := byCat[c]
		if len(g.Blocks) == 0 {
			continue
		}
		out = append(out, *g)
	}
	return out
}

// mergeBySource 把同来源的块合并成一块。
//
// 合并后块的内容是各条内容的连接——点开仍能看到全部原文，
// 但 treemap 上只占一格，符合「哪些来源」的阅读方式。
func mergeBySource(blocks []Block) []Block {
	var out []Block
	index := map[string]int{}
	for _, b := range blocks {
		key, mergeable := sourceKey(b)
		if !mergeable {
			out = append(out, b)
			continue
		}
		if i, ok := index[key]; ok {
			out[i].Size += b.Size
			out[i].Count += b.Count
			out[i].Content += "\n\n" + b.Content
			out[i].Preview = preview(out[i].Content)
			continue
		}
		index[key] = len(out)
		out = append(out, b)
	}
	return out
}

// sourceKey 返回块的来源键，以及它是否该被合并。
//
// 只有「有明确来源」的类才合并：工具（工具名）、技能（技能名）、
// 注入（来源名）。用户与助手消息不合并。
func sourceKey(b Block) (string, bool) {
	switch b.Category {
	case CatTools:
		return "tool:" + b.ToolName, true
	case CatSkill:
		return "skill:" + b.Label, true
	case CatInject:
		return "inject:" + b.Label, true
	case CatTool:
		if b.ToolName != "" {
			return "call:" + b.ToolName, true
		}
		return "tool-result", true
	default:
		return "", false
	}
}

// CategoryGroup 是 treemap 的第一层：一个分类下的所有块。
type CategoryGroup struct {
	Category Category `json:"category"`
	Label    string   `json:"label"`
	Count    int      `json:"count"`
	Size     int      `json:"size"`
	Blocks   []Block  `json:"blocks"`
}
