package modao

import (
	"context"
	"fmt"
	"image"
	"image/draw"
	"math"
)

func drawGaussianShadow(ctx context.Context, target *image.NRGBA, mask *image.Alpha, offset image.Point, radius, scale float64, rgb [3]float64, opacity float64) error {
	pad := int(math.Ceil(radius))
	shadow := mask.Rect.Inset(-pad).Add(offset)
	area := target.Rect.Union(shadow)
	bounds := mask.Rect.Inset(-pad - int(math.Ceil(scale)))
	if int64(area.Dx())*int64(area.Dy()) > effectMaxPixels || int64(bounds.Dx())*int64(bounds.Dy()) > effectMaxPixels {
		return fmt.Errorf("%w：阴影画布面积超出限制", ErrGoRenderUnsupported)
	}
	input := image.NewRGBA(bounds.Sub(bounds.Min))
	for y := mask.Rect.Min.Y; y < mask.Rect.Max.Y; y++ {
		for x := mask.Rect.Min.X; x < mask.Rect.Max.X; x++ {
			input.Pix[input.PixOffset(x-bounds.Min.X, y-bounds.Min.Y)+3] = mask.AlphaAt(x, y).A
		}
	}
	filtered, err := filterGaussian(ctx, input, radius/math.E)
	if err != nil {
		return err
	}
	sx, sy := float64(filtered.Rect.Dx()-2)/float64(bounds.Dx()), float64(filtered.Rect.Dy()-2)/float64(bounds.Dy())
	out := image.NewNRGBA(area)
	for y := shadow.Min.Y; y < shadow.Max.Y; y++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		for x := shadow.Min.X; x < shadow.Max.X; x++ {
			u := (float64(x-offset.X-bounds.Min.X)+.5)*sx + .5
			v := (float64(y-offset.Y-bounds.Min.Y)+.5)*sy + .5
			coverage := float64(blurSample(filtered, u, v)[3]) * opacity
			a := int(math.Round(coverage))
			if a == 0 {
				continue
			}
			i := out.PixOffset(x, y)
			out.Pix[i+3] = byte(a)
			for c, channel := range rgb {
				premul := int(math.Round(channel * coverage / 255))
				out.Pix[i+c] = byte((premul*255 + a/2) / a)
			}
		}
	}
	draw.Draw(out, target.Rect, target, target.Rect.Min, draw.Over)
	*target = *out
	return nil
}

const (
	gaussianMaxSigma  = 4.0
	filterTileSize    = 512
	filterTilePadding = 128
)

// 单个大半径模糊在降采样后卷积。多重效果仍按原顺序逐层应用。
func largeForegroundBlur(effects []KiwiEffect, scale float64) bool {
	if len(effects) != 1 {
		return false
	}
	e := effects[0]
	return (e.Type == effectForegroundBlur || e.Type == effectLayerBlur) && e.Radius*scale/math.E > gaussianMaxSigma
}

