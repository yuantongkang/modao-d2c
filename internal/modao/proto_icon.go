package modao

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"image"
	"image/color"
	"math"
	"strconv"
	"strings"
	"unicode"
)

type protoIconLexer struct {
	text string
	pos  int
}

func (l *protoIconLexer) skip() {
	for l.pos < len(l.text) {
		ch := l.text[l.pos]
		if ch != ',' && !unicode.IsSpace(rune(ch)) {
			break
		}
		l.pos++
	}
}

func (l *protoIconLexer) number() (float64, bool) {
	l.skip()
	start := l.pos
	if l.pos < len(l.text) && (l.text[l.pos] == '+' || l.text[l.pos] == '-') {
		l.pos++
	}
	digits := false
	for l.pos < len(l.text) {
		ch := l.text[l.pos]
		if ch >= '0' && ch <= '9' {
			digits = true
			l.pos++
			continue
		}
		if ch == '.' || ch == 'e' || ch == 'E' {
			l.pos++
			if (ch == 'e' || ch == 'E') && l.pos < len(l.text) && (l.text[l.pos] == '+' || l.text[l.pos] == '-') {
				l.pos++
			}
			continue
		}
		break
	}
	if !digits {
		return 0, false
	}
	value, err := strconv.ParseFloat(l.text[start:l.pos], 64)
	return value, err == nil && !math.IsNaN(value) && !math.IsInf(value, 0)
}

type protoSVGNode struct {
	XMLName xml.Name
	Attrs   []xml.Attr     `xml:",any,attr"`
	Nodes   []protoSVGNode `xml:",any"`
}

func (n *protoSVGNode) attr(name string) (string, bool) {
	for _, entry := range n.Attrs {
		if entry.Name.Local == name {
			return entry.Value, true
		}
	}
	return "", false
}

func protoSVGStyleValue(n *protoSVGNode, name string) (string, bool) {
	if raw, ok := n.attr("style"); ok {
		for _, decl := range strings.Split(raw, ";") {
			parts := strings.SplitN(decl, ":", 2)
			if len(parts) != 2 {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(parts[0]), name) {
				return strings.TrimSpace(parts[1]), true
			}
		}
	}
	return n.attr(name)
}

type protoSVGState struct {
	fill          string
	stroke        string
	strokeWidth   float64
	fillOpacity   float64
	strokeOpacity float64
	opacity       float64
	fillRule      string
	strokeLinecap string
}

func protoParseSVGNumber(raw string, fallback float64) float64 {
	raw = strings.TrimSpace(strings.TrimSuffix(strings.ToLower(raw), "px"))
	if raw == "" {
		return fallback
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		return fallback
	}
	return value
}

func protoResolveSVGColor(raw string, defaultColor color.NRGBA) (color.NRGBA, bool) {
	value := strings.TrimSpace(raw)
	lower := strings.ToLower(value)
	switch lower {
	case "", "currentcolor", "inherit":
		return defaultColor, defaultColor.A > 0
	case "none", "transparent":
		return color.NRGBA{}, false
	case "black":
		return color.NRGBA{A: 255}, true
	case "white":
		return color.NRGBA{R: 255, G: 255, B: 255, A: 255}, true
	}
	if strings.HasPrefix(lower, "url(") {
		return defaultColor, defaultColor.A > 0
	}
	if value, ok := parseProtoCSSColor(value); ok {
		return value, true
	}
	return defaultColor, defaultColor.A > 0
}

func drawProtoIcon(dst *image.NRGBA, rect image.Rectangle, node map[string]any, fill color.NRGBA) bool {
	if dst == nil || rect.Empty() || fill.A == 0 {
		return false
	}
	raw, ok := node["icP"].(string)
	if !ok || strings.TrimSpace(raw) == "" {
		return false
	}
	viewBox := strings.TrimSpace(str(node, "icVB"))
	if viewBox == "" {
		viewBox = extractProtoViewBox(raw)
	}
	return drawProtoSVGMarkup(dst, rect, raw, viewBox, fill)
}

func drawProtoIconGradient(dst *image.NRGBA, rect image.Rectangle, node map[string]any, gradient *protoGradient) bool {
	if dst == nil || rect.Empty() || gradient == nil {
		return false
	}
	raw, ok := node["icP"].(string)
	if !ok || strings.TrimSpace(raw) == "" {
		return false
	}
	viewBox := strings.TrimSpace(str(node, "icVB"))
	if viewBox == "" {
		viewBox = extractProtoViewBox(raw)
	}
	return drawProtoSVGMarkupGradient(dst, rect, raw, viewBox, color.NRGBA{R: 255, G: 255, B: 255, A: 255}, gradient)
}

func drawProtoSVGMarkup(dst *image.NRGBA, rect image.Rectangle, raw, viewBox string, defaultColor color.NRGBA) bool {
	return drawProtoSVGMarkupGradient(dst, rect, raw, viewBox, defaultColor, nil)
}

