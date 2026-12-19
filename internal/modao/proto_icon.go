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

type protoIconPath struct {
	D string `xml:"d,attr"`
}

type protoIconSVG struct {
	Paths []protoIconPath `xml:"path"`
}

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

func drawProtoIcon(dst *image.NRGBA, rect image.Rectangle, node map[string]any, fill color.NRGBA) bool {
	if dst == nil || rect.Empty() || fill.A == 0 {
		return false
	}
	raw, ok := node["icP"].(string)
	if !ok || strings.TrimSpace(raw) == "" {
		return false
	}
	var svg protoIconSVG
	if err := xml.Unmarshal([]byte("<svg>"+raw+"</svg>"), &svg); err != nil || len(svg.Paths) == 0 {
		return false
	}
	minX, minY, maxX, maxY := 0.0, 0.0, 0.0, 0.0
	viewBox, _ := node["icVB"].(string)
	if viewBox == "" {
		viewBox = extractProtoViewBox(raw)
	}
	viewBox = normalizeProtoIconViewBox(viewBox, svg.Paths)
	if fields := strings.Fields(viewBox); len(fields) == 4 {
		values := [4]float64{}
		for i, field := range fields {
			value, err := strconv.ParseFloat(field, 64)
			if err != nil {
				return false
			}
			values[i] = value
		}
		minX, minY, maxX, maxY = values[0], values[1], values[0]+values[2], values[1]+values[3]
	}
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
	mask := image.NewAlpha(clip.Sub(clip.Min))
	evenOdd := strings.Contains(strings.ToLower(raw), "evenodd")
	for _, iconPath := range svg.Paths {
		edges, err := parseProtoIconPath(iconPath.D, minX, minY, scaleX, scaleY, rect, clip)
		if err != nil || len(edges) < 2 {
			continue
		}
		pathMask, pathErr := rasterEdges(context.Background(), edges, clip.Dx(), clip.Dy(), evenOdd)
		if pathErr != nil {
			continue
		}
		for y := 0; y < clip.Dy(); y++ {
			for x := 0; x < clip.Dx(); x++ {
				value := mask.AlphaAt(x, y).A
				add := pathMask.AlphaAt(x, y).A
				if int(value)+int(add) > 255 {
					value = 255
				} else {
					value += add
				}
				mask.SetAlpha(x, y, color.Alpha{A: value})
			}
		}
	}
	drawn := false
	for y := 0; y < clip.Dy(); y++ {
		for x := 0; x < clip.Dx(); x++ {
			coverage := mask.AlphaAt(x, y).A
			if coverage == 0 {
				continue
			}
			px, py := clip.Min.X+x, clip.Min.Y+y
			source := fill
			source.A = uint8(math.Round(float64(coverage) * float64(fill.A) / 255))
			dst.SetNRGBA(px, py, goTextBlendNRGBA(dst.NRGBAAt(px, py), source))
			drawn = true
		}
	}
	return drawn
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

func parseProtoIconPath(data string, minX, minY, scaleX, scaleY float64, rect, clip image.Rectangle) ([]pathEdge, error) {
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
	limit := len(data) * 8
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
					_ = p.appendEdge(currentPoint(), startPoint())
					active = false
				}
				command = 0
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
			if command == 'm' && active {
				next.x += current.x
				next.y += current.y
			}
			if active {
				_ = p.appendEdge(currentPoint(), startPoint())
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
				_ = p.appendEdge(currentPoint(), toPoint(next.x, next.y))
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
			_ = p.appendEdge(currentPoint(), toPoint(next.x, next.y))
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
			_ = p.appendEdge(currentPoint(), toPoint(next.x, next.y))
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
			_ = p.addCubic(currentPoint(), toPoint(points[0].x, points[0].y), toPoint(points[1].x, points[1].y), toPoint(points[2].x, points[2].y))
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
			_ = p.addCubic(currentPoint(), toPoint(control1.x, control1.y), toPoint(control2.x, control2.y), toPoint(end.x, end.y))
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
			_ = p.addQuadratic(currentPoint(), toPoint(control.x, control.y), toPoint(end.x, end.y))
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
			_ = p.addQuadratic(currentPoint(), toPoint(control.x, control.y), toPoint(end.x, end.y))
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
			next := pathPoint{x: x, y: y}
			_ = p.appendEdge(currentPoint(), toPoint(next.x, next.y))
			current = next
			lastCommand = command
		default:
			return nil, fmt.Errorf("不支持的 SVG path 命令 %q", command)
		}
	}
	if active {
		_ = p.appendEdge(currentPoint(), startPoint())
	}
	if len(p.edges) == 0 {
		return nil, errors.New("SVG path 没有可填充区域")
	}
	if len(p.edges) > maxPathEdges {
		return nil, errors.New("SVG path 线段过多")
	}
	return p.edges, nil
}
