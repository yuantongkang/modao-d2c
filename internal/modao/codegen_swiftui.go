package modao

import (
	"fmt"
	"math"
	"strings"
)

type swiftUIGen struct {
	opts       CodegenOptions
	nodes      int
	textStyles []string
	binary     map[string][]byte
}

func generateSwiftUICode(roots []*SpecNode, opts CodegenOptions) (code, textStyles string, project *ProjectMetadata, nodes int, binary map[string][]byte) {
	g := &swiftUIGen{opts: opts, binary: map[string][]byte{}}
	sel := DetectResponsiveSelection(roots)
	structName := "ContentView"
	if sel != nil && sel.Name != "" {
		structName = toPascalIdent(sel.Name, "ContentView")
	} else if len(roots) > 0 && roots[0].Name != "" {
		structName = toPascalIdent(roots[0].Name, "ContentView")
	}

	var body string
	if sel != nil {
		body = RenderResponsiveSwiftUI(sel, func(n *SpecNode) string {
			return g.renderNode(n, nil, "")
		})
	} else if len(roots) == 1 {
		body = g.renderNode(roots[0], nil, "")
	} else {
		var parts []string
		for _, r := range roots {
			parts = append(parts, g.renderNode(r, nil, ""))
		}
		body = "VStack(alignment: .leading, spacing: 0) {\n" + indentLines(strings.Join(parts, "\n"), 2) + "\n}"
	}

	mode := opts.swiftUIMode()
	switch mode {
	case "struct":
		code = fmt.Sprintf("import SwiftUI\n\nstruct %s: View {\n  var body: some View {\n%s\n  }\n}\n", structName, indentLines(body, 4))
	case "preview":
		code = fmt.Sprintf("import SwiftUI\n\nstruct ContentView: View {\n  var body: some View {\n%s\n  }\n}\n\n#Preview {\n  ContentView()\n}\n", indentLines(body, 4))
	default:
		code = body
	}

	ts := "// No text styles in this selection"
	if len(g.textStyles) > 0 {
		ts = strings.Join(g.textStyles, "\n// ---\n")
	}
	project = &ProjectMetadata{Kind: "swiftui", Entry: structName}
	return code, ts, project, g.nodes, g.binary
}

func swiftColorLiteral(raw string) string {
	c, ok := parseColorString(raw)
	if !ok {
		return "Color.black"
	}
	if c.R == 0 && c.G == 0 && c.B == 0 && c.A >= 0.995 {
		return ".black"
	}
	if c.R == 255 && c.G == 255 && c.B == 255 && c.A >= 0.995 {
		return ".white"
	}
	r := float64(c.R) / 255.0
	g := float64(c.G) / 255.0
	b := float64(c.B) / 255.0
	base := fmt.Sprintf("Color(red: %.4f, green: %.4f, blue: %.4f)", r, g, b)
	if c.A < 0.995 {
		return fmt.Sprintf("%s.opacity(%s)", base, fmtCodeNum(c.A))
	}
	return base
}

func swiftFontWeight(w float64) string {
	switch int(math.Round(w/100.0)) * 100 {
	case 100:
		return ".ultraLight"
	case 200:
		return ".thin"
	case 300:
		return ".light"
	case 400:
		return ".regular"
	case 500:
		return ".medium"
	case 600:
		return ".semibold"
	case 700:
		return ".bold"
	case 800:
		return ".heavy"
	case 900:
		return ".black"
	default:
		return ".regular"
	}
}

