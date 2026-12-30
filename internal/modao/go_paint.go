package modao

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"math"
	"sort"
)

type paintStop struct {
	position float64
	red      float64
	green    float64
	blue     float64
	alpha    float64
}

type paintRamp struct {
	matrix KiwiMatrix
	stops  []paintStop
}

// 每个导出块的纹理坐标从留白边缘重新开始，同一渐变跨块时仍按画板坐标插值。
func gradientCoordinate(pos, extent int) int {
	last := max(0, (extent-filterTileSize-1)/filterTileSize) * filterTileSize
	return pos - min(last, pos/filterTileSize*filterTileSize) + filterTilePadding
}

func paintLinearGradient(ctx context.Context, node *KiwiNode, mask *image.Alpha, left, top, scale float64, window renderWindow) (*image.NRGBA, error) {
	return paintLinearGradientPool(ctx, node, mask, left, top, scale, window, nil)
}

func paintLinearGradientPool(ctx context.Context, node *KiwiNode, mask *image.Alpha, left, top, scale float64, window renderWindow, pool *pixelPool) (*image.NRGBA, error) {
	canvas := window.canvas
	paint := node.FillPaints[0]
	result := pool.allocNRGBA(mask.Rect)
	if paint.HasVisible && !paint.Visible {
		return result, nil
	}
	source, err := makeFillSource(paint, node)
	if err != nil {
		pool.releaseNRGBA(result)
		return nil, err
	}
	if node.Type == "FRAME" && left == 0 && top == 0 {
		window.copyOpaqueBackdrop(result)
	}
	origin := image.Pt(int(math.Round(left*scale)), int(math.Round(top*scale))).Sub(canvas.Min)
	// 轴向渐变在整行或整列上共享色标插值和感知权重，抖动仍以每个像素的局部坐标计算。
	var columns []gradientColor
	if source.ramp.matrix.M01 == 0 {
		columns = make([]gradientColor, mask.Rect.Dx())
		for x := range columns {
			columns[x] = source.gradientAt(left+(float64(x)+.5)/scale, 0)
		}
	}
	width, height := mask.Rect.Dx(), mask.Rect.Dy()
	renderRows := func(start, end int) error {
		for y := start; y < end; y++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			v := gradientCoordinate(origin.Y+y, canvas.Dy())
			py := top + (float64(y)+0.5)/scale
			var shade gradientColor
			if source.ramp.matrix.M00 == 0 {
				shade = source.gradientAt(0, py)
			}
			maskRow := mask.Pix[y*mask.Stride : y*mask.Stride+width]
			dstRow := result.Pix[y*result.Stride : y*result.Stride+4*width]
			for x, coverage := range maskRow {
				if coverage == 0 {
					continue
				}
				u := gradientCoordinate(origin.X+x, canvas.Dx())
				if columns != nil {
					shade = columns[x]
				} else if source.ramp.matrix.M00 != 0 {
					shade = source.gradientAt(left+(float64(x)+.5)/scale, py)
				}
				i := 4 * x
				noise := gradientNoise(u, v)
				if dstRow[i+3] == 255 {
					shade.blendOpaque(dstRow[i:i+4], noise, float64(coverage)/255)
					continue
				}
				p := shade.pixel(noise, float64(coverage)/255)
				if p[3] == 0 {
					continue
				}
				for c := range 3 {
					dstRow[i+c] = byte(min(255, (int(p[c])*255+int(p[3])/2)/int(p[3])))
				}
				dstRow[i+3] = p[3]
			}
		}
		return nil
	}
	if width*height >= 64<<10 {
		err = parallelRanges(height, renderRows)
	} else {
		err = renderRows(0, height)
	}
	if err != nil {
		pool.releaseNRGBA(result)
		return nil, err
	}
	return result, nil
}

func paintKiwiMask(ctx context.Context, node *KiwiNode, mask *image.Alpha, left, top, scale float64) (*image.NRGBA, error) {
	return paintKiwiMaskPool(ctx, node, mask, left, top, scale, nil)
}

