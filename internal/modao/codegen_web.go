package modao

import (
	"fmt"
	"html"
	"math"
	"strings"
)

type richWebGen struct {
	opts          CodegenOptions
	mode          string // html | react | vue | svelte | styled-components
	nodes         int
	cssRules      []string
	styledDefs    []string
	textStyles    []string
	classCounts   map[string]int
	compCounts    map[string]int
	binary        map[string][]byte
	rootComponent string
}

func generateRichWebCode(roots []*SpecNode, opts CodegenOptions) (code, css, textStyles, entry string, nodes int, binary map[string][]byte) {
	g := &richWebGen{
		opts:        opts,
		mode:        opts.Target,
		classCounts: map[string]int{},
		compCounts:  map[string]int{},
		binary:      map[string][]byte{},
	}
	sel := DetectResponsiveSelection(roots)
	rootName := "Design"
	if sel != nil && sel.Name != "" {
		rootName = toPascalIdent(sel.Name, "Design")
	} else if len(roots) > 0 && roots[0].Name != "" {
		rootName = toPascalIdent(roots[0].Name, "Design")
	}
	g.rootComponent = rootName

	var body string
	var respCSS string
	if sel != nil {
		body, respCSS = RenderResponsiveWeb(sel, func(n *SpecNode) string {
			return g.renderNode(n, nil, "", 0, true)
		})
	} else {
		var parts []string
		for _, r := range roots {
			parts = append(parts, g.renderNode(r, nil, "", 0, opts.Responsive))
		}
		body = strings.Join(parts, "\n")
	}

	allCSS := strings.Join(g.cssRules, "\n\n")
	if respCSS != "" {
		if allCSS != "" {
			allCSS = respCSS + "\n\n" + allCSS
		} else {
			allCSS = respCSS
		}
	}

	switch g.mode {
	case "styled-components":
		entry = rootName
		var sb strings.Builder
		sb.WriteString("import React from \"react\";\nimport styled from \"styled-components\";\n")
		if len(g.styledDefs) > 0 {
			sb.WriteString("\n" + strings.Join(g.styledDefs, "\n\n") + "\n")
		}
		jsxBody := body
		if respCSS != "" {
			jsxBody = fmt.Sprintf("<>\n  <style>{%s}</style>\n%s\n</>", escapeQuotedString(respCSS), indentLines(body, 2))
		} else if len(roots) > 1 {
			jsxBody = "<>\n" + indentLines(body, 2) + "\n</>"
		}
		fmt.Fprintf(&sb, "\nexport const %s = () => {\n  return (\n%s\n  );\n};\n\nexport default %s;\n", rootName, indentLines(jsxBody, 4), rootName)
		code = sb.String()
	case "svelte":
		var sb strings.Builder
		sb.WriteString(body)
		if allCSS != "" {
			sb.WriteString("\n\n<style>\n")
			sb.WriteString(allCSS)
			sb.WriteString("\n</style>\n")
		}
		code = sb.String()
	case "vue":
		var sb strings.Builder
		sb.WriteString("<template>\n")
		sb.WriteString(indentLines(body, 2))
		sb.WriteString("\n</template>\n")
		if allCSS != "" {
			sb.WriteString("\n<style scoped>\n")
			sb.WriteString(allCSS)
			sb.WriteString("\n</style>\n")
		}
		code = sb.String()
	case "react":
		entry = rootName
		jsxBody := body
		if respCSS != "" {
			jsxBody = fmt.Sprintf("<>\n  <style>{%s}</style>\n%s\n</>", escapeQuotedString(respCSS), indentLines(body, 2))
		} else if len(roots) > 1 {
			jsxBody = "<>\n" + indentLines(body, 2) + "\n</>"
		}
		code = fmt.Sprintf("import React from \"react\";\nimport \"./styles.css\";\n\nexport default function %s() {\n  return (\n%s\n  );\n}\n", rootName, indentLines(jsxBody, 4))
		css = allCSS
	default: // html
		if allCSS != "" {
			code = "<style>\n" + allCSS + "\n</style>\n" + body
		} else {
			code = body
		}
		css = allCSS
	}

	ts := "// No text styles in this selection"
	if len(g.textStyles) > 0 {
		ts = strings.Join(g.textStyles, "\n---\n")
	}
	return code, css, ts, entry, g.nodes, g.binary
}

