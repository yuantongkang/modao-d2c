package modao

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"math"
)

// Kiwi 的开放矢量网络用独立的顶点表与带切线的边表表示，线段可以不含填充路径。
func (scene *kiwiScene) networkEdges(ctx context.Context, node *KiwiNode) ([]pathEdge, error) {
	if node.Size == nil {
		return nil, errors.New("描边缺少尺寸")
	}
	if node.Type == "LINE" {
		return []pathEdge{{x1: node.Size.X, y1: node.Size.Y}}, nil
	}
	if node.VectorNetwork == nil || node.VectorSize == nil {
		return nil, fmt.Errorf("%w：缺少矢量网络", ErrGoRenderUnsupported)
	}
	index := int(*node.VectorNetwork)
	if index < 0 || index >= len(scene.doc.Blobs) {
		return nil, errors.New("矢量网络索引越界")
	}
	data := scene.doc.Blobs[index]
	if len(data) < 12 {
		return nil, errors.New("矢量网络头不完整")
	}
	word := binary.LittleEndian.Uint32
	vertices, segments := int(word(data)), int(word(data[4:]))
	if vertices < 1 || segments < 1 || vertices > 1<<18 || segments > 1<<18 || len(data) < 12+12*vertices+28*segments {
		return nil, errors.New("矢量网络长度无效")
	}
	sx, sy := 1.0, 1.0
	if node.VectorSize.X > 0 {
		sx = node.Size.X / node.VectorSize.X
	}
	if node.VectorSize.Y > 0 {
		sy = node.Size.Y / node.VectorSize.Y
	}
	readPoint := func(raw []byte) pathPoint {
		return pathPoint{float64(math.Float32frombits(word(raw))) * sx, float64(math.Float32frombits(word(raw[4:]))) * sy}
	}
	endpoint := func(raw []byte) (pathPoint, pathPoint, error) {
		id := int(word(raw))
		if id < 0 || id >= vertices {
			return pathPoint{}, pathPoint{}, errors.New("矢量网络顶点越界")
		}
		anchor := readPoint(data[16+12*id:])
		tangent := readPoint(raw[4:])
		control := pathPoint{anchor.x + tangent.x, anchor.y + tangent.y}
		if !(max(math.Abs(anchor.x), math.Abs(anchor.y), math.Abs(control.x), math.Abs(control.y)) < 1e8) {
			return pathPoint{}, pathPoint{}, errors.New("矢量网络坐标无效")
		}
		return anchor, control, nil
	}
	parser := pathParser{scale: scene.scale}
	for i := 0; i < segments; i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		segment := data[12+12*vertices+28*i:]
		start, first, err := endpoint(segment[4:])
		if err != nil {
			return nil, err
		}
		end, last, err := endpoint(segment[16:])
		if err != nil {
			return nil, err
		}
		if err := parser.addCubic(start, first, last, end); err != nil {
			return nil, err
		}
	}
	return parser.edges, nil
}

func (scene *kiwiScene) strokeGeometryEdges(ctx context.Context, refs []KiwiPathRef) ([]pathEdge, error) {
	var edges []pathEdge
	for _, ref := range refs {
		if ref.BlobIndex < 0 || int(ref.BlobIndex) >= len(scene.doc.Blobs) {
			return nil, errors.New("描边路径索引越界")
		}
		parser := pathParser{data: scene.doc.Blobs[ref.BlobIndex], scale: scene.scale}
		if err := parser.parseWithClose(ctx, false); err != nil {
			return nil, err
		}
		edges = append(edges, parser.edges...)
		if len(edges) > maxPathEdges {
			return nil, errors.New("描边路径线段数量超出限制")
		}
	}
	return edges, nil
}

func strokeWidth(node *KiwiNode) float64 {
	if !node.HasStrokeWeight && node.StrokeWeight == 0 {
		return 1
	}
	return node.StrokeWeight
}

func flatStroke(node *KiwiNode) bool {
	if node.Size == nil || (node.Type != "LINE" && node.Type != "VECTOR") {
		return false
	}
	w, h := node.Size.X, node.Size.Y
	return (w == 0 && isFinitePositive(h)) || (h == 0 && isFinitePositive(w))
}