func paintKiwiMaskPool(ctx context.Context, node *KiwiNode, mask *image.Alpha, left, top, scale float64, pool *pixelPool) (*image.NRGBA, error) {
	if ctx == nil {
		return nil, errors.New("缺少渲染上下文")
	}
	if node == nil {
		return nil, errors.New("缺少矢量图层")
	}
	if mask == nil {
		return nil, errors.New("缺少路径蒙版")
	}
	bounds := mask.Bounds()
	if bounds.Min.X != 0 || bounds.Min.Y != 0 || bounds.Dx() <= 0 || bounds.Dy() <= 0 {
		return nil, errors.New("路径蒙版必须使用零原点非空画布")
	}
	if !paintFinite(scale) || scale <= 0 {
		return nil, errors.New("渲染倍率必须为有限正数")
	}
	if !paintFinite(left) || !paintFinite(top) {
		return nil, errors.New("路径原点必须为有限数值")
	}
	layerOpacity := node.EffectiveOpacity()
	if !paintFinite(layerOpacity) || layerOpacity < 0 || layerOpacity > 1 {
		return nil, errors.New("图层透明度必须在 0 到 1 之间")
	}
	if len(node.FillPaints) == 0 {
		return nil, fmt.Errorf("%w：矢量图层缺少填充", ErrGoRenderUnsupported)
	}
	if len(node.FillPaints) > 64 || len(node.FillPaints)*len(mask.Pix) > 64<<20 {
		return nil, fmt.Errorf("%w：填充层数过多", ErrGoRenderUnsupported)
	}

	paints := make([]fillSource, 0, len(node.FillPaints))
	for index, paint := range node.FillPaints {
		if paint.HasVisible && !paint.Visible {
			continue
		}
		source, err := makeFillSource(paint, node)
		if err != nil {
			return nil, fmt.Errorf("填充 %d 无效：%w", index, err)
		}
		paints = append(paints, source)
	}

	if len(paints) == 0 {
		return pool.allocNRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy())), nil
	}
	if len(paints) == 1 && paints[0].kind == "SOLID" {
		fill := paints[0].color
		opacity := layerOpacity * paints[0].alpha
		if activeGoGPU() != nil {
			result := pool.allocNRGBARaw(bounds)
			fill.A = 255
			if gpuFill(result, bounds, fill, true, mask, opacity) {
				if err := ctx.Err(); err != nil {
					pool.releaseNRGBA(result)
					return nil, err
				}
				return result, nil
			}
			pool.releaseNRGBA(result)
		}
		if mask.Opaque() {
			fill.A = paintClampByte(255 * opacity)
			if fill.A > 0 {
				result := pool.allocNRGBARaw(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
				// 先写一行原始通道值，再复制其余行，保留非预乘颜色。
				row := result.Pix[:result.Stride]
				for x := 0; x < len(row); x += 4 {
					row[x], row[x+1], row[x+2], row[x+3] = fill.R, fill.G, fill.B, fill.A
				}
				for y := 1; y < bounds.Dy(); y++ {
					copy(result.Pix[y*result.Stride:], row)
				}
				return result, ctx.Err()
			}
			return pool.allocNRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy())), ctx.Err()
		}
		result := pool.allocNRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
		var alpha [256]byte
		for coverage := range alpha {
			alpha[coverage] = paintClampByte(float64(coverage) * opacity)
		}
		for row := 0; row < bounds.Dy(); row++ {
			if err := ctx.Err(); err != nil {
				pool.releaseNRGBA(result)
				return nil, err
			}
			pixels := result.Pix[row*result.Stride : (row+1)*result.Stride]
			line := mask.Pix[row*mask.Stride:][:bounds.Dx()]
			if row > 0 && bytes.Equal(line, mask.Pix[(row-1)*mask.Stride:][:bounds.Dx()]) {
				copy(pixels, result.Pix[(row-1)*result.Stride:])
				continue
			}
			for col, coverage := range line {
				if value := alpha[coverage]; value > 0 {
					pixel := pixels[4*col : 4*col+4]
					pixel[0], pixel[1], pixel[2], pixel[3] = fill.R, fill.G, fill.B, value
				}
			}
		}
		return result, nil
	}
	result := pool.allocNRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
	width, height := bounds.Dx(), bounds.Dy()
	if len(paints) == 1 {
		source := paints[0]
		if gpuGradient(result, mask, source, left, top, scale, layerOpacity) {
			if err := ctx.Err(); err != nil {
				pool.releaseNRGBA(result)
				return nil, err
			}
			return result, nil
		}
		renderRows := func(start, end int) error {
			for y := start; y < end; y++ {
				if y&63 == 0 {
					if err := ctx.Err(); err != nil {
						return err
					}
				}
				localY := (float64(y)+0.5)/scale + top
				maskRow := mask.Pix[y*mask.Stride : y*mask.Stride+width]
				dstRow := result.Pix[y*result.Stride : y*result.Stride+4*width]
				for x, cov := range maskRow {
					if cov == 0 {
						continue
					}
					localX := (float64(x)+0.5)/scale + left
					red, green, blue, alpha := source.sample(localX, localY)
					if alpha <= 0 {
						continue
					}
					// 单层填充直接在浮点域乘以蒙版覆盖率和图层透明度，避免中间 8-bit 二次量化误差。
					finalA := paintClampByte(alpha * float64(cov) * layerOpacity)
					if finalA == 0 {
						continue
					}
					i := 4 * x
					dstRow[i] = paintClampByte(red)
					dstRow[i+1] = paintClampByte(green)
					dstRow[i+2] = paintClampByte(blue)
					dstRow[i+3] = finalA
				}
			}
			return nil
		}
		var err error
		if width*height >= 64<<10 {
			err = parallelRanges(height, renderRows)
		} else {
			err = renderRows(0, height)
		}
		if err != nil {
			pool.releaseNRGBA(result)
			return nil, err
		}
		return result, nil
	}
	renderMultiRows := func(start, end int) error {
		for y := start; y < end; y++ {
			if y&63 == 0 {
				if err := ctx.Err(); err != nil {
					return err
				}
			}
			localY := (float64(y)+0.5)/scale + top
			maskRow := mask.Pix[y*mask.Stride : y*mask.Stride+width]
			dstRow := result.Pix[y*result.Stride : y*result.Stride+4*width]
			for x, cov := range maskRow {
				if cov == 0 {
					continue
				}
				maskAlpha := float64(cov) / 255
				localX := (float64(x)+0.5)/scale + left
				i := 4 * x
				dstPixel := dstRow[i : i+4]
				for _, source := range paints {
					red, green, blue, alpha := source.sample(localX, localY)
					if alpha <= 0 {
						continue
					}
					blendNRGBAMode(dstPixel, red, green, blue, alpha, source.blendMode)
				}
				dstRow[i+3] = paintClampByte(float64(dstRow[i+3]) * maskAlpha * layerOpacity)
			}
		}
		return nil
	}
	var err error
	if width*height >= 64<<10 {
		err = parallelRanges(height, renderMultiRows)
	} else {
		err = renderMultiRows(0, height)
	}
	if err != nil {
		pool.releaseNRGBA(result)
		return nil, err
	}
	return result, nil
}

