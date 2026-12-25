package modao

import (
	"context"
	"image"
	"image/color"
	"math"
	"strconv"
	"strings"
)

type protoChartSeries struct {
	name     string
	values   []float64
	color    color.NRGBA
	hasColor bool
	flag     string
}

type protoChartData struct {
	categories []string
	series     []protoChartSeries
}

type protoChartTheme struct {
	chartType  int
	stackMode  int
	grid       color.NRGBA
	accent     color.NRGBA
	text       color.NRGBA
	track      color.NRGBA
	axis       color.NRGBA
	ring       color.NRGBA
	hasRing    bool
	percent    float64
	labelSize  int
	showLegend bool
}

var protoChartPalette = []color.NRGBA{
	{R: 80, G: 135, B: 236, A: 255},
	{R: 104, G: 187, B: 196, A: 255},
	{R: 88, G: 165, B: 92, A: 255},
	{R: 249, G: 180, B: 73, A: 255},
	{R: 97, G: 235, B: 216, A: 255},
	{R: 57, G: 117, B: 249, A: 255},
}

func decodeProtoChart(node map[string]any) (protoChartData, protoChartTheme, bool) {
	var data protoChartData
	raw, ok := node["chtD"].([]any)
	if !ok || len(raw) < 3 {
		return data, protoChartTheme{}, false
	}
	if categories, ok := raw[0].([]any); ok {
		for _, item := range categories {
			data.categories = append(data.categories, protoChartScalarString(item))
		}
	}
	seriesRaw, ok := raw[2].([]any)
	if !ok {
		return data, protoChartTheme{}, false
	}
	for _, item := range seriesRaw {
		entry, ok := item.([]any)
		if !ok || len(entry) < 2 {
			continue
		}
		series := protoChartSeries{name: protoChartScalarString(entry[0])}
		if values, ok := entry[1].([]any); ok {
			for _, value := range values {
				if number, valid := protoChartScalarNumber(value); valid {
					series.values = append(series.values, number)
				}
			}
		}
		if len(entry) > 2 {
			if token, ok := entry[2].(string); ok && strings.TrimSpace(token) != "" {
				if shade, ok := decodeProtoBase86Color(strings.TrimSpace(token)); ok {
					if shade.A == 0 {
						shade.A = 255
					}
					series.color = shade
					series.hasColor = true
				} else if shade, ok := parseProtoCSSColor(token); ok && shade.A > 0 {
					series.color = shade
					series.hasColor = true
				}
			}
		}
		if len(entry) > 5 {
			series.flag, _ = entry[5].(string)
		}
		data.series = append(data.series, series)
	}
	if len(data.series) == 0 {
		return data, protoChartTheme{}, false
	}
	theme := protoChartTheme{
		grid:      color.NRGBA{R: 215, G: 218, B: 224, A: 255},
		accent:    color.NRGBA{R: 22, G: 132, B: 252, A: 255},
		text:      color.NRGBA{R: 100, G: 106, B: 115, A: 255},
		track:     color.NRGBA{R: 232, G: 232, B: 232, A: 255},
		percent:   0,
		labelSize: 12,
	}
	tokens := strings.Fields(str(node, "chtP"))
	parseColorAt := func(index int) (color.NRGBA, bool) {
		if index < 0 || index >= len(tokens) {
			return color.NRGBA{}, false
		}
		if shade, ok := decodeProtoBase86Color(tokens[index]); ok && shade.A > 0 {
			return shade, true
		}
		return color.NRGBA{}, false
	}
	if shade, ok := parseColorAt(9); ok {
		theme.track = shade
	}
	if shade, ok := parseColorAt(10); ok {
		theme.accent = shade
	}
	if shade, ok := parseColorAt(14); ok {
		theme.axis = shade
	}
	if shade, ok := parseColorAt(15); ok && shade.A > 0 {
		theme.ring = shade
		theme.hasRing = true
	}
	if tokens, ok := node["ttv0P"].(string); ok {
		if fields := strings.Fields(tokens); len(fields) > 0 {
			if shade, ok := decodeProtoBase86Color(fields[0]); ok && shade.A > 0 {
				theme.text = shade
			}
		}
	}
	if index := len(tokens) - 2; index >= 0 && tokens[index] != "" {
		if shade, ok := parseColorAt(index); ok {
			theme.text = shade
		}
	}
	if index := len(tokens) - 4; index >= 0 && tokens[index] != "" {
		if value, ok := protoNumber(tokens[index]); ok && value > 0 && value <= 48 {
			theme.labelSize = int(value)
		}
	}
	if len(tokens) > 2 {
		if value, ok := protoNumber(tokens[2]); ok {
			theme.stackMode = int(value)
		}
	}
	if len(tokens) > 16 {
		if shade, ok := parseColorAt(16); ok {
			theme.text = shade
		}
	}
	if len(tokens) > 11 {
		if value, ok := protoNumber(tokens[11]); ok && value == 4 {
			theme.showLegend = true
		}
	}
	if len(tokens) > 0 {
		if value, ok := protoNumber(tokens[0]); ok {
			theme.chartType = int(value)
		}
	}
	if len(tokens) > 7 {
		if value, ok := protoNumber(tokens[7]); ok {
			theme.percent = float64(value)
		}
	}
	return data, theme, true
}

func protoChartScalarString(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case float64:
		if v == math.Trunc(v) {
			return strconv.FormatInt(int64(v), 10)
		}
		return strconv.FormatFloat(v, 'f', -1, 64)
	case int:
		return strconv.Itoa(v)
	}
	return ""
}

func protoChartScalarNumber(value any) (float64, bool) {
	switch v := value.(type) {
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		return parsed, err == nil && !math.IsNaN(parsed) && !math.IsInf(parsed, 0)
	case float64:
		return v, !math.IsNaN(v) && !math.IsInf(v, 0)
	case int:
		return float64(v), true
	}
	return 0, false
}

