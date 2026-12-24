package modao

import (
	"fmt"
	"math"
	"strings"
)

type flutterGen struct {
	opts       CodegenOptions
	nodes      int
	textStyles []string
	usesGrid   bool
	usesBlur   bool
	binary     map[string][]byte
}

func generateFlutterCode(roots []*SpecNode, opts CodegenOptions) (code, textStyles string, project *ProjectMetadata, nodes int, binary map[string][]byte) {
	g := &flutterGen{opts: opts, binary: map[string][]byte{}}
	sel := DetectResponsiveSelection(roots)
	className := "GeneratedWidget"
	if sel != nil && sel.Name != "" {
		className = toPascalIdent(sel.Name, "GeneratedWidget")
	} else if len(roots) > 0 && roots[0].Name != "" {
		className = toPascalIdent(roots[0].Name, "GeneratedWidget")
	}

	var widget string
	if sel != nil {
		widget = RenderResponsiveFlutter(sel, func(n *SpecNode) string {
			return g.renderNode(n, nil, "")
		})
	} else if len(roots) == 1 {
		widget = g.renderNode(roots[0], nil, "")
	} else {
		var parts []string
		for _, r := range roots {
			parts = append(parts, g.renderNode(r, nil, ""))
		}
		widget = fmt.Sprintf("Column(\n  crossAxisAlignment: CrossAxisAlignment.start,\n  children: [\n%s,\n  ],\n)", indentLines(strings.Join(parts, ",\n"), 4))
	}

	mode := opts.flutterMode()
	switch mode {
	case "stateless":
		code = fmt.Sprintf("class %s extends StatelessWidget {\n  const %s({super.key});\n\n  @override\n  Widget build(BuildContext context) {\n    return %s;\n  }\n}\n", className, className, indentLines(widget, 4)[4:])
	case "fullApp":
		imports := "import 'package:flutter/material.dart';\n"
		if g.usesBlur {
			imports += "import 'dart:ui';\n"
		}
		code = fmt.Sprintf(`%s
void main() {
  runApp(const ModaoToCodeApp());
}

class ModaoToCodeApp extends StatelessWidget {
  const ModaoToCodeApp({super.key});

  @override
  Widget build(BuildContext context) {
    return MaterialApp(
      home: Scaffold(
        body: SafeArea(
          child: SingleChildScrollView(
            child: const %s(),
          ),
        ),
      ),
    );
  }
}

class %s extends StatelessWidget {
  const %s({super.key});

  @override
  Widget build(BuildContext context) {
    return %s;
  }
}
`, imports, className, className, className, indentLines(widget, 4)[4:])
	default:
		code = widget
	}

	ts := "// No text styles in this selection"
	if len(g.textStyles) > 0 {
		ts = strings.Join(g.textStyles, "\n// ---\n")
	}
	project = &ProjectMetadata{
		Kind:  "flutter",
		Entry: className,
		Dependencies: &FlutterDependencies{
			Material: false,
			Grid:     g.usesGrid,
			Launcher: false,
		},
	}
	return code, ts, project, g.nodes, g.binary
}

func flutterColorLiteral(raw string) string {
	c, ok := parseColorString(raw)
	if !ok {
		return "const Color(0xFF000000)"
	}
	return "const Color(" + c.argbHex() + ")"
}

func flutterFontWeight(w float64) string {
	switch int(math.Round(w/100.0)) * 100 {
	case 100:
		return "FontWeight.w100"
	case 200:
		return "FontWeight.w200"
	case 300:
		return "FontWeight.w300"
	case 400:
		return "FontWeight.w400"
	case 500:
		return "FontWeight.w500"
	case 600:
		return "FontWeight.w600"
	case 700:
		return "FontWeight.w700"
	case 800:
		return "FontWeight.w800"
	case 900:
		return "FontWeight.w900"
	default:
		return "FontWeight.w400"
	}
}