type fillSource struct {
	kind      string
	blendMode string
	color     color.NRGBA
	ramp      *paintRamp
	alpha     float64
}

func makeFillSource(paint KiwiPaint, node *KiwiNode) (fillSource, error) {
	kind := paint.Type
	if kind == "" {
		kind = "SOLID"
	}
	blendMode := paint.BlendMode
	if blendMode == "" {
		blendMode = "NORMAL"
	}
	if !isSupportedBlendMode(blendMode) {
		return fillSource{}, fmt.Errorf("%w：暂不支持混合模式 %s", ErrGoRenderUnsupported, blendMode)
	}
	opacity := 1.0
	if paint.HasOpacity {
		opacity = paint.Opacity
	}
	if !paintFinite(opacity) || opacity < 0 || opacity > 1 {
		return fillSource{}, errors.New("填充透明度必须在 0 到 1 之间")
	}
	source := fillSource{
		kind:      kind,
		blendMode: blendMode,
		alpha:     opacity,
	}
	switch kind {
	case "SOLID":
		if paint.Color == nil {
			return fillSource{}, errors.New("纯色填充缺少颜色")
		}
		if err := validatePaintColor(*paint.Color); err != nil {
			return fillSource{}, err
		}
		source.color = paintNRGBA(*paint.Color, 255)
		if !paint.HasOpacity {
			source.alpha = paint.Color.A
			if source.alpha > 1 {
				source.alpha /= 255
			}
		}
		return source, nil
	case "GRADIENT_LINEAR", "GRADIENT_RADIAL", "GRADIENT_ANGULAR", "GRADIENT_DIAMOND":
		if node.Size == nil {
			return fillSource{}, errors.New("渐变填充需要有效图层尺寸")
		}
		width, height := node.Size.X, node.Size.Y
		// 线的中心路径在一个轴上为零，以描边中心为该轴的渐变中点。
		if node.Type == "LINE" || node.Type == "VECTOR" {
			weight := node.StrokeWeight
			if !node.HasStrokeWeight && weight == 0 {
				weight = 1
			}
			if width == 0 && height > 0 {
				width = weight
			} else if height == 0 && width > 0 {
				height = weight
			}
		}
		if !isFinitePositive(width) || !isFinitePositive(height) {
			return fillSource{}, errors.New("渐变填充需要有效图层尺寸")
		}
		transform := KiwiMatrix{M00: 1, M11: 1}
		if paint.Transform != nil {
			transform = *paint.Transform
			if !paintMatrixFinite(transform) {
				return fillSource{}, errors.New("渐变变换包含无效数值")
			}
			if math.Abs(transform.M00*transform.M11-transform.M01*transform.M10) < 1e-9 {
				return fillSource{}, errors.New("渐变变换不可逆")
			}
		}
		// Kiwi 的渐变矩阵将归一化图层坐标映射到色标空间。
		if node.Size.X == 0 {
			transform.M02 += transform.M00 / 2
			transform.M12 += transform.M10 / 2
		}
		if node.Size.Y == 0 {
			transform.M02 += transform.M01 / 2
			transform.M12 += transform.M11 / 2
		}
		transform.M00 /= width
		transform.M10 /= width
		transform.M01 /= height
		transform.M11 /= height
		if len(paint.Stops) > 256 {
			return fillSource{}, fmt.Errorf("%w：渐变色标过多", ErrGoRenderUnsupported)
		}
		stops, err := makePaintStops(paint.Stops)
		if err != nil {
			return fillSource{}, err
		}
		source.ramp = &paintRamp{matrix: transform, stops: stops}
		if len(source.ramp.stops) < 2 {
			return fillSource{}, errors.New("渐变至少需要两个色标")
		}
		return source, nil
	default:
		return fillSource{}, fmt.Errorf("%w：暂不支持填充类型 %s", ErrGoRenderUnsupported, kind)
	}
}

