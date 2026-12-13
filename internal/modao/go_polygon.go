package modao

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"
)

const (
	minPolygonPoints      = 3
	maxPolygonPoints      = 1024
	polygonArcMaxSegments = 64
)

// polygonMask rasterizes regular polygons and stars that are defined by Count
// instead of an explicit Kiwi fill geometry.
func polygonMask(ctx context.Context, node *KiwiNode, scale float64) (*image.Alpha, error) {
	if ctx == nil {
		return nil, errors.New("缺少渲染上下文")
	}
	if node == nil || node.Size == nil {
		return nil, errors.New("多边形缺少尺寸")
	}
	if node.Type != "REGULAR_POLYGON" && node.Type != "STAR" {
		return nil, fmt.Errorf("图层 %s 不是多边形", node.ID())
	}
	if node.Count < minPolygonPoints || node.Count > maxPolygonPoints {
		return nil, fmt.Errorf("多边形点数 %d 超出范围", node.Count)
	}
	if !isFinitePositive(scale) {
		return nil, errors.New("多边形渲染倍率无效")
	}
	width, height := node.Size.X*scale, node.Size.Y*scale
	if math.Abs(width-math.Round(width)) < 1e-4 {
		width = math.Round(width)
	}
	if math.Abs(height-math.Round(height)) < 1e-4 {
		height = math.Round(height)
	}
	if !isFinitePositive(width) || !isFinitePositive(height) ||
		max(width, height) > 32768 || math.Ceil(width)*math.Ceil(height) > maxRasterPixels {
		return nil, fmt.Errorf("多边形尺寸 %gx%g 超出范围", width, height)
	}
	if !paintFinite(node.CornerRadius) || node.CornerRadius < 0 {
		return nil, errors.New("多边形圆角无效")
	}
	innerScale := 1.0
	if node.Type == "STAR" {
		innerScale = node.StarInnerScale
		if innerScale == 0 {
			innerScale = 0.5
		}
		if !paintFinite(innerScale) || innerScale <= 0 || innerScale >= 1 {
			return nil, fmt.Errorf("星形内径比例 %g 无效", innerScale)
		}
	}

	vertexCount := int(node.Count)
	if node.Type == "STAR" {
		vertexCount *= 2
	}
	vertices := make([]pathPoint, vertexCount)
	for index := range vertices {
		radius := 1.0
		if node.Type == "STAR" && index%2 == 1 {
			radius = innerScale
		}
		angle := -math.Pi/2 + 2*math.Pi*float64(index)/float64(vertexCount)
		vertices[index] = pathPoint{
			x: width/2 + width/2*radius*math.Cos(angle),
			y: height/2 + height/2*radius*math.Sin(angle),
		}
	}

	edges, err := roundedPolygonEdges(ctx, vertices, node.CornerRadius*scale)
	if err != nil {
		return nil, err
	}
	return rasterEdges(ctx, edges, int(math.Ceil(width)), int(math.Ceil(height)), true)
}

func roundedPolygonEdges(ctx context.Context, vertices []pathPoint, radius float64) ([]pathEdge, error) {
	if len(vertices) < minPolygonPoints {
		return nil, errors.New("多边形顶点不足")
	}
	corners := make([]polygonCorner, len(vertices))
	for index, vertex := range vertices {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		previous := vertices[(index+len(vertices)-1)%len(vertices)]
		next := vertices[(index+1)%len(vertices)]
		corner, err := makePolygonCorner(previous, vertex, next, radius)
		if err != nil {
			return nil, err
		}
		corners[index] = corner
	}

	edges := make([]pathEdge, 0, len(vertices)*12)
	for index, corner := range corners {
		arc := corner.arcPoints()
		for point := 1; point < len(arc); point++ {
			edges = append(edges, pathEdge{
				x0: arc[point-1].x, y0: arc[point-1].y,
				x1: arc[point].x, y1: arc[point].y,
			})
		}
		next := corners[(index+1)%len(corners)]
		edges = append(edges, pathEdge{
			x0: arc[len(arc)-1].x, y0: arc[len(arc)-1].y,
			x1: next.start.x, y1: next.start.y,
		})
	}
	return edges, nil
}