func drawProtoSVGMarkupGradient(dst *image.NRGBA, rect image.Rectangle, raw, viewBox string, defaultColor color.NRGBA, defaultGradient *protoGradient) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	var root protoSVGNode
	xmlText := trimmed
	if !strings.HasPrefix(trimmed, "<svg") {
		xmlText = "<svg>" + trimmed + "</svg>"
	}
	if err := xml.Unmarshal([]byte(xmlText), &root); err != nil {
		return false
	}
	if viewBox == "" {
		if value, ok := root.attr("viewBox"); ok {
			viewBox = value
		} else if value, ok := root.attr("viewbox"); ok {
			viewBox = value
		}
	}
	viewBox = normalizeProtoIconViewBox(viewBox, collectProtoSVGPaths(&root))
	fields := strings.Fields(viewBox)
	if len(fields) != 4 {
		return false
	}
	values := [4]float64{}
	for i, field := range fields {
		value, err := strconv.ParseFloat(field, 64)
		if err != nil {
			return false
		}
		values[i] = value
	}
	minX, minY, maxX, maxY := values[0], values[1], values[0]+values[2], values[1]+values[3]
	if !(maxX > minX && maxY > minY) {
		return false
	}
	clip := rect.Intersect(dst.Bounds())
	if clip.Empty() {
		return false
	}
	scaleX := float64(rect.Dx()) / (maxX - minX)
	scaleY := float64(rect.Dy()) / (maxY - minY)
	if scaleX <= 0 || scaleY <= 0 || scaleX > 4096 || scaleY > 4096 {
		return false
	}
	state := protoSVGState{strokeWidth: 1, fillOpacity: 1, strokeOpacity: 1, opacity: 1, fillRule: "nonzero"}
	if value, ok := protoSVGStyleValue(&root, "fill"); ok {
		state.fill = value
	}
	if value, ok := protoSVGStyleValue(&root, "stroke"); ok {
		state.stroke = value
	}
	if value, ok := protoSVGStyleValue(&root, "stroke-width"); ok {
		state.strokeWidth = protoParseSVGNumber(value, 1)
	}
	renderer := protoSVGRenderer{
		dst:          dst,
		clip:         clip,
		rect:         rect,
		minX:         minX,
		minY:         minY,
		scaleX:       scaleX,
		scaleY:       scaleY,
		viewportW:    maxX - minX,
		viewportH:    maxY - minY,
		gradients:       map[string]protoGradientDef{},
		defaultColor:    defaultColor,
		defaultGradient: defaultGradient,
	}
	collectProtoSVGGradients(&root, renderer.gradients)
	if state.fill == "" && state.stroke == "" {
		// Root attributes are absent for proto2 icP fragments; leave unset so
		// stroke-only paths are not implicitly filled with their closed outline.
	}
	for i := range root.Nodes {
		renderer.walk(&root.Nodes[i], state, 1)
	}
	return renderer.drawn
}

type protoGradientDef struct {
	radial     bool
	unitsUser  bool
	x1, y1     float64
	x2, y2     float64
	cx, cy, r  float64
	transform  [6]float64
	hasMatrix  bool
	stops      []paintStop
}

type protoSVGRenderer struct {
	dst          *image.NRGBA
	clip         image.Rectangle
	rect         image.Rectangle
	minX, minY   float64
	scaleX       float64
	scaleY       float64
	viewportW    float64
	viewportH    float64
	gradients       map[string]protoGradientDef
	defaultColor    color.NRGBA
	defaultGradient *protoGradient
	drawn           bool
}

func (r *protoSVGRenderer) mapPoint(x, y float64) pathPoint {
	return pathPoint{
		x: (x-r.minX)*r.scaleX + float64(r.rect.Min.X-r.clip.Min.X),
		y: (y-r.minY)*r.scaleY + float64(r.rect.Min.Y-r.clip.Min.Y),
	}
}

func (r *protoSVGRenderer) walk(node *protoSVGNode, inherited protoSVGState, opacity float64) {
	name := strings.ToLower(node.XMLName.Local)
	switch name {
	case "defs", "clippath", "mask", "filter", "lineargradient", "radialgradient", "stop", "title", "desc":
		return
	}
	style := inherited
	if value, ok := protoSVGStyleValue(node, "fill"); ok {
		style.fill = value
	}
	if value, ok := protoSVGStyleValue(node, "stroke"); ok {
		style.stroke = value
	}
	if value, ok := protoSVGStyleValue(node, "stroke-width"); ok {
		style.strokeWidth = protoParseSVGNumber(value, style.strokeWidth)
	}
	if value, ok := protoSVGStyleValue(node, "fill-opacity"); ok {
		style.fillOpacity = paintClamp01(protoParseSVGNumber(value, 1))
	}
	if value, ok := protoSVGStyleValue(node, "stroke-opacity"); ok {
		style.strokeOpacity = paintClamp01(protoParseSVGNumber(value, 1))
	}
	if value, ok := protoSVGStyleValue(node, "fill-rule"); ok {
		style.fillRule = strings.ToLower(strings.TrimSpace(value))
	}
	if value, ok := protoSVGStyleValue(node, "stroke-linecap"); ok {
		style.strokeLinecap = strings.ToLower(strings.TrimSpace(value))
	}
	if value, ok := protoSVGStyleValue(node, "opacity"); ok {
		opacity *= paintClamp01(protoParseSVGNumber(value, 1))
	}
	if value, ok := protoSVGStyleValue(node, "display"); ok && strings.EqualFold(strings.TrimSpace(value), "none") {
		return
	}
	if value, ok := protoSVGStyleValue(node, "visibility"); ok && strings.EqualFold(strings.TrimSpace(value), "hidden") {
		return
	}
	if name == "g" || name == "svg" || name == "a" {
		for i := range node.Nodes {
			r.walk(&node.Nodes[i], style, opacity)
		}
		return
	}
	edges, closed := r.shapeEdges(node, name)
	if len(edges) == 0 {
		return
	}
	fillValue := style.fill
	if fillValue == "" {
		if style.stroke != "" && !strings.EqualFold(style.stroke, "none") {
			fillValue = "none"
		} else {
			fillValue = "currentColor"
		}
	}
	if strings.HasPrefix(strings.TrimSpace(fillValue), "url(") {
		id := protoSVGURLID(fillValue)
		if gradient, ok := r.gradients[id]; ok {
			alpha := paintClamp01(style.fillOpacity) * paintClamp01(opacity)
			fillEdges := edges
			if !closed {
				fillEdges = r.closeEdges(edges)
			}
			r.drawGradientFill(fillEdges, gradient, alpha, strings.EqualFold(style.fillRule, "evenodd"))
		}
	} else if strings.EqualFold(strings.TrimSpace(fillValue), "currentColor") && r.defaultGradient != nil {
		alpha := paintClamp01(style.fillOpacity) * paintClamp01(opacity)
		fillEdges := edges
		if !closed {
			fillEdges = r.closeEdges(edges)
		}
		r.drawNodeGradientFill(fillEdges, r.defaultGradient, alpha, strings.EqualFold(style.fillRule, "evenodd"))
	} else if fillColor, ok := protoResolveSVGColor(fillValue, r.defaultColor); ok {
		alpha := float64(fillColor.A) / 255 * paintClamp01(style.fillOpacity) * paintClamp01(opacity)
		if alpha > 0 {
			fillEdges := edges
			if !closed {
				fillEdges = r.closeEdges(edges)
			}
			r.drawFill(fillEdges, fillColor, alpha, strings.EqualFold(style.fillRule, "evenodd"))
		}
	}
	if strokeColor, ok := protoResolveSVGColor(style.stroke, r.defaultColor); ok {
		alpha := float64(strokeColor.A) / 255 * paintClamp01(style.strokeOpacity) * paintClamp01(opacity)
		strokeScale := (r.scaleX + r.scaleY) / 2
		width := style.strokeWidth * strokeScale
		if width > 0 && alpha > 0 {
			r.drawStroke(edges, strokeColor, alpha, width, style.strokeLinecap)
		}
	}
}

