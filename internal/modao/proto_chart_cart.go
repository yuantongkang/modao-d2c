package modao

import (
	"image"
	"image/color"
	"math"
	"strconv"
	"strings"
)

type protoChartEntry struct {
	series protoChartSeries
	color  color.NRGBA
	right  bool
}

func protoChartAxisScale(rawMax float64) (axisMax, step float64, steps int) {
	if rawMax <= 0 || math.IsNaN(rawMax) || math.IsInf(rawMax, 0) {
		rawMax = 1
	}
	adjusted := rawMax * 1.05
	target := adjusted / 5
	exponent := math.Floor(math.Log10(target))
	base := math.Pow(10, exponent)
	candidates := [...]float64{1, 2, 2.5, 5, 10}
	best := base
	bestDist := math.Inf(1)
	for _, multiplier := range candidates {
		candidate := multiplier * base
		dist := math.Abs(math.Log(candidate / target))
		if dist < bestDist {
			bestDist = dist
			best = candidate
		}
	}
	step = best
	steps = int(math.Ceil(adjusted/step - 1e-9))
	if steps < 3 {
		steps = 3
	}
	if steps > 10 {
		step *= 2
		steps = int(math.Ceil(adjusted/step - 1e-9))
		if steps < 3 {
			steps = 3
		}
	}
	axisMax = step * float64(steps)
	return
}

func protoChartTickLabel(value, step float64) string {
	if step >= 1 {
		return strconv.FormatInt(int64(math.Round(value)), 10)
	}
	decimals := int(math.Ceil(-math.Log10(step)))
	if decimals < 1 {
		decimals = 1
	}
	if decimals > 4 {
		decimals = 4
	}
	return strconv.FormatFloat(value, 'f', decimals, 64)
}

func protoChartTextWidth(text string, fontSize float64) float64 {
	width := 0.0
	for _, r := range text {
		if r > 0x2e80 {
			width += fontSize
		} else {
			width += fontSize * 0.56
		}
	}
	return width
}

func protoChartEntryValue(series protoChartSeries, index int) float64 {
	if index < 0 || index >= len(series.values) {
		return 0
	}
	return series.values[index]
}

func drawProtoChartLegend(dst *image.NRGBA, rect image.Rectangle, entries []protoChartEntry, theme protoChartTheme, scale float64, left, right float64) {
	type legendItem struct {
		name  string
		color color.NRGBA
		width float64
	}
	var items []legendItem
	total := 0.0
	for _, entry := range entries {
		if strings.TrimSpace(entry.series.name) == "" {
			continue
		}
		textWidth := protoChartTextWidth(entry.series.name, 12*scale)
		itemWidth := 16*scale + textWidth
		items = append(items, legendItem{name: entry.series.name, color: entry.color, width: itemWidth})
		total += itemWidth
	}
	if len(items) == 0 {
		return
	}
	total += float64(len(items)-1) * 18 * scale
	x := (left + right - total) / 2
	baseline := float64(rect.Min.Y) + 14*scale
	for _, item := range items {
		fillRoundedRectFloat(dst, x, baseline-8*scale, x+14*scale, baseline+1*scale, 2.5*scale, item.color)
		drawChartLabel(dst, item.name, x+18*scale, baseline, 12, theme.text, 0, 400, scale)
		x += item.width + 18*scale
	}
}

func protoChartSmooth(points []pathPoint) []pathPoint {
	if len(points) < 3 {
		return append([]pathPoint{}, points...)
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
			x := 0.5 * ((2 * p1.x) + (-p0.x+p2.x)*t + (2*p0.x-5*p1.x+4*p2.x-p3.x)*t2 + (-p0.x+3*p1.x-3*p2.x+p3.x)*t3)
			y := 0.5 * ((2 * p1.y) + (-p0.y+p2.y)*t + (2*p0.y-5*p1.y+4*p2.y-p3.y)*t2 + (-p0.y+3*p1.y-3*p2.y+p3.y)*t3)
			smooth = append(smooth, pathPoint{x: x, y: y})
		}
	}
	return smooth
}

