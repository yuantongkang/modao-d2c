package modao

import (
	"fmt"
	"html"
	"math"
	"regexp"
	"strings"
)

var reTwigComponentName = regexp.MustCompile(`^[A-Za-z][\w-]*(?::[A-Za-z][\w-]*)*$`)

type tailwindGen struct {
	opts       CodegenOptions
	mode       string // html | jsx | vue | twig
	nodes      int
	textStyles []string
	binary     map[string][]byte
}

func generateTailwindCode(roots []*SpecNode, opts CodegenOptions) (code, textStyles string, nodes int, binary map[string][]byte) {
	mode := "html"
	switch opts.Target {
	case "react-tailwind":
		mode = "jsx"
	case "vue-tailwind":
		mode = "vue"
	case "twig":
		mode = "twig"
	}
	g := &tailwindGen{opts: opts, mode: mode, binary: map[string][]byte{}}

	if sel := DetectResponsiveSelection(roots); sel != nil {
		markup, css := RenderResponsiveWeb(sel, func(n *SpecNode) string {
			var out strings.Builder
			g.renderNode(&out, n, nil, "", 0, true)
			return out.String()
		})
		switch mode {
		case "jsx":
			styleEl := fmt.Sprintf("<style>{%s}</style>", escapeQuotedString(css))
			code = "<>\n" + styleEl + "\n" + markup + "\n</>"
		case "vue":
			code = "<template>\n" + markup + "\n</template>\n\n<style scoped>\n" + css + "\n</style>\n"
		case "twig":
			code = escapeTwigDelimiters("<style>\n" + css + "\n</style>\n" + markup)
		default:
			code = "<style>\n" + css + "\n</style>\n" + markup
		}
	} else {
		var out strings.Builder
		for i, r := range roots {
			if i > 0 {
				out.WriteByte('\n')
			}
			g.renderNode(&out, r, nil, "", 0, opts.Responsive)
		}
		body := out.String()
		switch mode {
		case "jsx":
			if len(roots) > 1 {
				code = "<>\n" + indentLines(body, 2) + "\n</>"
			} else {
				code = body
			}
		case "vue":
			code = "<template>\n" + indentLines(body, 2) + "\n</template>\n"
		case "twig":
			code = escapeTwigDelimiters(body)
		default:
			code = body
		}
	}

	ts := "// No text styles in this selection"
	if len(g.textStyles) > 0 {
		ts = strings.Join(g.textStyles, "\n---\n")
	}
	return code, ts, g.nodes, g.binary
}

func escapeTwigDelimiters(s string) string {
	s = strings.ReplaceAll(s, "{{", "&#123;{")
	s = strings.ReplaceAll(s, "{%", "&#123;%")
	s = strings.ReplaceAll(s, "{#", "&#123;#")
	return s
}

func (g *tailwindGen) isJSX() bool { return g.mode == "jsx" }