func drawProtoChart(dst *image.NRGBA, rect image.Rectangle, node map[string]any, scale float64) {
	if dst == nil || rect.Empty() || !isFinitePositive(scale) || node == nil {
		return
	}
	data, theme, ok := decodeProtoChart(node)
	if !ok {
		return
	}
	name := strings.ToLower(str(node, "N"))
	switch {
	case theme.chartType == 14:
		drawProtoLiquidChart(dst, rect, data, theme, scale)
	case theme.chartType == 6:
		drawProtoProgressRing(dst, rect, theme, scale)
	case theme.chartType == 4 || theme.chartType == 5 || theme.chartType == 11:
		drawProtoPieChart(dst, rect, data, theme, scale, theme.chartType != 4)
	case theme.chartType == 7:
		drawProtoRadarChart(dst, rect, data, theme, scale)
	case theme.chartType == 13:
		drawProtoGauge(dst, rect, data, theme, scale)
	case theme.chartType == 9:
		drawProtoCartesianChart(dst, rect, data, theme, scale, "waterfall")
	case theme.chartType == 3:
		drawProtoCartesianChartV2(dst, rect, data, theme, scale, "area")
	case theme.chartType == 2:
		drawProtoCartesianChartV2(dst, rect, data, theme, scale, "line")
	case theme.chartType == 0:
		drawProtoCartesianChartV2(dst, rect, data, theme, scale, "bar")
	case theme.chartType == 8:
		drawProtoCartesianChartV2(dst, rect, data, theme, scale, "combo")
	case strings.Contains(name, "水波"):
		drawProtoLiquidChart(dst, rect, data, theme, scale)
	case strings.Contains(name, "进度圆环"):
		drawProtoProgressRing(dst, rect, theme, scale)
	case strings.Contains(name, "玫瑰"), strings.Contains(name, "环形"), strings.Contains(name, "饼"):
		drawProtoPieChart(dst, rect, data, theme, scale, !strings.Contains(name, "饼"))
	case strings.Contains(name, "雷达"):
		drawProtoRadarChart(dst, rect, data, theme, scale)
	case strings.Contains(name, "仪表"):
		drawProtoGauge(dst, rect, data, theme, scale)
	case strings.Contains(name, "瀑布"):
		drawProtoCartesianChart(dst, rect, data, theme, scale, "waterfall")
	case strings.Contains(name, "面积"):
		drawProtoCartesianChart(dst, rect, data, theme, scale, "area")
	case strings.Contains(name, "折线"):
		drawProtoCartesianChart(dst, rect, data, theme, scale, "line")
	case strings.Contains(name, "柱状"):
		drawProtoCartesianChart(dst, rect, data, theme, scale, "bar")
	}
}

func drawProtoLiquidChart(dst *image.NRGBA, rect image.Rectangle, data protoChartData, theme protoChartTheme, scale float64) {
	value := 0.0
	if len(data.series) > 0 && len(data.series[0].values) > 0 {
		value = data.series[0].values[0]
	}
	if value > 1 {
		value /= 100
	}
	fraction := paintClamp01(value)
	active := color.NRGBA{R: 80, G: 135, B: 236, A: 255}
	if len(data.series) > 0 && data.series[0].hasColor {
		active = data.series[0].color
		active.A = 255
	}
	light := color.NRGBA{
		R: paintClampByte(float64(active.R) + (255-float64(active.R))*0.84),
		G: paintClampByte(float64(active.G) + (255-float64(active.G))*0.93),
		B: paintClampByte(float64(active.B) + (255-float64(active.B))*1.0),
		A: 255,
	}
	diameter := float64(min(rect.Dx(), rect.Dy()))
	cx := float64(rect.Min.X) + float64(rect.Dx())/2
	cy := float64(rect.Min.Y) + float64(rect.Dy())/2
	outerRadius := diameter * 0.492
	ringWidth := math.Max(2*scale, diameter*0.0333)
	innerRadius := diameter * 0.425
	drawChartRing(dst, cx, cy, outerRadius-ringWidth/2, ringWidth, active)
	drawChartCircle(dst, cx, cy, innerRadius, light)
	body := color.NRGBA{
		R: paintClampByte(float64(active.R) + (float64(light.R)-float64(active.R))*0.08),
		G: paintClampByte(float64(active.G) + (float64(light.G)-float64(active.G))*0.08),
		B: paintClampByte(float64(active.B) + (float64(light.B)-float64(active.B))*0.08),
		A: 255,
	}
	crest := color.NRGBA{
		R: paintClampByte(float64(active.R) + (float64(light.R)-float64(active.R))*0.5),
		G: paintClampByte(float64(active.G) + (float64(light.G)-float64(active.G))*0.5),
		B: paintClampByte(float64(active.B) + (float64(light.B)-float64(active.B))*0.5),
		A: 255,
	}
	bounds := image.Rect(int(math.Floor(cx-innerRadius))-1, int(math.Floor(cy-innerRadius))-1, int(math.Ceil(cx+innerRadius))+1, int(math.Ceil(cy+innerRadius))+1).Intersect(dst.Bounds())
	baseY := cy + innerRadius - fraction*2*innerRadius
	amplitude := innerRadius * 0.105
	waveLength := math.Max(28*scale, innerRadius*1.5)
	drawWave := func(shade color.NRGBA, phase, ampScale, levelShift float64) {
		for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
			py := float64(y) + 0.5
			for x := bounds.Min.X; x < bounds.Max.X; x++ {
				px := float64(x) + 0.5
				dx, dy := px-cx, py-cy
				distance := math.Hypot(dx, dy)
				innerCoverage := paintClamp01(innerRadius + 0.5 - distance)
				if innerCoverage <= 0 {
					continue
				}
				waveY := baseY + levelShift + math.Sin((px-cx)/waveLength*2*math.Pi+phase)*amplitude*ampScale
				coverage := paintClamp01(py-waveY+0.5) * innerCoverage
				if coverage <= 0 {
					continue
				}
				alpha := coverage * float64(shade.A) / 255
				blendNRGBA(dst, x, y, float64(shade.R), float64(shade.G), float64(shade.B), alpha)
			}
		}
	}
	_ = crest
	drawWave(body, -0.35, 1.0, 0)
	// Center percentage text: big number followed by smaller percent sign,
	// dark glyphs with a white halo.
	text := strconv.Itoa(int(math.Round(fraction * 100)))
	numberSize := int(math.Round(diameter * 0.19))
	percentSize := int(math.Round(diameter * 0.125))
	if numberSize < 10 {
		numberSize = 10
	}
	if percentSize < 7 {
		percentSize = 7
	}
	baseline := cy + diameter*0.058
	numberRight := cx + diameter*0.075
	percentLeft := numberRight + diameter*0.012
	ink := color.NRGBA{R: 46, G: 55, B: 61, A: 255}
	halo := color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	for _, offset := range [][2]float64{{-1.3, 0}, {1.3, 0}, {0, -1.3}, {0, 1.3}, {-0.9, -0.9}, {0.9, -0.9}, {-0.9, 0.9}, {0.9, 0.9}} {
		dx, dy := offset[0]*scale, offset[1]*scale
		drawChartLabel(dst, text, numberRight+dx, baseline+dy, numberSize, ink, 2, 700, scale)
		drawChartLabel(dst, "%", percentLeft+dx, baseline+dy, percentSize, ink, 0, 700, scale)
	}
	drawChartLabel(dst, text, numberRight, baseline, numberSize, halo, 2, 700, scale)
	drawChartLabel(dst, "%", percentLeft, baseline, percentSize, halo, 0, 700, scale)
}