func (g *richWebGen) allocClass(n *SpecNode) string {
	base := toKebabIdent(n.Name, strings.ToLower(n.Type))
	if base == "" {
		base = "layer"
	}
	g.classCounts[base]++
	if g.classCounts[base] == 1 {
		return base
	}
	return fmt.Sprintf("%s-%d", base, g.classCounts[base])
}

func (g *richWebGen) allocStyledName(n *SpecNode) string {
	base := "Styled" + toPascalIdent(n.Name, toPascalIdent(n.Type, "Box"))
	g.compCounts[base]++
	if g.compCounts[base] == 1 {
		return base
	}
	return fmt.Sprintf("%s%d", base, g.compCounts[base])
}

func (g *richWebGen) isJSX() bool {
	return g.mode == "react" || g.mode == "styled-components"
}

func (g *richWebGen) renderNode(n, parent *SpecNode, parentFlow string, depth int, responsiveRoot bool) string {
	if n == nil {
		return ""
	}
	g.nodes++
	indent := strings.Repeat("  ", depth)
	styles := make([]string, 0, 16)
	addStyle := func(k, v string) {
		if v != "" {
			styles = append(styles, k+": "+v)
		}
	}

	addStyle("box-sizing", "border-box")
	isAbs := parent != nil && (parentFlow == "" || (n.Layout != nil && n.Layout.Absolute))
	if parent == nil {
		addStyle("position", "relative")
		if responsiveRoot {
			addStyle("width", "100%")
		} else if n.W > 0 {
			addStyle("width", webPx(n.W))
		}
		if n.H > 0 {
			addStyle("height", webPx(n.H))
		}
	} else if isAbs {
		addStyle("position", "absolute")
		if g.opts.Responsive {
			w := webAxis(n.HorizontalConstraint, "left", "right", n.X-parent.X, n.W, parent.W, addStyle)
			h := webAxis(n.VerticalConstraint, "top", "bottom", n.Y-parent.Y, n.H, parent.H, addStyle)
			addStyle("width", w)
			addStyle("height", h)
		} else {
			addStyle("left", webPx(n.X-parent.X))
			addStyle("top", webPx(n.Y-parent.Y))
			if n.W > 0 {
				addStyle("width", webPx(n.W))
			}
			if n.H > 0 {
				addStyle("height", webPx(n.H))
			}
		}
	} else {
		addStyle("position", "relative")
		wHandled, hHandled := false, false
		if n.Layout != nil {
			if parentFlow == "row" && n.Layout.FillWidth || parentFlow == "column" && n.Layout.FillHeight {
				addStyle("flex", "1 1 auto")
				if parentFlow == "row" {
					wHandled = true
				} else {
					hHandled = true
				}
			}
			if parentFlow == "row" && n.Layout.FillHeight {
				addStyle("align-self", "stretch")
				hHandled = true
			}
			if parentFlow == "column" && n.Layout.FillWidth {
				addStyle("align-self", "stretch")
				wHandled = true
			}
		}
		if !wHandled && n.W > 0 && (n.Layout == nil || !n.Layout.HugWidth) {
			addStyle("width", webPx(n.W))
		}
		if !hHandled && n.H > 0 && (n.Layout == nil || !n.Layout.HugHeight) {
			addStyle("height", webPx(n.H))
		}
	}

	if n.Layout != nil {
		if n.Layout.MinWidth > 0 {
			addStyle("min-width", webPx(n.Layout.MinWidth))
		}
		if n.Layout.MaxWidth > 0 {
			addStyle("max-width", webPx(n.Layout.MaxWidth))
		}
		if n.Layout.MinHeight > 0 {
			addStyle("min-height", webPx(n.Layout.MinHeight))
		}
		if n.Layout.MaxHeight > 0 {
			addStyle("max-height", webPx(n.Layout.MaxHeight))
		}
	}

	// Custom PNG asset replacement
	if data, ok := g.opts.Assets[n.ID]; ok {
		file := "layer-" + SafeName(n.ID) + ".png"
		g.binary[file] = data
		src := placeholderImageURL(n, g.opts)
		return g.emitElement(n, "img", indent, styles, "", ` src="`+html.EscapeString(src)+`" alt="`+html.EscapeString(n.Name)+`"`)
	}

	// Inline SVG
	if g.opts.EmbedVectors && isVectorLikeNode(n) {
		if svg := renderNodeSVG(n, g.isJSX()); svg != "" {
			return g.emitElement(n, "div", indent, styles, svg, "")
		}
	}

	// Layout
	childFlow := ""
	kids := n.Children
	if n.Layout != nil && n.Layout.Mode == "GRID" {
		addStyle("display", "grid")
		if len(n.Layout.GridColumns) > 0 {
			addStyle("grid-template-columns", strings.Join(n.Layout.GridColumns, " "))
		}
		if len(n.Layout.GridRows) > 0 {
			addStyle("grid-template-rows", strings.Join(n.Layout.GridRows, " "))
		}
		if n.Layout.GridColGap > 0 {
			addStyle("column-gap", webPx(n.Layout.GridColGap))
		}
		if n.Layout.GridRowGap > 0 {
			addStyle("row-gap", webPx(n.Layout.GridRowGap))
		}
		childFlow = "grid"
	} else if fk, dir, align := webFlow(n); dir != "" {
		kids = fk
		childFlow = dir
		addStyle("display", "flex")
		addStyle("flex-direction", dir)
		addStyle("align-items", align)
		if n.Layout.Primary != "" {
			addStyle("justify-content", n.Layout.Primary)
		}
		if n.Layout.Gap > 0 && n.Layout.Primary != "space-between" {
			addStyle("gap", webPx(n.Layout.Gap))
		}
		if n.Layout.PaddingTop > 0 || n.Layout.PaddingR > 0 || n.Layout.PaddingB > 0 || n.Layout.PaddingL > 0 {
			addStyle("padding", fmt.Sprintf("%s %s %s %s", webPx(n.Layout.PaddingTop), webPx(n.Layout.PaddingR), webPx(n.Layout.PaddingB), webPx(n.Layout.PaddingL)))
		}
	} else if n.Layout != nil && (n.Layout.Mode == "HORIZONTAL" || n.Layout.Mode == "VERTICAL") && n.Layout.Wrap {
		childFlow = "row"
		if n.Layout.Mode == "VERTICAL" {
			childFlow = "column"
		}
		addStyle("display", "flex")
		addStyle("flex-direction", childFlow)
		addStyle("flex-wrap", "wrap")
		if n.Layout.Gap > 0 {
			addStyle("gap", webPx(n.Layout.Gap))
		}
		if n.Layout.PaddingTop > 0 || n.Layout.PaddingR > 0 || n.Layout.PaddingB > 0 || n.Layout.PaddingL > 0 {
			addStyle("padding", fmt.Sprintf("%s %s %s %s", webPx(n.Layout.PaddingTop), webPx(n.Layout.PaddingR), webPx(n.Layout.PaddingB), webPx(n.Layout.PaddingL)))
		}
	}

	if n.ClipsContent && len(n.Children) > 0 {
		addStyle("overflow", "hidden")
	}
	if n.Opacity != nil && *n.Opacity < 0.995 {
		addStyle("opacity", fmtCodeNum(*n.Opacity))
	}
	if math.Abs(n.Rotation) > 0.01 {
		addStyle("transform", fmt.Sprintf("rotate(%sdeg)", fmtCodeNum(n.Rotation)))
	}
	if bm := cssBlendMode(n.BlendMode); bm != "" {
		addStyle("mix-blend-mode", bm)
	}
	if n.Type == "ELLIPSE" {
		addStyle("border-radius", "50%")
	} else if n.Radius != "" {
		addStyle("border-radius", n.Radius)
	}

	// Fills
	if n.Text == nil && !isVectorLikeNode(n) {
		if p := primaryFillPaint(n); p != nil {
			if p.Type == "IMAGE" {
				src := placeholderImageURL(n, g.opts)
				addStyle("background-image", fmt.Sprintf("url(%q)", src))
				addStyle("background-size", "cover")
				addStyle("background-position", "center")
			} else if bg := paintToCSSColor(*p, g.opts.UseColorVariables); bg != "" {
				addStyle("background", bg)
			}
		}
	}

	// Strokes
	if sw, sc, _, dashed := primaryStroke(n); sw > 0 && sc != "" {
		style := "solid"
		if dashed {
			style = "dashed"
		}
		addStyle("border", fmt.Sprintf("%s %s %s", webPx(sw), style, sc))
	}

	// Effects
	var shadows []string
	for _, ef := range n.EffectDetails {
		switch ef.Type {
		case "DROP_SHADOW", "INNER_SHADOW":
			inset := ""
			if ef.Type == "INNER_SHADOW" {
				inset = "inset "
			}
			spread := ""
			if ef.Spread != 0 {
				spread = " " + webPx(ef.Spread)
			}
			shadows = append(shadows, fmt.Sprintf("%s%s %s %s%s %s", inset, webPx(ef.OffsetX), webPx(ef.OffsetY), webPx(ef.Radius), spread, ef.Color))
		case "LAYER_BLUR":
			if ef.Radius > 0 {
				addStyle("filter", fmt.Sprintf("blur(%s)", webPx(ef.Radius)))
			}
		case "BACKGROUND_BLUR":
			if ef.Radius > 0 {
				addStyle("backdrop-filter", fmt.Sprintf("blur(%s)", webPx(ef.Radius)))
			}
		}
	}
	if len(shadows) > 0 {
		addStyle("box-shadow", strings.Join(shadows, ", "))
	}

	// Typography
	if t := n.Text; t != nil {
		tStyles := make([]string, 0, 10)
		addT := func(k, v string) {
			if v != "" {
				decl := k + ": " + v
				styles = append(styles, decl)
				tStyles = append(tStyles, decl)
			}
		}
		addT("white-space", "pre-wrap")
		if t.Color != "" {
			addT("color", t.Color)
		}
		if t.FontSize > 0 {
			addT("font-size", webPx(t.FontSize))
		}
		if t.FontWeight > 0 {
			addT("font-weight", fmtCodeNum(t.FontWeight))
		}
		if t.Italic {
			addT("font-style", "italic")
		}
		if t.FontFamily != "" && webFamily.MatchString(t.FontFamily) {
			addT("font-family", fmt.Sprintf("%q, sans-serif", t.FontFamily))
		}
		if t.LineHeight != "" {
			addT("line-height", t.LineHeight)
		}
		if t.LetterSpacing != "" {
			addT("letter-spacing", t.LetterSpacing)
		}
		if t.AlignH != "" {
			addT("text-align", strings.ToLower(t.AlignH))
		}
		switch t.Decoration {
		case "UNDERLINE":
			addT("text-decoration", "underline")
		case "STRIKETHROUGH":
			addT("text-decoration", "line-through")
		}
		switch t.TextCase {
		case "UPPER":
			addT("text-transform", "uppercase")
		case "LOWER":
			addT("text-transform", "lowercase")
		case "TITLE":
			addT("text-transform", "capitalize")
		}
		if t.ParagraphIndent != 0 {
			addT("text-indent", webPx(t.ParagraphIndent))
		}
		if t.MaxLines > 0 {
			addT("display", "-webkit-box")
			addT("-webkit-box-orient", "vertical")
			addT("-webkit-line-clamp", fmt.Sprintf("%d", t.MaxLines))
			addT("overflow", "hidden")
		}
		g.textStyles = append(g.textStyles, "// "+truncateStr(t.Text, 40)+"\n"+strings.Join(tStyles, ";\n"))

		return g.emitElement(n, "div", indent, styles, g.textBody(t), "")
	}

	if len(kids) == 0 {
		return g.emitElement(n, "div", indent, styles, "", "")
	}
	childStrs := make([]string, 0, len(kids))
	for _, ch := range kids {
		childStrs = append(childStrs, g.renderNode(ch, n, childFlow, depth+1, false))
	}
	return g.emitElement(n, "div", indent, styles, "\n"+strings.Join(childStrs, "\n")+"\n"+indent, "")
}