func (g *swiftUIGen) renderNode(n, parent *SpecNode, parentFlow string) string {
	if n == nil {
		return "EmptyView()"
	}
	g.nodes++

	var base string
	var mods []string

	if data, ok := g.opts.Assets[n.ID]; ok {
		file := "layer-" + SafeName(n.ID) + ".png"
		g.binary[file] = data
		assetName := strings.TrimSuffix(file, ".png")
		base = fmt.Sprintf("Image(%s)\n  .resizable()\n  .scaledToFill()", escapeSwiftString(assetName))
	} else if t := n.Text; t != nil {
		base = fmt.Sprintf("Text(%s)", escapeSwiftString(t.Text))
		var tMods []string
		if t.FontFamily != "" && t.FontSize > 0 {
			tMods = append(tMods, fmt.Sprintf(".font(.custom(%s, size: %s))", escapeSwiftString(t.FontFamily), fmtCodeNum(t.FontSize)))
		} else if t.FontSize > 0 {
			tMods = append(tMods, fmt.Sprintf(".font(.system(size: %s, weight: %s))", fmtCodeNum(t.FontSize), swiftFontWeight(t.FontWeight)))
		}
		if t.FontWeight > 0 && t.FontFamily != "" {
			tMods = append(tMods, fmt.Sprintf(".fontWeight(%s)", swiftFontWeight(t.FontWeight)))
		}
		if t.Italic {
			tMods = append(tMods, ".italic()")
		}
		if t.Color != "" {
			tMods = append(tMods, fmt.Sprintf(".foregroundStyle(%s)", swiftColorLiteral(t.Color)))
		}
		if t.Decoration == "UNDERLINE" {
			tMods = append(tMods, ".underline()")
		} else if t.Decoration == "STRIKETHROUGH" {
			tMods = append(tMods, ".strikethrough()")
		}
		switch strings.ToLower(t.AlignH) {
		case "center":
			tMods = append(tMods, ".multilineTextAlignment(.center)")
		case "right":
			tMods = append(tMods, ".multilineTextAlignment(.trailing)")
		}
		if t.MaxLines > 0 {
			tMods = append(tMods, fmt.Sprintf(".lineLimit(%d)", t.MaxLines))
		}
		mods = append(mods, tMods...)
		g.textStyles = append(g.textStyles, "// "+truncateStr(t.Text, 40)+"\n"+strings.Join(tMods, "\n"))
	} else if len(n.Children) > 0 {
		if fk, dir, align := webFlow(n); dir != "" {
			var childViews []string
			for _, ch := range fk {
				childViews = append(childViews, g.renderNode(ch, n, dir))
			}
			stack := "HStack"
			alignArg := ".top"
			if dir == "column" {
				stack = "VStack"
				alignArg = ".leading"
				switch align {
				case "center":
					alignArg = ".center"
				case "flex-end":
					alignArg = ".trailing"
				}
			} else {
				switch align {
				case "center":
					alignArg = ".center"
				case "flex-end":
					alignArg = ".bottom"
				}
			}
			spacing := fmtCodeNum(n.Layout.Gap)
			if n.Layout.Primary == "space-between" && len(childViews) > 1 {
				var spaced []string
				for i, cv := range childViews {
					if i > 0 {
						spaced = append(spaced, "Spacer()")
					}
					spaced = append(spaced, cv)
				}
				childViews = spaced
				spacing = "0"
			}
			base = fmt.Sprintf("%s(alignment: %s, spacing: %s) {\n%s\n}", stack, alignArg, spacing, indentLines(strings.Join(childViews, "\n"), 2))
		} else if n.Layout != nil && n.Layout.Mode == "GRID" {
			var childViews []string
			for _, ch := range n.Children {
				childViews = append(childViews, g.renderNode(ch, n, "grid"))
			}
			cols := max(1, len(n.Layout.GridColumns))
			base = fmt.Sprintf("LazyVGrid(columns: Array(repeating: GridItem(.flexible(), spacing: %s), count: %d), spacing: %s) {\n%s\n}", fmtCodeNum(n.Layout.GridColGap), cols, fmtCodeNum(n.Layout.GridRowGap), indentLines(strings.Join(childViews, "\n"), 2))
		} else {
			var childViews []string
			for _, ch := range n.Children {
				childViews = append(childViews, g.renderNode(ch, n, ""))
			}
			base = fmt.Sprintf("ZStack(alignment: .topLeading) {\n%s\n}", indentLines(strings.Join(childViews, "\n"), 2))
		}
	} else {
		if n.Type == "ELLIPSE" {
			base = "Circle()"
		} else {
			base = "Rectangle()"
		}
		if p := primaryFillPaint(n); p != nil {
			mods = append(mods, g.fillModifier(p, true))
		} else {
			mods = append(mods, ".fill(.clear)")
		}
	}

	// Padding
	if l := n.Layout; l != nil && (l.PaddingTop > 0 || l.PaddingR > 0 || l.PaddingB > 0 || l.PaddingL > 0) {
		if l.PaddingTop == l.PaddingR && l.PaddingR == l.PaddingB && l.PaddingB == l.PaddingL {
			mods = append(mods, fmt.Sprintf(".padding(%s)", fmtCodeNum(l.PaddingTop)))
		} else {
			mods = append(mods, fmt.Sprintf(".padding(EdgeInsets(top: %s, leading: %s, bottom: %s, trailing: %s))", fmtCodeNum(l.PaddingTop), fmtCodeNum(l.PaddingL), fmtCodeNum(l.PaddingB), fmtCodeNum(l.PaddingR)))
		}
	}

	// Frame size
	if n.W > 0 || n.H > 0 {
		var fArgs []string
		if n.W > 0 {
			fArgs = append(fArgs, "width: "+fmtCodeNum(n.W))
		}
		if n.H > 0 {
			fArgs = append(fArgs, "height: "+fmtCodeNum(n.H))
		}
		mods = append(mods, fmt.Sprintf(".frame(%s)", strings.Join(fArgs, ", ")))
	}

	// Container background (for non-leaf shapes)
	if n.Text == nil && len(n.Children) > 0 {
		if p := primaryFillPaint(n); p != nil {
			mods = append(mods, g.fillModifier(p, false))
		}
	}

	// Corner radius
	if n.Type != "ELLIPSE" {
		if tl, _, _, _, _, ok := parseRadiusValues(n.Radius); ok {
			mods = append(mods, fmt.Sprintf(".cornerRadius(%s)", fmtCodeNum(tl)))
		}
	}

	// Border overlay
	if sw, sc, _, _ := primaryStroke(n); sw > 0 && sc != "" {
		shape := "Rectangle()"
		if n.Type == "ELLIPSE" {
			shape = "Circle()"
		} else if tl, _, _, _, _, ok := parseRadiusValues(n.Radius); ok {
			shape = fmt.Sprintf("RoundedRectangle(cornerRadius: %s)", fmtCodeNum(tl))
		}
		mods = append(mods, fmt.Sprintf(".overlay(%s.stroke(%s, lineWidth: %s))", shape, swiftColorLiteral(sc), fmtCodeNum(sw)))
	}

	// Shadows & blur
	for _, ef := range n.EffectDetails {
		switch ef.Type {
		case "DROP_SHADOW":
			mods = append(mods, fmt.Sprintf(".shadow(color: %s, radius: %s, x: %s, y: %s)", swiftColorLiteral(ef.Color), fmtCodeNum(ef.Radius/2.0), fmtCodeNum(ef.OffsetX), fmtCodeNum(ef.OffsetY)))
		case "LAYER_BLUR":
			if ef.Radius > 0 {
				mods = append(mods, fmt.Sprintf(".blur(radius: %s)", fmtCodeNum(ef.Radius)))
			}
		}
	}

	if n.ClipsContent && len(n.Children) > 0 {
		mods = append(mods, ".clipped()")
	}
	if n.Opacity != nil && *n.Opacity < 0.995 {
		mods = append(mods, fmt.Sprintf(".opacity(%s)", fmtCodeNum(*n.Opacity)))
	}
	if math.Abs(n.Rotation) > 0.01 {
		mods = append(mods, fmt.Sprintf(".rotationEffect(.degrees(%s))", fmtCodeNum(n.Rotation)))
	}

	// Absolute offset inside ZStack
	if parent != nil && (parentFlow == "" || (n.Layout != nil && n.Layout.Absolute)) {
		dx, dy := n.X-parent.X, n.Y-parent.Y
		if dx != 0 || dy != 0 {
			mods = append(mods, fmt.Sprintf(".offset(x: %s, y: %s)", fmtCodeNum(dx), fmtCodeNum(dy)))
		}
	}

	if len(mods) == 0 {
		return base
	}
	return base + "\n" + indentLines(strings.Join(mods, "\n"), 2)
}

