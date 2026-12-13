package web

import (
	"sort"

	"github.com/chentianxiong123/agent-context-lab/internal/wire"
)

// treemap 的几何常量。
//
// 数值跟 dsh-context 的布局对齐：GAP 是块之间的缝，FRAME 是外框，
// PAD 是框内留白，HEAD 是分类标题占的高度。留白不够放标题时
// （showHead=false）就不放标题，只留颜色。
const (
	gap      = 2.0
	frame    = 1.0
	pad      = 2.0
	head     = 16.0
	headMinW = 56.0
	headMinH = 40.0
	minRect  = 6.0
)

// Treemap 的画布尺寸。
const (
	CanvasW = 1180.0
	CanvasH = 380.0
)

// CategoryBox 是分类框的布局结果（treemap 第一层）。
type CategoryBox struct {
	Key      string     `json:"key"`
	Label    string     `json:"label"`
	Category string     `json:"category"`
	Size     int        `json:"size"`
	Count    int        `json:"count"`
	X        float64    `json:"x"`
	Y        float64    `json:"y"`
	W        float64    `json:"w"`
	H        float64    `json:"h"`
	ShowHead bool       `json:"showHead"`
	Blocks   []BlockBox `json:"blocks"`
}

// BlockBox 是块的布局结果（treemap 第二层）。
type BlockBox struct {
	Key   string  `json:"key"`
	Label string  `json:"label"`
	Size  int     `json:"size"`
	Count int     `json:"count"`
	X     float64 `json:"x"`
	Y     float64 `json:"y"`
	W     float64 `json:"w"`
	H     float64 `json:"h"`
}

// Treemap 是一次请求的完整布局。
type Treemap struct {
	W          float64       `json:"w"`
	H          float64       `json:"h"`
	Total      int           `json:"total"`
	Categories []CategoryBox `json:"categories"`
}

// rect 是一个矩形。
type rect struct{ x, y, w, h float64 }

// item 是参与布局的一项——面积正比于 size。
//
// idx 回指它在原切片里的位置：squarify 只管排布，
// 排完还要拿回原来的分类与块。
type item struct {
	idx   int
	key   string
	label string
	size  int
	count int
}

// placed 是布局好的一项。
type placed struct {
	it   item
	rect rect
}

// BuildTreemap 把分类构成排成两层 treemap。
//
// 两层：先给分类布局，再在分类矩形内给块布局。
//
// 布局放在 Go 侧而不是模板里的 JS——因为「块有没有互相盖住」
// 「面积是不是正比于字符数」是最要紧的两个几何性质，
// 必须能被 Go 测试断言。浏览器只负责画。
func BuildTreemap(cats []wire.CategoryGroup) *Treemap {
	t := &Treemap{W: CanvasW, H: CanvasH}
	kept := make([]wire.CategoryGroup, 0, len(cats))
	for _, c := range cats {
		if len(c.Blocks) == 0 {
			continue
		}
		kept = append(kept, c)
		t.Total += c.Size
	}
	t.Categories = layoutTree(kept, CanvasW, CanvasH)
	return t
}

// layoutTree 排布分类框，并在每个分类框内排布它的块。
func layoutTree(cats []wire.CategoryGroup, w, h float64) []CategoryBox {
	out := []CategoryBox{}
	for _, lc := range squarify(catItems(cats), rect{0, 0, w, h}) {
		cat := cats[lc.it.idx]
		rw, rh := lc.rect.w-gap, lc.rect.h-gap
		if rw < minRect || rh < minRect {
			continue
		}
		showHead := rw >= headMinW && rh >= headMinH
		headH := 0.0
		if showHead {
			headH = head
		}
		iw := rw - 2*frame - 2*pad
		ih := rh - 2*frame - headH - 2*pad

		cb := CategoryBox{
			Key:      lc.it.key,
			Label:    lc.it.label,
			Category: string(cat.Category),
			Size:     lc.it.size,
			Count:    lc.it.count,
			X:        lc.rect.x + gap/2,
			Y:        lc.rect.y + gap/2,
			W:        rw,
			H:        rh,
			ShowHead: showHead,
			Blocks:   []BlockBox{},
		}

		if iw >= minRect && ih >= minRect {
			for _, lb := range squarify(blockItems(cat.Blocks), rect{0, 0, iw, ih}) {
				bw, bh := lb.rect.w-gap, lb.rect.h-gap
				if bw < minRect || bh < minRect {
					continue
				}
				cb.Blocks = append(cb.Blocks, BlockBox{
					Key:   lb.it.key,
					Label: lb.it.label,
					Size:  lb.it.size,
					Count: lb.it.count,
					// 绝对坐标：分类框的左上角 + 框内留白 + 块在 inner area 里的位置。
					// 这里必须是绝对坐标——用局部坐标会让所有分类的块都画到
					// SVG 原点，互相盖住。
					X: lc.rect.x + gap/2 + frame + pad + lb.rect.x,
					Y: lc.rect.y + gap/2 + frame + headH + pad + lb.rect.y,
					W: bw,
					H: bh,
				})
			}
		}
		out = append(out, cb)
	}
	return out
}

