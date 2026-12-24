package modao

import (
	"image"
	"image/color"
	"math"
	"strings"
)

func protoIconColor(node map[string]any) (color.NRGBA, bool) {
	raw, ok := node["icNCS"].([]any)
	if ok && len(raw) > 1 {
		if value, ok := parseProtoCSSColor(strOf(raw[1])); ok {
			return value, true
		}
	}
	return color.NRGBA{}, false
}

func decodeProtoBorder(node map[string]any) (color.NRGBA, float64, bool) {
	raw := strings.TrimSpace(str(node, "brdRV"))
	if raw == "" {
		return color.NRGBA{}, 0, false
	}
	parts := strings.Split(raw, "!")
	if len(parts) < 2 {
		return color.NRGBA{}, 0, false
	}
	fields := strings.Fields(parts[0])
	if len(fields) < 2 || fields[0] != "h" {
		return color.NRGBA{}, 0, false
	}
	shade, ok := decodeProtoBase86Color(fields[1])
	if !ok || shade.A == 0 {
		return color.NRGBA{}, 0, false
	}
	width := 1.0
	if len(parts) >= 3 {
		if value, ok := protoNumber(strings.TrimSpace(parts[2])); ok && value > 0 && value <= 8 {
			width = max(1.0, float64(value)/10)
		}
	}
	return shade, width, true
}

type protoShadow struct {
	color            color.NRGBA
	offsetX, offsetY float64
	blur, spread     float64
}

func decodeProtoShadow(node map[string]any) (protoShadow, bool) {
	raw := strings.TrimSpace(str(node, "shd"))
	if raw == "" {
		return protoShadow{}, false
	}
	fields := strings.Fields(raw)
	if len(fields) < 6 || fields[0] != ")" || fields[1] != "h" {
		return protoShadow{}, false
	}
	shade, ok := decodeProtoBase86Color(fields[2])
	if !ok || shade.A == 0 {
		return protoShadow{}, false
	}
	parseFloat := func(token string) (float64, bool) {
		bits, ok := protoNumber(token)
		if !ok || bits > 0xffffffff {
			return 0, false
		}
		value := float64(math.Float32frombits(uint32(bits)))
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return 0, false
		}
		return value, true
	}
	var values [4]float64
	for index := 0; index < 4 && index+3 < len(fields); index++ {
		value, valid := parseFloat(fields[index+3])
		if !valid {
			return protoShadow{}, false
		}
		values[index] = value
	}
	shadow := protoShadow{color: shade, offsetX: values[0], offsetY: values[1], blur: values[2], spread: values[3]}
	if shadow.blur < 0 {
		shadow.blur = 0
	}
	if shadow.blur > 96 || math.Abs(shadow.offsetX) > 256 || math.Abs(shadow.offsetY) > 256 || math.Abs(shadow.spread) > 128 {
		return protoShadow{}, false
	}
	return shadow, true
}