func (g *tailwindGen) renderNode(out *strings.Builder, n, parent *SpecNode, parentFlow string, depth int, responsiveRoot bool) {
	if n == nil {
		return
	}
	g.nodes++
	indent := strings.Repeat("  ", depth)
	out.WriteString(indent)
	classAttr := "class"
	if g.isJSX() {
		classAttr = "className"
	}

	// Twig Symfony UX component instance
	if g.mode == "twig" && n.Type == "INSTANCE" && !strings.HasPrefix(n.Name, "HTML:") && !strings.HasPrefix(n.Name, "TwigContent") && reTwigComponentName.MatchString(n.Name) {
		tag := "twig:" + n.Name
		out.WriteString("<" + tag)
		hasContent := false
		for _, ch := range n.Children {
			if ch != nil && strings.HasPrefix(ch.Name, "TwigContent") {
				if !hasContent {
					out.WriteByte('>')
					hasContent = true
				}
				out.WriteByte('\n')
				g.renderNode(out, ch, n, "", depth+1, false)
			}
		}
		if hasContent {
			out.WriteString("\n" + indent + "</" + tag + ">")
		} else {
			out.WriteString(" />")
		}
		return
	}

	classes := make([]string, 0, 16)
	var inlineStyles []string

	// Placement & sizing
	isAbs := parent != nil && (parentFlow == "" || (n.Layout != nil && n.Layout.Absolute))
	if parent == nil {
		classes = append(classes, "relative")
		if responsiveRoot {
			classes = append(classes, "w-full")
		} else if n.W > 0 {
			classes = append(classes, "w-"+pxToTailwindSize(g.opts, n.W))
		}
		if n.H > 0 {
			classes = append(classes, "h-"+pxToTailwindSize(g.opts, n.H))
		}
	} else if isAbs {
		classes = append(classes, "absolute")
		if g.opts.Responsive {
			classes = append(classes, g.responsiveAbsClasses(n, parent)...)
		} else {
			classes = append(classes,
				"left-"+pxToTailwindSize(g.opts, n.X-parent.X),
				"top-"+pxToTailwindSize(g.opts, n.Y-parent.Y),
			)
			if n.W > 0 {
				classes = append(classes, "w-"+pxToTailwindSize(g.opts, n.W))
			}
			if n.H > 0 {
				classes = append(classes, "h-"+pxToTailwindSize(g.opts, n.H))
			}
		}
	} else {
		classes = append(classes, "relative")
		wHandled, hHandled := false, false
		if n.Layout != nil {
			if parentFlow == "row" && n.Layout.FillWidth || parentFlow == "column" && n.Layout.FillHeight {
				classes = append(classes, "flex-1")
				if parentFlow == "row" {
					wHandled = true
				} else {
					hHandled = true
				}
			}
			if parentFlow == "row" && n.Layout.FillHeight {
				classes = append(classes, "self-stretch")
				hHandled = true
			}
			if parentFlow == "column" && n.Layout.FillWidth {
				classes = append(classes, "self-stretch")
				wHandled = true
			}
		}
		if !wHandled && n.W > 0 {
			if n.Layout == nil || !n.Layout.HugWidth {
				classes = append(classes, "w-"+pxToTailwindSize(g.opts, n.W))
			}
		}
		if !hHandled && n.H > 0 {
			if n.Layout == nil || !n.Layout.HugHeight {
				classes = append(classes, "h-"+pxToTailwindSize(g.opts, n.H))
			}
		}
	}

	if n.Layout != nil {
		if n.Layout.MinWidth > 0 {
			classes = append(classes, "min-w-"+pxToTailwindSize(g.opts, n.Layout.MinWidth))
		}
		if n.Layout.MaxWidth > 0 {
			classes = append(classes, "max-w-"+pxToTailwindSize(g.opts, n.Layout.MaxWidth))
		}
		if n.Layout.MinHeight > 0 {
			classes = append(classes, "min-h-"+pxToTailwindSize(g.opts, n.Layout.MinHeight))
		}
		if n.Layout.MaxHeight > 0 {
			classes = append(classes, "max-h-"+pxToTailwindSize(g.opts, n.Layout.MaxHeight))
		}
	}

	// Custom PNG asset replacement
	if data, ok := g.opts.Assets[n.ID]; ok {
		file := "layer-" + SafeName(n.ID) + ".png"
		g.binary[file] = data
		src := placeholderImageURL(n, g.opts)
		classes = applyTailwindPrefix(classes, g.opts)
		clsStr := strings.Join(classes, " ")
		fmt.Fprintf(out, `<img %s="%s" src="%s" alt="%s" />`, classAttr, html.EscapeString(clsStr), html.EscapeString(src), html.EscapeString(n.Name))
		return
	}

	// Inline SVG for vector nodes
	if g.opts.EmbedVectors && isVectorLikeNode(n) {
		if svg := renderNodeSVG(n, g.isJSX()); svg != "" {
			classes = applyTailwindPrefix(classes, g.opts)
			clsStr := strings.Join(classes, " ")
			fmt.Fprintf(out, `<div %s="%s">%s</div>`, classAttr, html.EscapeString(clsStr), svg)
			return
		}
	}

	// Container layout (Grid / Flexbox)
	childFlow := ""
	kids := n.Children
	if n.Layout != nil && n.Layout.Mode == "GRID" {
		classes = append(classes, "grid")
		if len(n.Layout.GridColumns) > 0 {
			classes = append(classes, fmt.Sprintf("grid-cols-[%s]", strings.Join(n.Layout.GridColumns, "_")))
		}
		if len(n.Layout.GridRows) > 0 {
			classes = append(classes, fmt.Sprintf("grid-rows-[%s]", strings.Join(n.Layout.GridRows, "_")))
		}
		if n.Layout.GridColGap > 0 {
			classes = append(classes, "gap-x-"+pxToTailwindSize(g.opts, n.Layout.GridColGap))
		}
		if n.Layout.GridRowGap > 0 {
			classes = append(classes, "gap-y-"+pxToTailwindSize(g.opts, n.Layout.GridRowGap))
		}
		childFlow = "grid"
	} else if fk, dir, align := webFlow(n); dir != "" {
		kids = fk
		childFlow = dir
		classes = append(classes, "flex")
		if dir == "column" {
			classes = append(classes, "flex-col")
		}
		switch align {
		case "center":
			classes = append(classes, "items-center")
		case "flex-end":
			classes = append(classes, "items-end")
		case "baseline":
			classes = append(classes, "items-baseline")
		default:
			classes = append(classes, "items-start")
		}
		switch n.Layout.Primary {
		case "center":
			classes = append(classes, "justify-center")
		case "flex-end":
			classes = append(classes, "justify-end")
		case "space-between":
			classes = append(classes, "justify-between")
		default:
			classes = append(classes, "justify-start")
		}
		if n.Layout.Gap > 0 && n.Layout.Primary != "space-between" {
			classes = append(classes, "gap-"+pxToTailwindSize(g.opts, n.Layout.Gap))
		}
		if n.Layout.Wrap {
			classes = append(classes, "flex-wrap")
			if n.Layout.CounterGap > 0 {
				axis := "y"
				if dir == "column" {
					axis = "x"
				}
				classes = append(classes, "gap-"+axis+"-"+pxToTailwindSize(g.opts, n.Layout.CounterGap))
			}
		}
		classes = append(classes, tailwindPaddingClasses(g.opts, n.Layout)...)
	} else if n.Layout != nil && (n.Layout.Mode == "HORIZONTAL" || n.Layout.Mode == "VERTICAL") && n.Layout.Wrap {
		childFlow = "row"
		if n.Layout.Mode == "VERTICAL" {
			childFlow = "column"
		}
		classes = append(classes, "flex", "flex-wrap")
		if childFlow == "column" {
			classes = append(classes, "flex-col")
		}
		if n.Layout.Gap > 0 {
			classes = append(classes, "gap-"+pxToTailwindSize(g.opts, n.Layout.Gap))
		}
		classes = append(classes, tailwindPaddingClasses(g.opts, n.Layout)...)
	}

	if n.ClipsContent && len(n.Children) > 0 {
		classes = append(classes, "overflow-hidden")
	}
	if n.Opacity != nil && *n.Opacity < 0.995 {
		classes = append(classes, tailwindOpacityClass(g.opts, *n.Opacity))
	}
	if math.Abs(n.Rotation) > 0.01 {
		classes = append(classes, fmt.Sprintf("rotate-[%sdeg]", fmtCodeNum(n.Rotation)))
	}
	if bm := cssBlendMode(n.BlendMode); bm != "" {
		classes = append(classes, "mix-blend-"+bm)
	}

	// Radius
	if n.Type == "ELLIPSE" {
		classes = append(classes, "rounded-full")
	} else if tl, tr, br, bl, uniform, ok := parseRadiusValues(n.Radius); ok {
		if uniform {
			classes = append(classes, pxToTailwindRadius(g.opts, tl))
		} else {
			if tl > 0 {
				classes = append(classes, "rounded-tl-["+fmtCodeNum(tl)+"px]")
			}
			if tr > 0 {
				classes = append(classes, "rounded-tr-["+fmtCodeNum(tr)+"px]")
			}
			if br > 0 {
				classes = append(classes, "rounded-br-["+fmtCodeNum(br)+"px]")
			}
			if bl > 0 {
				classes = append(classes, "rounded-bl-["+fmtCodeNum(bl)+"px]")
			}
		}
	}

	// Background / Fill
	if n.Text == nil && !isVectorLikeNode(n) {
		if p := primaryFillPaint(n); p != nil {
			switch {
			case p.Type == "SOLID":
				if cls := tailwindColorClass(g.opts, "bg", p.Color, p.VariableName); cls != "" {
					classes = append(classes, cls)
				}
			case strings.HasPrefix(p.Type, "GRADIENT_"):
				if grad := paintToCSSGradient(*p); grad != "" {
					inlineStyles = append(inlineStyles, "background: "+grad)
				}
			case p.Type == "IMAGE":
				src := placeholderImageURL(n, g.opts)
				classes = append(classes, "bg-cover", "bg-center")
				inlineStyles = append(inlineStyles, "background-image: url('"+src+"')")
			}
		}
	}

	// Strokes / Borders
	if sw, sc, _, dashed := primaryStroke(n); sw > 0 && sc != "" {
		if sw == 1 {
			classes = append(classes, "border")
		} else if sw == 2 || sw == 4 || sw == 8 || g.opts.useTailwind4() {
			classes = append(classes, "border-"+fmtCodeNum(sw))
		} else {
			classes = append(classes, "border-["+fmtCodeNum(sw)+"px]")
		}
		if dashed {
			classes = append(classes, "border-dashed")
		}
		if cls := tailwindColorClass(g.opts, "border", sc, ""); cls != "" {
			classes = append(classes, cls)
		}
	}

	// Shadows & blurs
	var shadows []string
	for _, ef := range n.EffectDetails {
		switch ef.Type {
		case "DROP_SHADOW", "INNER_SHADOW":
			inset := ""
			if ef.Type == "INNER_SHADOW" {
				inset = "inset_"
			}
			spread := ""
			if ef.Spread != 0 {
				spread = "_" + fmtCodeNum(ef.Spread) + "px"
			}
			c := strings.ReplaceAll(ef.Color, " ", "")
			shadows = append(shadows, fmt.Sprintf("%s%spx_%spx_%spx%s_%s", inset, fmtCodeNum(ef.OffsetX), fmtCodeNum(ef.OffsetY), fmtCodeNum(ef.Radius), spread, c))
		case "LAYER_BLUR":
			if ef.Radius > 0 {
				classes = append(classes, pxToTailwindBlur(g.opts, ef.Radius, false))
			}
		case "BACKGROUND_BLUR":
			if ef.Radius > 0 {
				classes = append(classes, pxToTailwindBlur(g.opts, ef.Radius, true))
			}
		}
	}
	if len(shadows) > 0 {
		classes = append(classes, "shadow-["+strings.Join(shadows, ",")+"]")
	}

	// Typography
	var textContent string
	if t := n.Text; t != nil {
		tClasses := make([]string, 0, 10)
		if strings.ContainsAny(t.Text, "\n\t") || strings.Contains(t.Text, "  ") {
			tClasses = append(tClasses, "whitespace-pre-wrap")
		}
		if t.Color != "" {
			if cls := tailwindColorClass(g.opts, "text", t.Color, ""); cls != "" {
				tClasses = append(tClasses, cls)
			}
		}
		if t.FontSize > 0 {
			tClasses = append(tClasses, pxToTailwindFontSize(g.opts, t.FontSize))
		}
		if fw := tailwindFontWeight(t.FontWeight); fw != "" {
			tClasses = append(tClasses, fw)
		}
		if t.Italic {
			tClasses = append(tClasses, "italic")
		}
		if t.FontFamily != "" {
			tClasses = append(tClasses, "font-['"+strings.ReplaceAll(t.FontFamily, " ", "_")+"']")
		}
		if t.LineHeight != "" {
			tClasses = append(tClasses, "leading-["+t.LineHeight+"]")
		}
		if t.LetterSpacing != "" {
			tClasses = append(tClasses, "tracking-["+t.LetterSpacing+"]")
		}
		switch strings.ToLower(t.AlignH) {
		case "center":
			tClasses = append(tClasses, "text-center")
		case "right":
			tClasses = append(tClasses, "text-right")
		case "justify":
			tClasses = append(tClasses, "text-justify")
		}
		switch t.Decoration {
		case "UNDERLINE":
			tClasses = append(tClasses, "underline")
		case "STRIKETHROUGH":
			tClasses = append(tClasses, "line-through")
		}
		switch t.TextCase {
		case "UPPER":
			tClasses = append(tClasses, "uppercase")
		case "LOWER":
			tClasses = append(tClasses, "lowercase")
		case "TITLE":
			tClasses = append(tClasses, "capitalize")
		}
		if t.MaxLines > 0 {
			if t.MaxLines <= 6 {
				tClasses = append(tClasses, fmt.Sprintf("line-clamp-%d", t.MaxLines))
			} else {
				tClasses = append(tClasses, fmt.Sprintf("line-clamp-[%d]", t.MaxLines))
			}
		}
		classes = append(classes, tClasses...)
		g.textStyles = append(g.textStyles, "// "+truncateStr(t.Text, 40)+"\n"+strings.Join(applyTailwindPrefix(tClasses, g.opts), "\n"))

		if len(t.Runs) > 0 {
			var sb strings.Builder
			consumed := 0
			for _, run := range t.Runs {
				if !strings.HasPrefix(t.Text[consumed:], run.Text) {
					sb.Reset()
					consumed = 0
					break
				}
				consumed += len(run.Text)
				var rc []string
				if run.Color != "" && run.Color != t.Color {
					if cls := tailwindColorClass(g.opts, "text", run.Color, ""); cls != "" {
						rc = append(rc, cls)
					}
				}
				if run.FontSize > 0 && run.FontSize != t.FontSize {
					rc = append(rc, pxToTailwindFontSize(g.opts, run.FontSize))
				}
				if run.FontWeight > 0 && run.FontWeight != t.FontWeight {
					if fw := tailwindFontWeight(run.FontWeight); fw != "" {
						rc = append(rc, fw)
					}
				}
				if run.FontFamily != t.FontFamily && webFamily.MatchString(run.FontFamily) {
					rc = append(rc, "font-['"+strings.ReplaceAll(run.FontFamily, " ", "_")+"']")
				}
				if run.Italic && !t.Italic {
					rc = append(rc, "italic")
				} else if !run.Italic && t.Italic {
					rc = append(rc, "not-italic")
				}
				if run.Decoration != t.Decoration {
					switch run.Decoration {
					case "UNDERLINE":
						rc = append(rc, "underline")
					case "STRIKETHROUGH":
						rc = append(rc, "line-through")
					}
				}
				rc = applyTailwindPrefix(rc, g.opts)
				body := webTextLiteral(run.Text, g.isJSX())
				if len(rc) > 0 {
					fmt.Fprintf(&sb, `<span %s="%s">%s</span>`, classAttr, html.EscapeString(strings.Join(rc, " ")), body)
				} else {
					sb.WriteString(body)
				}
			}
			if consumed < len(t.Text) {
				sb.WriteString(webTextLiteral(t.Text[consumed:], g.isJSX()))
			}
			textContent = sb.String()
		} else {
			textContent = webTextLiteral(t.Text, g.isJSX())
		}
	}

	classes = applyTailwindPrefix(classes, g.opts)
	out.WriteString("<div")
	if g.opts.ShowLayerNames && n.Name != "" {
		fmt.Fprintf(out, ` data-layer="%s"`, html.EscapeString(n.Name))
	}
	if len(classes) > 0 {
		out.WriteString(" " + classAttr + `="`)
		out.WriteString(html.EscapeString(strings.Join(classes, " ")))
		out.WriteByte('"')
	}
	if len(inlineStyles) > 0 {
		if g.isJSX() {
			var jsxPairs []string
			for _, st := range inlineStyles {
				k, v, _ := strings.Cut(st, ":")
				jsxPairs = append(jsxPairs, cssPropToCamel(strings.TrimSpace(k))+": "+escapeQuotedString(strings.TrimSpace(v)))
			}
			fmt.Fprintf(out, ` style={{ %s }}`, strings.Join(jsxPairs, ", "))
		} else {
			fmt.Fprintf(out, ` style="%s"`, html.EscapeString(strings.Join(inlineStyles, "; ")))
		}
	}

	if textContent == "" && len(kids) == 0 && g.isJSX() {
		out.WriteString(" />")
		return
	}
	out.WriteByte('>')
	if textContent != "" {
		out.WriteString(textContent)
	} else if len(kids) > 0 {
		for _, ch := range kids {
			out.WriteByte('\n')
			g.renderNode(out, ch, n, childFlow, depth+1, false)
		}
		out.WriteByte('\n')
		out.WriteString(indent)
	}
	out.WriteString("</div>")
}