// catItems 把分类转成布局项。
func catItems(cats []wire.CategoryGroup) []item {
	out := make([]item, 0, len(cats))
	for i, c := range cats {
		out = append(out, item{
			idx:   i,
			key:   string(c.Category),
			label: c.Label,
			size:  c.Size,
			count: c.Count,
		})
	}
	return out
}

// blockItems 把块转成布局项。
func blockItems(blocks []wire.Block) []item {
	out := make([]item, 0, len(blocks))
	for i, b := range blocks {
		out = append(out, item{
			idx:   i,
			key:   b.Key,
			label: b.Label,
			size:  b.Size,
			count: b.Count,
		})
	}
	return out
}

// squarify 是 Bruls/Huizing/van Wijk 的 squarified treemap 算法。
//
// 面积正比于 size，所以「面积 = 字符数」是天然的，不是事后校准的。
func squarify(items []item, box rect) []placed {
	sized := make([]item, 0, len(items))
	total := 0
	for _, it := range items {
		if it.size > 0 {
			sized = append(sized, it)
			total += it.size
		}
	}
	if total <= 0 || box.w <= 0 || box.h <= 0 {
		return nil
	}
	sort.SliceStable(sized, func(i, j int) bool { return sized[i].size > sized[j].size })

	scale := box.w * box.h / float64(total)
	areas := make([]float64, len(sized))
	for i, it := range sized {
		areas[i] = float64(it.size) * scale
	}

	out := []placed{}
	rem := box
	row := []int{}

	flush := func() {
		if len(row) == 0 {
			return
		}
		sum := 0.0
		for _, idx := range row {
			sum += areas[idx]
		}
		if rem.w >= rem.h {
			thick := sum / rem.h
			y := rem.y
			for _, idx := range row {
				length := areas[idx] / thick
				out = append(out, placed{it: sized[idx], rect: rect{rem.x, y, thick, length}})
				y += length
			}
			rem = rect{rem.x + thick, rem.y, rem.w - thick, rem.h}
		} else {
			thick := sum / rem.w
			x := rem.x
			for _, idx := range row {
				length := areas[idx] / thick
				out = append(out, placed{it: sized[idx], rect: rect{x, rem.y, length, thick}})
				x += length
			}
			rem = rect{rem.x, rem.y + thick, rem.w, rem.h - thick}
		}
		row = row[:0]
	}

	for i := range sized {
		if len(row) > 0 {
			side := min(rem.w, rem.h)
			without := worst(areas, row, side)
			with := worst(areas, append(append([]int{}, row...), i), side)
			if with > without {
				flush()
			}
		}
		row = append(row, i)
	}
	flush()
	return out
}

// worst 算一行在给定边长下的最差长宽比。
func worst(areas []float64, row []int, side float64) float64 {
	sum := 0.0
	for _, idx := range row {
		sum += areas[idx]
	}
	if sum <= 0 || side <= 0 {
		return 0
	}
	thick := sum / side
	bad := 0.0
	for _, idx := range row {
		length := areas[idx] / thick
		ratio := length / thick
		if ratio < 1 {
			ratio = 1 / ratio
		}
		if ratio > bad {
			bad = ratio
		}
	}
	return bad
}

// min 取两数小的那个。
func min(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}
