package modao

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"math"
	"slices"
	"strings"
)

const (
	maxRasterPixels = 16_777_216
	maxPathEdges    = 1 << 20
	pathSubSamples  = 8
)

type pathPoint struct {
	x float64
	y float64
}

type pathEdge struct {
	x0 float64
	y0 float64
	x1 float64
	y1 float64
}

type pathBounds struct {
	min pathPoint
	max pathPoint
	set bool
}

type pathParser struct {
	data    []byte
	offset  int
	scale   float64
	bounds  pathBounds
	edges   []pathEdge
	start   pathPoint
	current pathPoint
	active  bool
}

type crossing struct {
	x     float64
	delta int
}

func rasterPathAt(ctx context.Context, blob []byte, winding string, scale float64, origin pathPoint) (*image.Alpha, float64, float64, error) {
	path, err := prepareRasterPath(ctx, blob, winding, scale, origin)
	if err != nil {
		return nil, 0, 0, err
	}
	mask, err := rasterEdges(ctx, path.edges, path.width, path.height, path.evenOdd)
	if err != nil {
		return nil, 0, 0, err
	}
	return mask, path.left, path.top, nil
}

type rasterPath struct {
	edges         []pathEdge
	width, height int
	left, top     float64
	evenOdd       bool
}

func prepareRasterPath(ctx context.Context, blob []byte, winding string, scale float64, origin pathPoint) (rasterPath, error) {
	if len(blob) == 0 {
		return rasterPath{}, errors.New("路径为空")
	}
	if !isFinitePositive(scale) {
		return rasterPath{}, errors.New("倍率必须是有限正数")
	}
	rule, err := parsePathWinding(winding)
	if err != nil {
		return rasterPath{}, err
	}
	parser := pathParser{data: blob, scale: scale}
	if err := parser.parse(ctx); err != nil {
		return rasterPath{}, err
	}
	if len(parser.edges) < 2 || !parser.bounds.set {
		return rasterPath{}, errors.New("路径没有可填充区域")
	}
	left, top := parser.bounds.min.x, parser.bounds.min.y
	widthValue := pathSpan(origin.x, left, parser.bounds.max.x, scale)
	heightValue := pathSpan(origin.y, top, parser.bounds.max.y, scale)
	if !isFinitePositive(widthValue) || !isFinitePositive(heightValue) {
		return rasterPath{}, errors.New("路径边界无效")
	}
	if math.Ceil(widthValue)*math.Ceil(heightValue) > maxRasterPixels || max(widthValue, heightValue) > 32768 {
		return rasterPath{}, fmt.Errorf("%w：光栅尺寸超出限制", ErrGoRenderUnsupported)
	}
	width, height := int(math.Ceil(widthValue)), int(math.Ceil(heightValue))
	for index, edge := range parser.edges {
		parser.edges[index] = pathEdge{
			x0: (edge.x0 - left) * scale,
			y0: (edge.y0 - top) * scale,
			x1: (edge.x1 - left) * scale,
			y1: (edge.y1 - top) * scale,
		}
	}
	return rasterPath{parser.edges, width, height, left, top, rule}, nil
}

// 大画布中，两个边界在单精度世界坐标上都恰好落在整数格时，消除本地浮点尾差产生的额外透明列。
func pathSpan(origin, start, end, scale float64) float64 {
	span := (end - start) * scale
	first := float64(float32(origin + start))
	last := float64(float32(origin + end))
	snapped := (last - first) * scale
	if first == math.Trunc(first) && last == math.Trunc(last) && snapped > 0 && math.Abs(span-snapped) < 1.0/255 {
		return snapped
	}
	return span
}

func isFinitePositive(value float64) bool {
	return value > 0 && !math.IsNaN(value) && !math.IsInf(value, 0)
}

func parsePathWinding(value string) (bool, error) {
	switch strings.ToUpper(strings.TrimSpace(value)) {
	case "ODD", "EVENODD", "EVEN_ODD":
		return true, nil
	case "", "NONZERO", "NON_ZERO":
		return false, nil
	default:
		return false, fmt.Errorf("不支持的填充规则 %q", value)
	}
}

func (p *pathParser) parse(ctx context.Context) error {
	return p.parseWithClose(ctx, true)
}