type polygonCorner struct {
	start, end, center pathPoint
	sweep              float64
	radius             float64
}

func makePolygonCorner(previous, vertex, next pathPoint, radius float64) (polygonCorner, error) {
	toPrevious := pathPoint{x: previous.x - vertex.x, y: previous.y - vertex.y}
	toNext := pathPoint{x: next.x - vertex.x, y: next.y - vertex.y}
	previousLength, nextLength := math.Hypot(toPrevious.x, toPrevious.y), math.Hypot(toNext.x, toNext.y)
	if previousLength <= 1e-12 || nextLength <= 1e-12 {
		return polygonCorner{}, errors.New("多边形包含重合顶点")
	}
	previousUnit := pathPoint{x: toPrevious.x / previousLength, y: toPrevious.y / previousLength}
	nextUnit := pathPoint{x: toNext.x / nextLength, y: toNext.y / nextLength}
	cosine := paintClamp(previousUnit.x*nextUnit.x+previousUnit.y*nextUnit.y, -1, 1)
	interior := math.Acos(cosine)
	if interior <= 1e-9 || interior >= math.Pi-1e-9 {
		return polygonCorner{}, errors.New("多边形夹角无效")
	}
	if radius <= 1e-9 {
		return polygonCorner{
			start: vertex, end: vertex, center: vertex,
			radius: 0,
		}, nil
	}

	tangentLength := radius / math.Tan(interior/2)
	tangentLength = min(tangentLength, previousLength/2, nextLength/2)
	effectiveRadius := tangentLength * math.Tan(interior/2)
	start := pathPoint{
		x: vertex.x + previousUnit.x*tangentLength,
		y: vertex.y + previousUnit.y*tangentLength,
	}
	end := pathPoint{
		x: vertex.x + nextUnit.x*tangentLength,
		y: vertex.y + nextUnit.y*tangentLength,
	}
	bisector := pathPoint{x: previousUnit.x + nextUnit.x, y: previousUnit.y + nextUnit.y}
	bisectorLength := math.Hypot(bisector.x, bisector.y)
	if bisectorLength <= 1e-12 {
		return polygonCorner{}, errors.New("多边形角平分线无效")
	}
	distance := effectiveRadius / math.Sin(interior/2)
	center := pathPoint{
		x: vertex.x + bisector.x/bisectorLength*distance,
		y: vertex.y + bisector.y/bisectorLength*distance,
	}
	return polygonCorner{
		start: start, end: end, center: center,
		sweep: math.Pi - interior, radius: effectiveRadius,
	}, nil
}

func (corner polygonCorner) arcPoints() []pathPoint {
	if corner.radius <= 1e-9 || distance(corner.start, corner.end) <= 1e-12 {
		return []pathPoint{corner.start}
	}
	startAngle := math.Atan2(corner.start.y-corner.center.y, corner.start.x-corner.center.x)
	endAngle := math.Atan2(corner.end.y-corner.center.y, corner.end.x-corner.center.x)
	delta := math.Remainder(endAngle-startAngle, 2*math.Pi)
	if math.Abs(math.Abs(delta)-corner.sweep) > 1e-5 {
		// The point order determines arc direction. Use the shortest arc when a
		// wrapped angle differs from the geometric sweep by a full turn.
		if delta >= 0 {
			delta = corner.sweep
		} else {
			delta = -corner.sweep
		}
	}
	segments := max(4, min(polygonArcMaxSegments, int(math.Ceil(math.Abs(delta)*corner.radius/0.35))))
	points := make([]pathPoint, segments+1)
	for index := range points {
		angle := startAngle + delta*float64(index)/float64(segments)
		points[index] = pathPoint{
			x: corner.center.x + corner.radius*math.Cos(angle),
			y: corner.center.y + corner.radius*math.Sin(angle),
		}
	}
	points[0], points[len(points)-1] = corner.start, corner.end
	return points
}