func drawProtoCartesianChartV2(dst *image.NRGBA, rect image.Rectangle, data protoChartData, theme protoChartTheme, scale float64, kind string) {
	if dst == nil || rect.Empty() || scale <= 0 {
		return
	}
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
	dark := false
	if !rect.Empty() {
		pt := image.Pt(min(rect.Min.X+2, rect.Max.X-1), min(rect.Min.Y+2, rect.Max.Y-1))
		if pt.In(dst.Rect) {
			bg := dst.NRGBAAt(pt.X, pt.Y)
			dark = (float64(bg.R)+float64(bg.G)+float64(bg.B))/3 < 110
		}
	}
	if dark {
		grid := theme.axis
		if grid.A == 0 {
			grid = color.NRGBA{R: 31, G: 89, B: 153, A: 255}
		}
		theme.grid = grid
		if (float64(theme.text.R)+float64(theme.text.G)+float64(theme.text.B))/3 < 120 {
			theme.text = color.NRGBA{R: 215, G: 228, B: 238, A: 255}
		}
	}

	var bars, lines []protoChartEntry
	for _, series := range data.series {
		if len(series.values) == 0 {
			continue
		}
		switch kind {
		case "combo":
			if !series.hasColor {
				continue
			}
			entry := protoChartEntry{series: series, color: series.color}
			if strings.TrimSpace(series.flag) == ")" {
				entry.right = true
				lines = append(lines, entry)
			} else {
				bars = append(bars, entry)
			}
		case "area", "line":
			if !series.hasColor {
				continue
			}
			lines = append(lines, protoChartEntry{series: series, color: series.color})
		default:
			if !series.hasColor {
				continue
			}
			bars = append(bars, protoChartEntry{series: series, color: series.color})
		}
	}
	if len(bars) == 0 && len(lines) == 0 {
		return
	}
	stacked := theme.stackMode == 2 && kind != "combo"

	// Value ranges.
	maxLeft := 0.0
	if len(bars) > 0 {
		for i := 0; i < count; i++ {
			sum := 0.0
			for _, entry := range bars {
				value := protoChartEntryValue(entry.series, i)
				if stacked {
					sum += value
					if sum > maxLeft {
						maxLeft = sum
					}
				} else if value > maxLeft {
					maxLeft = value
				}
			}
		}
	}
	maxRight := 0.0
	if len(lines) > 0 {
		if kind == "combo" {
			for _, entry := range lines {
				if !entry.right {
					continue
				}
				for _, value := range entry.series.values {
					if value > maxRight {
						maxRight = value
					}
				}
			}
		} else {
			if stacked {
				running := make([]float64, count)
				for _, entry := range lines {
					for i := 0; i < count; i++ {
						if i < len(entry.series.values) {
							running[i] += entry.series.values[i]
						}
						if running[i] > maxLeft {
							maxLeft = running[i]
						}
					}
				}
			} else {
				for _, entry := range lines {
					for _, value := range entry.series.values {
						if value > maxLeft {
							maxLeft = value
						}
					}
				}
			}
		}
	}
	if maxLeft <= 0 {
		maxLeft = 1
	}
	axisLeft, stepLeft, stepsLeft := protoChartAxisScale(maxLeft)
	axisRight, stepRight, stepsRight := 0.0, 0.0, 0
	hasRight := false
	if maxRight > 0 {
		axisRight, stepRight, stepsRight = protoChartAxisScale(maxRight)
		hasRight = true
	}

	visibleEntries := append(append([]protoChartEntry{}, bars...), lines...)
	showLegend := !small && theme.showLegend && len(visibleEntries) >= 2
	legendHeight := 0.0
	if showLegend {
		legendHeight = 24 * scale
	}
	leftLabel := protoChartTickLabel(axisLeft, stepLeft)
	labelWidth := protoChartTextWidth(leftLabel, 12*scale)
	leftMargin := 0.042*float64(rect.Dx()) + math.Max(34*scale, labelWidth+14*scale)
	if leftMargin > 0.25*float64(rect.Dx()) {
		leftMargin = 0.25 * float64(rect.Dx())
	}
	rightMargin := 0.05 * float64(rect.Dx())
	if hasRight {
		rightLabel := protoChartTickLabel(axisRight, stepRight)
		rightMargin += 6*scale + protoChartTextWidth(rightLabel, 12*scale)
	}
	if rightMargin < 12*scale {
		rightMargin = 12 * scale
	}
	topMargin := 16*scale + legendHeight
	if small {
		leftMargin = 2 * scale
		rightMargin = 2 * scale
		topMargin = 2 * scale
	}
	bottomMargin := 10 * scale
	if !small {
		bottomMargin = 25 * scale
	}
	plotLeft := float64(rect.Min.X) + leftMargin
	plotRight := float64(rect.Max.X) - rightMargin
	plotTop := float64(rect.Min.Y) + topMargin
	plotBottom := float64(rect.Max.Y) - bottomMargin
	if plotRight <= plotLeft || plotBottom <= plotTop {
		return
	}
	plotHeight := plotBottom - plotTop
	slot := (plotRight - plotLeft) / float64(count)

	valueToLeftY := func(value float64) float64 {
		return plotBottom - value/axisLeft*plotHeight
	}
	valueToRightY := func(value float64) float64 {
		if axisRight <= 0 {
			return plotBottom
		}
		return plotBottom - value/axisRight*plotHeight
	}

	if showLegend {
		drawProtoChartLegend(dst, rect, visibleEntries, theme, scale, plotLeft, plotRight)
	}

	// Horizontal grid and axes.
	if !small {
		gridWidth := math.Max(1*scale, 1)
		for stepIndex := 1; stepIndex <= stepsLeft; stepIndex++ {
			value := stepLeft * float64(stepIndex)
			y := valueToLeftY(value)
			if dark {
				drawChartLine(dst, plotLeft, y, plotRight, y, gridWidth, theme.grid, 0.85)
			} else {
				drawChartDashedLine(dst, plotLeft, y, plotRight, y, gridWidth, theme.grid, 0.9)
			}
		}
		for stepIndex := 0; stepIndex <= stepsLeft; stepIndex++ {
			value := stepLeft * float64(stepIndex)
			y := valueToLeftY(value)
			label := protoChartTickLabel(value, stepLeft)
			drawChartLabel(dst, label, plotLeft-6*scale, y+4*scale, 12, theme.text, 2, 400, scale)
		}
		if hasRight {
			for stepIndex := 0; stepIndex <= stepsRight; stepIndex++ {
				value := stepRight * float64(stepIndex)
				y := plotBottom - value/axisRight*plotHeight
				label := protoChartTickLabel(value, stepRight)
				if dark {
					drawChartLine(dst, plotRight-3*scale, y, plotRight, y, gridWidth, theme.grid, 0.85)
				}
				drawChartLabel(dst, label, plotRight+6*scale, y+4*scale, 12, theme.text, 0, 400, scale)
			}
		}
		axisColor := color.NRGBA{R: 160, G: 170, B: 180, A: 255}
		if dark {
			axisColor = color.NRGBA{R: 90, G: 115, B: 145, A: 255}
		}
		drawChartLine(dst, plotLeft, plotBottom, plotRight, plotBottom, math.Max(1*scale, 1), axisColor, 1)
		for i := 0; i < count; i++ {
			x := plotLeft + slot*(float64(i)+0.5)
			drawChartLine(dst, x, plotBottom, x, plotBottom+4*scale, math.Max(1*scale, 1), axisColor, 0.8)
		}
	}

	// X labels.
	if !small {
		fontSize := 12
		maxWidth := 0.0
		for i := 0; i < count && i < len(data.categories); i++ {
			width := protoChartTextWidth(data.categories[i], float64(fontSize)*scale)
			if width > maxWidth {
				maxWidth = width
			}
		}
		if maxWidth > slot*0.96 {
			fontSize = 11
			if maxWidth*11.0/12.0 > slot*1.05 {
				fontSize = 10
			}
			if maxWidth*10.0/12.0 > slot*1.2 {
				fontSize = 9
			}
		}
		for i := 0; i < count; i++ {
			label := ""
			if i < len(data.categories) {
				label = data.categories[i]
			}
			if strings.TrimSpace(label) == "" {
				continue
			}
			x := plotLeft + slot*(float64(i)+0.5)
			drawChartLabel(dst, label, x, plotBottom+16*scale, fontSize, theme.text, 1, 400, scale)
		}
	}

	// Bars.
	if len(bars) > 0 {
		if stacked {
			barWidth := math.Min(slot*0.15, 16*scale)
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
					yTop := valueToLeftY(cumulative + value)
					yBottom := valueToLeftY(cumulative)
					cumulative += value
					if yBottom-yTop < 0.2 {
						continue
					}
					fillChartRect(dst, x-barWidth/2, yTop, x+barWidth/2, yBottom, bar.color, 1)
				}
			}
		} else {
			n := len(bars)
			barWidth := math.Min(slot*0.24, 20*scale)
			groupWidth := barWidth
			barGap := 0.0
			if n > 1 {
				groupWidth = math.Min(slot*0.24, 26*scale)
				barWidth = groupWidth / float64(n)
				if barWidth < 1*scale {
					barWidth = 1 * scale
				}
			}
			if small {
				barWidth = math.Max(1*scale, slot*0.3)
				groupWidth = barWidth * float64(n)
			}
			for i := 0; i < count; i++ {
				groupLeft := plotLeft + slot*float64(i) + (slot-groupWidth)/2
				for bi, bar := range bars {
					if i >= len(bar.series.values) {
						continue
					}
					value := bar.series.values[i]
					yTop := valueToLeftY(value)
					yBottom := valueToLeftY(0)
					if yTop > yBottom {
						yTop, yBottom = yBottom, yTop
					}
					if yBottom-yTop < 0.2 {
						continue
					}
					x0 := groupLeft + float64(bi)*(barWidth+barGap)
					fillChartRect(dst, x0, yTop, x0+barWidth, yBottom, bar.color, 1)
				}
			}
		}
	}

	// Lines and areas.
	if len(lines) > 0 {
		cumulative := make([]float64, count)
		for _, entry := range lines {
			points := make([]pathPoint, 0, count)
			lowerPoints := make([]pathPoint, 0, count)
			for i := 0; i < count; i++ {
				value := protoChartEntryValue(entry.series, i)
				lower := 0.0
				if stacked && !entry.right {
					lower = cumulative[i]
					cumulative[i] += value
					value = cumulative[i]
				}
				x := plotLeft + slot*(float64(i)+0.5)
				y := valueToLeftY(value)
				lowerY := valueToLeftY(lower)
				if entry.right {
					y = valueToRightY(value)
					lowerY = plotBottom
				}
				points = append(points, pathPoint{x: x, y: y})
				lowerPoints = append(lowerPoints, pathPoint{x: x, y: lowerY})
			}
			smooth := protoChartSmooth(points)
			if kind == "area" || small {
				fillShade := entry.color
				fillShade.A = paintClampByte(float64(entry.color.A) * 0.25)
				if dark {
					fillShade.A = paintClampByte(float64(entry.color.A) * 0.28)
				}
				lowerSmooth := protoChartSmooth(lowerPoints)
				polygon := make([]pathPoint, 0, len(smooth)+len(lowerSmooth))
				polygon = append(polygon, smooth...)
				for i := len(lowerSmooth) - 1; i >= 0; i-- {
					polygon = append(polygon, lowerSmooth[i])
				}
				fillChartPolygon(dst, polygon, fillShade)
			}
			lineWidth := math.Max(1.6*scale, 1.5)
			for i := 0; i+1 < len(smooth); i++ {
				drawChartLine(dst, smooth[i].x, smooth[i].y, smooth[i+1].x, smooth[i+1].y, lineWidth, entry.color, 1)
			}
			if !small {
				markerRadius := 2.4 * scale
				for _, point := range points {
					if dark {
						drawChartCircle(dst, point.x, point.y, 2.1*scale, color.NRGBA{R: 224, G: 240, B: 248, A: 255})
					} else {
						drawChartCircle(dst, point.x, point.y, markerRadius, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
						drawChartRing(dst, point.x, point.y, markerRadius, 1.5*scale, entry.color)
					}
				}
			}
		}
	}
}