func drawProtoShadow(dst *image.NRGBA, rect image.Rectangle, radius float64, shadow protoShadow, scale float64) {
	if dst == nil || rect.Empty() || scale <= 0 || shadow.color.A == 0 {
		return
	}
	blur := shadow.blur * scale
	spread := shadow.spread * scale
	halfW := float64(rect.Dx())/2 + spread
	halfH := float64(rect.Dy())/2 + spread
	if halfW <= 0 || halfH <= 0 {
		return
	}
	cx := float64(rect.Min.X) + float64(rect.Dx())/2 + shadow.offsetX*scale
	cy := float64(rect.Min.Y) + float64(rect.Dy())/2 + shadow.offsetY*scale
	shapeRadius := math.Max(0, math.Min(radius+spread, math.Min(halfW, halfH)))
	sigma := blur * 0.5
	support := 0.0
	if sigma > 0.05 {
		support = math.Ceil(sigma * 3.5)
	}
	shapeLeft := cx - halfW
	shapeTop := cy - halfH
	shapeRight := cx + halfW
	shapeBottom := cy + halfH
	area := image.Rect(
		int(math.Floor(shapeLeft-support))-1,
		int(math.Floor(shapeTop-support))-1,
		int(math.Ceil(shapeRight+support))+1,
		int(math.Ceil(shapeBottom+support))+1,
	).Intersect(dst.Bounds())
	if area.Empty() {
		return
	}
	width, height := area.Dx(), area.Dy()
	alpha := make([]float32, width*height)
	shapeCoverage := make([]float32, width*height)
	for y := 0; y < height; y++ {
		py := float64(area.Min.Y+y) + 0.5 - cy
		for x := 0; x < width; x++ {
			px := float64(area.Min.X+x) + 0.5 - cx
			sx := math.Abs(px) - (halfW - shapeRadius)
			sy := math.Abs(py) - (halfH - shapeRadius)
			distance := math.Hypot(math.Max(sx, 0), math.Max(sy, 0)) + math.Min(math.Max(sx, sy), 0) - shapeRadius
			coverage := float32(paintClamp01(0.5 - distance))
			alpha[y*width+x] = coverage
			shapeCoverage[y*width+x] = coverage
		}
	}
	if sigma > 0.05 {
		radiusInt := int(math.Ceil(sigma * 3.5))
		kernel := make([]float32, radiusInt*2+1)
		var total float32
		for i := -radiusInt; i <= radiusInt; i++ {
			weight := float32(math.Exp(-float64(i*i) / (2 * sigma * sigma)))
			kernel[i+radiusInt] = weight
			total += weight
		}
		for i := range kernel {
			kernel[i] /= total
		}
		temp := make([]float32, width*height)
		for y := 0; y < height; y++ {
			row := y * width
			for x := 0; x < width; x++ {
				var sum float32
				for k := -radiusInt; k <= radiusInt; k++ {
					sx := x + k
					if sx < 0 {
						sx = 0
					} else if sx >= width {
						sx = width - 1
					}
					sum += alpha[row+sx] * kernel[k+radiusInt]
				}
				temp[row+x] = sum
			}
		}
		for y := 0; y < height; y++ {
			for x := 0; x < width; x++ {
				var sum float32
				for k := -radiusInt; k <= radiusInt; k++ {
					sy := y + k
					if sy < 0 {
						sy = 0
					} else if sy >= height {
						sy = height - 1
					}
					sum += temp[sy*width+x] * kernel[k+radiusInt]
				}
				alpha[y*width+x] = sum
			}
		}
	}
	colorAlpha := float64(shadow.color.A) / 255
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			index := y*width + x
			outside := 1 - float64(shapeCoverage[index])
			if outside <= 0 {
				continue
			}
			coverage := float64(alpha[index]) * outside * colorAlpha
			if coverage <= 0.001 {
				continue
			}
			blendNRGBA(dst, area.Min.X+x, area.Min.Y+y, float64(shadow.color.R), float64(shadow.color.G), float64(shadow.color.B), coverage)
		}
	}
}

func drawProtoBorder(dst *image.NRGBA, rect image.Rectangle, radius float64, shade color.NRGBA, width float64) {
	if dst == nil || rect.Empty() || shade.A == 0 || width <= 0 {
		return
	}
	area := rect.Inset(-1).Intersect(dst.Bounds())
	if area.Empty() {
		return
	}
	halfW := float64(rect.Dx()) / 2
	halfH := float64(rect.Dy()) / 2
	cx := float64(rect.Min.X) + halfW
	cy := float64(rect.Min.Y) + halfH
	radius = math.Max(0, math.Min(radius, math.Min(halfW, halfH)))
	for y := area.Min.Y; y < area.Max.Y; y++ {
		for x := area.Min.X; x < area.Max.X; x++ {
			px := math.Abs(float64(x)+0.5-cx) - (halfW - radius)
			py := math.Abs(float64(y)+0.5-cy) - (halfH - radius)
			outside := math.Hypot(math.Max(px, 0), math.Max(py, 0))
			inside := math.Min(math.Max(px, py), 0)
			distance := outside + inside - radius
			outerCoverage := paintClamp01(0.5 - distance)
			innerCoverage := paintClamp01(0.5 - (distance + width))
			coverage := outerCoverage - innerCoverage
			if coverage <= 0.001 {
				continue
			}
			source := shade
			source.A = paintClampByte(float64(shade.A) * coverage)
			blendNRGBA(dst, x, y, float64(source.R), float64(source.G), float64(source.B), float64(source.A)/255)
		}
	}
}

