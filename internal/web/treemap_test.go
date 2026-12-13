package web

import (
	"math"
	"testing"

	"github.com/chentianxiong123/agent-context-lab/internal/wire"
)

// fixtureCats 造一份有多个分类、多个块的构成。
func fixtureCats() []wire.CategoryGroup {
	return []wire.CategoryGroup{
		{
			Category: wire.CatTools, Label: "工具定义", Count: 3, Size: 6000,
			Blocks: []wire.Block{
				{Key: "tool:read", Category: wire.CatTools, Label: "read", Size: 3000, Count: 1},
				{Key: "tool:bash", Category: wire.CatTools, Label: "bash", Size: 2000, Count: 1},
				{Key: "tool:edit", Category: wire.CatTools, Label: "edit", Size: 1000, Count: 1},
			},
		},
		{
			Category: wire.CatSystem, Label: "系统提示词", Count: 1, Size: 3000,
			Blocks: []wire.Block{
				{Key: "sys:0", Category: wire.CatSystem, Label: "系统提示词", Size: 3000, Count: 1},
			},
		},
		{
			Category: wire.CatUser, Label: "用户输入", Count: 2, Size: 200,
			Blocks: []wire.Block{
				{Key: "msg:1", Category: wire.CatUser, Label: "用户输入", Size: 150, Count: 1},
				{Key: "msg:2", Category: wire.CatUser, Label: "用户输入", Size: 50, Count: 1},
			},
		},
	}
}

// 分类框不能互相盖住。
//
// 这是真 bug 过的性质：块用 inner area 的局部坐标渲染时，
// 所有分类的块都画到 SVG 原点，互相盖住——肉眼可见，但字符串测试抓不到。
func TestTreemapCategoriesDoNotOverlap(t *testing.T) {
	tm := BuildTreemap(fixtureCats())
	if len(tm.Categories) != 3 {
		t.Fatalf("分类数 = %d, want 3", len(tm.Categories))
	}
	for i := 0; i < len(tm.Categories); i++ {
		for j := i + 1; j < len(tm.Categories); j++ {
			a, b := tm.Categories[i], tm.Categories[j]
			ox := math.Min(a.X+a.W, b.X+b.W) - math.Max(a.X, b.X)
			oy := math.Min(a.Y+a.H, b.Y+b.H) - math.Max(a.Y, b.Y)
			if ox > 0.5 && oy > 0.5 {
				t.Errorf("分类 %s 与 %s 重叠 %.1fx%.1f", a.Key, b.Key, ox, oy)
			}
		}
	}
}

// 块必须落在它自己的分类框里——不能跑到别的分类那儿去。
func TestTreemapBlocksStayInsideCategory(t *testing.T) {
	tm := BuildTreemap(fixtureCats())
	for _, c := range tm.Categories {
		for _, b := range c.Blocks {
			if b.X < c.X-0.5 || b.Y < c.Y-0.5 ||
				b.X+b.W > c.X+c.W+0.5 || b.Y+b.H > c.Y+c.H+0.5 {
				t.Errorf("块 %s 跑出了分类 %s：块 (%.1f,%.1f,%.1f,%.1f) 分类 (%.1f,%.1f,%.1f,%.1f)",
					b.Key, c.Key, b.X, b.Y, b.W, b.H, c.X, c.Y, c.W, c.H)
			}
		}
	}
}

// 同一个分类里的块不能互相盖住。
func TestTreemapBlocksInCategoryDoNotOverlap(t *testing.T) {
	tm := BuildTreemap(fixtureCats())
	for _, c := range tm.Categories {
		for i := 0; i < len(c.Blocks); i++ {
			for j := i + 1; j < len(c.Blocks); j++ {
				a, b := c.Blocks[i], c.Blocks[j]
				ox := math.Min(a.X+a.W, b.X+b.W) - math.Max(a.X, b.X)
				oy := math.Min(a.Y+a.H, b.Y+b.H) - math.Max(a.Y, b.Y)
				if ox > 0.5 && oy > 0.5 {
					t.Errorf("分类 %s 内块 %s 与 %s 重叠 %.1fx%.1f", c.Key, a.Key, b.Key, ox, oy)
				}
			}
		}
	}
}

// 面积必须正比于字符数——「面积 = 字符数」是产品的承诺，不是视觉效果。
func TestTreemapAreaProportionalToChars(t *testing.T) {
	tm := BuildTreemap(fixtureCats())
	totalArea := 0.0
	totalChars := 0
	for _, c := range tm.Categories {
		totalArea += c.W * c.H
		totalChars += c.Size
	}
	if totalArea <= 0 || totalChars == 0 {
		t.Fatalf("总面积 %.1f 总字符 %d", totalArea, totalChars)
	}
	for _, c := range tm.Categories {
		areaPct := c.W * c.H / totalArea * 100
		charPct := float64(c.Size) / float64(totalChars) * 100
		if math.Abs(areaPct-charPct) > 1.0 {
			t.Errorf("分类 %s 面积占比 %.2f%%，字符占比 %.2f%%（差 %.2f%%）",
				c.Key, areaPct, charPct, math.Abs(areaPct-charPct))
		}
	}
}