func (r *protoSVGRenderer) shapeEdges(node *protoSVGNode, name string) ([]pathEdge, bool) {
	switch name {
	case "path":
		d, ok := node.attr("d")
		if !ok || strings.TrimSpace(d) == "" {
			return nil, false
		}
		edges, err := parseProtoIconPath(d, r.minX, r.minY, r.scaleX, r.scaleY, r.rect, r.clip, true)
		if err != nil || len(edges) < 2 {
			return nil, false
		}
		return edges, true
	case "circle":
		cx := protoParseSVGNumber(attrOr(node, "cx", "0"), 0)
		cy := protoParseSVGNumber(attrOr(node, "cy", "0"), 0)
		radius := protoParseSVGNumber(attrOr(node, "r", "0"), 0)
		if radius <= 0 {
			return nil, false
		}
		return r.ellipseEdges(cx, cy, radius, radius), true
	case "ellipse":
		cx := protoParseSVGNumber(attrOr(node, "cx", "0"), 0)
		cy := protoParseSVGNumber(attrOr(node, "cy", "0"), 0)
		rx := protoParseSVGNumber(attrOr(node, "rx", "0"), 0)
		ry := protoParseSVGNumber(attrOr(node, "ry", "0"), 0)
		if rx <= 0 || ry <= 0 {
			return nil, false
		}
		return r.ellipseEdges(cx, cy, rx, ry), true
	case "rect":
		x := protoParseSVGNumber(attrOr(node, "x", "0"), 0)
		y := protoParseSVGNumber(attrOr(node, "y", "0"), 0)
		w := protoParseSVGNumber(attrOr(node, "width", "0"), 0)
		h := protoParseSVGNumber(attrOr(node, "height", "0"), 0)
		if w <= 0 || h <= 0 {
			return nil, false
		}
		rx := protoParseSVGNumber(attrOr(node, "rx", "0"), 0)
		ry := protoParseSVGNumber(attrOr(node, "ry", "0"), 0)
		if rx <= 0 && ry > 0 {
			rx = ry
		}
		if ry <= 0 && rx > 0 {
			ry = rx
		}
		return r.roundedRectEdges(x, y, w, h, rx, ry), true
	case "line":
		x1 := protoParseSVGNumber(attrOr(node, "x1", "0"), 0)
		y1 := protoParseSVGNumber(attrOr(node, "y1", "0"), 0)
		x2 := protoParseSVGNumber(attrOr(node, "x2", "0"), 0)
		y2 := protoParseSVGNumber(attrOr(node, "y2", "0"), 0)
		p1, p2 := r.mapPoint(x1, y1), r.mapPoint(x2, y2)
		return []pathEdge{{x0: p1.x, y0: p1.y, x1: p2.x, y1: p2.y}}, false
	case "polyline", "polygon":
		raw := attrOr(node, "points", "")
		lexer := protoIconLexer{text: raw}
		var points []pathPoint
		for {
			x, okX := lexer.number()
			y, okY := lexer.number()
			if !okX || !okY {
				break
			}
			points = append(points, r.mapPoint(x, y))
		}
		if len(points) < 2 {
			return nil, false
		}
		if name == "polygon" {
			points = append(points, points[0])
		}
		edges := make([]pathEdge, 0, len(points)-1)
		for i := 0; i+1 < len(points); i++ {
			edges = append(edges, pathEdge{x0: points[i].x, y0: points[i].y, x1: points[i+1].x, y1: points[i+1].y})
		}
		return edges, name == "polygon"
	}
	return nil, false
}

func attrOr(node *protoSVGNode, name, fallback string) string {
	if value, ok := node.attr(name); ok {
		return value
	}
	return fallback
}

func (r *protoSVGRenderer) ellipseEdges(cx, cy, rx, ry float64) []pathEdge {
	const segments = 48
	points := make([]pathPoint, 0, segments)
	for i := 0; i < segments; i++ {
		angle := 2 * math.Pi * float64(i) / segments
		points = append(points, r.mapPoint(cx+rx*math.Cos(angle), cy+ry*math.Sin(angle)))
	}
	edges := make([]pathEdge, segments)
	for i := 0; i < segments; i++ {
		next := (i + 1) % segments
		edges[i] = pathEdge{x0: points[i].x, y0: points[i].y, x1: points[next].x, y1: points[next].y}
	}
	return edges
}

func (r *protoSVGRenderer) roundedRectEdges(x, y, w, h, rx, ry float64) []pathEdge {
	rx = math.Min(rx, w/2)
	ry = math.Min(ry, h/2)
	appendPoint := func(points *[]pathPoint, px, py float64) {
		*points = append(*points, r.mapPoint(px, py))
	}
	if rx <= 0 || ry <= 0 {
		points := []pathPoint{}
		appendPoint(&points, x, y)
		appendPoint(&points, x+w, y)
		appendPoint(&points, x+w, y+h)
		appendPoint(&points, x, y+h)
		points = append(points, points[0])
		edges := make([]pathEdge, 0, 4)
		for i := 0; i < 4; i++ {
			edges = append(edges, pathEdge{x0: points[i].x, y0: points[i].y, x1: points[i+1].x, y1: points[i+1].y})
		}
		return edges
	}
	const cornerSegments = 8
	var points []pathPoint
	corners := [][3]float64{
		{x + w - rx, y + ry, -math.Pi / 2},
		{x + w - rx, y + h - ry, 0},
		{x + rx, y + h - ry, math.Pi / 2},
		{x + rx, y + ry, math.Pi},
	}
	for _, corner := range corners {
		for step := 0; step <= cornerSegments; step++ {
			angle := corner[2] + math.Pi/2*float64(step)/cornerSegments
			appendPoint(&points, corner[0]+rx*math.Cos(angle), corner[1]+ry*math.Sin(angle))
		}
	}
	points = append(points, points[0])
	edges := make([]pathEdge, 0, len(points)-1)
	for i := 0; i+1 < len(points); i++ {
		edges = append(edges, pathEdge{x0: points[i].x, y0: points[i].y, x1: points[i+1].x, y1: points[i+1].y})
	}
	return edges
}