func drawProtoStatusBar(dst *image.NRGBA, rect image.Rectangle, style protoTextStyle, scale float64) {
	if dst == nil || rect.Empty() || scale <= 0 {
		return
	}
	shade := style.color
	if shade.A == 0 {
		return
	}
	// Left clock text.
	timeStyle := style
	timeStyle.align = 0
	timeStyle.weight = 600
	if timeStyle.size <= 0 {
		timeStyle.size = 14
	}
	if timeStyle.family == "" {
		timeStyle.family = "PingFangSC"
	}
	timeRect := image.Rect(
		rect.Min.X+int(math.Round(22*scale)),
		rect.Min.Y,
		rect.Min.X+int(math.Round(110*scale)),
		rect.Max.Y,
	)
	drawProtoText(dst, "12:00", timeStyle, timeRect, scale)

	cy := float64(rect.Min.Y) + float64(rect.Dy())/2
	right := float64(rect.Max.X) - 20*scale
	// Signal bars (4 bars growing to the right).
	barStart := right - 63*scale
	barBottom := cy + 5*scale
	offsets := [4]float64{0, 5, 9, 14}
	heights := [4]float64{5, 6, 8, 10}
	for i := 0; i < 4; i++ {
		x0 := barStart + offsets[i]*scale
		y0 := barBottom - heights[i]*scale
		fillRectFloat(dst, x0, y0, x0+3*scale, barBottom, shade)
	}
	// Wi-Fi icon: three arcs plus dot.
	wifiCenterX := right - 33.5*scale
	wifiBottom := cy + 4.5*scale
	drawWifiIcon(dst, wifiCenterX, wifiBottom, scale, shade)
	// Battery: rounded outline with inner body and terminal cap.
	batteryRight := right - 2*scale
	batteryLeft := batteryRight - 22*scale
	batteryTop := cy - 5*scale
	batteryBottom := cy + 5*scale
	drawRoundedRectOutline(dst, batteryLeft, batteryTop, batteryRight, batteryBottom, 2.5*scale, 1.0*scale, shade)
	if batteryRight-batteryLeft > 4*scale {
		fillRoundedRectFloat(dst, batteryLeft+2*scale, batteryTop+2*scale, batteryRight-3*scale, batteryBottom-2*scale, 1.2*scale, shade)
	}
	fillRectFloat(dst, batteryRight+1*scale, cy-2*scale, batteryRight+3*scale, cy+2*scale, shade)
}

func drawWifiIcon(dst *image.NRGBA, cx, bottom, scale float64, shade color.NRGBA) {
	area := image.Rect(
		int(math.Floor(cx-13*scale)), int(math.Floor(bottom-11*scale)),
		int(math.Ceil(cx+13*scale)), int(math.Ceil(bottom+2*scale)),
	).Intersect(dst.Bounds())
	if area.Empty() {
		return
	}
	for y := area.Min.Y; y < area.Max.Y; y++ {
		for x := area.Min.X; x < area.Max.X; x++ {
			dx := float64(x) + 0.5 - cx
			dy := bottom - (float64(y) + 0.5)
			if dy < -1*scale {
				continue
			}
			dist := math.Hypot(dx, dy)
			angle := math.Atan2(math.Abs(dx), math.Max(dy, 0.001))
			coverage := 0.0
			for _, radius := range []float64{10.5, 7.0, 3.5} {
				band := 1.15 * scale
				outer := paintClamp01(radius*scale + band + 0.5 - dist)
				inner := paintClamp01(radius*scale - band + 0.5 - dist)
				ring := outer - inner
				if radius == 3.5 {
					// Filled dot at the bottom of the fan.
					ring = paintClamp01(1.9*scale + 0.5 - dist)
				} else if angle > 0.92 {
					ring = 0
				}
				coverage = math.Max(coverage, ring)
			}
			if coverage <= 0.001 {
				continue
			}
			source := shade
			source.A = paintClampByte(float64(shade.A) * paintClamp01(coverage))
			blendNRGBA(dst, x, y, float64(source.R), float64(source.G), float64(source.B), float64(source.A)/255)
		}
	}
}