func webTextLiteral(s string, jsx bool) string {
	if jsx {
		return "{" + escapeQuotedString(s) + "}"
	}
	return html.EscapeString(s)
}

// 只输出片段相对父文本的变化，保持未覆盖的字体和排版继承。
func (g *richWebGen) textBody(t *SpecText) string {
	jsx := g.isJSX()
	if len(t.Runs) == 0 {
		return webTextLiteral(t.Text, jsx)
	}
	var out strings.Builder
	consumed := 0
	for _, run := range t.Runs {
		if !strings.HasPrefix(t.Text[consumed:], run.Text) {
			return webTextLiteral(t.Text, jsx)
		}
		consumed += len(run.Text)
		var styles []string
		add := func(prop, value string) {
			if jsx {
				styles = append(styles, cssPropToCamel(prop)+": "+escapeQuotedString(value))
			} else {
				styles = append(styles, prop+": "+value)
			}
		}
		if run.Color != "" && run.Color != t.Color {
			if _, ok := parseColorString(run.Color); ok {
				add("color", run.Color)
			}
		}
		if run.FontSize > 0 && run.FontSize != t.FontSize {
			add("font-size", webPx(run.FontSize))
		}
		if run.FontWeight > 0 && run.FontWeight != t.FontWeight {
			add("font-weight", fmtCodeNum(run.FontWeight))
		}
		if run.FontFamily != t.FontFamily && webFamily.MatchString(run.FontFamily) {
			add("font-family", fmt.Sprintf("%q, sans-serif", run.FontFamily))
		}
		if run.Italic != t.Italic {
			if run.Italic {
				add("font-style", "italic")
			} else {
				add("font-style", "normal")
			}
		}
		if run.Decoration != t.Decoration {
			switch run.Decoration {
			case "UNDERLINE":
				add("text-decoration", "underline")
			case "STRIKETHROUGH":
				add("text-decoration", "line-through")
			}
		}
		body := webTextLiteral(run.Text, jsx)
		switch {
		case len(styles) == 0:
			out.WriteString(body)
		case jsx:
			fmt.Fprintf(&out, "<span style={{ %s }}>%s</span>", strings.Join(styles, ", "), body)
		default:
			fmt.Fprintf(&out, `<span style="%s">%s</span>`, html.EscapeString(strings.Join(styles, "; ")), body)
		}
	}
	if consumed < len(t.Text) {
		out.WriteString(webTextLiteral(t.Text[consumed:], jsx))
	}
	return out.String()
}