func (r *protoSVGRenderer) closeEdges(edges []pathEdge) []pathEdge {
	if len(edges) == 0 {
		return edges
	}
	result := append([]pathEdge(nil), edges...)
	last := result[len(result)-1]
	first := result[0]
	if math.Hypot(last.x1-first.x0, last.y1-first.y0) > 1e-6 {
		result = append(result, pathEdge{x0: last.x1, y0: last.y1, x1: first.x0, y1: first.y0})
	}
	return result
}

func (r *protoSVGRenderer) drawFill(edges []pathEdge, shade color.NRGBA, alpha float64, evenOdd bool) {
	pathMask, err := rasterEdges(context.Background(), edges, r.clip.Dx(), r.clip.Dy(), evenOdd)
	if err != nil {
		return
	}
	r.blendMask(pathMask, shade, alpha)
}

func protoSVGURLID(value string) string {
	value = strings.TrimSpace(value)
	if index := strings.IndexByte(value, '#'); index >= 0 {
		rest := value[index+1:]
		if end := strings.IndexAny(rest, ")\"' "); end >= 0 {
			rest = rest[:end]
		}
		return strings.TrimSpace(rest)
	}
	return ""
}

func collectProtoSVGGradients(root *protoSVGNode, gradients map[string]protoGradientDef) {
	var walk func(node *protoSVGNode, inherited map[string]string)
	walk = func(node *protoSVGNode, inherited map[string]string) {
		name := strings.ToLower(node.XMLName.Local)
		attrs := map[string]string{}
		for key, value := range inherited {
			attrs[key] = value
		}
		// Gradient attributes are not inherited in SVG, but href references are
		// sparse; copy only when this node is a gradient root.
		if name == "lineargradient" || name == "radialgradient" {
			attrs = map[string]string{}
			for _, entry := range node.Attrs {
				attrs[strings.ToLower(entry.Name.Local)] = entry.Value
			}
			id, _ := node.attr("id")
			if id != "" {
				gradient := protoGradientDef{radial: name == "radialgradient"}
				gradient.unitsUser = strings.EqualFold(attrs["gradientunits"], "userSpaceOnUse")
				parsePercent := func(key string, fallback float64) float64 {
					value := strings.TrimSpace(attrs[key])
					if value == "" {
						return fallback
					}
					if strings.HasSuffix(value, "%") {
						number, err := strconv.ParseFloat(strings.TrimSuffix(value, "%"), 64)
						if err == nil {
							return number / 100
						}
						return fallback
					}
					number, err := strconv.ParseFloat(value, 64)
					if err != nil {
						return fallback
					}
					if strings.HasSuffix(key, "x") && strings.Contains(value, "%") {
						return number / 100
					}
					return number
				}
				if gradient.radial {
					gradient.cx = parsePercent("cx", 0.5)
					gradient.cy = parsePercent("cy", 0.5)
					gradient.r = parsePercent("r", 0.5)
				} else {
					gradient.x1 = parsePercent("x1", 0)
					gradient.y1 = parsePercent("y1", 0)
					gradient.x2 = parsePercent("x2", 1)
					gradient.y2 = parsePercent("y2", 0)
				}
				if transform := strings.TrimSpace(attrs["gradienttransform"]); transform != "" {
					matrix := parseProtoSVGTransform(transform)
					if matrix != [6]float64{1, 0, 0, 1, 0, 0} {
						gradient.transform = matrix
						gradient.hasMatrix = true
					}
				}
				gradients[id] = gradient
			}
		}
		for i := range node.Nodes {
			child := &node.Nodes[i]
			childName := strings.ToLower(child.XMLName.Local)
			if childName == "stop" && (name == "lineargradient" || name == "radialgradient") {
				id, _ := node.attr("id")
				if gradient, ok := gradients[id]; ok {
					offsetRaw := attrOr(child, "offset", "0")
					offset := 0.0
					if strings.HasSuffix(strings.TrimSpace(offsetRaw), "%") {
						offset = protoParseSVGNumber(strings.TrimSuffix(strings.TrimSpace(offsetRaw), "%"), 0) / 100
					} else {
						offset = protoParseSVGNumber(offsetRaw, 0)
					}
					offset = paintClamp01(offset)
					stopColorRaw := attrOr(child, "stop-color", "#000000")
					if value, ok := protoSVGStyleValue(child, "stop-color"); ok {
						stopColorRaw = value
					}
					shade, ok := parseProtoCSSColor(stopColorRaw)
					if !ok {
						shade = color.NRGBA{A: 255}
					}
					stopOpacity := protoParseSVGNumber(attrOr(child, "stop-opacity", "1"), 1)
					if value, ok := protoSVGStyleValue(child, "stop-opacity"); ok {
						stopOpacity = protoParseSVGNumber(value, 1)
					}
					gradient.stops = append(gradient.stops, paintStop{
						position: offset,
						red:      float64(shade.R),
						green:    float64(shade.G),
						blue:     float64(shade.B),
						alpha:    float64(shade.A) / 255 * paintClamp01(stopOpacity),
					})
					gradients[id] = gradient
				}
				continue
			}
			walk(child, attrs)
		}
	}
	walk(root, nil)
}