func extendedCap(node *KiwiNode) bool {
	return node.StrokeCap == "ROUND" || node.StrokeCap == "SQUARE"
}

// 直线的路径框有一条边为零，画笔宽度只补足该轴，不改变原始节点。
func strokePaintSize(node *KiwiNode) (float64, float64) {
	w, h := node.Size.X, node.Size.Y
	if flatStroke(node) {
		if w == 0 {
			w = strokeWidth(node)
		} else {
			h = strokeWidth(node)
		}
	}
	return w, h
}

func (scene *kiwiScene) strokeMask(ctx context.Context, node *KiwiNode, mask *image.Alpha, left, top float64) (*image.Alpha, float64, float64, error) {
	shapeMask := mask
	shapeLeft, shapeTop := left, top
	dashedShapeFallback := mask != nil && len(node.DashPattern) > 0 && len(node.StrokeGeometry) > 0
	if mask != nil && len(node.DashPattern) > 0 && !dashedShapeFallback {
		return nil, 0, 0, fmt.Errorf("%w：闭合形状虚线描边", ErrGoRenderUnsupported)
	}
	weight := strokeWidth(node)
	if !isFinitePositive(weight) || weight*scene.scale > 2048 {
		return nil, 0, 0, errors.New("描边宽度无效")
	}
	dashedAlign := ""
	if dashedShapeFallback {
		dashedAlign = node.StrokeAlign
		if dashedAlign == "" {
			dashedAlign = "INSIDE"
		}
		if dashedAlign == "INSIDE" || dashedAlign == "OUTSIDE" {
			weight *= 2
		}
	}
	if mask != nil && !dashedShapeFallback {
		w, h := mask.Rect.Dx(), mask.Rect.Dy()
		if node.BorderLeft != node.BorderRight || node.BorderTop != node.BorderBottom || node.BorderTop != node.BorderLeft {
			border := scene.pool.allocAlpha(mask.Bounds())
			for row := 0; row < h; row++ {
				if err := ctx.Err(); err != nil {
					scene.pool.releaseAlpha(border)
					return nil, 0, 0, err
				}
				mRow := mask.Pix[row*mask.Stride : row*mask.Stride+w]
				bRow := border.Pix[row*border.Stride : row*border.Stride+w]
				vertical := max(node.BorderTop*scene.scale-float64(row), node.BorderBottom*scene.scale-float64(h-row-1))
				for col, cov := range mRow {
					if cov == 0 {
						continue
					}
					horizontal := max(node.BorderLeft*scene.scale-float64(col), node.BorderRight*scene.scale-float64(w-col-1))
					bRow[col] = paintClampByte(min(1.0, max(0.0, horizontal, vertical)) * float64(cov))
				}
			}
			return border, left, top, nil
		}
		if border, sx, sy, ok, err := scene.analyticStrokeMask(ctx, node, mask, left, top, weight); err != nil {
			return nil, 0, 0, err
		} else if ok {
			return border, sx, sy, nil
		}
		border := scene.pool.allocAlpha(mask.Bounds())
		distance := max(1, int(math.Round(weight*scene.scale)))
		if node.StrokeAlign == "CENTER" {
			distance = max(1, int(math.Round(weight*scene.scale/2)))
		}
		stride := mask.Stride
		for y := 0; y < h; y++ {
			if err := ctx.Err(); err != nil {
				scene.pool.releaseAlpha(border)
				return nil, 0, 0, err
			}
			mRow := mask.Pix[y*stride : y*stride+w]
			bRow := border.Pix[y*border.Stride : y*border.Stride+w]
			topRow := y - distance
			botRow := y + distance
			for x, coverage := range mRow {
				if coverage == 0 {
					continue
				}
				var inner byte
				if x >= distance && x+distance < w && topRow >= 0 && botRow < h {
					inner = min(mRow[x-distance], mRow[x+distance], mask.Pix[topRow*stride+x], mask.Pix[botRow*stride+x])
				}
				bRow[x] = coverage - min(coverage, inner)
			}
		}
		return border, left, top, nil
	}
	var edges []pathEdge
	var err error
	if len(node.StrokeGeometry) > 0 {
		edges, err = scene.strokeGeometryEdges(ctx, node.StrokeGeometry)
	} else {
		edges, err = scene.networkEdges(ctx, node)
	}
	if err != nil {
		return nil, 0, 0, err
	}
	var bounds pathBounds
	for _, edge := range edges {
		bounds.add(pathPoint{edge.x0, edge.y0})
		bounds.add(pathPoint{edge.x1, edge.y1})
	}
	if !bounds.set {
		return nil, 0, 0, errors.New("描边路径为空")
	}
	if len(node.DashPattern) > 0 {
		edges, err = dashedEdges(ctx, edges, node.DashPattern)
		if err != nil {
			return nil, 0, 0, err
		}
	}
	left, top = bounds.min.x-weight/2, bounds.min.y-weight/2
	right, bottom := bounds.max.x+weight/2, bounds.max.y+weight/2
	// 平头描边沿路径方向没有端点外扩，竖线与横线采用相同规则。
	if !extendedCap(node) && flatStroke(node) {
		if node.Size.Y == 0 && bounds.min.y == bounds.max.y {
			left, right = bounds.min.x, bounds.max.x
		} else if node.Size.X == 0 && bounds.min.x == bounds.max.x {
			top, bottom = bounds.min.y, bounds.max.y
		}
	}
	width, height := math.Ceil((right-left)*scene.scale), math.Ceil((bottom-top)*scene.scale)
	if !isFinitePositive(width) || !isFinitePositive(height) || width*height > maxRasterPixels {
		return nil, 0, 0, fmt.Errorf("%w：描边区域过大", ErrGoRenderUnsupported)
	}
	mask = image.NewAlpha(image.Rect(0, 0, int(width), int(height)))
	radius := weight * scene.scale / 2
	work := 0
	for _, edge := range edges {
		if err := ctx.Err(); err != nil {
			return nil, 0, 0, err
		}
		x0, y0 := (edge.x0-left)*scene.scale, (edge.y0-top)*scene.scale
		dx, dy := (edge.x1-edge.x0)*scene.scale, (edge.y1-edge.y0)*scene.scale
		length := dx*dx + dy*dy
		if length == 0 {
			continue
		}
		loX, loY := max(0, int(math.Floor(min(x0, x0+dx)-radius))), max(0, int(math.Floor(min(y0, y0+dy)-radius)))
		hiX, hiY := min(int(width), int(math.Ceil(max(x0, x0+dx)+radius))), min(int(height), int(math.Ceil(max(y0, y0+dy)+radius)))
		if hiX <= loX || hiY <= loY {
			continue
		}
		work += (hiX - loX) * (hiY - loY)
		if work > 64<<20 {
			return nil, 0, 0, fmt.Errorf("%w：描边面积过大", ErrGoRenderUnsupported)
		}
		for y := loY; y < hiY; y++ {
			for x := loX; x < hiX; x++ {
				px, py := float64(x)+0.5-x0, float64(y)+0.5-y0
				along := (px*dx + py*dy) / length
				if len(node.DashPattern) > 0 && node.StrokeCap != "ROUND" {
					extension := 0.0
					if node.StrokeCap == "SQUARE" {
						extension = radius / math.Sqrt(length)
					}
					if along < -extension || along >= 1+extension {
						continue
					}
				} else {
					along = min(1.0, max(0.0, along))
				}
				coverage := min(1.0, max(0.0, radius+0.5-math.Hypot(px-along*dx, py-along*dy)), weight*scene.scale)
				offset := y*mask.Stride + x
				mask.Pix[offset] = max(mask.Pix[offset], paintClampByte(coverage*255))
			}
		}
	}
	if dashedShapeFallback && shapeMask != nil && (dashedAlign == "INSIDE" || dashedAlign == "OUTSIDE") {
		if dashedAlign == "INSIDE" {
			result := scene.pool.allocAlpha(shapeMask.Bounds())
			offX := int(math.Round((shapeLeft - left) * scene.scale))
			offY := int(math.Round((shapeTop - top) * scene.scale))
			for y := 0; y < result.Rect.Dy(); y++ {
				for x := 0; x < result.Rect.Dx(); x++ {
					coverage := shapeMask.Pix[y*shapeMask.Stride+x]
					if coverage == 0 {
						continue
					}
					bx, by := x+offX, y+offY
					if bx < 0 || by < 0 || bx >= mask.Rect.Dx() || by >= mask.Rect.Dy() {
						continue
					}
					ba := mask.Pix[by*mask.Stride+bx]
					result.Pix[y*result.Stride+x] = paintClampByte(float64(coverage) * float64(ba) / 255)
				}
			}
			scene.pool.releaseAlpha(mask)
			return result, shapeLeft, shapeTop, nil
		}
		offX := int(math.Round((left - shapeLeft) * scene.scale))
		offY := int(math.Round((top - shapeTop) * scene.scale))
		for y := 0; y < mask.Rect.Dy(); y++ {
			smY := y + offY
			for x := 0; x < mask.Rect.Dx(); x++ {
				idx := y*mask.Stride + x
				if mask.Pix[idx] == 0 {
					continue
				}
				smX := x + offX
				var inside byte
				if smX >= 0 && smY >= 0 && smX < shapeMask.Rect.Dx() && smY < shapeMask.Rect.Dy() {
					inside = shapeMask.Pix[smY*shapeMask.Stride+smX]
				}
				mask.Pix[idx] = paintClampByte(float64(mask.Pix[idx]) * (1 - float64(inside)/255))
			}
		}
	}
	return mask, left, top, nil
}