func makePaintStops(stops []KiwiColorStop) ([]paintStop, error) {
	result := make([]paintStop, 0, len(stops))
	for _, stop := range stops {
		if !paintFinite(stop.Position) {
			return nil, errors.New("渐变色标位置无效")
		}
		if err := validatePaintColor(stop.Color); err != nil {
			return nil, err
		}
		red, green, blue := normalizeKiwiRGB(stop.Color)
		alpha := stop.Color.A
		if alpha > 1 {
			alpha /= 255
		}
		result = append(result, paintStop{
			position: stop.Position,
			red:      red,
			green:    green,
			blue:     blue,
			alpha:    paintClamp01(alpha),
		})
	}
	sort.SliceStable(result, func(first, second int) bool {
		return result[first].position < result[second].position
	})
	return result, nil
}

func (source fillSource) sample(x, y float64) (float64, float64, float64, float64) {
	if source.kind == "SOLID" {
		return float64(source.color.R), float64(source.color.G), float64(source.color.B), source.alpha
	}
	matrix := source.ramp.matrix
	position := x*matrix.M00 + y*matrix.M01 + matrix.M02
	switch source.kind {
	case "GRADIENT_RADIAL":
		vertical := x*matrix.M10 + y*matrix.M11 + matrix.M12
		position = 2 * math.Hypot(position-0.5, vertical-0.5)
	case "GRADIENT_ANGULAR":
		vertical := x*matrix.M10 + y*matrix.M11 + matrix.M12
		angle := math.Atan2(vertical-0.5, position-0.5)
		if angle < 0 {
			angle += 2 * math.Pi
		}
		position = angle / (2 * math.Pi)
	case "GRADIENT_DIAMOND":
		vertical := x*matrix.M10 + y*matrix.M11 + matrix.M12
		position = 2 * (math.Abs(position-0.5) + math.Abs(vertical-0.5))
	}
	red, green, blue, alpha := interpolateStops(source.ramp.stops, position)
	return red, green, blue, alpha * source.alpha
}