// 在父画框内先裁出效果的输入区域。缩小、卷积和放大都按预乘颜色计算，
// 边缘复制裁剪后的末行和末列，避免画框外的图形渗入。
func (scene *kiwiScene) blurForeground(ctx context.Context, src *image.NRGBA, node *KiwiNode, window renderWindow) (*image.NRGBA, error) {
	scale := scene.scale
	effect := node.Effects[0]
	if err := validateEffectRadius(effect.Radius, scale); err != nil {
		return nil, err
	}
	if err := validateEffectBlurOp(effect.BlurOpType); err != nil {
		return nil, err
	}
	if err := validateEffectCanvas(src); err != nil {
		return nil, err
	}
	radius := effect.Radius * scale
	bounds := src.Rect.Inset(-int(math.Ceil(radius)))
	if !window.clip.Empty() {
		bounds = bounds.Intersect(window.clip)
		if bounds.Empty() {
			return image.NewNRGBA(image.Rect(0, 0, 1, 1)), nil
		}
	}
	if bounds.Dx()*bounds.Dy() > effectMaxPixels {
		return nil, fmt.Errorf("%w：模糊画布面积超出限制", ErrGoRenderUnsupported)
	}
	paint, err := scene.blurEllipsePaint(node)
	if err != nil {
		return nil, err
	}
	result := image.NewNRGBA(bounds)
	// 导出按 512 像素分块，最后最多 1024 像素合并处理；每边预留 128 像素供滤镜取样。
	canvas := window.canvas
	if canvas.Empty() {
		canvas = bounds
	}
	for y := canvas.Min.Y; y < canvas.Max.Y; {
		bottom := filterTileEnd(y, canvas.Max.Y)
		for x := canvas.Min.X; x < canvas.Max.X; {
			right := filterTileEnd(x, canvas.Max.X)
			tile := image.Rect(x, y, right, bottom)
			x = right
			output := tile.Intersect(bounds)
			if output.Empty() {
				continue
			}
			inputBounds := bounds
			if node.Type == "GROUP" {
				inputBounds = inputBounds.Inset(-int(math.Ceil(scale)))
				if !window.clip.Empty() {
					inputBounds = inputBounds.Intersect(window.clip)
				}
			}
			region := tile.Inset(-filterTilePadding).Intersect(inputBounds)
			if !region.Overlaps(src.Rect) {
				continue
			}
			if err := blurTile(ctx, src, result, node, paint, scale, region, output); err != nil {
				return nil, err
			}
		}
		y = bottom
	}
	return result, nil
}

func filterTileEnd(start, end int) int {
	if end-start <= 2*filterTileSize {
		return end
	}
	return start + filterTileSize
}

// 只有无子层、无自定义轮廓的椭圆可直接计算预乘填充，避免先将渐变透明度舍入成八位。
func (scene *kiwiScene) blurEllipsePaint(node *KiwiNode) (*fillSource, error) {
	if node.Type != "ELLIPSE" || node.Size == nil || len(node.FillGeometry) > 0 || hasVisibleStroke(node) || len(node.FillPaints) != 1 || len(scene.doc.Children[node.ID()]) > 0 {
		return nil, nil
	}
	p := node.FillPaints[0]
	if (p.HasVisible && !p.Visible) || (p.Type != "SOLID" && p.Type != "GRADIENT_LINEAR") {
		return nil, nil
	}
	source, err := makeFillSource(p, node)
	if err != nil {
		return nil, err
	}
	if source.ramp != nil {
		for i, stop := range source.ramp.stops {
			source.ramp.stops[i].alpha = math.Round(stop.alpha*255) / 255
		}
	}
	return &source, nil
}

func blurTile(ctx context.Context, src, result *image.NRGBA, node *KiwiNode, paint *fillSource, scale float64, bounds, output image.Rectangle) error {
	input := image.NewRGBA(bounds.Sub(bounds.Min))
	visible := bounds.Intersect(src.Rect)
	for y := visible.Min.Y; y < visible.Max.Y; y++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		for x := visible.Min.X; x < visible.Max.X; x++ {
			j := input.PixOffset(x-bounds.Min.X, y-bounds.Min.Y)
			if paint != nil {
				pixel := blurEllipsePixel(node, paint, x, y, bounds.Min, scale)
				copy(input.Pix[j:j+4], pixel[:])
				continue
			}
			i := src.PixOffset(x, y)
			alpha := int(src.Pix[i+3])
			for c := range 3 {
				input.Pix[j+c] = byte((int(src.Pix[i+c])*alpha + 127) / 255)
			}
			input.Pix[j+3] = byte(alpha)
		}
	}
	filtered, err := filterGaussian(ctx, input, node.Effects[0].Radius*scale/math.E)
	if err != nil {
		return err
	}
	xScale, yScale := float64(filtered.Rect.Dx()-2)/float64(bounds.Dx()), float64(filtered.Rect.Dy()-2)/float64(bounds.Dy())
	for y := output.Min.Y; y < output.Max.Y; y++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		for x := output.Min.X; x < output.Max.X; x++ {
			pixel := blurSample(filtered, (float64(x-bounds.Min.X)+0.5)*xScale+0.5, (float64(y-bounds.Min.Y)+0.5)*yScale+0.5)
			alpha := int(pixel[3])
			if alpha == 0 {
				continue
			}
			i := result.PixOffset(x, y)
			for c := range 3 {
				result.Pix[i+c] = byte(min(255, (int(pixel[c])*255+alpha/2)/alpha))
			}
			result.Pix[i+3] = pixel[3]
		}
	}
	return nil
}

