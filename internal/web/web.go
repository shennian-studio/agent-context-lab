// Package web 把上下文报告渲染成自包含的 HTML 面板。
//
// 单文件产出：数据、样式、脚本全内嵌，浏览器直接打开即可。
// 不引框架，不连服务器——报告是一次性快照，交互只需要切轮次和看明细。
package web

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"html/template"
	"strings"

	"github.com/chentianxiong123/agent-context-lab/internal/wire"
)

//go:embed template.html
var templateHTML string

var tmpl = template.Must(template.New("ctxlab").Funcs(template.FuncMap{
	"pct": func(part, total int) float64 {
		if total == 0 {
			return 0
		}
		return float64(part) / float64(total) * 100
	},
}).Parse(templateHTML))

// panelData 是内嵌进面板的数据。
//
// 布局放在这里而不是让浏览器算：treemap 的几何性质
// （块不互相盖住、面积正比于字符数）必须在 Go 侧算完并被测试断言。
// 浏览器只负责画。
type panelData struct {
	*wire.Report
	// Layouts 与 Requests 一一对应——第 i 个请求的 treemap 布局。
	Layouts []*Treemap `json:"layouts"`
}

// Render 生成自包含的 HTML 面板。
func Render(rep *wire.Report) ([]byte, error) {
	layouts := make([]*Treemap, len(rep.Requests))
	for i, r := range rep.Requests {
		layouts[i] = BuildTreemap(r.Categories)
	}
	payload := panelData{Report: rep, Layouts: layouts}

	data, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal report: %w", err)
	}
	// 内嵌进 <script> 前必须防注入：闭合标签与 HTML 注释起始符都要转义。
	safe := strings.NewReplacer(
		"<", `\u003c`,
		">", `\u003e`,
		"&", `\u0026`,
	).Replace(string(data))

	var out strings.Builder
	err = tmpl.Execute(&out, struct {
		Report *wire.Report
		Data   template.JS
	}{
		Report: rep,
		Data:   template.JS(safe),
	})
	if err != nil {
		return nil, fmt.Errorf("render template: %w", err)
	}
	return []byte(out.String()), nil
}