func (p *pathParser) parseWithClose(ctx context.Context, closeOpen bool) error {
	for p.offset < len(p.data) {
		if err := ctx.Err(); err != nil {
			return err
		}
		op := p.data[p.offset]
		p.offset++
		switch op {
		case 0:
			if !p.active {
				return errors.New("路径包含孤立的闭合命令")
			}
			if err := p.addLine(p.current, p.start); err != nil {
				return err
			}
			p.active = false
		case 1:
			if closeOpen && p.active {
				if err := p.addLine(p.current, p.start); err != nil {
					return err
				}
			}
			point, err := p.readPoint()
			if err != nil {
				return err
			}
			p.active = true
			p.start = point
			p.current = point
		case 2:
			point, err := p.readPoint()
			if err != nil {
				return err
			}
			if !p.active {
				return errors.New("路径在起点前包含线段")
			}
			if err := p.addLine(p.current, point); err != nil {
				return err
			}
			p.current = point
		case 3:
			control, point, err := p.readQuadratic()
			if err != nil {
				return err
			}
			if !p.active {
				return errors.New("路径在起点前包含二次曲线")
			}
			if err := p.addQuadratic(p.current, control, point); err != nil {
				return err
			}
			p.current = point
		case 4:
			control1, control2, point, err := p.readCubic()
			if err != nil {
				return err
			}
			if !p.active {
				return errors.New("路径在起点前包含三次曲线")
			}
			if err := p.addCubic(p.current, control1, control2, point); err != nil {
				return err
			}
			p.current = point
		default:
			return fmt.Errorf("未知的路径操作码 %d", op)
		}
	}
	if closeOpen && p.active && distance(p.current, p.start) > 1e-9 {
		if err := p.addLine(p.current, p.start); err != nil {
			return err
		}
	}
	return nil
}

func (p *pathParser) readFloat() (float64, error) {
	if p.offset+4 > len(p.data) {
		return 0, errors.New("路径坐标被截断")
	}
	value := float64(math.Float32frombits(binary.LittleEndian.Uint32(p.data[p.offset : p.offset+4])))
	p.offset += 4
	if math.IsNaN(value) || math.IsInf(value, 0) || math.Abs(value) > 1e12 {
		return 0, errors.New("路径包含无效坐标")
	}
	return value, nil
}

func (p *pathParser) readPoint() (pathPoint, error) {
	x, err := p.readFloat()
	if err != nil {
		return pathPoint{}, err
	}
	y, err := p.readFloat()
	if err != nil {
		return pathPoint{}, err
	}
	return pathPoint{x: x, y: y}, nil
}

func (p *pathParser) readQuadratic() (pathPoint, pathPoint, error) {
	control, err := p.readPoint()
	if err != nil {
		return pathPoint{}, pathPoint{}, err
	}
	point, err := p.readPoint()
	return control, point, err
}

func (p *pathParser) readCubic() (pathPoint, pathPoint, pathPoint, error) {
	control1, err := p.readPoint()
	if err != nil {
		return pathPoint{}, pathPoint{}, pathPoint{}, err
	}
	control2, err := p.readPoint()
	if err != nil {
		return pathPoint{}, pathPoint{}, pathPoint{}, err
	}
	point, err := p.readPoint()
	return control1, control2, point, err
}

func (p *pathParser) appendEdge(from, to pathPoint) error {
	if len(p.edges) >= maxPathEdges {
		return errors.New("路径线段数量超出限制")
	}
	if distance(from, to) > 1e-12 {
		p.edges = append(p.edges, pathEdge{x0: from.x, y0: from.y, x1: to.x, y1: to.y})
	}
	p.bounds.add(from)
	p.bounds.add(to)
	return nil
}

func (p *pathParser) addLine(from, to pathPoint) error {
	return p.appendEdge(from, to)
}

func (p *pathParser) addQuadratic(from, control, to pathPoint) error {
	p.bounds.addQuadraticExtrema(from, control, to)
	tolerance := 0.08 / p.scale
	return p.flattenQuadratic(from, control, to, tolerance, 0)
}

func (p *pathParser) addCubic(from, control1, control2, to pathPoint) error {
	p.bounds.addCubicExtrema(from, control1, control2, to)
	tolerance := 0.08 / p.scale
	return p.flattenCubic(from, control1, control2, to, tolerance, 0)
}

func (p *pathParser) flattenQuadratic(from, control, to pathPoint, tolerance float64, depth int) error {
	if depth >= 14 || (pointLineDistance(control, from, to) <= tolerance && distance(from, control)+distance(control, to)-distance(from, to) <= tolerance) {
		return p.appendEdge(from, to)
	}
	fromControl := midpoint(from, control)
	controlTo := midpoint(control, to)
	middle := midpoint(fromControl, controlTo)
	if err := p.flattenQuadratic(from, fromControl, middle, tolerance, depth+1); err != nil {
		return err
	}
	return p.flattenQuadratic(middle, controlTo, to, tolerance, depth+1)
}