func (g *swiftUIGen) fillModifier(p *SpecPaint, isLeafShape bool) string {
	fn := ".background"
	if isLeafShape {
		fn = ".fill"
	}
	switch {
	case p.Type == "SOLID":
		return fmt.Sprintf("%s(%s)", fn, swiftColorLiteral(p.Color))
	case p.Type == "GRADIENT_LINEAR" && len(p.Stops) > 0:
		var stops []string
		for _, st := range p.Stops {
			stops = append(stops, fmt.Sprintf(".init(color: %s, location: %s)", swiftColorLiteral(st.Color), fmtCodeNum(st.Position)))
		}
		return fmt.Sprintf("%s(LinearGradient(stops: [%s], startPoint: .top, endPoint: .bottom))", fn, strings.Join(stops, ", "))
	case p.Type == "GRADIENT_RADIAL" && len(p.Stops) > 0:
		var stops []string
		for _, st := range p.Stops {
			stops = append(stops, fmt.Sprintf(".init(color: %s, location: %s)", swiftColorLiteral(st.Color), fmtCodeNum(st.Position)))
		}
		return fmt.Sprintf("%s(EllipticalGradient(stops: [%s], center: .center))", fn, strings.Join(stops, ", "))
	case p.Type == "GRADIENT_ANGULAR" && len(p.Stops) > 0:
		var stops []string
		for _, st := range p.Stops {
			stops = append(stops, fmt.Sprintf(".init(color: %s, location: %s)", swiftColorLiteral(st.Color), fmtCodeNum(st.Position)))
		}
		return fmt.Sprintf("%s(AngularGradient(stops: [%s], center: .center))", fn, strings.Join(stops, ", "))
	default:
		return fmt.Sprintf("%s(Color.gray.opacity(0.2))", fn)
	}
}
