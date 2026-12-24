package modao

import (
	"image"
	"math"
	"strings"
)

type protoGradient struct {
	startX, startY, endX, endY float64
	radial                     bool
	radiusX, radiusY           float64
	stops                      []paintStop
}

func parseProtoGradient(fill string) *protoGradient {
	fields := strings.Fields(fill)
	if len(fields) < 5 || fields[0] != "h" || (fields[1] != ")" && fields[1] != "*") || len(fields[2]) != 15 {
		return nil
	}
	var coords [5]float64
	for index := range coords {
		value, ok := protoNumber(fields[2][index*3 : index*3+3])
		if !ok {
			return nil
		}
		coords[index] = (float64(value) - 100000) / 1000
	}
	gradient := &protoGradient{
		startX: coords[0], startY: coords[1], endX: coords[2], endY: coords[3],
	}
	if fields[1] == "*" {
		gradient.radial = true
		gradient.radiusX = coords[2]
		gradient.radiusY = coords[3]
	}
	for _, field := range fields[3:] {
		if len(field) != 7 {
			return nil
		}
		pos, ok := protoNumber(field[:2])
		shade, valid := decodeProtoBase86Color(field[2:])
		if !ok || !valid || pos > 1000 {
			return nil
		}
		gradient.stops = append(gradient.stops, paintStop{position: float64(pos) / 1000, red: float64(shade.R), green: float64(shade.G), blue: float64(shade.B), alpha: float64(shade.A) / 255})
	}
	if len(gradient.stops) == 0 {
		return nil
	}
	return gradient
}

func protoRadius(node map[string]any, rect image.Rectangle, scale float64) float64 {
	limit := float64(min(rect.Dx(), rect.Dy())) / 2
	if str(node, "T") == "Q" {
		return limit
	}
	fields := strings.Split(str(node, "brdRV"), "!")
	if len(fields) < 2 {
		return 0
	}
	radiusFields := strings.Fields(fields[1])
	if len(radiusFields) == 0 {
		return 0
	}
	value, ok := protoNumber(radiusFields[0])
	if !ok {
		return 0
	}
	return min(limit, float64(value)*scale)
}

func (item protoDrawItem) drawShape(dst *image.NRGBA, rect image.Rectangle, radius float64) {
	gradient := item.gradient
	if gradient == nil {
		shade := item.fill
		gradient = &protoGradient{endX: 1, stops: []paintStop{{red: float64(shade.R), green: float64(shade.G), blue: float64(shade.B), alpha: float64(shade.A) / 255}}}
	}
	width, height := float64(rect.Dx()), float64(rect.Dy())
	dx, dy := (gradient.endX-gradient.startX)*width, (gradient.endY-gradient.startY)*height
	norm := dx*dx + dy*dy
	if !gradient.radial && norm == 0 {
		return
	}
	if gradient.radial && (gradient.radiusX <= 0 || gradient.radiusY <= 0) {
		return
	}
	area := rect.Intersect(dst.Rect)
	for row := area.Min.Y; row < area.Max.Y; row++ {
		py := float64(row-rect.Min.Y) + 0.5
		for column := area.Min.X; column < area.Max.X; column++ {
			px := float64(column-rect.Min.X) + 0.5
			position := 0.0
			if gradient.radial {
				nx := (px - gradient.startX*width) / (gradient.radiusX * width / 2)
				ny := (py - gradient.startY*height) / (gradient.radiusY * height)
				position = math.Hypot(nx, ny)
			} else {
				horizontal := (px - gradient.startX*width) * dx
				vertical := (py - gradient.startY*height) * dy
				position = (horizontal + vertical) / norm
			}
			red, green, blue, alpha := interpolateStops(gradient.stops, position)
			if radius > 0 {
				x := radius - 0.5 - float64(min(column-rect.Min.X, rect.Max.X-1-column))
				y := radius - 0.5 - float64(min(row-rect.Min.Y, rect.Max.Y-1-row))
				if x > 0 && y > 0 {
					alpha *= paintClamp01(radius + 0.5 - math.Hypot(x, y))
				}
			}
			blendNRGBA(dst, column, row, red, green, blue, alpha)
		}
	}
}