func (p *pathParser) flattenCubic(from, control1, control2, to pathPoint, tolerance float64, depth int) error {
	curveLength := distance(from, control1) + distance(control1, control2) + distance(control2, to)
	chordLength := distance(from, to)
	flat := max(pointLineDistance(control1, from, to), pointLineDistance(control2, from, to)) <= tolerance &&
		curveLength-chordLength <= tolerance
	if depth >= 14 || flat {
		return p.appendEdge(from, to)
	}
	leftControl1 := midpoint(from, control1)
	center := midpoint(control1, control2)
	leftControl2 := midpoint(leftControl1, center)
	rightControl2 := midpoint(control2, to)
	rightControl1 := midpoint(center, rightControl2)
	middle := midpoint(leftControl2, rightControl1)
	if err := p.flattenCubic(from, leftControl1, leftControl2, middle, tolerance, depth+1); err != nil {
		return err
	}
	return p.flattenCubic(middle, rightControl1, rightControl2, to, tolerance, depth+1)
}

func rasterEdges(ctx context.Context, edges []pathEdge, width, height int, evenOdd bool) (*image.Alpha, error) {
	mask := image.NewAlpha(image.Rect(0, 0, width, height))
	spans := newCoverageSpans(height)
	if spans.data != nil {
		if err := scanEdges(ctx, edges, width, height, evenOdd, &spans, nil); err != nil {
			return nil, err
		}
		if spans.rasterize(mask, 255.0/pathSubSamples) {
			return mask, nil
		}
	}
	if err := scanEdges(ctx, edges, width, height, evenOdd, nil, mask); err != nil {
		return nil, err
	}
	return mask, nil
}

// 扫描线统一处理绕组和奇偶规则，既可生成 GPU 区间，也可直接写入软件蒙版。
func scanEdges(ctx context.Context, edges []pathEdge, width, height int, evenOdd bool, spans *coverageSpans, mask *image.Alpha) error {
	var coverage []float64
	if spans == nil {
		coverage = make([]float64, width)
	}
	add := func(left, right float64) {
		if spans != nil {
			spans.add(left, right)
		} else {
			addCoverage(coverage, left, right, 1.0/pathSubSamples)
		}
	}
	// 按起始行加入活动边，避免每个子采样点都遍历整条路径。
	slices.SortFunc(edges, func(a, b pathEdge) int { return cmp.Compare(min(a.y0, a.y1), min(b.y0, b.y1)) })
	var active []pathEdge
	var crossings []crossing
	work := 0
	for row := 0; row < height; row++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		clear(coverage)
		if spans != nil {
			spans.begin(row)
		}
		active = slices.DeleteFunc(active, func(edge pathEdge) bool { return max(edge.y0, edge.y1) <= float64(row) })
		for len(edges) > 0 && min(edges[0].y0, edges[0].y1) < float64(row+1) {
			active = append(active, edges[0])
			edges = edges[1:]
		}
		work += len(active)
		if work > 8<<20 {
			return fmt.Errorf("%w：路径交点过多", ErrGoRenderUnsupported)
		}
		for sample := 0; sample < pathSubSamples; sample++ {
			sampleY := float64(row) + (float64(sample)+0.5)/pathSubSamples
			crossings = crossings[:0]
			for _, edge := range active {
				low, high := edge.y0, edge.y1
				delta := 1
				if low > high {
					low, high = high, low
					delta = -1
				}
				if sampleY < low || sampleY >= high || high-low <= 1e-15 {
					continue
				}
				x := edge.x0 + (sampleY-edge.y0)*(edge.x1-edge.x0)/(edge.y1-edge.y0)
				crossings = append(crossings, crossing{x: x, delta: delta})
			}
			if len(crossings) < 2 {
				continue
			}
			slices.SortFunc(crossings, func(a, b crossing) int { return cmp.Compare(a.x, b.x) })
			if evenOdd {
				for index := 0; index+1 < len(crossings); index += 2 {
					add(crossings[index].x, crossings[index+1].x)
				}
				continue
			}
			winding := 0
			for index := 0; index+1 < len(crossings); index++ {
				winding += crossings[index].delta
				if winding != 0 {
					add(crossings[index].x, crossings[index+1].x)
				}
			}
		}
		for column, value := range coverage {
			value = math.Max(0, math.Min(1, value))
			mask.Pix[row*mask.Stride+column] = uint8(math.Round(value * 255))
		}
	}
	return nil
}