func (g *richWebGen) emitElement(n *SpecNode, tag, indent string, styles []string, inner, extraAttrs string) string {
	dataAttr := ""
	if g.opts.ShowLayerNames && n.Name != "" {
		dataAttr = fmt.Sprintf(` data-layer="%s"`, html.EscapeString(n.Name))
	}
	if g.mode == "styled-components" {
		comp := g.allocStyledName(n)
		cssBlock := "  " + strings.Join(styles, ";\n  ") + ";"
		g.styledDefs = append(g.styledDefs, fmt.Sprintf("const %s = styled.%s`\n%s\n`;", comp, tag, cssBlock))
		if tag == "img" || inner == "" {
			return fmt.Sprintf("%s<%s%s%s />", indent, comp, dataAttr, extraAttrs)
		}
		return fmt.Sprintf("%s<%s%s%s>%s</%s>", indent, comp, dataAttr, extraAttrs, inner, comp)
	}
	cls := g.allocClass(n)
	if len(styles) > 0 {
		g.cssRules = append(g.cssRules, fmt.Sprintf(".%s {\n  %s;\n}", cls, strings.Join(styles, ";\n  ")))
	}
	classAttr := "class"
	if g.isJSX() {
		classAttr = "className"
	}
	if tag == "img" {
		return fmt.Sprintf(`%s<img %s="%s"%s%s />`, indent, classAttr, cls, dataAttr, extraAttrs)
	}
	if inner == "" && g.isJSX() {
		return fmt.Sprintf(`%s<%s %s="%s"%s%s />`, indent, tag, classAttr, cls, dataAttr, extraAttrs)
	}
	return fmt.Sprintf(`%s<%s %s="%s"%s%s>%s</%s>`, indent, tag, classAttr, cls, dataAttr, extraAttrs, inner, tag)
}
