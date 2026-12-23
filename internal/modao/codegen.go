package modao

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

type CodeBundle struct {
	Files         map[string][]byte
	Nodes, Tokens int
	Warnings      []string
}

type styleToken struct {
	Value  string   `json:"value"`
	Layers []string `json:"layers"`
}

type webGenerator struct {
	CodeBundle
	responsive       bool
	scope            string
	assets           map[string][]byte
	tokens           map[string]*styleToken
	names            map[string]string
	counts           map[string]int
	css, markup, jsx strings.Builder
}

// GenerateWebCode 用已提供的 PNG 替代对应子树，不访问外部资源。
func GenerateWebCode(ctx context.Context, spec *DesignSpec, id string, assets map[string][]byte, responsive bool) (*CodeBundle, error) {
	if spec == nil || spec.SchemaVersion != 1 || spec.Tree == nil {
		return nil, fmt.Errorf("需要 schemaVersion 为 1 且包含 tree 的 design-spec.json")
	}
	var root *SpecNode
	matches := map[string]int{}
	count := 0
	var visit func(*SpecNode, int) error
	visit = func(n *SpecNode, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		count++
		if n == nil || depth > 128 || count > 50000 || n.W < 0 || n.H < 0 {
			return fmt.Errorf("图层无效或超出限制（最多 50000 个节点、128 层）")
		}
		if _, ok := assets[n.ID]; ok {
			matches[n.ID]++
		}
		if id == "" && depth == 0 || id != "" && n.ID == id {
			if root != nil {
				return fmt.Errorf("图层 ID %s 匹配多个实例", id)
			}
			root = n
		}
		for _, child := range n.Children {
			if err := visit(child, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := visit(spec.Tree, 0); err != nil {
		return nil, err
	}
	if root == nil {
		return nil, fmt.Errorf("找不到图层 %s", id)
	}
	for key := range assets {
		if matches[key] != 1 {
			return nil, fmt.Errorf("切图需匹配唯一图层：%s", key)
		}
	}
	scopeKey := spec.Board.ID + "/" + root.ID
	if responsive {
		scopeKey += "/responsive"
	}
	g := webGenerator{assets: assets, responsive: responsive, scope: "mdc-" + SHA256Bytes([]byte(scopeKey))[:12], tokens: map[string]*styleToken{}, names: map[string]string{}, counts: map[string]int{}}
	g.Files = map[string][]byte{}
	fmt.Fprintf(&g.css, ".%s, .%s * { box-sizing: border-box; position: relative; flex: none; min-inline-size: 0; }\n", g.scope, g.scope)
	g.node(root, nil, "", 0, 0)
	if len(g.Files) != len(assets) {
		return nil, fmt.Errorf("切图不在导出范围内，或已被父层切图覆盖")
	}
	var variables strings.Builder
	fmt.Fprintf(&variables, ".%s {\n", g.scope)
	for _, name := range sortedTokenNames(g.tokens) {
		fmt.Fprintf(&variables, "  %s: %s;\n", name, g.tokens[name].Value)
	}
	variables.WriteString("}\n")
	g.Tokens = len(g.tokens)
	tokens, err := json.MarshalIndent(g.tokens, "", "  ")
	if err != nil {
		return nil, err
	}
	page := `<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>` + html.EscapeString(root.Name) + `</title><link rel="stylesheet" href="styles.css"><style>body{margin:0}</style></head><body>`
	g.Files["index.html"] = []byte(page + "\n" + g.markup.String() + "\n</body></html>\n")
	g.Files["Design.jsx"] = []byte("import React from 'react';\nimport './styles.css';\nexport default function Design() {\n  return (\n" + g.jsx.String() + "\n  );\n}\n")
	g.Files["Design.vue"] = []byte("<template>\n" + strings.Replace(g.markup.String(), "<div ", "<div v-pre ", 1) + "\n</template>\n<style src=\"./styles.css\"></style>\n")
	g.Files["styles.css"] = []byte(variables.String() + g.css.String())
	g.Files["tokens.json"] = append(tokens, '\n')
	return &g.CodeBundle, nil
}

func sortedTokenNames(tokens map[string]*styleToken) []string {
	names := make([]string, 0, len(tokens))
	for name := range tokens {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (g *webGenerator) token(kind, value, id string) string {
	key := kind + ":" + value
	name := g.names[key]
	if name == "" {
		g.counts[kind]++
		name = fmt.Sprintf("--%s-%d", kind, g.counts[kind])
		g.names[key] = name
		g.tokens[name] = &styleToken{Value: value}
	}
	t := g.tokens[name]
	if len(t.Layers) == 0 || t.Layers[len(t.Layers)-1] != id {
		t.Layers = append(t.Layers, id)
	}
	return "var(" + name + ")"
}

func webPx(v float64) string { return strconv.FormatFloat(round2(v), 'f', -1, 64) + "px" }

// 规范按画板给出坐标，子节点列表可能按图层堆叠顺序排列。仅在坐标能复现时使用单轴布局。
func webFlow(n *SpecNode) ([]*SpecNode, string, string) {
	l := n.Layout
	if l == nil || l.Wrap || len(n.Children) == 0 || n.Text != nil || min(l.Gap, l.PaddingL, l.PaddingR, l.PaddingTop, l.PaddingB) < 0 {
		return n.Children, "", ""
	}
	vertical := l.Mode == "VERTICAL"
	if !vertical && l.Mode != "HORIZONTAL" {
		return n.Children, "", ""
	}
	axis := func(c *SpecNode) (float64, float64, float64, float64) {
		if vertical {
			return c.Y, c.X, c.H, c.W
		}
		return c.X, c.Y, c.W, c.H
	}
	var kids, overlays []*SpecNode
	for _, c := range n.Children {
		if c.Layout != nil && c.Layout.Absolute {
			overlays = append(overlays, c)
		} else {
			kids = append(kids, c)
		}
	}
	if len(kids) == 0 {
		return n.Children, "", ""
	}
	sort.SliceStable(kids, func(i, j int) bool { a, _, _, _ := axis(kids[i]); b, _, _, _ := axis(kids[j]); return a < b })
	main, cross, extent, span := axis(n)
	dir, start, before, after := "row", l.PaddingL, l.PaddingTop, l.PaddingB
	if vertical {
		dir, start, before, after = "column", l.PaddingTop, l.PaddingL, l.PaddingR
	}
	cursor := main + start
	end := l.PaddingR
	if vertical {
		end = l.PaddingB
	}
	gap := l.Gap
	free := extent - start - end - gap*float64(len(kids)-1)
	for _, child := range kids {
		_, _, size, _ := axis(child)
		free -= size
	}
	switch l.Primary {
	case "", "flex-start":
	case "center":
		cursor += free / 2
	case "flex-end":
		cursor += free
	case "space-between":
		if len(kids) > 1 {
			gap += max(0, free) / float64(len(kids)-1)
		}
	default:
		return n.Children, "", ""
	}
	first, center, last := true, true, true
	for _, c := range kids {
		p, q, size, h := axis(c)
		if math.Abs(p-cursor) > .02 {
			return n.Children, "", ""
		}
		cursor += size + gap
		first = first && math.Abs(q-cross-before) <= .02
		center = center && math.Abs(q-cross-(span+before-after-h)/2) <= .02
		last = last && math.Abs(q-cross-span+after+h) <= .02
	}
	kids = append(kids, overlays...)
	if l.Counter == "center" && center || l.Counter == "flex-end" && last {
		return kids, dir, l.Counter
	}
	switch {
	case first:
		return kids, dir, "flex-start"
	case center:
		return kids, dir, "center"
	case last:
		return kids, dir, "flex-end"
	}
	return n.Children, "", ""
}

var (
	webColor  = regexp.MustCompile(`^(#[0-9A-Fa-f]{6}|rgba\([0-9]{1,3},[0-9]{1,3},[0-9]{1,3},[0-9.]+\))$`)
	webRadius = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?px( [0-9]+(\.[0-9]+)?px){0,3}$`)
	webLength = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?(px|%)$`)
	webFamily = regexp.MustCompile(`^[\pL\pN ._-]+$`)
)

func (g *webGenerator) node(n, parent *SpecNode, flow string, depth, z int) {
	g.Nodes++
	class := "mdc-" + strconv.Itoa(g.Nodes)
	selector := "." + g.scope + " ." + class
	if parent == nil {
		class = g.scope
		selector = "." + class
	}
	indent := strings.Repeat("  ", depth)
	attrs := ` data-layer-id="` + html.EscapeString(n.ID) + `" data-name="` + html.EscapeString(n.Name) + `">`
	g.markup.WriteString(indent + `<div class="` + class + `"` + attrs)
	g.jsx.WriteString(indent + `<div className="` + class + `"` + attrs)
	g.css.WriteString(selector + " {\n")
	prop := func(k, v string) { fmt.Fprintf(&g.css, "  %s: %s;\n", k, v) }
	token := func(k, v string) string { return g.token(k, v, n.ID) }
	warn := func(s string) { g.Warnings = append(g.Warnings, n.ID+"："+s) }
	if z > 0 {
		prop("z-index", strconv.Itoa(z))
	}
	webPlacement(n, parent, flow, g.responsive, prop)
	if data, ok := g.assets[n.ID]; ok {
		file := "layer-" + strconv.Itoa(g.Nodes) + ".png"
		g.Files[file] = data
		prop("background-image", `url("./`+file+`")`)
		prop("background-size", "100% 100%")
		g.css.WriteString("}\n")
		g.markup.WriteString("</div>")
		g.jsx.WriteString("</div>")
		return
	}
	kids, dir, align := webFlow(n)
	if dir != "" {
		l := n.Layout
		prop("display", "flex")
		prop("flex-direction", dir)
		prop("align-items", align)
		if l.Primary != "" {
			prop("justify-content", l.Primary)
		}
		space := func(v float64) string {
			if v == 0 {
				return "0"
			}
			return token("space", webPx(v))
		}
		prop("gap", space(l.Gap))
		prop("padding", strings.Join([]string{space(l.PaddingTop), space(l.PaddingR), space(l.PaddingB), space(l.PaddingL)}, " "))
	} else if len(kids) > 0 {
		if n.Layout != nil && n.Layout.Mode != "" && n.Layout.Mode != "NONE" {
			warn("自动布局与坐标不一致，保留相对父层的定位")
		}
		kids = slices.Clone(kids)
		if n.Layout == nil || !n.Layout.ReverseDraw {
			slices.Reverse(kids)
		}
	}
	if n.Opacity != nil {
		prop("opacity", strconv.FormatFloat(*n.Opacity, 'f', -1, 64))
	}
	if n.Type == "ELLIPSE" {
		prop("border-radius", "50%")
	} else if webRadius.MatchString(n.Radius) {
		prop("border-radius", token("radius", n.Radius))
	}
	color := ""
	if len(n.Fills) > 0 {
		color = n.Fills[0]
	}
	if t := n.Text; t != nil {
		g.markup.WriteString(html.EscapeString(t.Text))
		quoted, _ := json.Marshal(t.Text)
		g.jsx.WriteString("{" + string(quoted) + "}")
		prop("white-space", "pre-wrap")
		if t.Color != "" {
			color = t.Color
		}
		if t.FontSize > 0 {
			prop("font-size", token("size", webPx(t.FontSize)))
		}
		if t.FontWeight > 0 {
			prop("font-weight", token("weight", fmt.Sprint(t.FontWeight)))
		}
		if webFamily.MatchString(t.FontFamily) {
			prop("font-family", token("family", `"`+t.FontFamily+`"`))
		} else if t.FontFamily != "" {
			warn("字体名称未导出")
		}
		if webLength.MatchString(t.LineHeight) {
			prop("line-height", token("line", t.LineHeight))
		}
		if webLength.MatchString(t.LetterSpacing) {
			ls := t.LetterSpacing
			if strings.HasSuffix(ls, "%") {
				v, _ := strconv.ParseFloat(strings.TrimSuffix(ls, "%"), 64)
				ls = fmt.Sprint(v/100) + "em"
			}
			prop("letter-spacing", token("tracking", ls))
		}
		switch a := strings.ToLower(t.AlignH); a {
		case "left", "right", "center", "justify":
			prop("text-align", a)
		}
	}
	vector := n.Type == "VECTOR" || n.SVGSha != "" || n.Type == "STAR" || n.Type == "BOOLEAN_OPERATION" || n.Type == "REGULAR_POLYGON" || n.Type == "LINE"
	if webColor.MatchString(color) && !vector {
		key := "background-color"
		if n.Text != nil {
			key = "color"
		}
		prop(key, token("color", color))
	}
	if len(n.Strokes) == 1 {
		w, c, _ := strings.Cut(n.Strokes[0], " ")
		if webRadius.MatchString(w) && webColor.MatchString(c) {
			prop("box-shadow", "inset 0 0 0 "+token("stroke", w)+" "+token("color", c))
		} else {
			warn("描边参数不完整")
		}
	}
	if len(n.Effects) > 0 || len(n.Strokes) > 1 || len(n.Fills) > 1 {
		warn("复杂效果或多层样式需核对")
	}
	if vector || len(n.ImageHashes) > 0 || color != "" && !webColor.MatchString(color) {
		warn("缺少素材，可通过 --asset 指定图层 PNG")
	}
	var stack map[*SpecNode]int
	if dir != "" && kids[len(kids)-1].Layout != nil && kids[len(kids)-1].Layout.Absolute {
		stack = make(map[*SpecNode]int, len(kids))
		for i, c := range n.Children {
			stack[c] = len(kids) - i
			if n.Layout.ReverseDraw {
				stack[c] = i + 1
			}
		}
		prop("isolation", "isolate")
	}
	g.css.WriteString("}\n")
	for _, child := range kids {
		g.markup.WriteByte('\n')
		g.jsx.WriteByte('\n')
		g.node(child, n, dir, depth+1, stack[child])
	}
	if len(kids) > 0 {
		g.markup.WriteString("\n" + indent)
		g.jsx.WriteString("\n" + indent)
	}
	g.markup.WriteString("</div>")
	g.jsx.WriteString("</div>")
}