func (g *tailwindGen) responsiveAbsClasses(n, parent *SpecNode) []string {
	var out []string
	dx, dy := n.X-parent.X, n.Y-parent.Y
	switch n.HorizontalConstraint {
	case "MAX":
		out = append(out, "right-"+pxToTailwindSize(g.opts, parent.W-dx-n.W), "w-"+pxToTailwindSize(g.opts, n.W))
	case "STRETCH":
		out = append(out, "left-"+pxToTailwindSize(g.opts, dx), "right-"+pxToTailwindSize(g.opts, parent.W-dx-n.W))
	case "CENTER":
		delta := dx - parent.W/2
		sign := "+"
		if delta < 0 {
			sign = "-"
		}
		out = append(out, fmt.Sprintf("left-[calc(50%%%s%spx)]", sign, fmtCodeNum(math.Abs(delta))), "w-"+pxToTailwindSize(g.opts, n.W))
	case "SCALE":
		if parent.W > 0 {
			out = append(out, fmt.Sprintf("left-[%s%%]", fmtCodeNum(dx/parent.W*100)), fmt.Sprintf("w-[%s%%]", fmtCodeNum(n.W/parent.W*100)))
		}
	default:
		out = append(out, "left-"+pxToTailwindSize(g.opts, dx), "w-"+pxToTailwindSize(g.opts, n.W))
	}
	switch n.VerticalConstraint {
	case "MAX":
		out = append(out, "bottom-"+pxToTailwindSize(g.opts, parent.H-dy-n.H), "h-"+pxToTailwindSize(g.opts, n.H))
	case "STRETCH":
		out = append(out, "top-"+pxToTailwindSize(g.opts, dy), "bottom-"+pxToTailwindSize(g.opts, parent.H-dy-n.H))
	case "CENTER":
		delta := dy - parent.H/2
		sign := "+"
		if delta < 0 {
			sign = "-"
		}
		out = append(out, fmt.Sprintf("top-[calc(50%%%s%spx)]", sign, fmtCodeNum(math.Abs(delta))), "h-"+pxToTailwindSize(g.opts, n.H))
	case "SCALE":
		if parent.H > 0 {
			out = append(out, fmt.Sprintf("top-[%s%%]", fmtCodeNum(dy/parent.H*100)), fmt.Sprintf("h-[%s%%]", fmtCodeNum(n.H/parent.H*100)))
		}
	default:
		out = append(out, "top-"+pxToTailwindSize(g.opts, dy), "h-"+pxToTailwindSize(g.opts, n.H))
	}
	return out
}