func parseProtoSVGTransform(raw string) [6]float64 {
	matrix := [6]float64{1, 0, 0, 1, 0, 0}
	value := strings.TrimSpace(raw)
	for value != "" {
		value = strings.TrimLeft(value, " ,\t\r\n")
		end := strings.IndexAny(value, "( ")
		if end < 0 {
			break
		}
		name := strings.ToLower(strings.TrimSpace(value[:end]))
		open := strings.IndexByte(value, '(')
		if open < 0 {
			break
		}
		close := strings.IndexByte(value[open:], ')')
		if close < 0 {
			break
		}
		argsRaw := value[open+1 : open+close]
		value = value[open+close+1:]
		args := parseProtoSVGArgs(argsRaw)
		var local [6]float64
		switch name {
		case "translate":
			tx, ty := 0.0, 0.0
			if len(args) > 0 {
				tx = args[0]
			}
			if len(args) > 1 {
				ty = args[1]
			}
			local = [6]float64{1, 0, 0, 1, tx, ty}
		case "scale":
			sx, sy := 1.0, 1.0
			if len(args) > 0 {
				sx, sy = args[0], args[0]
			}
			if len(args) > 1 {
				sy = args[1]
			}
			local = [6]float64{sx, 0, 0, sy, 0, 0}
		case "rotate":
			angle := 0.0
			if len(args) > 0 {
				angle = args[0] * math.Pi / 180
			}
			cosA, sinA := math.Cos(angle), math.Sin(angle)
			if len(args) >= 3 {
				cx, cy := args[1], args[2]
				t1 := [6]float64{1, 0, 0, 1, cx, cy}
				rot := [6]float64{cosA, sinA, -sinA, cosA, 0, 0}
				t2 := [6]float64{1, 0, 0, 1, -cx, -cy}
				local = protoSVGMatrixMultiply(protoSVGMatrixMultiply(t1, rot), t2)
			} else {
				local = [6]float64{cosA, sinA, -sinA, cosA, 0, 0}
			}
		case "matrix":
			if len(args) >= 6 {
				local = [6]float64{args[0], args[1], args[2], args[3], args[4], args[5]}
			} else {
				continue
			}
		default:
			continue
		}
		matrix = protoSVGMatrixMultiply(matrix, local)
	}
	return matrix
}

func parseProtoSVGArgs(raw string) []float64 {
	lexer := protoIconLexer{text: raw}
	var args []float64
	for {
		value, ok := lexer.number()
		if !ok {
			break
		}
		args = append(args, value)
	}
	return args
}

func protoSVGMatrixMultiply(a, b [6]float64) [6]float64 {
	return [6]float64{
		a[0]*b[0] + a[2]*b[1],
		a[1]*b[0] + a[3]*b[1],
		a[0]*b[2] + a[2]*b[3],
		a[1]*b[2] + a[3]*b[3],
		a[0]*b[4] + a[2]*b[5] + a[4],
		a[1]*b[4] + a[3]*b[5] + a[5],
	}
}

func protoSVGMatrixInverse(m [6]float64) ([6]float64, bool) {
	det := m[0]*m[3] - m[1]*m[2]
	if math.Abs(det) < 1e-12 {
		return [6]float64{}, false
	}
	inv := 1 / det
	return [6]float64{
		m[3] * inv,
		-m[1] * inv,
		-m[2] * inv,
		m[0] * inv,
		(m[2]*m[5] - m[3]*m[4]) * inv,
		(m[1]*m[4] - m[0]*m[5]) * inv,
	}, true
}

func (r *protoSVGRenderer) drawNodeGradientFill(edges []pathEdge, gradient *protoGradient, alpha float64, evenOdd bool) {
	if gradient == nil || len(gradient.stops) == 0 || alpha <= 0 {
		return
	}
	pathMask, err := rasterEdges(context.Background(), edges, r.clip.Dx(), r.clip.Dy(), evenOdd)
	if err != nil {
		return
	}
	width, height := float64(r.rect.Dx()), float64(r.rect.Dy())
	if width <= 0 || height <= 0 {
		return
	}
	offsetX := float64(r.rect.Min.X - r.clip.Min.X)
	offsetY := float64(r.rect.Min.Y - r.clip.Min.Y)
	dx, dy := (gradient.endX-gradient.startX)*width, (gradient.endY-gradient.startY)*height
	norm := dx*dx + dy*dy
	for y := 0; y < r.clip.Dy(); y++ {
		for x := 0; x < r.clip.Dx(); x++ {
			coverage := pathMask.AlphaAt(x, y).A
			if coverage == 0 {
				continue
			}
			px := float64(x) + 0.5 - offsetX
			py := float64(y) + 0.5 - offsetY
			position := 0.0
			if gradient.radial {
				nx := (px - gradient.startX*width) / (gradient.radiusX * width / 2)
				ny := (py - gradient.startY*height) / (gradient.radiusY * height)
				position = math.Hypot(nx, ny)
			} else if norm > 1e-12 {
				position = ((px-gradient.startX*width)*dx + (py-gradient.startY*height)*dy) / norm
			}
			red, green, blue, gradientAlpha := interpolateStops(gradient.stops, position)
			finalAlpha := alpha * gradientAlpha * float64(coverage) / 255
			if finalAlpha <= 0 {
				continue
			}
			blendNRGBA(r.dst, r.clip.Min.X+x, r.clip.Min.Y+y, red, green, blue, finalAlpha)
		}
	}
	r.drawn = true
}