func (g *flutterGen) renderNode(n, parent *SpecNode, parentFlow string) string {
	if n == nil {
		return "const SizedBox.shrink()"
	}
	g.nodes++

	var widget string
	if data, ok := g.opts.Assets[n.ID]; ok {
		file := "layer-" + SafeName(n.ID) + ".png"
		g.binary[file] = data
		widget = fmt.Sprintf("Image.asset('assets/images/%s', width: %s, height: %s, fit: BoxFit.cover)", file, fmtCodeNum(n.W), fmtCodeNum(n.H))
	} else if t := n.Text; t != nil {
		widget = g.renderText(n, t)
	} else {
		widget = g.renderContainer(n)
	}

	// Opacity / rotation / blur wrappers
	for _, ef := range n.EffectDetails {
		if ef.Type == "LAYER_BLUR" && ef.Radius > 0 {
			g.usesBlur = true
			widget = fmt.Sprintf("ImageFiltered(\n  imageFilter: ImageFilter.blur(sigmaX: %s, sigmaY: %s),\n  child: %s,\n)", fmtCodeNum(ef.Radius), fmtCodeNum(ef.Radius), indentLines(widget, 2)[2:])
		}
	}
	if math.Abs(n.Rotation) > 0.01 {
		rad := round2(n.Rotation * math.Pi / 180.0)
		widget = fmt.Sprintf("Transform.rotate(\n  angle: %s,\n  child: %s,\n)", fmtCodeNum(rad), indentLines(widget, 2)[2:])
	}
	if n.Opacity != nil && *n.Opacity < 0.995 {
		widget = fmt.Sprintf("Opacity(\n  opacity: %s,\n  child: %s,\n)", fmtCodeNum(*n.Opacity), indentLines(widget, 2)[2:])
	}

	// Parent placement
	if parent != nil {
		isAbs := parentFlow == "" || (n.Layout != nil && n.Layout.Absolute)
		if isAbs {
			dx, dy := n.X-parent.X, n.Y-parent.Y
			widget = fmt.Sprintf("Positioned(\n  left: %s,\n  top: %s,\n  child: %s,\n)", fmtCodeNum(dx), fmtCodeNum(dy), indentLines(widget, 2)[2:])
		} else if n.Layout != nil && ((parentFlow == "row" && n.Layout.FillWidth) || (parentFlow == "column" && n.Layout.FillHeight)) {
			widget = fmt.Sprintf("Expanded(\n  child: %s,\n)", indentLines(widget, 2)[2:])
		}
	}
	return widget
}

func (g *flutterGen) renderText(n *SpecNode, t *SpecText) string {
	var styleProps []string
	if t.Color != "" {
		styleProps = append(styleProps, "color: "+flutterColorLiteral(t.Color))
	}
	if t.FontSize > 0 {
		styleProps = append(styleProps, "fontSize: "+fmtCodeNum(t.FontSize))
	}
	if t.FontWeight > 0 {
		styleProps = append(styleProps, "fontWeight: "+flutterFontWeight(t.FontWeight))
	}
	if t.Italic {
		styleProps = append(styleProps, "fontStyle: FontStyle.italic")
	}
	if t.FontFamily != "" {
		styleProps = append(styleProps, "fontFamily: "+escapeDartString(t.FontFamily))
	}
	switch t.Decoration {
	case "UNDERLINE":
		styleProps = append(styleProps, "decoration: TextDecoration.underline")
	case "STRIKETHROUGH":
		styleProps = append(styleProps, "decoration: TextDecoration.lineThrough")
	}
	textStyle := fmt.Sprintf("TextStyle(\n  %s,\n)", strings.Join(styleProps, ",\n  "))
	g.textStyles = append(g.textStyles, "// "+truncateStr(t.Text, 40)+"\n"+textStyle)

	if len(t.Runs) > 1 {
		var spans []string
		for _, run := range t.Runs {
			var rp []string
			if run.Color != "" {
				rp = append(rp, "color: "+flutterColorLiteral(run.Color))
			}
			if run.FontSize > 0 {
				rp = append(rp, "fontSize: "+fmtCodeNum(run.FontSize))
			}
			if run.FontWeight > 0 {
				rp = append(rp, "fontWeight: "+flutterFontWeight(run.FontWeight))
			}
			if run.Italic {
				rp = append(rp, "fontStyle: FontStyle.italic")
			}
			spans = append(spans, fmt.Sprintf("TextSpan(text: %s, style: TextStyle(%s))", escapeDartString(run.Text), strings.Join(rp, ", ")))
		}
		return fmt.Sprintf("Text.rich(\n  TextSpan(\n    children: [\n%s,\n    ],\n  ),\n)", indentLines(strings.Join(spans, ",\n"), 6))
	}

	var args []string
	args = append(args, escapeDartString(t.Text))
	if len(styleProps) > 0 {
		args = append(args, "style: "+textStyle)
	}
	switch strings.ToLower(t.AlignH) {
	case "center":
		args = append(args, "textAlign: TextAlign.center")
	case "right":
		args = append(args, "textAlign: TextAlign.right")
	case "justify":
		args = append(args, "textAlign: TextAlign.justify")
	}
	if t.MaxLines > 0 {
		args = append(args, fmt.Sprintf("maxLines: %d", t.MaxLines), "overflow: TextOverflow.ellipsis")
	}
	return fmt.Sprintf("Text(\n%s,\n)", indentLines(strings.Join(args, ",\n"), 2))
}