func fillRectFloat(dst *image.NRGBA, x0, y0, x1, y1 float64, shade color.NRGBA) {
	area := image.Rect(int(math.Floor(x0)), int(math.Floor(y0)), int(math.Ceil(x1)), int(math.Ceil(y1))).Intersect(dst.Bounds())
	for y := area.Min.Y; y < area.Max.Y; y++ {
		for x := area.Min.X; x < area.Max.X; x++ {
			px0, px1 := float64(x), float64(x+1)
			py0, py1 := float64(y), float64(y+1)
			cx := math.Min(px1, x1) - math.Max(px0, x0)
			cy := math.Min(py1, y1) - math.Max(py0, y0)
			coverage := paintClamp01(cx) * paintClamp01(cy)
			if coverage <= 0 {
				continue
			}
			source := shade
			source.A = paintClampByte(float64(shade.A) * coverage)
			blendNRGBA(dst, x, y, float64(source.R), float64(source.G), float64(source.B), float64(source.A)/255)
		}
	}
}

func fillRoundedRectFloat(dst *image.NRGBA, x0, y0, x1, y1, radius float64, shade color.NRGBA) {
	area := image.Rect(int(math.Floor(x0)), int(math.Floor(y0)), int(math.Ceil(x1)), int(math.Ceil(y1))).Intersect(dst.Bounds())
	halfW, halfH := (x1-x0)/2, (y1-y0)/2
	cx, cy := (x0+x1)/2, (y0+y1)/2
	radius = math.Max(0, math.Min(radius, math.Min(halfW, halfH)))
	for y := area.Min.Y; y < area.Max.Y; y++ {
		for x := area.Min.X; x < area.Max.X; x++ {
			px := math.Abs(float64(x)+0.5-cx) - (halfW - radius)
			py := math.Abs(float64(y)+0.5-cy) - (halfH - radius)
			distance := math.Hypot(math.Max(px, 0), math.Max(py, 0)) + math.Min(math.Max(px, py), 0) - radius
			coverage := paintClamp01(0.5 - distance)
			if coverage <= 0 {
				continue
			}
			source := shade
			source.A = paintClampByte(float64(shade.A) * coverage)
			blendNRGBA(dst, x, y, float64(source.R), float64(source.G), float64(source.B), float64(source.A)/255)
		}
	}
}

func drawRoundedRectOutline(dst *image.NRGBA, x0, y0, x1, y1, radius, width float64, shade color.NRGBA) {
	area := image.Rect(int(math.Floor(x0)), int(math.Floor(y0)), int(math.Ceil(x1)), int(math.Ceil(y1))).Intersect(dst.Bounds())
	halfW, halfH := (x1-x0)/2, (y1-y0)/2
	cx, cy := (x0+x1)/2, (y0+y1)/2
	radius = math.Max(0, math.Min(radius, math.Min(halfW, halfH)))
	for y := area.Min.Y; y < area.Max.Y; y++ {
		for x := area.Min.X; x < area.Max.X; x++ {
			px := math.Abs(float64(x)+0.5-cx) - (halfW - radius)
			py := math.Abs(float64(y)+0.5-cy) - (halfH - radius)
			distance := math.Hypot(math.Max(px, 0), math.Max(py, 0)) + math.Min(math.Max(px, py), 0) - radius
			coverage := paintClamp01(0.5-distance) - paintClamp01(0.5-(distance+width))
			if coverage <= 0 {
				continue
			}
			source := shade
			source.A = paintClampByte(float64(shade.A) * coverage)
			blendNRGBA(dst, x, y, float64(source.R), float64(source.G), float64(source.B), float64(source.A)/255)
		}
	}
}
