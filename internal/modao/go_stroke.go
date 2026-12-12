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
	if len(node.StrokeGeometry) > 1 || len(node.DashPattern) > 0 {
		return nil, 0, 0, fmt.Errorf("%w：多路径或虚线描边", ErrGoRenderUnsupported)
	}
	weight := node.StrokeWeight
	if !node.HasStrokeWeight && weight == 0 {
		weight = 1
	}
	if !isFinitePositive(weight) || weight*scene.scale > 2048 {
		return nil, 0, 0, errors.New("描边宽度无效")
	}
	if mask != nil {
		border := image.NewAlpha(mask.Bounds())
		if node.BorderLeft != node.BorderRight || node.BorderTop != node.BorderBottom || node.BorderTop != node.BorderLeft {
			for row := 0; row < mask.Rect.Dy(); row++ {
				if err := ctx.Err(); err != nil {
					return nil, 0, 0, err
				}
				for col := 0; col < mask.Rect.Dx(); col++ {
					horizontal := max(node.BorderLeft*scene.scale-float64(col), node.BorderRight*scene.scale-float64(mask.Rect.Dx()-col-1))
					vertical := max(node.BorderTop*scene.scale-float64(row), node.BorderBottom*scene.scale-float64(mask.Rect.Dy()-row-1))
					border.Pix[row*border.Stride+col] = paintClampByte(min(1.0, max(0.0, horizontal, vertical)) * float64(mask.AlphaAt(col, row).A))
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
	left, top = bounds.min.x-weight/2, bounds.min.y-weight/2
	right, bottom := bounds.max.x+weight/2, bounds.max.y+weight/2
	if node.Type == "LINE" && node.Size.Y == 0 && node.StrokeCap != "ROUND" && node.StrokeCap != "SQUARE" {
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
				along := min(1.0, max(0.0, (px*dx+py*dy)/length))
				coverage := min(1.0, max(0.0, radius+0.5-math.Hypot(px-along*dx, py-along*dy)), weight*scene.scale)
				offset := y*mask.Stride + x
				mask.Pix[offset] = max(mask.Pix[offset], paintClampByte(coverage*255))
			}
		}
	}
	return mask, left, top, nil
}