func (r *protoSVGRenderer) drawGradientFill(edges []pathEdge, gradient protoGradientDef, alpha float64, evenOdd bool) {
	if len(gradient.stops) == 0 || alpha <= 0 {
		return
	}
	pathMask, err := rasterEdges(context.Background(), edges, r.clip.Dx(), r.clip.Dy(), evenOdd)
	if err != nil {
		return
	}
	// Compute local bounding box for objectBoundingBox gradients.
	minLocalX, minLocalY := math.Inf(1), math.Inf(1)
	maxLocalX, maxLocalY := math.Inf(-1), math.Inf(-1)
	for _, edge := range edges {
		for _, point := range [][2]float64{{edge.x0, edge.y0}, {edge.x1, edge.y1}} {
			minLocalX = math.Min(minLocalX, point[0])
			minLocalY = math.Min(minLocalY, point[1])
			maxLocalX = math.Max(maxLocalX, point[0])
			maxLocalY = math.Max(maxLocalY, point[1])
		}
	}
	offsetX := float64(r.rect.Min.X - r.clip.Min.X)
	offsetY := float64(r.rect.Min.Y - r.clip.Min.Y)
	toUser := func(lx, ly float64) (float64, float64) {
		return (lx-offsetX)/r.scaleX + r.minX, (ly-offsetY)/r.scaleY + r.minY
	}
	bboxMinX, bboxMinY := toUser(minLocalX, minLocalY)
	bboxMaxX, bboxMaxY := toUser(maxLocalX, maxLocalY)
	bboxW, bboxH := bboxMaxX-bboxMinX, bboxMaxY-bboxMinY
	var inverse [6]float64
	inverseValid := false
	if gradient.hasMatrix {
		inverse, inverseValid = protoSVGMatrixInverse(gradient.transform)
	}
	for y := 0; y < r.clip.Dy(); y++ {
		for x := 0; x < r.clip.Dx(); x++ {
			coverage := pathMask.AlphaAt(x, y).A
			if coverage == 0 {
				continue
			}
			ux, uy := toUser(float64(x)+0.5, float64(y)+0.5)
			position := 0.0
			if gradient.radial {
				gx, gy := ux, uy
				switch {
				case gradient.unitsUser && inverseValid:
					gx = inverse[0]*ux + inverse[2]*uy + inverse[4]
					gy = inverse[1]*ux + inverse[3]*uy + inverse[5]
				case gradient.unitsUser:
				case bboxW > 0 && bboxH > 0:
					nx := (ux - bboxMinX) / bboxW
					ny := (uy - bboxMinY) / bboxH
					if inverseValid {
						gx, gy = inverse[0]*nx+inverse[2]*ny+inverse[4], inverse[1]*nx+inverse[3]*ny+inverse[5]
					} else {
						gx, gy = nx, ny
					}
				}
				radius := gradient.r
				if !gradient.unitsUser && radius <= 0 {
					radius = 0.5
				}
				if radius <= 1e-9 {
					continue
				}
				position = math.Hypot(gx-gradient.cx, gy-gradient.cy) / radius
			} else {
				var p1x, p1y, p2x, p2y, px, py float64
				if gradient.unitsUser {
					p1x, p1y, p2x, p2y = gradient.x1*r.viewportW, gradient.y1*r.viewportH, gradient.x2*r.viewportW, gradient.y2*r.viewportH
					px, py = ux, uy
					if inverseValid {
						px, py = inverse[0]*ux+inverse[2]*uy+inverse[4], inverse[1]*ux+inverse[3]*uy+inverse[5]
					}
				} else {
					p1x = gradient.x1 * bboxW
					p1y = gradient.y1 * bboxH
					p2x = gradient.x2 * bboxW
					p2y = gradient.y2 * bboxH
					px, py = ux-bboxMinX, uy-bboxMinY
					if inverseValid {
						px, py = inverse[0]*px+inverse[2]*py+inverse[4], inverse[1]*px+inverse[3]*py+inverse[5]
					}
				}
				dx, dy := p2x-p1x, p2y-p1y
				norm := dx*dx + dy*dy
				if norm <= 1e-12 {
					position = 0
				} else {
					position = ((px-p1x)*dx + (py-p1y)*dy) / norm
				}
			}
			red, green, blue, gradientAlpha := interpolateStops(gradient.stops, position)
			finalAlpha := alpha * gradientAlpha * float64(coverage) / 255
			if finalAlpha <= 0 {
				continue
			}
			source := color.NRGBA{
				R: paintClampByte(red),
				G: paintClampByte(green),
				B: paintClampByte(blue),
				A: paintClampByte(finalAlpha * 255),
			}
			blendNRGBA(r.dst, r.clip.Min.X+x, r.clip.Min.Y+y, float64(source.R), float64(source.G), float64(source.B), finalAlpha)
			r.drawn = true
		}
	}
}

func (r *protoSVGRenderer) drawStroke(edges []pathEdge, shade color.NRGBA, alpha, width float64, linecap string) {
	mask := image.NewAlpha(image.Rect(0, 0, r.clip.Dx(), r.clip.Dy()))
	radius := math.Max(width/2, 0.35)
	squareCap := strings.EqualFold(linecap, "square")
	for _, edge := range edges {
		dx := edge.x1 - edge.x0
		dy := edge.y1 - edge.y0
		lengthSq := dx*dx + dy*dy
		if lengthSq < 1e-9 {
			continue
		}
		minX := int(math.Floor(math.Min(edge.x0, edge.x1) - radius - 1))
		maxX := int(math.Ceil(math.Max(edge.x0, edge.x1) + radius + 1))
		minY := int(math.Floor(math.Min(edge.y0, edge.y1) - radius - 1))
		maxY := int(math.Ceil(math.Max(edge.y0, edge.y1) + radius + 1))
		minX = max(minX, 0)
		minY = max(minY, 0)
		maxX = min(maxX, r.clip.Dx())
		maxY = min(maxY, r.clip.Dy())
		length := math.Sqrt(lengthSq)
		invLength := 1 / length
		for y := minY; y < maxY; y++ {
			for x := minX; x < maxX; x++ {
				px := float64(x) + 0.5
				py := float64(y) + 0.5
				t := ((px-edge.x0)*dx + (py-edge.y0)*dy) / lengthSq
				if squareCap {
					if t < -radius*invLength {
						t = -radius * invLength
					} else if t > 1+radius*invLength {
						t = 1 + radius*invLength
					}
				} else {
					if t < 0 {
						t = 0
					} else if t > 1 {
						t = 1
					}
				}
				nearestX := edge.x0 + t*dx
				nearestY := edge.y0 + t*dy
				distance := math.Hypot(px-nearestX, py-nearestY)
				coverage := paintClamp01(radius + 0.5 - distance)
				if coverage <= 0 {
					continue
				}
				index := y*mask.Stride + x
				value := uint8(math.Round(coverage * 255))
				if value > mask.Pix[index] {
					mask.Pix[index] = value
				}
			}
		}
	}
	r.blendMask(mask, shade, alpha)
}

func (r *protoSVGRenderer) blendMask(mask *image.Alpha, shade color.NRGBA, alpha float64) {
	alpha *= float64(shade.A) / 255
	for y := 0; y < r.clip.Dy(); y++ {
		for x := 0; x < r.clip.Dx(); x++ {
			coverage := mask.AlphaAt(x, y).A
			if coverage == 0 {
				continue
			}
			px, py := r.clip.Min.X+x, r.clip.Min.Y+y
			sourceAlpha := alpha * float64(coverage) / 255
			source := shade
			source.A = paintClampByte(sourceAlpha * 255)
			blendNRGBA(r.dst, px, py, float64(source.R), float64(source.G), float64(source.B), sourceAlpha)
			r.drawn = true
		}
	}
}

type protoIconPath struct {
	D string `xml:"d,attr"`
}

func collectProtoSVGPaths(root *protoSVGNode) []protoIconPath {
	var paths []protoIconPath
	var walk func(node *protoSVGNode)
	walk = func(node *protoSVGNode) {
		if strings.EqualFold(node.XMLName.Local, "path") {
			if d, ok := node.attr("d"); ok && strings.TrimSpace(d) != "" {
				paths = append(paths, protoIconPath{D: d})
			}
		}
		for i := range node.Nodes {
			walk(&node.Nodes[i])
		}
	}
	walk(root)
	return paths
}

