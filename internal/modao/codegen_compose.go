package modao

import (
	"fmt"
	"math"
	"strings"
)

type composeGen struct {
	opts       CodegenOptions
	nodes      int
	textStyles []string
	binary     map[string][]byte
}

func generateComposeCode(roots []*SpecNode, opts CodegenOptions) (code, textStyles string, project *ProjectMetadata, nodes int, binary map[string][]byte) {
	g := &composeGen{opts: opts, binary: map[string][]byte{}}
	sel := DetectResponsiveSelection(roots)
	compName := "GeneratedView"
	if sel != nil && sel.Name != "" {
		compName = toPascalIdent(sel.Name, "GeneratedView")
	} else if len(roots) > 0 && roots[0].Name != "" {
		compName = toPascalIdent(roots[0].Name, "GeneratedView")
	}

	var body string
	if sel != nil {
		body = RenderResponsiveCompose(sel, func(n *SpecNode) string {
			return g.renderNode(n, nil, "")
		})
	} else if len(roots) == 1 {
		body = g.renderNode(roots[0], nil, "")
	} else {
		var parts []string
		for _, r := range roots {
			parts = append(parts, g.renderNode(r, nil, ""))
		}
		body = "Column {\n" + indentLines(strings.Join(parts, "\n"), 2) + "\n}"
	}

	entry := compName
	mode := opts.composeMode()
	switch mode {
	case "composable":
		code = fmt.Sprintf("@Composable\nfun %s() {\n%s\n}\n", compName, indentLines(body, 4))
	case "screen":
		entry = compName + "Screen"
		code = fmt.Sprintf(`import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.rotate
import androidx.compose.ui.draw.shadow
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.font.FontStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextDecoration
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.tooling.preview.Preview
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp

@Composable
fun %s() {
    Surface(modifier = Modifier.fillMaxSize()) {
        Box {
            %s()
        }
    }
}

@Composable
fun %s() {
%s
}

@Preview(showBackground = true)
@Composable
fun %sPreview() {
    %s()
}
`, entry, compName, compName, indentLines(body, 4), compName, compName)
	default:
		code = body
	}

	ts := "// No text styles in this selection"
	if len(g.textStyles) > 0 {
		ts = strings.Join(g.textStyles, "\n// ---\n")
	}
	project = &ProjectMetadata{Kind: "compose", Entry: entry}
	return code, ts, project, g.nodes, g.binary
}

func composeColorLiteral(raw string) string {
	c, ok := parseColorString(raw)
	if !ok {
		return "Color(0xFF000000)"
	}
	return "Color(" + c.argbHex() + ")"
}

func composeFontWeight(w float64) string {
	switch int(math.Round(w/100.0)) * 100 {
	case 100:
		return "FontWeight.Thin"
	case 200:
		return "FontWeight.ExtraLight"
	case 300:
		return "FontWeight.Light"
	case 400:
		return "FontWeight.Normal"
	case 500:
		return "FontWeight.Medium"
	case 600:
		return "FontWeight.SemiBold"
	case 700:
		return "FontWeight.Bold"
	case 800:
		return "FontWeight.ExtraBold"
	case 900:
		return "FontWeight.Black"
	default:
		return "FontWeight.Normal"
	}
}