// 块面积也要正比于字符数。
func TestTreemapBlockAreaProportionalToChars(t *testing.T) {
	tm := BuildTreemap(fixtureCats())
	for _, c := range tm.Categories {
		totalArea, totalChars := 0.0, 0
		for _, b := range c.Blocks {
			totalArea += b.W * b.H
			totalChars += b.Size
		}
		if totalArea <= 0 || totalChars == 0 {
			continue
		}
		for _, b := range c.Blocks {
			areaPct := b.W * b.H / totalArea * 100
			charPct := float64(b.Size) / float64(totalChars) * 100
			if math.Abs(areaPct-charPct) > 2.0 {
				t.Errorf("分类 %s 的块 %s 面积占比 %.2f%%，字符占比 %.2f%%",
					c.Key, b.Key, areaPct, charPct)
			}
		}
	}
}

// 所有矩形都要在画布内，且尺寸有效。
func TestTreemapWithinCanvas(t *testing.T) {
	tm := BuildTreemap(fixtureCats())
	for _, c := range tm.Categories {
		if c.W <= 0 || c.H <= 0 {
			t.Errorf("分类 %s 尺寸无效 %.1fx%.1f", c.Key, c.W, c.H)
		}
		if c.X < -0.5 || c.Y < -0.5 ||
			c.X+c.W > tm.W+0.5 || c.Y+c.H > tm.H+0.5 {
			t.Errorf("分类 %s 越出画布 (%.1f,%.1f,%.1f,%.1f) 画布 %.0fx%.0f",
				c.Key, c.X, c.Y, c.W, c.H, tm.W, tm.H)
		}
		for _, b := range c.Blocks {
			if b.W <= 0 || b.H <= 0 {
				t.Errorf("块 %s 尺寸无效 %.1fx%.1f", b.Key, b.W, b.H)
			}
			if b.X < -0.5 || b.Y < -0.5 ||
				b.X+b.W > tm.W+0.5 || b.Y+b.H > tm.H+0.5 {
				t.Errorf("块 %s 越出画布 (%.1f,%.1f,%.1f,%.1f)", b.Key, b.X, b.Y, b.W, b.H)
			}
		}
	}
}

// 每一块都要有标签和 key——点开看内容靠 key 定位。
func TestTreemapBlocksHaveIdentity(t *testing.T) {
	tm := BuildTreemap(fixtureCats())
	for _, c := range tm.Categories {
		if c.Label == "" {
			t.Errorf("分类 %s 没有标签", c.Key)
		}
		for _, b := range c.Blocks {
			if b.Key == "" {
				t.Errorf("分类 %s 里有个块没有 key", c.Key)
			}
			if b.Label == "" {
				t.Errorf("块 %s 没有标签", b.Key)
			}
		}
	}
}

// 没有块的分类不进 treemap——空框是噪音。
func TestTreemapSkipsEmptyCategories(t *testing.T) {
	cats := []wire.CategoryGroup{
		{Category: wire.CatSystem, Label: "系统提示词", Size: 100},
		{Category: wire.CatTools, Label: "工具定义", Size: 200,
			Blocks: []wire.Block{{Key: "tool:x", Label: "x", Size: 200}}},
	}
	tm := BuildTreemap(cats)
	if len(tm.Categories) != 1 {
		t.Fatalf("分类数 = %d, want 1（空分类要被跳过）", len(tm.Categories))
	}
	if tm.Categories[0].Key != string(wire.CatTools) {
		t.Errorf("留下的分类 = %s, want tools", tm.Categories[0].Key)
	}
}

// 全部为零时不能崩，也不能画出无效矩形。
func TestTreemapEmptyInput(t *testing.T) {
	tm := BuildTreemap(nil)
	if len(tm.Categories) != 0 {
		t.Errorf("分类数 = %d, want 0", len(tm.Categories))
	}
	if tm.Total != 0 {
		t.Errorf("总字符 = %d, want 0", tm.Total)
	}
}

// 只有一个分类时也要能排。
func TestTreemapSingleCategory(t *testing.T) {
	cats := []wire.CategoryGroup{{
		Category: wire.CatSystem, Label: "系统提示词", Size: 1000,
		Blocks: []wire.Block{{Key: "sys:0", Label: "系统提示词", Size: 1000}},
	}}
	tm := BuildTreemap(cats)
	if len(tm.Categories) != 1 {
		t.Fatalf("分类数 = %d, want 1", len(tm.Categories))
	}
	c := tm.Categories[0]
	if c.W < tm.W*0.9 {
		t.Errorf("唯一分类只占了 %.0f 宽度，画布 %.0f", c.W, tm.W)
	}
}