func tailwindPaddingClasses(opts CodegenOptions, l *SpecAutoLayout) []string {
	if l == nil {
		return nil
	}
	pt, pr, pb, pl := l.PaddingTop, l.PaddingR, l.PaddingB, l.PaddingL
	if pt == 0 && pr == 0 && pb == 0 && pl == 0 {
		return nil
	}
	if pt == pr && pr == pb && pb == pl {
		return []string{"p-" + pxToTailwindSize(opts, pt)}
	}
	var out []string
	if pt == pb && pt > 0 {
		out = append(out, "py-"+pxToTailwindSize(opts, pt))
	} else {
		if pt > 0 {
			out = append(out, "pt-"+pxToTailwindSize(opts, pt))
		}
		if pb > 0 {
			out = append(out, "pb-"+pxToTailwindSize(opts, pb))
		}
	}
	if pl == pr && pl > 0 {
		out = append(out, "px-"+pxToTailwindSize(opts, pl))
	} else {
		if pl > 0 {
			out = append(out, "pl-"+pxToTailwindSize(opts, pl))
		}
		if pr > 0 {
			out = append(out, "pr-"+pxToTailwindSize(opts, pr))
		}
	}
	return out
}

func cssPropToCamel(prop string) string {
	parts := strings.Split(prop, "-")
	for i := 1; i < len(parts); i++ {
		if len(parts[i]) > 0 {
			parts[i] = strings.ToUpper(parts[i][:1]) + parts[i][1:]
		}
	}
	return strings.Join(parts, "")
}