func (g *composeGen) renderNode(n, parent *SpecNode, parentFlow string) string {
	if n == nil {
		return "Spacer(modifier = Modifier)"
	}
	g.nodes++

	var mods []string
	// Absolute offset
	if parent != nil && (parentFlow == "" || (n.Layout != nil && n.Layout.Absolute)) {
		dx, dy := n.X-parent.X, n.Y-parent.Y
		if dx != 0 || dy != 0 {
			mods = append(mods, fmt.Sprintf("offset(x = %s.dp, y = %s.dp)", fmtCodeNum(dx), fmtCodeNum(dy)))
		}
	}
	// Size
	if parent != nil && n.Layout != nil && ((parentFlow == "row" && n.Layout.FillWidth) || (parentFlow == "column" && n.Layout.FillHeight)) {
		mods = append(mods, "weight(1f)")
	} else if n.W > 0 && n.H > 0 {
		mods = append(mods, fmt.Sprintf("size(width = %s.dp, height = %s.dp)", fmtCodeNum(n.W), fmtCodeNum(n.H)))
	} else {
		if n.W > 0 {
			mods = append(mods, fmt.Sprintf("width(%s.dp)", fmtCodeNum(n.W)))
		}
		if n.H > 0 {
			mods = append(mods, fmt.Sprintf("height(%s.dp)", fmtCodeNum(n.H)))
		}
	}

	shape := "RoundedCornerShape(0.dp)"
	hasShape := false
	if n.Type == "ELLIPSE" {
		shape = "CircleShape"
		hasShape = true
	} else if tl, tr, br, bl, uniform, ok := parseRadiusValues(n.Radius); ok {
		hasShape = true
		if uniform {
			shape = fmt.Sprintf("RoundedCornerShape(%s.dp)", fmtCodeNum(tl))
		} else {
			shape = fmt.Sprintf("RoundedCornerShape(topStart = %s.dp, topEnd = %s.dp, bottomEnd = %s.dp, bottomStart = %s.dp)", fmtCodeNum(tl), fmtCodeNum(tr), fmtCodeNum(br), fmtCodeNum(bl))
		}
	}

	for _, ef := range n.EffectDetails {
		if ef.Type == "DROP_SHADOW" && ef.Radius > 0 {
			mods = append(mods, fmt.Sprintf("shadow(elevation = %s.dp, shape = %s)", fmtCodeNum(ef.Radius/2.0), shape))
		}
	}

	if n.Text == nil {
		if p := primaryFillPaint(n); p != nil {
			switch {
			case p.Type == "SOLID":
				if hasShape {
					mods = append(mods, fmt.Sprintf("background(color = %s, shape = %s)", composeColorLiteral(p.Color), shape))
				} else {
					mods = append(mods, fmt.Sprintf("background(color = %s)", composeColorLiteral(p.Color)))
				}
			case strings.HasPrefix(p.Type, "GRADIENT_") && len(p.Stops) > 0:
				var colors []string
				for _, st := range p.Stops {
					colors = append(colors, composeColorLiteral(st.Color))
				}
				brush := fmt.Sprintf("Brush.linearGradient(colors = listOf(%s))", strings.Join(colors, ", "))
				if p.Type == "GRADIENT_RADIAL" {
					brush = fmt.Sprintf("Brush.radialGradient(colors = listOf(%s))", strings.Join(colors, ", "))
				}
				if hasShape {
					mods = append(mods, fmt.Sprintf("background(brush = %s, shape = %s)", brush, shape))
				} else {
					mods = append(mods, fmt.Sprintf("background(brush = %s)", brush))
				}
			}
		}
	}

	if sw, sc, _, _ := primaryStroke(n); sw > 0 && sc != "" {
		mods = append(mods, fmt.Sprintf("border(width = %s.dp, color = %s, shape = %s)", fmtCodeNum(sw), composeColorLiteral(sc), shape))
	}
	if n.ClipsContent && len(n.Children) > 0 {
		mods = append(mods, fmt.Sprintf("clip(%s)", shape))
	}
	if l := n.Layout; l != nil && (l.PaddingTop > 0 || l.PaddingR > 0 || l.PaddingB > 0 || l.PaddingL > 0) {
		if l.PaddingTop == l.PaddingR && l.PaddingR == l.PaddingB && l.PaddingB == l.PaddingL {
			mods = append(mods, fmt.Sprintf("padding(%s.dp)", fmtCodeNum(l.PaddingTop)))
		} else {
			mods = append(mods, fmt.Sprintf("padding(start = %s.dp, top = %s.dp, end = %s.dp, bottom = %s.dp)", fmtCodeNum(l.PaddingL), fmtCodeNum(l.PaddingTop), fmtCodeNum(l.PaddingR), fmtCodeNum(l.PaddingB)))
		}
	}
	if n.Opacity != nil && *n.Opacity < 0.995 {
		mods = append(mods, fmt.Sprintf("alpha(%sf)", fmtCodeNum(*n.Opacity)))
	}
	if math.Abs(n.Rotation) > 0.01 {
		mods = append(mods, fmt.Sprintf("rotate(%sf)", fmtCodeNum(n.Rotation)))
	}

	modStr := "Modifier"
	if len(mods) > 0 {
		modStr = "Modifier." + strings.Join(mods, ".")
	}

	if data, ok := g.opts.Assets[n.ID]; ok {
		file := "layer-" + SafeName(n.ID) + ".png"
		g.binary[file] = data
		return fmt.Sprintf("Box(modifier = %s) /* drawable: %s */", modStr, file)
	}

	if t := n.Text; t != nil {
		var args []string
		args = append(args, "text = "+escapeKotlinString(t.Text))
		if t.Color != "" {
			args = append(args, "color = "+composeColorLiteral(t.Color))
		}
		if t.FontSize > 0 {
			args = append(args, fmt.Sprintf("fontSize = %s.sp", fmtCodeNum(t.FontSize)))
		}
		if t.FontWeight > 0 {
			args = append(args, "fontWeight = "+composeFontWeight(t.FontWeight))
		}
		if t.Italic {
			args = append(args, "fontStyle = FontStyle.Italic")
		}
		switch t.Decoration {
		case "UNDERLINE":
			args = append(args, "textDecoration = TextDecoration.Underline")
		case "STRIKETHROUGH":
			args = append(args, "textDecoration = TextDecoration.LineThrough")
		}
		switch strings.ToLower(t.AlignH) {
		case "center":
			args = append(args, "textAlign = TextAlign.Center")
		case "right":
			args = append(args, "textAlign = TextAlign.End")
		case "justify":
			args = append(args, "textAlign = TextAlign.Justify")
		}
		if t.MaxLines > 0 {
			args = append(args, fmt.Sprintf("maxLines = %d", t.MaxLines), "overflow = TextOverflow.Ellipsis")
		}
		args = append(args, "modifier = "+modStr)
		g.textStyles = append(g.textStyles, "// "+truncateStr(t.Text, 40)+"\n"+strings.Join(args, ",\n"))
		return fmt.Sprintf("Text(\n%s\n)", indentLines(strings.Join(args, ",\n"), 2))
	}

	if len(n.Children) == 0 {
		return fmt.Sprintf("Box(modifier = %s)", modStr)
	}

	if fk, dir, align := webFlow(n); dir != "" {
		var childStrs []string
		for _, ch := range fk {
			childStrs = append(childStrs, g.renderNode(ch, n, dir))
		}
		if dir == "row" {
			arr := fmt.Sprintf("Arrangement.spacedBy(%s.dp)", fmtCodeNum(n.Layout.Gap))
			if n.Layout.Primary == "space-between" {
				arr = "Arrangement.SpaceBetween"
			} else if n.Layout.Primary == "center" {
				arr = fmt.Sprintf("Arrangement.spacedBy(%s.dp, Alignment.CenterHorizontally)", fmtCodeNum(n.Layout.Gap))
			} else if n.Layout.Primary == "flex-end" {
				arr = fmt.Sprintf("Arrangement.spacedBy(%s.dp, Alignment.End)", fmtCodeNum(n.Layout.Gap))
			}
			vAlign := "Alignment.Top"
			if align == "center" {
				vAlign = "Alignment.CenterVertically"
			} else if align == "flex-end" {
				vAlign = "Alignment.Bottom"
			}
			return fmt.Sprintf("Row(\n  horizontalArrangement = %s,\n  verticalAlignment = %s,\n  modifier = %s\n) {\n%s\n}", arr, vAlign, modStr, indentLines(strings.Join(childStrs, "\n"), 2))
		}
		arr := fmt.Sprintf("Arrangement.spacedBy(%s.dp)", fmtCodeNum(n.Layout.Gap))
		if n.Layout.Primary == "space-between" {
			arr = "Arrangement.SpaceBetween"
		} else if n.Layout.Primary == "center" {
			arr = fmt.Sprintf("Arrangement.spacedBy(%s.dp, Alignment.CenterVertically)", fmtCodeNum(n.Layout.Gap))
		} else if n.Layout.Primary == "flex-end" {
			arr = fmt.Sprintf("Arrangement.spacedBy(%s.dp, Alignment.Bottom)", fmtCodeNum(n.Layout.Gap))
		}
		hAlign := "Alignment.Start"
		if align == "center" {
			hAlign = "Alignment.CenterHorizontally"
		} else if align == "flex-end" {
			hAlign = "Alignment.End"
		}
		return fmt.Sprintf("Column(\n  verticalArrangement = %s,\n  horizontalAlignment = %s,\n  modifier = %s\n) {\n%s\n}", arr, hAlign, modStr, indentLines(strings.Join(childStrs, "\n"), 2))
	}

	var childStrs []string
	for _, ch := range n.Children {
		childStrs = append(childStrs, g.renderNode(ch, n, ""))
	}
	return fmt.Sprintf("Box(modifier = %s) {\n%s\n}", modStr, indentLines(strings.Join(childStrs, "\n"), 2))
}