func interpolateStops(stops []paintStop, position float64) (float64, float64, float64, float64) {
	if position <= stops[0].position {
		return stops[0].red, stops[0].green, stops[0].blue, stops[0].alpha
	}
	last := stops[len(stops)-1]
	if position >= last.position {
		return last.red, last.green, last.blue, last.alpha
	}
	for index := 1; index < len(stops); index++ {
		right := stops[index]
		if position > right.position {
			continue
		}
		left := stops[index-1]
		span := right.position - left.position
		if span <= 1e-12 {
			return right.red, right.green, right.blue, right.alpha
		}
		fraction := (position - left.position) / span
		return paintMix(left.red, right.red, fraction),
			paintMix(left.green, right.green, fraction),
			paintMix(left.blue, right.blue, fraction),
			paintMix(left.alpha, right.alpha, fraction)
	}
	return last.red, last.green, last.blue, last.alpha
}

func blendNRGBA(target *image.NRGBA, x, y int, sourceRed, sourceGreen, sourceBlue, sourceAlpha float64) {
	offset := target.PixOffset(x, y)
	destinationAlpha := float64(target.Pix[offset+3]) / 255
	finalAlpha := sourceAlpha + destinationAlpha*(1-sourceAlpha)
	if finalAlpha <= 0 {
		return
	}
	destinationRed := float64(target.Pix[offset])
	destinationGreen := float64(target.Pix[offset+1])
	destinationBlue := float64(target.Pix[offset+2])
	target.Pix[offset] = paintClampByte((sourceRed*sourceAlpha + destinationRed*destinationAlpha*(1-sourceAlpha)) / finalAlpha)
	target.Pix[offset+1] = paintClampByte((sourceGreen*sourceAlpha + destinationGreen*destinationAlpha*(1-sourceAlpha)) / finalAlpha)
	target.Pix[offset+2] = paintClampByte((sourceBlue*sourceAlpha + destinationBlue*destinationAlpha*(1-sourceAlpha)) / finalAlpha)
	target.Pix[offset+3] = paintClampByte(finalAlpha * 255)
}

func paintNRGBA(value KiwiColor, alpha byte) color.NRGBA {
	red, green, blue := normalizeKiwiRGB(value)
	return color.NRGBA{
		R: paintClampByte(red),
		G: paintClampByte(green),
		B: paintClampByte(blue),
		A: alpha,
	}
}

func paintClampByte(value float64) uint8 {
	return uint8(math.Round(paintClamp(value, 0, 255)))
}

func paintClamp01(value float64) float64 {
	return paintClamp(value, 0, 1)
}

func paintClamp(value, minimum, maximum float64) float64 {
	return max(minimum, min(maximum, value))
}

func paintMix(start, end, fraction float64) float64 {
	return start + (end-start)*fraction
}

func paintFinite(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}

func paintMatrixFinite(matrix KiwiMatrix) bool {
	return paintFinite(matrix.M00) && paintFinite(matrix.M01) && paintFinite(matrix.M02) &&
		paintFinite(matrix.M10) && paintFinite(matrix.M11) && paintFinite(matrix.M12)
}

func validatePaintColor(value KiwiColor) error {
	components := []float64{value.R, value.G, value.B, value.A}
	for _, component := range components {
		if !paintFinite(component) || component < 0 || component > 255 {
			return errors.New("颜色分量无效")
		}
	}
	return nil
}