func extractProtoViewBox(raw string) string {
	const prefix = `viewBox="`
	start := strings.Index(raw, prefix)
	if start < 0 {
		return ""
	}
	start += len(prefix)
	end := strings.IndexByte(raw[start:], '"')
	if end < 0 {
		return ""
	}
	return raw[start : start+end]
}

func normalizeProtoIconViewBox(declared string, paths []protoIconPath) string {
	fields := strings.Fields(declared)
	validDeclared := false
	var minX, minY, width, height, maxValue float64
	if len(fields) == 4 {
		values := [4]float64{}
		ok := true
		for i, field := range fields {
			value, err := strconv.ParseFloat(field, 64)
			if err != nil {
				ok = false
				break
			}
			values[i] = value
		}
		if ok && values[2] > 0 && values[3] > 0 {
			minX, minY, width, height = values[0], values[1], values[2], values[3]
			validDeclared = true
		}
	}
	for _, path := range paths {
		lex := protoIconLexer{text: path.D}
		for lex.pos < len(lex.text) {
			if (lex.text[lex.pos] >= 'a' && lex.text[lex.pos] <= 'z') || (lex.text[lex.pos] >= 'A' && lex.text[lex.pos] <= 'Z') {
				lex.pos++
				continue
			}
			if value, ok := lex.number(); ok {
				if math.Abs(value) > maxValue {
					maxValue = math.Abs(value)
				}
			} else {
				lex.pos++
			}
		}
	}
	if validDeclared && maxValue >= minX && maxValue >= minY && maxValue <= minX+width && maxValue <= minY+height {
		return fmt.Sprintf("%g %g %g %g", minX, minY, width, height)
	}
	if maxValue <= 24 {
		return "0 0 24 24"
	}
	side := math.Ceil(maxValue + 1)
	return fmt.Sprintf("0 0 %g %g", side, side)
}

func parseProtoIconPath(data string, minX, minY, scaleX, scaleY float64, rect, clip image.Rectangle, closeSubpaths bool) ([]pathEdge, error) {
	lexer := &protoIconLexer{text: data}
	p := pathParser{scale: 4}
	var start, current pathPoint
	active := false
	command := byte(0)
	var lastCubicControl pathPoint
	var lastQuadControl pathPoint
	lastCommand := byte(0)
	toPoint := func(x, y float64) pathPoint {
		return pathPoint{
			x: (x-minX)*scaleX + float64(rect.Min.X-clip.Min.X),
			y: (y-minY)*scaleY + float64(rect.Min.Y-clip.Min.Y),
		}
	}
	currentPoint := func() pathPoint { return toPoint(current.x, current.y) }
	startPoint := func() pathPoint { return toPoint(start.x, start.y) }
	limit := len(data)*8 + 16
	for steps := 0; steps < limit; steps++ {
		lexer.skip()
		if lexer.pos >= len(lexer.text) {
			break
		}
		ch := lexer.text[lexer.pos]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') {
			command = ch
			lexer.pos++
			if command == 'Z' || command == 'z' {
				if active {
					if err := p.appendEdge(currentPoint(), startPoint()); err != nil {
						return nil, err
					}
					active = false
				}
				current = start
				command = 0
				lastCommand = 0
			}
			continue
		}
		if command == 0 {
			return nil, errors.New("SVG path 缺少命令")
		}
		coordinates := func(count int) ([]float64, bool) {
			values := make([]float64, count)
			for i := range values {
				value, ok := lexer.number()
				if !ok {
					return nil, false
				}
				values[i] = value
			}
			return values, true
		}
		point := func() (pathPoint, bool) {
			x, okX := lexer.number()
			y, okY := lexer.number()
			return pathPoint{x: x, y: y}, okX && okY
		}
		switch command {
		case 'M', 'm':
			next, ok := point()
			if !ok {
				return nil, errors.New("SVG M 坐标无效")
			}
			if command == 'm' {
				next.x += current.x
				next.y += current.y
			}
			if active && closeSubpaths {
				if err := p.appendEdge(currentPoint(), startPoint()); err != nil {
					return nil, err
				}
			}
			start, current, active = next, next, true
			if command == 'M' {
				command = 'L'
			} else {
				command = 'l'
			}
			lastCommand = command
		case 'L', 'l':
			next, ok := point()
			if !ok {
				return nil, errors.New("SVG L 坐标无效")
			}
			if command == 'l' {
				next.x += current.x
				next.y += current.y
			}
			if !active {
				start, current, active = next, next, true
			} else {
				if err := p.appendEdge(currentPoint(), toPoint(next.x, next.y)); err != nil {
					return nil, err
				}
				current = next
			}
			lastCommand = command
		case 'H', 'h':
			value, ok := lexer.number()
			if !ok {
				return nil, errors.New("SVG H 坐标无效")
			}
			if command == 'h' {
				value += current.x
			}
			next := pathPoint{x: value, y: current.y}
			if err := p.appendEdge(currentPoint(), toPoint(next.x, next.y)); err != nil {
				return nil, err
			}
			current = next
			lastCommand = command
		case 'V', 'v':
			value, ok := lexer.number()
			if !ok {
				return nil, errors.New("SVG V 坐标无效")
			}
			if command == 'v' {
				value += current.y
			}
			next := pathPoint{x: current.x, y: value}
			if err := p.appendEdge(currentPoint(), toPoint(next.x, next.y)); err != nil {
				return nil, err
			}
			current = next
			lastCommand = command
		case 'C', 'c':
			values, ok := coordinates(6)
			if !ok {
				return nil, errors.New("SVG C 坐标无效")
			}
			points := [3]pathPoint{}
			for i := 0; i < 3; i++ {
				x, y := values[i*2], values[i*2+1]
				if command == 'c' {
					x += current.x
					y += current.y
				}
				points[i] = pathPoint{x: x, y: y}
			}
			if err := p.addCubic(currentPoint(), toPoint(points[0].x, points[0].y), toPoint(points[1].x, points[1].y), toPoint(points[2].x, points[2].y)); err != nil {
				return nil, err
			}
			current = points[2]
			lastCubicControl = points[1]
			lastCommand = command
		case 'S', 's':
			values, ok := coordinates(4)
			if !ok {
				return nil, fmt.Errorf("SVG %c 坐标无效", command)
			}
			control2 := pathPoint{x: values[0], y: values[1]}
			end := pathPoint{x: values[2], y: values[3]}
			if command == 's' {
				control2.x += current.x
				control2.y += current.y
				end.x += current.x
				end.y += current.y
			}
			control1 := current
			if lastCommand == 'C' || lastCommand == 'c' || lastCommand == 'S' || lastCommand == 's' {
				control1 = pathPoint{x: 2*current.x - lastCubicControl.x, y: 2*current.y - lastCubicControl.y}
			}
			if err := p.addCubic(currentPoint(), toPoint(control1.x, control1.y), toPoint(control2.x, control2.y), toPoint(end.x, end.y)); err != nil {
				return nil, err
			}
			current = end
			lastCubicControl = control2
			lastCommand = command
		case 'Q', 'q':
			values, ok := coordinates(4)
			if !ok {
				return nil, fmt.Errorf("SVG %c 坐标无效", command)
			}
			control := pathPoint{x: values[0], y: values[1]}
			end := pathPoint{x: values[2], y: values[3]}
			if command == 'q' {
				control.x += current.x
				control.y += current.y
				end.x += current.x
				end.y += current.y
			}
			if err := p.addQuadratic(currentPoint(), toPoint(control.x, control.y), toPoint(end.x, end.y)); err != nil {
				return nil, err
			}
			current = end
			lastQuadControl = control
			lastCommand = command
		case 'T', 't':
			end, ok := point()
			if !ok {
				return nil, errors.New("SVG T 坐标无效")
			}
			if command == 't' {
				end.x += current.x
				end.y += current.y
			}
			control := current
			if lastCommand == 'Q' || lastCommand == 'q' || lastCommand == 'T' || lastCommand == 't' {
				control = pathPoint{x: 2*current.x - lastQuadControl.x, y: 2*current.y - lastQuadControl.y}
			}
			if err := p.addQuadratic(currentPoint(), toPoint(control.x, control.y), toPoint(end.x, end.y)); err != nil {
				return nil, err
			}
			current = end
			lastQuadControl = control
			lastCommand = command
		case 'A', 'a':
			values, ok := coordinates(7)
			if !ok {
				return nil, errors.New("SVG A 坐标无效")
			}
			x, y := values[5], values[6]
			if command == 'a' {
				x += current.x
				y += current.y
			}
			rx, ry := math.Abs(values[0]), math.Abs(values[1])
			if rx < 1e-9 || ry < 1e-9 {
				next := pathPoint{x: x, y: y}
				if err := p.appendEdge(currentPoint(), toPoint(next.x, next.y)); err != nil {
					return nil, err
				}
				current = next
			} else {
				points := protoArcPoints(current.x, current.y, rx, ry, values[2], values[3] != 0, values[4] != 0, x, y)
				for _, sample := range points {
					if err := p.appendEdge(currentPoint(), toPoint(sample.x, sample.y)); err != nil {
						return nil, err
					}
					current = sample
				}
				current = pathPoint{x: x, y: y}
			}
			lastCommand = command
		default:
			return nil, fmt.Errorf("不支持的 SVG path 命令 %q", command)
		}
	}
	if active && closeSubpaths {
		if err := p.appendEdge(currentPoint(), startPoint()); err != nil {
			return nil, err
		}
	}
	if len(p.edges) == 0 {
		return nil, errors.New("SVG path 没有可填充区域")
	}
	if len(p.edges) > maxPathEdges {
		return nil, errors.New("SVG path 线段过多")
	}
	return p.edges, nil
}

