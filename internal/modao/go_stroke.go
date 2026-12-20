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

func (scene *kiwiScene) strokeMask(ctx context.Context, node *KiwiNode, mask *image.Alpha, left, top float64) (*image.Alpha, float64, float64, error) {
	if len(node.StrokeGeometry) == 1 {
		return scene.pathMask(ctx, node, node.StrokeGeometry[0])
	}
	if len(node.StrokeGeometry) > 1 || (mask != nil && len(node.DashPattern) > 0) {
		return nil, 0, 0, fmt.Errorf("%w：多路径或闭合形状虚线描边", ErrGoRenderUnsupported)
	}
	weight := node.StrokeWeight
	if !node.HasStrokeWeight && weight == 0 {
		weight = 1
	}
	if !isFinitePositive(weight) || weight*scene.scale > 2048 {
		return nil, 0, 0, errors.New("描边宽度无效")
	}
	if mask != nil {
		border := scene.pool.allocAlpha(mask.Bounds())
		w, h := mask.Rect.Dx(), mask.Rect.Dy()
		if node.BorderLeft != node.BorderRight || node.BorderTop != node.BorderBottom || node.BorderTop != node.BorderLeft {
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
		distance := max(1, int(math.Round(weight*scene.scale)))
		if node.StrokeAlign == "CENTER" {
			distance = max(1, int(math.Round(weight*scene.scale/2)))
		}
		for y := 0; y < mask.Rect.Dy(); y++ {
			if err := ctx.Err(); err != nil {
				return nil, 0, 0, err
			}
			for x := 0; x < mask.Rect.Dx(); x++ {
				coverage := mask.AlphaAt(x, y).A
				if coverage == 0 {
					continue
				}
				inner := min(mask.AlphaAt(x-distance, y).A, mask.AlphaAt(x+distance, y).A, mask.AlphaAt(x, y-distance).A, mask.AlphaAt(x, y+distance).A)
				border.Pix[y*border.Stride+x] = coverage - min(coverage, inner)
			}
		}
		return border, left, top, nil
	}
	edges, err := scene.networkEdges(ctx, node)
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
	if (node.Type == "LINE" || len(node.DashPattern) > 0) && node.Size.Y == 0 && node.StrokeCap != "ROUND" && node.StrokeCap != "SQUARE" {
		left, right = 0, node.Size.X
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