func drawProtoProgressRing(dst *image.NRGBA, rect image.Rectangle, theme protoChartTheme, scale float64) {
	cx := float64(rect.Min.X) + float64(rect.Dx())/2
	cy := float64(rect.Min.Y) + float64(rect.Dy())/2
	radius := float64(min(rect.Dx(), rect.Dy())) * 0.46
	width := math.Max(4*scale, radius*0.26)
	drawChartCircle(dst, cx, cy, radius-width, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
	drawChartRing(dst, cx, cy, radius-width/2, width, theme.track)
	fraction := paintClamp01(math.Abs(theme.percent) / 100)
	if fraction <= 0 {
		fraction = 0.32
	}
	drawChartArc(dst, cx, cy, radius-width/2, width, -math.Pi/2, -math.Pi/2+fraction*2*math.Pi, theme.accent)
	if rect.Dx() >= 70 && rect.Dy() >= 70 {
		// Large rings can carry the center percentage; small rings rely on the
		// surrounding metric text.
	}
}

func drawProtoPieChart(dst *image.NRGBA, rect image.Rectangle, data protoChartData, theme protoChartTheme, scale float64, donut bool) {
	type sliceDef struct {
		value float64
		name  string
		color color.NRGBA
	}
	var slices []sliceDef
	total := 0.0
	for index, series := range data.series {
		value := 0.0
		if len(series.values) > 0 {
			value = series.values[0]
		}
		if value <= 0 {
			continue
		}
		shade := series.color
		if !series.hasColor {
			shade = protoChartPalette[index%len(protoChartPalette)]
		}
		slices = append(slices, sliceDef{value: value, name: series.name, color: shade})
		total += value
	}
	if len(slices) == 0 || total <= 0 {
		return
	}
	shortSide := float64(min(rect.Dx(), rect.Dy()))
	cx := float64(rect.Min.X) + float64(rect.Dx())/2
	cy := float64(rect.Min.Y) + float64(rect.Dy())/2
	outerRadius := shortSide * 0.37
	if donut {
		outerRadius = shortSide * 0.33
	}
	innerRadius := 0.0
	if donut {
		innerRadius = outerRadius * 0.30
	}
	darkBackground := false
	if !rect.Empty() {
		pt := image.Pt(min(rect.Min.X+2, rect.Max.X-1), min(rect.Min.Y+2, rect.Max.Y-1))
		if pt.In(dst.Rect) {
			bg := dst.NRGBAAt(pt.X, pt.Y)
			darkBackground = (float64(bg.R)+float64(bg.G)+float64(bg.B))/3 < 70
		}
	}
	if darkBackground {
		if (float64(theme.text.R)+float64(theme.text.G)+float64(theme.text.B))/3 < 110 {
			theme.text = color.NRGBA{R: 224, G: 232, B: 240, A: 255}
		}
	}
	if !donut {
		// Dark templates place the pie on a larger circular backdrop.
		if darkBackground && theme.axis.A > 0 {
			backdrop := theme.axis
			backdrop.A = 255
			drawChartCircle(dst, cx, cy, shortSide*0.46, backdrop)
		}
	}
	gap := 0.0
	if donut {
		gap = 0.016
	}
	angle := -math.Pi / 2
	for _, slice := range slices {
		sweep := slice.value / total * 2 * math.Pi
		drawChartSector(dst, cx, cy, innerRadius, outerRadius, angle+gap/2, angle+sweep-gap/2, slice.color)
		angle += sweep
	}
	if shortSide >= 150 {
		angle = -math.Pi / 2
		for _, slice := range slices {
			sweep := slice.value / total * 2 * math.Pi
			mid := angle + sweep/2
			elbow := outerRadius + 16*scale
			ex := cx + math.Cos(mid)*elbow
			ey := cy + math.Sin(mid)*elbow
			direction := math.Cos(mid)
			align := 1
			textX := ex
			horizontal := 10 * scale
			if direction >= 0 {
				align = 0
				textX = ex + horizontal + 3*scale
				hx := ex + horizontal
				drawChartLine(dst, cx+math.Cos(mid)*(outerRadius+2*scale), cy+math.Sin(mid)*(outerRadius+2*scale), ex, ey, 1*scale, theme.text, 0.7)
				drawChartLine(dst, ex, ey, hx, ey, 1*scale, theme.text, 0.7)
			} else {
				align = 2
				textX = ex - horizontal - 3*scale
				hx := ex - horizontal
				drawChartLine(dst, cx+math.Cos(mid)*(outerRadius+2*scale), cy+math.Sin(mid)*(outerRadius+2*scale), ex, ey, 1*scale, theme.text, 0.7)
				drawChartLine(dst, ex, ey, hx, ey, 1*scale, theme.text, 0.7)
			}
			name := sliceDisplayName(slice.name, shortSide)
			if align == 2 {
				drawChartLabel(dst, name, textX, ey-4*scale, 12, theme.text, 2, 500, scale)
				drawChartLabel(dst, protoChartValueLabel(slice.value), textX, ey+11*scale, 12, theme.text, 2, 500, scale)
			} else if align == 1 {
				drawChartLabel(dst, name, textX, ey-4*scale, 12, theme.text, 0, 500, scale)
				drawChartLabel(dst, protoChartValueLabel(slice.value), textX, ey+11*scale, 12, theme.text, 0, 500, scale)
			} else {
				drawChartLabel(dst, name, textX, ey-4*scale, 12, theme.text, 0, 500, scale)
				drawChartLabel(dst, protoChartValueLabel(slice.value), textX, ey+11*scale, 12, theme.text, 0, 500, scale)
			}
			angle += sweep
		}
	}
}

func sliceDisplayName(name string, shortSide float64) string {
	runes := []rune(name)
	limit := 0
	if shortSide < 300 {
		limit = 3
	} else if shortSide < 330 {
		limit = 4
	}
	if limit > 0 && len(runes) > limit {
		return string(runes[:limit]) + "..."
	}
	return name
}

func protoChartValueLabel(value float64) string {
	if math.Abs(value-math.Round(value)) < 1e-6 {
		return strconv.FormatInt(int64(math.Round(value)), 10)
	}
	return strconv.FormatFloat(value, 'f', -1, 64)
}

func drawProtoRadarChart(dst *image.NRGBA, rect image.Rectangle, data protoChartData, theme protoChartTheme, scale float64) {
	count := len(data.categories)
	if count == 0 {
		for _, series := range data.series {
			if len(series.values) > count {
				count = len(series.values)
			}
		}
	}
	if count < 3 {
		return
	}
	cx := float64(rect.Min.X) + float64(rect.Dx())/2
	cy := float64(rect.Min.Y) + float64(rect.Dy())/2
	radius := float64(min(rect.Dx(), rect.Dy())) * 0.34
	maxValue := 0.0
	for _, series := range data.series {
		for _, value := range series.values {
			if value > maxValue {
				maxValue = value
			}
		}
	}
	if maxValue <= 0 {
		return
	}
	for ring := 1; ring <= 4; ring++ {
		points := make([]pathPoint, 0, count+1)
		r := radius * float64(ring) / 4
		for i := 0; i < count; i++ {
			angle := -math.Pi/2 + 2*math.Pi*float64(i)/float64(count)
			points = append(points, pathPoint{x: cx + math.Cos(angle)*r, y: cy + math.Sin(angle)*r})
		}
		points = append(points, points[0])
		for i := 0; i+1 < len(points); i++ {
			drawChartLine(dst, points[i].x, points[i].y, points[i+1].x, points[i+1].y, 1*scale, theme.grid, 0.8)
		}
	}
	for index, series := range data.series {
		if len(series.values) < 3 {
			continue
		}
		shade := series.color
		if !series.hasColor {
			shade = protoChartPalette[index%len(protoChartPalette)]
		}
		points := make([]pathPoint, 0, count)
		for i := 0; i < count && i < len(series.values); i++ {
			angle := -math.Pi/2 + 2*math.Pi*float64(i)/float64(count)
			r := radius * paintClamp01(series.values[i]/maxValue)
			points = append(points, pathPoint{x: cx + math.Cos(angle)*r, y: cy + math.Sin(angle)*r})
		}
		if len(points) < 3 {
			continue
		}
		fill := shade
		fill.A = 60
		fillChartPolygon(dst, points, fill)
		for i := 0; i < len(points); i++ {
			next := (i + 1) % len(points)
			drawChartLine(dst, points[i].x, points[i].y, points[next].x, points[next].y, 2*scale, shade, 1)
		}
	}
}

func drawProtoGauge(dst *image.NRGBA, rect image.Rectangle, data protoChartData, theme protoChartTheme, scale float64) {
	value := 0.0
	maxValue := 100.0
	if len(data.series) > 0 && len(data.series[0].values) > 0 {
		value = data.series[0].values[0]
		for _, series := range data.series {
			for _, item := range series.values {
				if item > maxValue {
					maxValue = item
				}
			}
		}
	}
	fraction := paintClamp01(value / maxValue)
	cx := float64(rect.Min.X) + float64(rect.Dx())/2
	cy := float64(rect.Min.Y) + float64(rect.Dy())*0.62
	radius := float64(min(rect.Dx(), rect.Dy())) * 0.38
	width := radius * 0.18
	drawChartArc(dst, cx, cy, radius, width, math.Pi, 2*math.Pi, theme.track)
	drawChartArc(dst, cx, cy, radius, width, math.Pi, math.Pi+fraction*math.Pi, theme.accent)
	drawChartLabel(dst, strconv.Itoa(int(math.Round(fraction*100)))+"%", cx, cy-6*scale, int(radius*0.5), theme.text, 1, 700, scale)
}

func drawProtoCartesianChart(dst *image.NRGBA, rect image.Rectangle, data protoChartData, theme protoChartTheme, scale float64, kind string) {
	count := len(data.categories)
	if count == 0 {
		for _, series := range data.series {
			if len(series.values) > count {
				count = len(series.values)
			}
		}
	}
	if count == 0 {
		return
	}
	small := float64(rect.Dy()) < 70
	leftMargin := math.Min(60*scale, math.Max(10*scale, float64(rect.Dx())*0.075))
	if small {
		leftMargin = 2 * scale
	}
	rightMargin := math.Max(10*scale, float64(rect.Dx())*0.03)
	if small {
		rightMargin = 2 * scale
	}
	topMargin := math.Min(20*scale, math.Max(4*scale, float64(rect.Dy())*0.06))
	if small {
		topMargin = 2 * scale
	}
	bottomMargin := math.Min(30*scale, math.Max(10*scale, float64(rect.Dy())*0.16))
	if small {
		bottomMargin = 2 * scale
	}
	plotLeft := float64(rect.Min.X) + leftMargin
	plotRight := float64(rect.Max.X) - rightMargin
	plotTop := float64(rect.Min.Y) + topMargin
	plotBottom := float64(rect.Max.Y) - bottomMargin
	if plotRight <= plotLeft || plotBottom <= plotTop {
		return
	}
	if !small && !rect.Empty() {
		pt := image.Pt(min(rect.Min.X+2, rect.Max.X-1), min(rect.Min.Y+2, rect.Max.Y-1))
		if pt.In(dst.Rect) {
			bg := dst.NRGBAAt(pt.X, pt.Y)
			if (float64(bg.R)+float64(bg.G)+float64(bg.B))/3 < 110 {
				grid := theme.grid
				if theme.axis.A > 0 {
					grid = theme.axis
				} else {
					grid = color.NRGBA{R: 70, G: 90, B: 120, A: 255}
				}
				theme.grid = grid
				if theme.text.R < 80 && theme.text.G < 80 && theme.text.B < 80 {
					theme.text = color.NRGBA{R: 235, G: 240, B: 245, A: 255}
				}
			}
		}
	}

	type renderSeries struct {
		series protoChartSeries
		color  color.NRGBA
		bar    bool
		right  bool
	}
	var bars []renderSeries
	var lines []renderSeries
	var totalSeries int
	for index, series := range data.series {
		if len(series.values) == 0 {
			continue
		}
		name := series.name
		flag := strings.TrimSpace(series.flag)
		if !series.hasColor {
			if flag == ")" {
				continue
			}
		}
		shade := series.color
		if !series.hasColor {
			shade = protoChartPalette[index%len(protoChartPalette)]
		}
		entry := renderSeries{series: series, color: shade}
		switch kind {
		case "area", "line":
			entry.bar = false
			_ = name
			lines = append(lines, entry)
		default:
			if flag == ")" {
				entry.bar = false
				entry.right = true
				if series.hasColor {
					lines = append(lines, entry)
				}
			} else {
				entry.bar = true
				bars = append(bars, entry)
			}
		}
		totalSeries++
	}
	stacked := false
	if kind == "bar" && len(bars) > 1 {
		stacked = true
		for _, bar := range bars {
			if strings.TrimSpace(bar.series.flag) != "" {
				stacked = false
				break
			}
		}
	}
	// Value range.
	maxValue := 0.0
	minValue := 0.0
	if stacked {
		for i := 0; i < count; i++ {
			sum := 0.0
			for _, bar := range bars {
				if i < len(bar.series.values) {
					sum += bar.series.values[i]
				}
			}
			if sum > maxValue {
				maxValue = sum
			}
		}
	} else {
		for _, entry := range append(append([]renderSeries{}, bars...), lines...) {
			if entry.right {
				continue
			}
			for _, value := range entry.series.values {
				if value > maxValue {
					maxValue = value
				}
				if value < minValue {
					minValue = value
				}
			}
		}
	}
	if maxValue == 0 && minValue == 0 {
		maxValue = 1
	}
	rangeMax := protoChartNiceMax(maxValue)
	rangeMin := 0.0
	if minValue < 0 {
		rangeMin = -protoChartNiceMax(-minValue)
	}
	rightMax := 0.0
	for _, entry := range lines {
		if !entry.right {
			continue
		}
		for _, value := range entry.series.values {
			if value > rightMax {
				rightMax = value
			}
		}
	}
	rightRange := 0.0
	if rightMax > 0 {
		rightRange = protoChartNiceMax(rightMax)
	}
	plotHeight := plotBottom - plotTop
	valueToY := func(value float64) float64 {
		span := rangeMax - rangeMin
		if span <= 0 {
			return plotBottom
		}
		return plotBottom - (value-rangeMin)/span*plotHeight
	}
	if !small {
		// Horizontal grid and left axis ticks.
		steps := 4
		for step := 0; step <= steps; step++ {
			value := rangeMin + (rangeMax-rangeMin)*float64(step)/float64(steps)
			y := valueToY(value)
			if step > 0 {
				drawChartDashedLine(dst, plotLeft, y, plotRight, y, 1*scale, theme.grid, 0.9)
			}
			label := protoChartFormatTick(value)
			drawChartLabel(dst, label, plotLeft-6*scale, y+4*scale, 11, theme.text, 2, 400, scale)
		}
		if rightRange > 0 {
			for step := 0; step <= steps; step++ {
				value := rightRange * float64(step) / float64(steps)
				y := plotBottom - value/rightRange*plotHeight
				drawChartLabel(dst, protoChartFormatTick(value), plotRight+6*scale, y+4*scale, 11, theme.text, 0, 400, scale)
			}
		}
		// Baseline x axis.
		drawChartLine(dst, plotLeft, plotBottom, plotRight, plotBottom, 1*scale, theme.grid, 1)
	}
	// X labels.
	if !small {
		stepX := (plotRight - plotLeft) / float64(count)
		labelSize := 11
		if stepX < 28*scale {
			labelSize = 9
		}
		for i := 0; i < count; i++ {
			label := ""
			if i < len(data.categories) {
				label = data.categories[i]
			}
			if label == "" {
				continue
			}
			x := plotLeft + stepX*(float64(i)+0.5)
			drawChartLabel(dst, label, x, plotBottom+16*scale, labelSize, theme.text, 1, 400, scale)
		}
	}
	// Bars.
	if len(bars) > 0 {
		slot := (plotRight - plotLeft) / float64(count)
		if stacked {
			barWidth := math.Min(slot*0.38, 26*scale)
			if small {
				barWidth = slot * 0.5
			}
			for i := 0; i < count; i++ {
				x := plotLeft + slot*(float64(i)+0.5)
				cumulative := 0.0
				for _, bar := range bars {
					if i >= len(bar.series.values) {
						continue
					}
					value := bar.series.values[i]
					if value <= 0 {
						continue
					}
					y0 := valueToY(cumulative)
					cumulative += value
					y1 := valueToY(cumulative)
					if math.Abs(y1-y0) < 0.2 {
						continue
					}
					fillChartRect(dst, x-barWidth/2, math.Min(y0, y1), x+barWidth/2, math.Max(y0, y1), bar.color, 1)
				}
			}
		} else {
			barCount := len(bars)
			groupWidth := slot * 0.62
			barWidth := groupWidth / float64(barCount)
			for i := 0; i < count; i++ {
				for bi, bar := range bars {
					if i >= len(bar.series.values) {
						continue
					}
					value := bar.series.values[i]
					x0 := plotLeft + slot*float64(i) + (slot-groupWidth)/2 + barWidth*float64(bi)
					y0 := valueToY(value)
					y1 := valueToY(0)
					if y0 > y1 {
						y0, y1 = y1, y0
					}
					if y1-y0 < 0.2 {
						continue
					}
					fillChartRect(dst, x0+0.5*scale, y0, x0+barWidth-0.5*scale, y1, bar.color, 1)
				}
			}
		}
	}
	// Lines / areas.
	slot := (plotRight - plotLeft) / float64(count)
	for _, entry := range lines {
		values := entry.series.values
		if len(values) == 0 {
			continue
		}
		points := make([]pathPoint, 0, count)
		for i := 0; i < count; i++ {
			value := 0.0
			if i < len(values) {
				value = values[i]
			}
			x := plotLeft + slot*(float64(i)+0.5)
			y := valueToY(value)
			if entry.right && rightRange > 0 {
				y = plotBottom - value/rightRange*plotHeight
			}
			points = append(points, pathPoint{x: x, y: y})
		}
		smooth := make([]pathPoint, 0, len(points)*8)
		for i := 0; i < len(points); i++ {
			if i == len(points)-1 {
				smooth = append(smooth, points[i])
				break
			}
			p0 := points[max(0, i-1)]
			p1 := points[i]
			p2 := points[i+1]
			p3 := points[min(len(points)-1, i+2)]
			for step := 0; step < 8; step++ {
				t := float64(step) / 8
				t2, t3 := t*t, t*t*t
				x := 0.5 * ((2*p1.x) + (-p0.x+p2.x)*t + (2*p0.x-5*p1.x+4*p2.x-p3.x)*t2 + (-p0.x+3*p1.x-3*p2.x+p3.x)*t3)
				y := 0.5 * ((2*p1.y) + (-p0.y+p2.y)*t + (2*p0.y-5*p1.y+4*p2.y-p3.y)*t2 + (-p0.y+3*p1.y-3*p2.y+p3.y)*t3)
				smooth = append(smooth, pathPoint{x: x, y: y})
			}
		}
		if kind == "area" || small {
			fill := entry.color
			if kind == "area" && !small {
				fill.A = 70
			} else if small {
				fill.A = 70
			}
			polygon := append([]pathPoint{}, smooth...)
			polygon = append(polygon, pathPoint{x: points[len(points)-1].x, y: plotBottom}, pathPoint{x: points[0].x, y: plotBottom})
			fillChartPolygon(dst, polygon, fill)
		}
		for i := 0; i+1 < len(smooth); i++ {
			drawChartLine(dst, smooth[i].x, smooth[i].y, smooth[i+1].x, smooth[i+1].y, math.Max(1.5*scale, 1.5), entry.color, 1)
		}
		for _, point := range points {
			if small {
				drawChartCircle(dst, point.x, point.y, 2*scale, entry.color)
			} else {
				drawChartCircle(dst, point.x, point.y, 3*scale, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
				drawChartRing(dst, point.x, point.y, 2*scale, 1*scale, entry.color)
			}
		}
	}
	// Waterfall connectors.
	if kind == "waterfall" && len(bars) == 1 {
		slot := (plotRight - plotLeft) / float64(count)
		barWidth := math.Min(slot*0.4, 24*scale)
		running := 0.0
		prevRight := 0.0
		for i := 0; i < count && i < len(bars[0].series.values); i++ {
			value := bars[0].series.values[i]
			start := running
			if bars[0].series.name == "减少值" {
				start = running + value
				running += value
			} else {
				running += value
			}
			x := plotLeft + slot*(float64(i)+0.5)
			y0 := valueToY(start)
			y1 := valueToY(start + value)
			if bars[0].series.name == "减少值" {
				y0 = valueToY(running - value)
				y1 = valueToY(running)
			}
			fillChartRect(dst, x-barWidth/2, math.Min(y0, y1), x+barWidth/2, math.Max(y0, y1), bars[0].color, 1)
			if i > 0 {
				yConnector := valueToY(start)
				drawChartDashedLine(dst, prevRight, yConnector, x-barWidth/2, yConnector, 1*scale, theme.grid, 0.8)
			}
			prevRight = x + barWidth/2
		}
	}
}

func protoChartNiceMax(value float64) float64 {
	if value <= 0 {
		return 1
	}
	exponent := math.Pow(10, math.Floor(math.Log10(value)))
	fraction := value / exponent
	nice := 1.0
	switch {
	case fraction <= 1:
		nice = 1
	case fraction <= 2:
		nice = 2
	case fraction <= 2.5:
		nice = 2.5
	case fraction <= 5:
		nice = 5
	default:
		nice = 10
	}
	return nice * exponent
}

func protoChartFormatTick(value float64) string {
	if math.Abs(value) >= 10000 {
		return strconv.FormatFloat(value/10000, 'f', 0, 64) + "万"
	}
	if math.Abs(value-math.Round(value)) < 1e-6 {
		return strconv.FormatInt(int64(math.Round(value)), 10)
	}
	return strconv.FormatFloat(value, 'f', 1, 64)
}

func drawChartLabel(dst *image.NRGBA, text string, x, baseline float64, size int, shade color.NRGBA, align, weight int, scale float64) {
	if strings.TrimSpace(text) == "" || size <= 0 || shade.A == 0 {
		return
	}
	style := protoTextStyle{
		family:     "PingFangSC",
		weight:     weight,
		size:       size,
		lineHeight: size,
		align:      align,
		color:      shade,
	}
	fontPx := float64(size) * scale
	rectW := int(math.Round(240 * scale))
	rectH := int(math.Round(fontPx))
	if rectH < 1 {
		rectH = 1
	}
	left := int(math.Round(x)) - rectW/2
	switch align {
	case 0:
		left = int(math.Round(x))
	case 2:
		left = int(math.Round(x)) - rectW
	}
	top := int(math.Round(baseline - 0.87*fontPx))
	rect := image.Rect(left, top, left+rectW, top+rectH)
	drawProtoText(dst, text, style, rect, scale)
}

func fillChartRect(dst *image.NRGBA, x0, y0, x1, y1 float64, shade color.NRGBA, alpha float64) {
	if x1 < x0 {
		x0, x1 = x1, x0
	}
	if y1 < y0 {
		y0, y1 = y1, y0
	}
	area := image.Rect(int(math.Floor(x0)), int(math.Floor(y0)), int(math.Ceil(x1)), int(math.Ceil(y1))).Intersect(dst.Bounds())
	if area.Empty() {
		return
	}
	for y := area.Min.Y; y < area.Max.Y; y++ {
		cy := math.Min(float64(y+1), y1) - math.Max(float64(y), y0)
		if cy <= 0 {
			continue
		}
		for x := area.Min.X; x < area.Max.X; x++ {
			cx := math.Min(float64(x+1), x1) - math.Max(float64(x), x0)
			if cx <= 0 {
				continue
			}
			coverage := paintClamp01(cx) * paintClamp01(cy) * alpha * float64(shade.A) / 255
			if coverage <= 0 {
				continue
			}
			blendNRGBA(dst, x, y, float64(shade.R), float64(shade.G), float64(shade.B), coverage)
		}
	}
}

func drawChartCircle(dst *image.NRGBA, cx, cy, radius float64, shade color.NRGBA) {
	if radius <= 0 || shade.A == 0 {
		return
	}
	area := image.Rect(int(math.Floor(cx-radius))-1, int(math.Floor(cy-radius))-1, int(math.Ceil(cx+radius))+1, int(math.Ceil(cy+radius))+1).Intersect(dst.Bounds())
	for y := area.Min.Y; y < area.Max.Y; y++ {
		for x := area.Min.X; x < area.Max.X; x++ {
			distance := math.Hypot(float64(x)+0.5-cx, float64(y)+0.5-cy)
			coverage := paintClamp01(radius+0.5-distance) * float64(shade.A) / 255
			if coverage <= 0 {
				continue
			}
			blendNRGBA(dst, x, y, float64(shade.R), float64(shade.G), float64(shade.B), coverage)
		}
	}
}

func drawChartRing(dst *image.NRGBA, cx, cy, radius, width float64, shade color.NRGBA) {
	drawChartArc(dst, cx, cy, radius, width, 0, 2*math.Pi, shade)
}

func drawChartArc(dst *image.NRGBA, cx, cy, radius, width, start, end float64, shade color.NRGBA) {
	if radius <= 0 || width <= 0 || shade.A == 0 || end <= start {
		return
	}
	outer := radius + width/2
	inner := math.Max(0, radius-width/2)
	area := image.Rect(int(math.Floor(cx-outer))-1, int(math.Floor(cy-outer))-1, int(math.Ceil(cx+outer))+1, int(math.Ceil(cy+outer))+1).Intersect(dst.Bounds())
	full := end-start >= 2*math.Pi-1e-6
	for y := area.Min.Y; y < area.Max.Y; y++ {
		for x := area.Min.X; x < area.Max.X; x++ {
			px, py := float64(x)+0.5-cx, float64(y)+0.5-cy
			distance := math.Hypot(px, py)
			coverage := math.Min(paintClamp01(outer+0.5-distance), paintClamp01(distance-inner+0.5))
			if coverage <= 0 {
				continue
			}
			if !full {
				angle := math.Atan2(py, px)
				for angle < start {
					angle += 2 * math.Pi
				}
				for angle >= start+2*math.Pi {
					angle -= 2 * math.Pi
				}
				if angle > end {
					// Anti-alias radial edges.
					delta := math.Min(angle-end, start+2*math.Pi-angle)
					coverage *= paintClamp01(0.5 - delta*distance)
				}
				if angle < start {
					coverage *= paintClamp01(0.5 - (start-angle)*distance)
				}
			}
			alpha := coverage * float64(shade.A) / 255
			if alpha <= 0 {
				continue
			}
			blendNRGBA(dst, x, y, float64(shade.R), float64(shade.G), float64(shade.B), alpha)
		}
	}
}

func drawChartSector(dst *image.NRGBA, cx, cy, inner, outer, start, end float64, shade color.NRGBA) {
	area := image.Rect(int(math.Floor(cx-outer))-1, int(math.Floor(cy-outer))-1, int(math.Ceil(cx+outer))+1, int(math.Ceil(cy+outer))+1).Intersect(dst.Bounds())
	if area.Empty() || shade.A == 0 {
		return
	}
	for y := area.Min.Y; y < area.Max.Y; y++ {
		for x := area.Min.X; x < area.Max.X; x++ {
			coverage := 0.0
			for sy := 0; sy < 2; sy++ {
				for sx := 0; sx < 2; sx++ {
					px := float64(x) + (float64(sx)+0.5)/2 - cx
					py := float64(y) + (float64(sy)+0.5)/2 - cy
					distance := math.Hypot(px, py)
					if distance < inner || distance > outer {
						continue
					}
					angle := math.Atan2(py, px)
					for angle < start {
						angle += 2 * math.Pi
					}
					for angle >= start+2*math.Pi {
						angle -= 2 * math.Pi
					}
					if angle <= end || end-start >= 2*math.Pi {
						coverage += 0.25
					}
				}
			}
			if coverage <= 0 {
				continue
			}
			alpha := coverage * float64(shade.A) / 255
			blendNRGBA(dst, x, y, float64(shade.R), float64(shade.G), float64(shade.B), alpha)
		}
	}
}

func drawChartLine(dst *image.NRGBA, x0, y0, x1, y1, width float64, shade color.NRGBA, alpha float64) {
	if width <= 0 || shade.A == 0 || alpha <= 0 {
		return
	}
	radius := width / 2
	if radius < 0.35 {
		radius = 0.35
	}
	dx, dy := x1-x0, y1-y0
	lengthSq := dx*dx + dy*dy
	if lengthSq < 1e-9 {
		return
	}
	area := image.Rect(int(math.Floor(math.Min(x0, x1)-radius-1)), int(math.Floor(math.Min(y0, y1)-radius-1)), int(math.Ceil(math.Max(x0, x1)+radius+1)), int(math.Ceil(math.Max(y0, y1)+radius+1))).Intersect(dst.Bounds())
	for y := area.Min.Y; y < area.Max.Y; y++ {
		for x := area.Min.X; x < area.Max.X; x++ {
			px, py := float64(x)+0.5, float64(y)+0.5
			t := ((px-x0)*dx + (py-y0)*dy) / lengthSq
			t = paintClamp01(t)
			nx, ny := x0+t*dx, y0+t*dy
			distance := math.Hypot(px-nx, py-ny)
			coverage := paintClamp01(radius+0.5-distance) * alpha * float64(shade.A) / 255
			if coverage <= 0 {
				continue
			}
			blendNRGBA(dst, x, y, float64(shade.R), float64(shade.G), float64(shade.B), coverage)
		}
	}
}

func drawChartDashedLine(dst *image.NRGBA, x0, y0, x1, y1, width float64, shade color.NRGBA, alpha float64) {
	dx, dy := x1-x0, y1-y0
	length := math.Hypot(dx, dy)
	if length < 1e-6 || shade.A == 0 {
		return
	}
	ux, uy := dx/length, dy/length
	dash, gap := 4.0, 3.0
	position := 0.0
	for position < length {
		end := math.Min(position+dash, length)
		drawChartLine(dst, x0+ux*position, y0+uy*position, x0+ux*end, y0+uy*end, width, shade, alpha)
		position += dash + gap
	}
}

func fillChartPolygon(dst *image.NRGBA, points []pathPoint, shade color.NRGBA) {
	if len(points) < 3 || shade.A == 0 {
		return
	}
	minX, minY := math.Inf(1), math.Inf(1)
	maxX, maxY := math.Inf(-1), math.Inf(-1)
	for _, point := range points {
		minX, maxX = math.Min(minX, point.x), math.Max(maxX, point.x)
		minY, maxY = math.Min(minY, point.y), math.Max(maxY, point.y)
	}
	left := max(int(math.Floor(minX))-1, dst.Rect.Min.X)
	top := max(int(math.Floor(minY))-1, dst.Rect.Min.Y)
	right := min(int(math.Ceil(maxX))+1, dst.Rect.Max.X)
	bottom := min(int(math.Ceil(maxY))+1, dst.Rect.Max.Y)
	if right <= left || bottom <= top {
		return
	}
	width, height := right-left, bottom-top
	edges := make([]pathEdge, 0, len(points))
	for i := range points {
		a := points[i]
		b := points[(i+1)%len(points)]
		edges = append(edges, pathEdge{x0: a.x - float64(left), y0: a.y - float64(top), x1: b.x - float64(left), y1: b.y - float64(top)})
	}
	mask, err := rasterEdges(context.Background(), edges, width, height, false)
	if err != nil {
		return
	}
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			coverage := float64(mask.AlphaAt(x, y).A) / 255 * float64(shade.A) / 255
			if coverage <= 0 {
				continue
			}
			blendNRGBA(dst, left+x, top+y, float64(shade.R), float64(shade.G), float64(shade.B), coverage)
		}
	}
}