func protoArcPoints(x1, y1, rx, ry, rotation float64, largeArc, sweep bool, x2, y2 float64) []pathPoint {
	if math.Hypot(x2-x1, y2-y1) < 1e-9 {
		return nil
	}
	phi := rotation * math.Pi / 180
	cosPhi, sinPhi := math.Cos(phi), math.Sin(phi)
	dx, dy := (x1-x2)/2, (y1-y2)/2
	x1p := cosPhi*dx + sinPhi*dy
	y1p := -sinPhi*dx + cosPhi*dy
	rxSq, rySq := rx*rx, ry*ry
	xpSq, ypSq := x1p*x1p, y1p*y1p
	lambda := xpSq/(rxSq+1e-12) + ypSq/(rySq+1e-12)
	if lambda > 1 {
		scale := math.Sqrt(lambda)
		rx *= scale
		ry *= scale
		rxSq, rySq = rx*rx, ry*ry
	}
	numerator := rxSq*rySq - rxSq*ypSq - rySq*xpSq
	denominator := rxSq*ypSq + rySq*xpSq
	factor := 0.0
	if denominator > 1e-12 && numerator > 0 {
		factor = math.Sqrt(numerator / denominator)
	}
	if largeArc == sweep {
		factor = -factor
	}
	cxp := factor * rx * y1p / (ry + 1e-12)
	cyp := -factor * ry * x1p / (rx + 1e-12)
	cx := cosPhi*cxp - sinPhi*cyp + (x1+x2)/2
	cy := sinPhi*cxp + cosPhi*cyp + (y1+y2)/2
	angle := func(ux, uy, vx, vy float64) float64 {
		cross := ux*vy - uy*vx
		dot := ux*vx + uy*vy
		return math.Atan2(cross, dot)
	}
	theta1 := angle(1, 0, (x1p-cxp)/rx, (y1p-cyp)/ry)
	delta := angle((x1p-cxp)/rx, (y1p-cyp)/ry, (-x1p-cxp)/rx, (-y1p-cyp)/ry)
	if !sweep && delta > 0 {
		delta -= 2 * math.Pi
	} else if sweep && delta < 0 {
		delta += 2 * math.Pi
	}
	arcLength := math.Abs(delta) * math.Max(rx, ry)
	steps := int(math.Ceil(arcLength / 2))
	steps = max(4, min(64, steps))
	points := make([]pathPoint, 0, steps)
	for i := 1; i <= steps; i++ {
		t := theta1 + delta*float64(i)/float64(steps)
		px := rx * math.Cos(t)
		py := ry * math.Sin(t)
		points = append(points, pathPoint{
			x: cosPhi*px - sinPhi*py + cx,
			y: sinPhi*px + cosPhi*py + cy,
		})
	}
	return points
}