// 先在逻辑坐标中按弧长切分，折线转角保留虚线相位，新的子路径从实段开始。
func dashedEdges(ctx context.Context, edges []pathEdge, pattern []float64) ([]pathEdge, error) {
	for _, length := range pattern {
		if !isFinitePositive(length) {
			return nil, errors.New("虚线长度必须是有限正数")
		}
	}
	var result []pathEdge
	var index, steps int
	var remaining float64
	for i, edge := range edges {
		if i == 0 || edges[i-1].x1 != edge.x0 || edges[i-1].y1 != edge.y0 {
			index, remaining = 0, pattern[0]
		}
		dx, dy := edge.x1-edge.x0, edge.y1-edge.y0
		length := math.Hypot(dx, dy)
		for pos := 0.0; pos < length; {
			steps++
			if steps > maxPathEdges {
				return nil, fmt.Errorf("%w：虚线分段过多", ErrGoRenderUnsupported)
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			end := min(length, pos+remaining)
			if end <= pos {
				return nil, errors.New("虚线步长过小")
			}
			if index%2 == 0 {
				result = append(result, pathEdge{edge.x0 + dx*pos/length, edge.y0 + dy*pos/length, edge.x0 + dx*end/length, edge.y0 + dy*end/length})
			}
			remaining -= end - pos
			if remaining <= 1e-9 {
				index++
				remaining = pattern[index%len(pattern)]
			}
			pos = end
		}
	}
	return result, nil
}

func isAnalyticStrokeShape(node *KiwiNode) bool {
	if node == nil || node.Size == nil {
		return false
	}
	switch node.Type {
	case "RECTANGLE", "ROUNDED_RECTANGLE":
		return len(node.FillGeometry) == 0
	case "FRAME", "INSTANCE", "SYMBOL", "COMPONENT", "SECTION":
		return true
	case "ELLIPSE":
		return len(node.FillGeometry) == 0 && !hasActiveArcData(node.ArcData)
	default:
		return false
	}
}

func offsetCornerRadius(r, delta float64) float64 {
	if delta > 0 {
		if r > 0 {
			return r + delta
		}
		return 0
	}
	return max(0.0, r+delta)
}

func buildOffsetShapeMask(ctx context.Context, node *KiwiNode, expandLogical, scale float64, pool *pixelPool) (*image.Alpha, error) {
	newW := node.Size.X + 2*expandLogical
	newH := node.Size.Y + 2*expandLogical
	if newW <= 1e-6 || newH <= 1e-6 {
		return nil, nil
	}
	shifted := *node
	shifted.Size = &KiwiVec2{X: newW, Y: newH}
	if node.Type != "ELLIPSE" {
		shifted.CornerRadius = offsetCornerRadius(node.CornerRadius, expandLogical)
		if node.HasCornerTopLeft {
			shifted.CornerTopLeft = offsetCornerRadius(node.CornerTopLeft, expandLogical)
		}
		if node.HasCornerTopRight {
			shifted.CornerTopRight = offsetCornerRadius(node.CornerTopRight, expandLogical)
		}
		if node.HasCornerBottomLeft {
			shifted.CornerBottomLeft = offsetCornerRadius(node.CornerBottomLeft, expandLogical)
		}
		if node.HasCornerBottomRight {
			shifted.CornerBottomRight = offsetCornerRadius(node.CornerBottomRight, expandLogical)
		}
	}
	return shapeMaskPool(ctx, &shifted, scale, pool)
}

// analyticStrokeMask 对矩形、圆角矩形、画框与椭圆按解析几何计算精确的 INSIDE/CENTER/OUTSIDE 描边蒙版，
// 避免四邻域腐蚀在圆角和椭圆上产生八边形切角，并支持向外扩展的 CENTER 与 OUTSIDE 描边。
func (scene *kiwiScene) analyticStrokeMask(ctx context.Context, node *KiwiNode, mask *image.Alpha, left, top, weight float64) (*image.Alpha, float64, float64, bool, error) {
	if !isAnalyticStrokeShape(node) {
		return nil, 0, 0, false, nil
	}
	align := node.StrokeAlign
	if align == "" {
		align = "INSIDE"
	}
	if align != "INSIDE" && align != "CENTER" && align != "OUTSIDE" {
		return nil, 0, 0, false, nil
	}
	var outer, inner *image.Alpha
	var releaseOuter, releaseInner bool
	var outLeft, outTop float64
	var err error
	switch align {
	case "INSIDE":
		outer = mask
		outLeft, outTop = left, top
		inner, err = buildOffsetShapeMask(ctx, node, -weight, scene.scale, scene.pool)
		if err != nil {
			return nil, 0, 0, false, err
		}
		releaseInner = inner != nil
	case "CENTER":
		hw := weight / 2
		outLeft, outTop = left-hw, top-hw
		outer, err = buildOffsetShapeMask(ctx, node, hw, scene.scale, scene.pool)
		if err != nil {
			return nil, 0, 0, false, err
		}
		if outer == nil {
			return nil, 0, 0, false, nil
		}
		releaseOuter = true
		inner, err = buildOffsetShapeMask(ctx, node, -hw, scene.scale, scene.pool)
		if err != nil {
			scene.pool.releaseAlpha(outer)
			return nil, 0, 0, false, err
		}
		releaseInner = inner != nil
	case "OUTSIDE":
		outLeft, outTop = left-weight, top-weight
		outer, err = buildOffsetShapeMask(ctx, node, weight, scene.scale, scene.pool)
		if err != nil {
			return nil, 0, 0, false, err
		}
		if outer == nil {
			return nil, 0, 0, false, nil
		}
		releaseOuter = true
		inner = mask
	}
	defer func() {
		if releaseOuter {
			scene.pool.releaseAlpha(outer)
		}
		if releaseInner {
			scene.pool.releaseAlpha(inner)
		}
	}()
	border := scene.pool.allocAlpha(outer.Bounds())
	if inner == nil {
		copy(border.Pix, outer.Pix)
		return border, outLeft, outTop, true, nil
	}
	offX := int(math.Round(weight * scene.scale))
	offY := offX
	ow, oh := outer.Rect.Dx(), outer.Rect.Dy()
	iw, ih := inner.Rect.Dx(), inner.Rect.Dy()
	for y := 0; y < oh; y++ {
		if y&63 == 0 {
			if err := ctx.Err(); err != nil {
				scene.pool.releaseAlpha(border)
				return nil, 0, 0, false, err
			}
		}
		oRow := outer.Pix[y*outer.Stride : y*outer.Stride+ow]
		bRow := border.Pix[y*border.Stride : y*border.Stride+ow]
		iy := y - offY
		if iy < 0 || iy >= ih {
			copy(bRow, oRow)
			continue
		}
		iRow := inner.Pix[iy*inner.Stride : iy*inner.Stride+iw]
		for x, oa := range oRow {
			if oa == 0 {
				continue
			}
			ix := x - offX
			if ix >= 0 && ix < iw {
				ia := iRow[ix]
				if ia >= oa {
					continue
				}
				bRow[x] = oa - ia
			} else {
				bRow[x] = oa
			}
		}
	}
	return border, outLeft, outTop, true, nil
}