func filterGaussian(ctx context.Context, input *image.RGBA, sigma float64) (*image.RGBA, error) {
	bounds := input.Rect
	width, height := bounds.Dx(), bounds.Dy()
	smallW := max(1, int(float64(width)*gaussianMaxSigma/sigma))
	smallH := max(1, int(float64(height)*gaussianMaxSigma/sigma))
	current := input
	for current.Rect.Dx() > 2*smallW || current.Rect.Dy() > 2*smallH {
		w, h := max(smallW, (current.Rect.Dx()+1)/2), max(smallH, (current.Rect.Dy()+1)/2)
		current = blurResize(current, w, h, nil)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	small := blurResize(current, smallW, smallH, input)
	xScale, yScale := float64(smallW)/float64(width), float64(smallH)/float64(height)
	horizontal, err := gaussianAxis(ctx, small, min(gaussianMaxSigma, sigma*xScale), true)
	if err != nil {
		return nil, err
	}
	return gaussianAxis(ctx, horizontal, min(gaussianMaxSigma, sigma*yScale), false)
}

func ellipseCoverage(rx, ry float64, x, y int, origin image.Point) float64 {
	dx, dy := float64(x)+0.5-rx, float64(y)+0.5-ry
	if rx == ry {
		return paintClamp01(rx + 0.5 - math.Hypot(dx, dy))
	}
	// 二次曲线在相邻 2×2 像素上的屏幕导数给出一个像素的过渡宽度。
	f := dx*dx/(rx*rx) + dy*dy/(ry*ry) - 1
	dfx := 2 * (dx + 0.5 - float64((x-origin.X)&1)) / (rx * rx)
	dfy := 2 * (dy + 0.5 - float64((y-origin.Y)&1)) / (ry * ry)
	return paintClamp01(0.5 - f/max(1e-12, math.Abs(dfx)+math.Abs(dfy)))
}

func blurEllipsePixel(node *KiwiNode, paint *fillSource, x, y int, origin image.Point, scale float64) [4]byte {
	px, py := float64(x)+0.5, float64(y)+0.5
	coverage := ellipseCoverage(node.Size.X*scale/2, node.Size.Y*scale/2, x, y, origin)
	if coverage == 0 {
		return [4]byte{}
	}
	if paint.kind == "SOLID" {
		a := math.Round(paint.alpha * 255)
		var result [4]byte
		for c, v := range [4]byte{paint.color.R, paint.color.G, paint.color.B, 255} {
			result[c] = byte(math.Round(math.Round(float64(v)*a/255) * coverage))
		}
		return result
	}
	return paint.gradientPixel(px/scale, py/scale, gradientNoise(x-origin.X, y-origin.Y), coverage)
}

func (paint *fillSource) gradientPixel(x, y, dither, coverage float64) [4]byte {
	m := paint.ramp.matrix
	position := x*m.M00 + y*m.M01 + m.M02 + 1e-5
	r, g, b, a := interpolateStops(paint.ramp.stops, position)
	alpha := math.Round(float64(float32(paint.alpha)*255)) * coverage
	var result [4]byte
	for c, v := range [4]float64{r, g, b, 255} {
		level := a * v / 255
		perceptual := math.Pow(level, 1/2.2)
		shift := dither*(0.5+2*perceptual*(1-perceptual)) + level - 0.5
		if c == 3 {
			shift += 255 * 1e-5
		}
		result[c] = byte(math.Round(paintClamp01(level+shift/255) * alpha))
	}
	return result
}

// 渐变在模糊前量化。按纹理局部坐标生成可重复的抖动，防止低透明度色阶断层。
func gradientNoise(x, y int) float64 {
	u, v := float32(x)+0.5, float32(y)+0.5
	phase := float32(float64(v)*float64(float32(78.233)) + float64(float32(u*12.9898)))
	turns := math.Floor(float64(phase / float32(math.Pi)))
	angle := float32(float64(phase) - turns*float64(float32(math.Pi)))
	value := float32(math.Sin(float64(angle))) * 43758.5469
	return 0.5 - (float64(value) - math.Floor(float64(value)))
}

func blurSample(src *image.RGBA, x, y float64) [4]byte {
	x = max(0, min(x, float64(src.Rect.Dx()-1)))
	y = max(0, min(y, float64(src.Rect.Dy()-1)))
	x0, y0 := int(x), int(y)
	x1, y1 := min(x0+1, src.Rect.Dx()-1), min(y0+1, src.Rect.Dy()-1)
	// 纹理坐标的小数部分使用 8 位定点，双线性滤波保留 4 位小数再写入八位通道。
	u, v := math.Round((x-float64(x0))*256)/256, math.Round((y-float64(y0))*256)/256
	var out [4]byte
	for c := range out {
		top := paintMix(float64(src.Pix[y0*src.Stride+x0*4+c]), float64(src.Pix[y0*src.Stride+x1*4+c]), u)
		bottom := paintMix(float64(src.Pix[y1*src.Stride+x0*4+c]), float64(src.Pix[y1*src.Stride+x1*4+c]), u)
		value := math.Round(paintMix(top, bottom, v)*16) / 16
		// 正好位于两个整数之间时，纹理回写向通道中点取整。
		if value > 127.5 {
			out[c] = byte(math.Ceil(value - 0.5))
		} else {
			out[c] = byte(math.Round(value))
		}
	}
	return out
}

func blurResize(src *image.RGBA, width, height int, border *image.RGBA) *image.RGBA {
	pad := 0
	if border != nil {
		pad = 1
	}
	result := image.NewRGBA(image.Rect(0, 0, width+2*pad, height+2*pad))
	for y := -pad; y < height+pad; y++ {
		for x := -pad; x < width+pad; x++ {
			input := src
			if x < 0 || x >= width || y < 0 || y >= height {
				input = border
			}
			u := (float64(x)+0.5)*float64(input.Rect.Dx())/float64(width) - 0.5
			v := (float64(y)+0.5)*float64(input.Rect.Dy())/float64(height) - 0.5
			pixel := blurSample(input, u, v)
			i := result.PixOffset(x+pad, y+pad)
			copy(result.Pix[i:i+4], pixel[:])
		}
	}
	return result
}

func gaussianAxis(ctx context.Context, src *image.RGBA, sigma float64, horizontal bool) (*image.RGBA, error) {
	radius := int(math.Ceil(3 * sigma))
	weights := make([]float64, 2*radius+1)
	var sum float64
	for i := range weights {
		d := float64(i-radius) / sigma
		weights[i] = math.Exp(-0.5 * d * d)
		sum += weights[i]
	}
	// 将相邻两个卷积核权重合成一次线性采样，保留纹理采样的定点精度。
	type tap struct {
		offset           int
		fraction, weight float64
	}
	var taps []tap
	for k := 0; k < len(weights); {
		if k == radius || k == len(weights)-1 || (k == 0 && radius%2 != 0) {
			taps = append(taps, tap{k - radius, 0, weights[k]})
			k++
			continue
		}
		weight := weights[k] + weights[k+1]
		taps = append(taps, tap{k - radius, math.Round(weights[k+1]/weight*256) / 256, weight})
		k += 2
	}
	result := image.NewRGBA(src.Rect)
	width, height := src.Rect.Dx(), src.Rect.Dy()
	for y := range height {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for x := range width {
			var values [4]float64
			for _, tap := range taps {
				var i, j int
				if horizontal {
					i = src.PixOffset(max(0, min(width-1, x+tap.offset)), y)
					j = src.PixOffset(max(0, min(width-1, x+tap.offset+1)), y)
				} else {
					i = src.PixOffset(x, max(0, min(height-1, y+tap.offset)))
					j = src.PixOffset(x, max(0, min(height-1, y+tap.offset+1)))
				}
				for c := range values {
					p := paintMix(float64(src.Pix[i+c]), float64(src.Pix[j+c]), tap.fraction)
					values[c] += math.Round(p*16) / 16 * tap.weight
				}
			}
			for c, v := range values {
				result.Pix[y*result.Stride+4*x+c] = byte(math.Round(v / sum))
			}
		}
	}
	return result, nil
}