func addCoverage(coverage []float64, start, end, weight float64) {
	width := float64(len(coverage))
	start = math.Max(0, math.Min(width, start))
	end = math.Max(0, math.Min(width, end))
	if end <= start {
		return
	}
	// 只有首尾像素需要计算部分覆盖，中间整段共享同一权重。
	first, last := int(start), int(end)
	if first == last {
		coverage[first] += (end - start) * weight
		return
	}
	coverage[first] += (float64(first+1) - start) * weight
	for i := first + 1; i < last; i++ {
		coverage[i] += weight
	}
	if last < len(coverage) {
		coverage[last] += (end - float64(last)) * weight
	}
}

func (bounds *pathBounds) add(point pathPoint) {
	if !bounds.set {
		bounds.min, bounds.max, bounds.set = point, point, true
		return
	}
	bounds.min.x = math.Min(bounds.min.x, point.x)
	bounds.min.y = math.Min(bounds.min.y, point.y)
	bounds.max.x = math.Max(bounds.max.x, point.x)
	bounds.max.y = math.Max(bounds.max.y, point.y)
}

func (bounds *pathBounds) addQuadraticExtrema(from, control, to pathPoint) {
	denominator := from.x - 2*control.x + to.x
	if math.Abs(denominator) > 1e-15 {
		t := (from.x - control.x) / denominator
		bounds.addQuadraticAt(from, control, to, t)
	}
	denominator = from.y - 2*control.y + to.y
	if math.Abs(denominator) > 1e-15 {
		t := (from.y - control.y) / denominator
		bounds.addQuadraticAt(from, control, to, t)
	}
}

func (bounds *pathBounds) addQuadraticAt(from, control, to pathPoint, t float64) {
	if t > 0 && t < 1 {
		bounds.add(quadraticAt(from, control, to, t))
	}
}

func (bounds *pathBounds) addCubicExtrema(from, control1, control2, to pathPoint) {
	bounds.addCubicAxis(from.x, control1.x, control2.x, to.x, func(t float64) pathPoint {
		return cubicAt(from, control1, control2, to, t)
	})
	bounds.addCubicAxis(from.y, control1.y, control2.y, to.y, func(t float64) pathPoint {
		return cubicAt(from, control1, control2, to, t)
	})
}

func (bounds *pathBounds) addCubicAxis(p0, p1, p2, p3 float64, evaluate func(float64) pathPoint) {
	a := 3 * (-p0 + 3*p1 - 3*p2 + p3)
	b := 6 * (p0 - 2*p1 + p2)
	c := 3 * (p1 - p0)
	for _, t := range quadraticRoots(a, b, c) {
		if t > 0 && t < 1 {
			bounds.add(evaluate(t))
		}
	}
}

func quadraticRoots(a, b, c float64) []float64 {
	if math.Abs(a) <= 1e-15 {
		if math.Abs(b) <= 1e-15 {
			return nil
		}
		return []float64{-c / b}
	}
	discriminant := b*b - 4*a*c
	if discriminant < -1e-15 {
		return nil
	}
	if discriminant < 0 {
		discriminant = 0
	}
	root := math.Sqrt(discriminant)
	return []float64{(-b + root) / (2 * a), (-b - root) / (2 * a)}
}

func quadraticAt(from, control, to pathPoint, t float64) pathPoint {
	oneMinus := 1 - t
	return pathPoint{
		x: oneMinus*oneMinus*from.x + 2*oneMinus*t*control.x + t*t*to.x,
		y: oneMinus*oneMinus*from.y + 2*oneMinus*t*control.y + t*t*to.y,
	}
}

func cubicAt(from, control1, control2, to pathPoint, t float64) pathPoint {
	oneMinus := 1 - t
	return pathPoint{
		x: oneMinus*oneMinus*oneMinus*from.x + 3*oneMinus*oneMinus*t*control1.x + 3*oneMinus*t*t*control2.x + t*t*t*to.x,
		y: oneMinus*oneMinus*oneMinus*from.y + 3*oneMinus*oneMinus*t*control1.y + 3*oneMinus*t*t*control2.y + t*t*t*to.y,
	}
}

func midpoint(first, second pathPoint) pathPoint {
	return pathPoint{x: (first.x + second.x) / 2, y: (first.y + second.y) / 2}
}

func distance(first, second pathPoint) float64 {
	return math.Hypot(first.x-second.x, first.y-second.y)
}

func pointLineDistance(point, start, end pathPoint) float64 {
	dx := end.x - start.x
	dy := end.y - start.y
	length := math.Hypot(dx, dy)
	if length <= 1e-15 {
		return distance(point, start)
	}
	return math.Abs(dy*point.x-dx*point.y+end.x*start.y-end.y*start.x) / length
}