func (g *flutterGen) renderContainer(n *SpecNode) string {
	var childWidget string
	kids := n.Children
	if len(kids) > 0 {
		if fk, dir, align := webFlow(n); dir != "" {
			var items []string
			for i, ch := range fk {
				if i > 0 && n.Layout.Gap > 0 && n.Layout.Primary != "space-between" {
					if dir == "row" {
						items = append(items, fmt.Sprintf("const SizedBox(width: %s)", fmtCodeNum(n.Layout.Gap)))
					} else {
						items = append(items, fmt.Sprintf("const SizedBox(height: %s)", fmtCodeNum(n.Layout.Gap)))
					}
				}
				items = append(items, g.renderNode(ch, n, dir))
			}
			layoutName := "Row"
			if dir == "column" {
				layoutName = "Column"
			}
			mainAxis := "MainAxisAlignment.start"
			switch n.Layout.Primary {
			case "center":
				mainAxis = "MainAxisAlignment.center"
			case "flex-end":
				mainAxis = "MainAxisAlignment.end"
			case "space-between":
				mainAxis = "MainAxisAlignment.spaceBetween"
			}
			crossAxis := "CrossAxisAlignment.start"
			switch align {
			case "center":
				crossAxis = "CrossAxisAlignment.center"
			case "flex-end":
				crossAxis = "CrossAxisAlignment.end"
			}
			childWidget = fmt.Sprintf("%s(\n  mainAxisSize: MainAxisSize.min,\n  mainAxisAlignment: %s,\n  crossAxisAlignment: %s,\n  children: [\n%s,\n  ],\n)", layoutName, mainAxis, crossAxis, indentLines(strings.Join(items, ",\n"), 4))
		} else if n.Layout != nil && n.Layout.Mode == "GRID" {
			g.usesGrid = true
			var items []string
			for _, ch := range kids {
				items = append(items, g.renderNode(ch, n, "grid"))
			}
			cols := max(1, len(n.Layout.GridColumns))
			childWidget = fmt.Sprintf("GridView.count(\n  shrinkWrap: true,\n  physics: const NeverScrollableScrollPhysics(),\n  crossAxisCount: %d,\n  mainAxisSpacing: %s,\n  crossAxisSpacing: %s,\n  children: [\n%s,\n  ],\n)", cols, fmtCodeNum(n.Layout.GridRowGap), fmtCodeNum(n.Layout.GridColGap), indentLines(strings.Join(items, ",\n"), 4))
		} else {
			var items []string
			for _, ch := range kids {
				items = append(items, g.renderNode(ch, n, ""))
			}
			childWidget = fmt.Sprintf("Stack(\n  children: [\n%s,\n  ],\n)", indentLines(strings.Join(items, ",\n"), 4))
		}
	}

	var props []string
	if n.W > 0 {
		props = append(props, "width: "+fmtCodeNum(n.W))
	}
	if n.H > 0 {
		props = append(props, "height: "+fmtCodeNum(n.H))
	}
	if l := n.Layout; l != nil && (l.PaddingTop > 0 || l.PaddingR > 0 || l.PaddingB > 0 || l.PaddingL > 0) {
		if l.PaddingTop == l.PaddingR && l.PaddingR == l.PaddingB && l.PaddingB == l.PaddingL {
			props = append(props, fmt.Sprintf("padding: const EdgeInsets.all(%s)", fmtCodeNum(l.PaddingTop)))
		} else {
			props = append(props, fmt.Sprintf("padding: const EdgeInsets.fromLTRB(%s, %s, %s, %s)", fmtCodeNum(l.PaddingL), fmtCodeNum(l.PaddingTop), fmtCodeNum(l.PaddingR), fmtCodeNum(l.PaddingB)))
		}
	}
	if n.ClipsContent && len(kids) > 0 {
		props = append(props, "clipBehavior: Clip.antiAlias")
	}

	var decProps []string
	if p := primaryFillPaint(n); p != nil {
		switch {
		case p.Type == "SOLID":
			decProps = append(decProps, "color: "+flutterColorLiteral(p.Color))
		case p.Type == "GRADIENT_LINEAR" && len(p.Stops) > 0:
			var colors, stops []string
			for _, st := range p.Stops {
				colors = append(colors, flutterColorLiteral(st.Color))
				stops = append(stops, fmtCodeNum(st.Position))
			}
			decProps = append(decProps, fmt.Sprintf("gradient: LinearGradient(colors: [%s], stops: [%s])", strings.Join(colors, ", "), strings.Join(stops, ", ")))
		case p.Type == "GRADIENT_RADIAL" && len(p.Stops) > 0:
			var colors []string
			for _, st := range p.Stops {
				colors = append(colors, flutterColorLiteral(st.Color))
			}
			decProps = append(decProps, fmt.Sprintf("gradient: RadialGradient(colors: [%s])", strings.Join(colors, ", ")))
		case p.Type == "IMAGE":
			decProps = append(decProps, fmt.Sprintf("image: DecorationImage(image: NetworkImage(%s), fit: BoxFit.cover)", escapeDartString(placeholderImageURL(n, g.opts))))
		}
	}
	if n.Type == "ELLIPSE" {
		decProps = append(decProps, "shape: BoxShape.circle")
	} else if tl, tr, br, bl, uniform, ok := parseRadiusValues(n.Radius); ok {
		if uniform {
			decProps = append(decProps, fmt.Sprintf("borderRadius: BorderRadius.circular(%s)", fmtCodeNum(tl)))
		} else {
			decProps = append(decProps, fmt.Sprintf("borderRadius: BorderRadius.only(topLeft: Radius.circular(%s), topRight: Radius.circular(%s), bottomRight: Radius.circular(%s), bottomLeft: Radius.circular(%s))", fmtCodeNum(tl), fmtCodeNum(tr), fmtCodeNum(br), fmtCodeNum(bl)))
		}
	}
	if sw, sc, _, _ := primaryStroke(n); sw > 0 && sc != "" {
		decProps = append(decProps, fmt.Sprintf("border: Border.all(width: %s, color: %s)", fmtCodeNum(sw), flutterColorLiteral(sc)))
	}
	var shadows []string
	for _, ef := range n.EffectDetails {
		if ef.Type == "DROP_SHADOW" {
			shadows = append(shadows, fmt.Sprintf("BoxShadow(color: %s, blurRadius: %s, spreadRadius: %s, offset: Offset(%s, %s))", flutterColorLiteral(ef.Color), fmtCodeNum(ef.Radius), fmtCodeNum(ef.Spread), fmtCodeNum(ef.OffsetX), fmtCodeNum(ef.OffsetY)))
		}
	}
	if len(shadows) > 0 {
		decProps = append(decProps, fmt.Sprintf("boxShadow: [%s]", strings.Join(shadows, ", ")))
	}
	if len(decProps) > 0 {
		props = append(props, fmt.Sprintf("decoration: BoxDecoration(\n%s,\n)", indentLines(strings.Join(decProps, ",\n"), 2)))
	}
	if childWidget != "" {
		props = append(props, "child: "+childWidget)
	}
	return fmt.Sprintf("Container(\n%s,\n)", indentLines(strings.Join(props, ",\n"), 2))
}
