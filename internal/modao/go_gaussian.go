package modao

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"iter"
	"math"
)

func gaussianInnerShadow(ctx context.Context, target *image.NRGBA, mask *image.Alpha, independentOutline bool, offset image.Point, radius, scale float64, rgb [3]float64, opacity float64, mode string) error {
	bounds := mask.Rect.Inset(-int(math.Ceil(radius + scale)))
	if int64(bounds.Dx())*int64(bounds.Dy()) > effectMaxPixels {
		return fmt.Errorf("%w：内阴影画布面积超出限制", ErrGoRenderUnsupported)
	}
	filtered, err := filterShadowMask(ctx, mask, bounds, radius)
	if err != nil {
		return err
	}
	sx, sy := float64(filtered.Rect.Dx()-2)/float64(bounds.Dx()), float64(filtered.Rect.Dy()-2)/float64(bounds.Dy())
	area := mask.Rect.Intersect(target.Rect)
	for y := area.Min.Y; y < area.Max.Y; y++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		v := (float64(y-offset.Y-bounds.Min.Y)+.5)*sy + .5
		for x := area.Min.X; x < area.Max.X; x++ {
			coverage := mask.AlphaAt(x, y).A
			if coverage == 0 {
				continue
			}
			u := (float64(x-offset.X-bounds.Min.X)+.5)*sx + .5
			shade := float64(255-sampleTexture(filtered, u, v, 3)[3]) / 255 * opacity
			if shade == 0 {
				continue
			}
			if independentOutline {
				blendInnerShadowTarget(target, x, y, rgb, shade*float64(coverage)/255, mode, false)
				continue
			}
			// 普通内阴影只染色，保留原有填充的透明度。
			blendInnerShadowTarget(target, x, y, rgb, shade, mode, true)
		}
	}
	return nil
}

// blurPremultipliedGaussian 使用与 FusionCore/Skia Ganesh 一致的分级降采样 + 1D 分离高斯卷积，
// 对任意半径（含 sigma > 4.0）的非预乘 NRGBA 图像做预乘高斯模糊。
func blurPremultipliedGaussian(ctx context.Context, src *image.NRGBA, sigma float64, mode gaussianMode) (*image.NRGBA, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if sigma <= 1e-6 {
		return cloneEffectImage(src), nil
	}
	bounds := src.Rect
	localRect := bounds.Sub(bounds.Min)
	input := allocRGBA(localRect)
	defer releaseRGBA(input)
	premulNRGBAToRGBA(input, src)
	result := allocNRGBARaw(bounds)
	if err := gaussianOutput(ctx, input, result, bounds, bounds, sigma, mode); err != nil {
		releaseNRGBA(result)
		return nil, err
	}
	return result, nil
}

func sampleAlphaBilinear(mask *image.Alpha, x, y float64) float64 {
	bounds := mask.Rect
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		return 0
	}
	fx := x - float64(bounds.Min.X)
	fy := y - float64(bounds.Min.Y)
	x0f, y0f := math.Floor(fx), math.Floor(fy)
	x0, y0 := int(x0f), int(y0f)
	dx, dy := fx-x0f, fy-y0f
	at := func(px, py int) float64 {
		if px < 0 || py < 0 || px >= w || py >= h {
			return 0
		}
		return float64(mask.Pix[py*mask.Stride+px])
	}
	return (at(x0, y0)*(1-dx)*(1-dy) + at(x0+1, y0)*dx*(1-dy) + at(x0, y0+1)*(1-dx)*dy + at(x0+1, y0+1)*dx*dy) / 255
}

// renderInnerShadowLayer 对齐 FusionCore/Skia 的内阴影离屏合成管线：
// 以完整形状轮廓为遮罩，按 Skia 高斯半径（radius * scale * gaussianSigmaFactor）模糊反相轮廓，
// 并以浮点亚像素偏移采样后按形状覆盖率裁切，输出独立的非预乘 NRGBA 阴影层供目标画布直接按混合模式合成。
func renderInnerShadowLayer(ctx context.Context, shape *image.Alpha, offsetX, offsetY, radius, spread, scale float64, rgb [3]float64, opacity float64) (*image.NRGBA, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if shape == nil || opacity <= 0 {
		return nil, nil
	}
	morphed := shape
	if math.Abs(spread) > 1e-6 {
		var err error
		morphed, err = applyEffectMaskSpread(ctx, shape, -spread)
		if err != nil {
			return nil, err
		}
	}
	out := allocNRGBA(shape.Rect)
	rByte, gByte, bByte := paintClampByte(rgb[0]), paintClampByte(rgb[1]), paintClampByte(rgb[2])
	offX, offY := offsetX*scale, offsetY*scale
	sigma := radius * scale * gaussianSigmaFactor
	if sigma <= 1e-6 {
		for y := shape.Rect.Min.Y; y < shape.Rect.Max.Y; y++ {
			if y&63 == 0 {
				if err := ctx.Err(); err != nil {
					releaseNRGBA(out)
					return nil, err
				}
			}
			di := out.PixOffset(shape.Rect.Min.X, y)
			for x := shape.Rect.Min.X; x < shape.Rect.Max.X; x++ {
				cov := shape.AlphaAt(x, y).A
				if cov > 0 {
					inside := sampleAlphaBilinear(morphed, float64(x)-offX, float64(y)-offY)
					shade := (1 - inside) * opacity * (float64(cov) / 255)
					if a := paintClampByte(shade * 255); a > 0 {
						out.Pix[di], out.Pix[di+1], out.Pix[di+2], out.Pix[di+3] = rByte, gByte, bByte, a
					}
				}
				di += 4
			}
		}
		return out, nil
	}
	pad := int(math.Ceil(radius*scale + scale + math.Abs(spread)))
	bounds := morphed.Rect.Inset(-pad)
	if int64(bounds.Dx())*int64(bounds.Dy()) > effectMaxPixels {
		releaseNRGBA(out)
		return nil, fmt.Errorf("%w：内阴影画布面积超出限制", ErrGoRenderUnsupported)
	}
	filtered, err := filterShadowMask(ctx, morphed, bounds, radius*scale)
	if err != nil {
		releaseNRGBA(out)
		return nil, err
	}
	sx, sy := float64(filtered.Rect.Dx()-2)/float64(bounds.Dx()), float64(filtered.Rect.Dy()-2)/float64(bounds.Dy())
	renderRows := func(start, end int) error {
		for row := start; row < end; row++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			y := shape.Rect.Min.Y + row
			v := (float64(y)-offY-float64(bounds.Min.Y)+.5)*sy + .5
			di := out.PixOffset(shape.Rect.Min.X, y)
			for x := shape.Rect.Min.X; x < shape.Rect.Max.X; x++ {
				cov := shape.AlphaAt(x, y).A
				if cov > 0 {
					u := (float64(x)-offX-float64(bounds.Min.X)+.5)*sx + .5
					shade := float64(255-sampleTexture(filtered, u, v, 3)[3]) / 255 * opacity * (float64(cov) / 255)
					if a := paintClampByte(shade * 255); a > 0 {
						out.Pix[di], out.Pix[di+1], out.Pix[di+2], out.Pix[di+3] = rByte, gByte, bByte, a
					}
				}
				di += 4
			}
		}
		return nil
	}
	if shape.Rect.Dx()*shape.Rect.Dy() >= 64<<10 {
		err = parallelRanges(shape.Rect.Dy(), renderRows)
	} else {
		err = renderRows(0, shape.Rect.Dy())
	}
	if err != nil {
		releaseNRGBA(out)
		return nil, err
	}
	return out, nil
}

// renderDropShadowLayer 对齐 FusionCore/Skia 的外阴影离屏渲染：
// 按 Skia 高斯半径模糊形状蒙版并偏移，非 ShowShadowBehindNode 时使用抗锯齿 (1 - shapeAlpha) 剔除形状内部。
func renderDropShadowLayer(ctx context.Context, shape *image.Alpha, offsetX, offsetY, radius, spread, scale float64, rgb [3]float64, opacity float64, showBehind bool) (*image.NRGBA, int, int, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, 0, err
	}
	if shape == nil || opacity <= 0 {
		return nil, 0, 0, nil
	}
	morphed := shape
	if math.Abs(spread) > 1e-6 {
		var err error
		morphed, err = applyEffectMaskSpread(ctx, shape, spread)
		if err != nil {
			return nil, 0, 0, err
		}
	}
	offX, offY := offsetX*scale, offsetY*scale
	sigma := radius * scale * gaussianSigmaFactor
	pad := int(math.Ceil(radius * scale))
	if sigma <= 1e-6 {
		pad = 1
	}
	shiftPt := image.Pt(int(math.Round(offX)), int(math.Round(offY)))
	shadowRect := morphed.Rect.Inset(-pad).Add(shiftPt)
	if int64(shadowRect.Dx())*int64(shadowRect.Dy()) > effectMaxPixels {
		return nil, 0, 0, fmt.Errorf("%w：阴影画布面积超出限制", ErrGoRenderUnsupported)
	}
	out := allocNRGBA(image.Rect(0, 0, shadowRect.Dx(), shadowRect.Dy()))
	rByte, gByte, bByte := paintClampByte(rgb[0]), paintClampByte(rgb[1]), paintClampByte(rgb[2])

	var filtered *image.RGBA
	var bounds image.Rectangle
	var sx, sy float64
	if sigma > 1e-6 {
		bounds = morphed.Rect.Inset(-pad - int(math.Ceil(scale)))
		if int64(bounds.Dx())*int64(bounds.Dy()) > effectMaxPixels {
			releaseNRGBA(out)
			return nil, 0, 0, fmt.Errorf("%w：阴影画布面积超出限制", ErrGoRenderUnsupported)
		}
		var err error
		filtered, err = filterShadowMask(ctx, morphed, bounds, radius*scale)
		if err != nil {
			releaseNRGBA(out)
			return nil, 0, 0, err
		}
		sx, sy = float64(filtered.Rect.Dx()-2)/float64(bounds.Dx()), float64(filtered.Rect.Dy()-2)/float64(bounds.Dy())
	}

	renderRows := func(start, end int) error {
		for row := start; row < end; row++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			y := shadowRect.Min.Y + row
			di := row * out.Stride
			var v float64
			if filtered != nil {
				v = (float64(y)-offY-float64(bounds.Min.Y)+.5)*sy + .5
			}
			for col := 0; col < shadowRect.Dx(); col++ {
				x := shadowRect.Min.X + col
				var shade float64
				if filtered != nil {
					u := (float64(x)-offX-float64(bounds.Min.X)+.5)*sx + .5
					shade = float64(float32(sampleTexture(filtered, u, v, 3)[3]) * float32(opacity))
				} else {
					shade = sampleAlphaBilinear(morphed, float64(x)-offX, float64(y)-offY) * opacity * 255
				}
				if !showBehind && image.Pt(x, y).In(shape.Rect) {
					cov := shape.AlphaAt(x, y).A
					if cov == 255 {
						di += 4
						continue
					}
					if cov > 0 {
						shade *= float64(255-cov) / 255
					}
				}
				if a := int(math.Ceil(shade - .5)); a > 0 {
					if a > 255 {
						a = 255
					}
					out.Pix[di], out.Pix[di+1], out.Pix[di+2], out.Pix[di+3] = rByte, gByte, bByte, byte(a)
				}
				di += 4
			}
		}
		return nil
	}
	var err error
	if shadowRect.Dx()*shadowRect.Dy() >= 64<<10 {
		err = parallelRanges(shadowRect.Dy(), renderRows)
	} else {
		err = renderRows(0, shadowRect.Dy())
	}
	if err != nil {
		releaseNRGBA(out)
		return nil, 0, 0, err
	}
	return out, shadowRect.Min.X, shadowRect.Min.Y, nil
}

func filterShadowMask(ctx context.Context, mask *image.Alpha, bounds image.Rectangle, radius float64) (*image.RGBA, error) {
	input := allocRGBA(bounds.Sub(bounds.Min))
	defer releaseRGBA(input)
	w := mask.Rect.Dx()
	for y := mask.Rect.Min.Y; y < mask.Rect.Max.Y; y++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		mRow := mask.Pix[mask.PixOffset(mask.Rect.Min.X, y) : mask.PixOffset(mask.Rect.Min.X, y)+w]
		di := input.PixOffset(mask.Rect.Min.X-bounds.Min.X, y-bounds.Min.Y) + 3
		for _, a := range mRow {
			input.Pix[di] = a
			di += 4
		}
	}
	return filterGaussian(ctx, input, radius*gaussianSigmaFactor, gaussianShadow)
}

func drawGaussianShadow(ctx context.Context, target *image.NRGBA, mask *image.Alpha, offset image.Point, radius, scale float64, rgb [3]float64, opacity float64) error {
	pad := int(math.Ceil(radius))
	shadow := mask.Rect.Inset(-pad).Add(offset)
	area := target.Rect.Union(shadow)
	bounds := mask.Rect.Inset(-pad - int(math.Ceil(scale)))
	if int64(area.Dx())*int64(area.Dy()) > effectMaxPixels || int64(bounds.Dx())*int64(bounds.Dy()) > effectMaxPixels {
		return fmt.Errorf("%w：阴影画布面积超出限制", ErrGoRenderUnsupported)
	}
	filtered, err := filterShadowMask(ctx, mask, bounds, radius)
	if err != nil {
		return err
	}
	sx, sy := float64(filtered.Rect.Dx()-2)/float64(bounds.Dx()), float64(filtered.Rect.Dy()-2)/float64(bounds.Dy())
	out := allocNRGBA(area)
	renderRows := func(start, end int) error {
		for row := start; row < end; row++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			y := shadow.Min.Y + row
			v := (float64(y-offset.Y-bounds.Min.Y)+.5)*sy + .5
			di := out.PixOffset(shadow.Min.X, y)
			for x := shadow.Min.X; x < shadow.Max.X; x++ {
				u := (float64(x-offset.X-bounds.Min.X)+.5)*sx + .5
				// 阴影着色阶段以单精度相乘，恰好位于两个透明度等级之间时取较低值。
				coverage := float64(float32(sampleTexture(filtered, u, v, 3)[3]) * float32(opacity))
				a := int(math.Ceil(coverage - .5))
				if a != 0 {
					out.Pix[di+3] = byte(a)
					for c, channel := range rgb {
						premul := min(a, int(math.Round(channel*coverage/255)))
						out.Pix[di+c] = byte((premul*255 + a/2) / a)
					}
				}
				di += 4
			}
		}
		return nil
	}
	if shadow.Dx()*shadow.Dy() >= 64<<10 {
		err = parallelRanges(shadow.Dy(), renderRows)
	} else {
		err = renderRows(0, shadow.Dy())
	}
	if err != nil {
		releaseNRGBA(out)
		return err
	}
	compositePixels(out, target, target.Rect)
	oldPix := target.Pix
	*target = *out
	releasePixelBytes(oldPix)
	return nil
}

type gaussianMode uint8

const (
	gaussianForeground gaussianMode = iota
	gaussianBackground
	gaussianShadow
)

const (
	// FusionCore v3.0.10 在生成滤镜参数时使用的单精度半径换算系数。
	gaussianSigmaFactor = 0.3678796887397766
	gaussianMaxSigma    = 4.0
	filterTileSize      = 512
	filterTilePadding   = 128
)

// 单个大半径模糊在降采样后卷积。多重效果仍按原顺序逐层应用。
func largeForegroundBlur(effects []KiwiEffect, scale float64) bool {
	if len(effects) != 1 {
		return false
	}
	e := effects[0]
	return (!e.HasVisible || e.Visible) && (e.Type == effectForegroundBlur || e.Type == effectLayerBlur) && e.Radius*scale*gaussianSigmaFactor > gaussianMaxSigma
}

// 在父画框内先裁出效果的输入区域。缩小、卷积和放大都按预乘颜色计算，
// 边缘复制裁剪后的末行和末列，避免画框外的图形渗入。
func (scene *kiwiScene) blurForeground(ctx context.Context, src *image.NRGBA, node *KiwiNode, window renderWindow) (*image.NRGBA, error) {
	if err := validateEffectCanvas(src); err != nil {
		return nil, err
	}
	area := src.Rect
	if node.Type == "RECTANGLE" && node.Size != nil && window.offset != (pathPoint{}) {
		// 滤镜覆盖完整几何边界，矩形源像素按中心落点取整。
		area.Max.X = max(area.Max.X, int(math.Ceil(node.Size.X*scene.scale+window.offset.x-1e-4)))
		area.Max.Y = max(area.Max.Y, int(math.Ceil(node.Size.Y*scene.scale+window.offset.y-1e-4)))
		shifted := *src
		shifted.Rect = src.Rect.Add(image.Pt(int(math.Ceil(window.offset.x-.5)), int(math.Ceil(window.offset.y-.5))))
		src = &shifted
	}
	paint, err := scene.blurEllipsePaint(node)
	if err != nil {
		return nil, err
	}
	return scene.blurRegion(ctx, src, area, nil, paint, node, window)
}

func (scene *kiwiScene) blurRegion(ctx context.Context, src *image.NRGBA, sourceRect image.Rectangle, layers []ellipseLayer, paint *fillSource, node *KiwiNode, window renderWindow) (*image.NRGBA, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	scale := scene.scale
	effect := node.Effects[0]
	if err := validateEffectRadius(effect.Radius, scale); err != nil {
		return nil, err
	}
	if err := validateEffectBlurOp(effect.BlurOpType); err != nil {
		return nil, err
	}
	radius := effect.Radius * scale
	bounds := sourceRect.Inset(-int(math.Ceil(radius)))
	if !window.clip.Empty() {
		bounds = bounds.Intersect(window.clip)
		if bounds.Empty() {
			return image.NewNRGBA(image.Rect(0, 0, 1, 1)), nil
		}
	}
	if bounds.Dx()*bounds.Dy() > effectMaxPixels {
		return nil, fmt.Errorf("%w：模糊画布面积超出限制", ErrGoRenderUnsupported)
	}
	result := scene.pool.allocNRGBA(bounds)
	// 导出按 512 像素分块，最后最多 1024 像素合并处理；每边预留 128 像素供滤镜取样。
	canvas := window.canvas
	if canvas.Empty() {
		canvas = bounds
	}
	inputBounds := bounds
	if node.Type == "GROUP" {
		inputBounds = inputBounds.Inset(-int(math.Ceil(scale)))
		if !window.clip.Empty() {
			inputBounds = inputBounds.Intersect(window.clip)
		}
	}
	for tile := range filterTiles(canvas, bounds) {
		region := tile.Inset(-filterTilePadding).Intersect(inputBounds)
		if !region.Overlaps(sourceRect) {
			continue
		}
		if err := blurTile(ctx, src, result, node, paint, layers, scale, sourceRect, region, tile.Intersect(bounds)); err != nil {
			scene.pool.releaseNRGBA(result)
			return nil, err
		}
	}
	return result, nil
}

func filterTiles(canvas, bounds image.Rectangle) iter.Seq[image.Rectangle] {
	return func(yield func(image.Rectangle) bool) {
		for y := canvas.Min.Y; y < canvas.Max.Y; {
			bottom := filterTileEnd(y, canvas.Max.Y)
			for x := canvas.Min.X; x < canvas.Max.X; {
				right := filterTileEnd(x, canvas.Max.X)
				tile := image.Rect(x, y, right, bottom)
				x = right
				if tile.Overlaps(bounds) && !yield(tile) {
					return
				}
			}
			y = bottom
		}
	}
}

// 只比较有效列，子图的行尾可能属于别的图层。
func emptyBackdropMask(mask *image.Alpha) bool {
	if mask.Rect.Empty() {
		return true
	}
	for y := range mask.Rect.Dy() {
		row := mask.Pix[y*mask.Stride:][:mask.Rect.Dx()]
		if row[0] != 0 || !bytes.Equal(row[1:], row[:len(row)-1]) {
			return false
		}
	}
	return true
}

func gaussianBackdrop(ctx context.Context, dst *image.NRGBA, mask *image.Alpha, canvas image.Rectangle, sigma float64) error {
	if err := ctx.Err(); err != nil || emptyBackdropMask(mask) {
		return err
	}
	region := mask.Rect
	if !region.In(dst.Rect) {
		return fmt.Errorf("背景遮罩超出画布")
	}
	local := *dst.SubImage(region).(*image.NRGBA)
	local.Rect = region.Sub(region.Min)
	localMask := *mask
	localMask.Rect = local.Rect
	// 整区使用同一个降采样网格，避免相邻分块独立舍入尺寸时出现接缝。
	// 限制额外工作缓冲的峰值，跨画布边界时保留原有裁剪语义。
	if region.In(canvas) && region.Dx()*region.Dy() <= 4<<20 {
		return applyGaussianBackdrop(ctx, &local, &localMask, sigma, 0)
	}
	// 大画布所有分块都读取原始背景，最后再统一合成。
	blurred := allocNRGBA(region)
	defer releaseNRGBA(blurred)
	var tiles []image.Rectangle
	for tile := range filterTiles(canvas, region) {
		tiles = append(tiles, tile)
	}
	err := parallelRanges(len(tiles), func(start, end int) error {
		for _, tile := range tiles[start:end] {
			if err := ctx.Err(); err != nil {
				return err
			}
			bounds := tile.Inset(-filterTilePadding).Intersect(region)
			source := dst.SubImage(bounds).(*image.NRGBA)
			if gpuGaussianPixels(source.Pix, source.Stride, true, blurred, bounds, tile.Intersect(region), sigma, gaussianBackground) {
				continue
			}
			input := allocRGBA(bounds.Sub(bounds.Min))
			premulNRGBAToRGBA(input, source)
			gErr := gaussianOutput(ctx, input, blurred, bounds, tile.Intersect(region), sigma, gaussianBackground)
			releaseRGBA(input)
			if gErr != nil {
				return gErr
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	blurred.Rect = local.Rect
	return compositeBackdrop(ctx, &local, blurred, &localMask)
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

// 先把角度折叠进 [0, π/2]，再以最接近的 1/64 弧度为展开点。
// 表中的余量用于还原单精度正弦值，避免大倍数抖动将末位误差放大到整级。
var blurSineTable = func() []byte {
	table := make([]byte, 0, 102*16)
	for i := range 102 {
		s, c := math.Sincos(float64(i) / 64)
		for _, v := range []float64{s, c, s - float64(float32(s)), c - float64(float32(c))} {
			table = binary.LittleEndian.AppendUint32(table, math.Float32bits(float32(v)))
		}
	}
	return table
}()

// 在 GPU 上直接生成带透明留白的预乘椭圆。像素位置用图层坐标，
// 覆盖率导数和抖动用滤镜块的局部坐标，与 blurEllipsePixel 一致。
func ellipseBlurInput(node *KiwiNode, paint *fillSource, scale float64, source, bounds image.Rectangle) (pixelParams, []byte) {
	p := pixelParams{op: pixelBlurEllipse, flags: pixelDiscard, width: int32(bounds.Dx()), height: int32(bounds.Dy())}
	p.x = [4]float32{float32(node.Size.X * scale / 2), float32(node.Size.Y * scale / 2), float32(bounds.Min.X), float32(bounds.Min.Y)}
	p.corners = [4]float32{float32(source.Min.X), float32(source.Min.Y), float32(source.Max.X), float32(source.Max.Y)}
	if paint.kind == "SOLID" {
		alpha := int(math.Round(paint.alpha * 255))
		c := paint.color
		c.R = byte(div255Round(int(c.R) * alpha))
		c.G = byte(div255Round(int(c.G) * alpha))
		c.B = byte(div255Round(int(c.B) * alpha))
		c.A = byte(alpha)
		p.color = packedColor(c)
		return p, make([]byte, 4)
	}
	m := paint.ramp.matrix
	p.y = [4]float32{float32(m.M00 / scale), float32(m.M01 / scale), float32(m.M02 + 1e-5), float32(math.Round(float64(float32(paint.alpha) * 255)))}
	p.srcWidth = int32(len(paint.ramp.stops))
	return p, append(packGradientStops(paint.ramp.stops), blurSineTable...)
}

func gpuBlurEllipse(result *image.NRGBA, node *KiwiNode, paint *fillSource, scale, sigma float64, source, bounds, output image.Rectangle) bool {
	gpu := activeGoGPU()
	// Metal setBytes 的内联参数包含色标和正弦表，总长度上限为 4 KiB。
	if gpu == nil || (paint.ramp != nil && 20*len(paint.ramp.stops)+len(blurSineTable) > 4096) {
		return false
	}
	p, stops := ellipseBlurInput(node, paint, scale, source, bounds)
	params := makeGoGPUGaussianParams(bounds.Dx(), bounds.Dy(), sigma, gaussianForeground)
	params.ellipse = &p
	offset := output.Min.Sub(bounds.Min)
	start := result.PixOffset(output.Min.X, output.Min.Y)
	return gpu.GaussianOutput(stops, len(stops), bounds.Dx(), bounds.Dy(), params, result.Pix[start:], result.Stride, offset.X, offset.Y, output.Dx(), output.Dy()) == nil
}

func blurTile(ctx context.Context, src, result *image.NRGBA, node *KiwiNode, paint *fillSource, layers []ellipseLayer, scale float64, sourceRect, bounds, output image.Rectangle) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sigma := node.Effects[0].Radius * scale * gaussianSigmaFactor
	if paint != nil && len(layers) == 0 && gpuBlurEllipse(result, node, paint, scale, sigma, sourceRect, bounds, output) {
		return ctx.Err()
	}
	if src != nil && paint == nil && len(layers) == 0 && bounds.In(src.Rect) {
		part := src.SubImage(bounds).(*image.NRGBA)
		if gpuGaussianPixels(part.Pix, part.Stride, true, result, bounds, output, sigma, gaussianForeground) {
			return nil
		}
	}
	input := allocRGBA(bounds.Sub(bounds.Min))
	defer releaseRGBA(input)
	for _, layer := range layers {
		if err := layer.draw(ctx, input, bounds); err != nil {
			return err
		}
	}
	var visible image.Rectangle
	if paint != nil {
		visible = bounds.Intersect(sourceRect)
	} else if src != nil {
		visible = bounds.Intersect(src.Rect)
	}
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
	return gaussianOutput(ctx, input, result, bounds, output, sigma, gaussianForeground)
}

func gaussianOutput(ctx context.Context, input *image.RGBA, result *image.NRGBA, bounds, output image.Rectangle, sigma float64, mode gaussianMode) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if gpuGaussianOutput(input, result, bounds, output, sigma, mode) {
		return nil
	}
	filtered, err := filterGaussian(ctx, input, sigma, mode)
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
			storePremultiplied(result, x, y, pixel)
		}
	}
	return nil
}

func storePremultiplied(result *image.NRGBA, x, y int, pixel [4]byte) {
	alpha := int(pixel[3])
	i := result.PixOffset(x, y)
	if alpha == 255 {
		copy(result.Pix[i:i+4], pixel[:])
		return
	}
	if alpha == 0 {
		clear(result.Pix[i : i+4])
		return
	}
	for c := range 3 {
		result.Pix[i+c] = byte(min(255, (int(pixel[c])*255+alpha/2)/alpha))
	}
	result.Pix[i+3] = pixel[3]
}

func filterGaussian(ctx context.Context, input *image.RGBA, sigma float64, mode gaussianMode) (*image.RGBA, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if out, ok := gpuFilterGaussian(input, sigma, mode); ok {
		return out, nil
	}
	return filterGaussianCPU(ctx, input, sigma, mode)
}

func filterGaussianCPU(ctx context.Context, input *image.RGBA, sigma float64, mode gaussianMode) (*image.RGBA, error) {
	bounds := input.Rect
	width, height := bounds.Dx(), bounds.Dy()
	shrink := min(1.0, gaussianMaxSigma/sigma)
	smallW := max(1, int(float64(width)*shrink))
	smallH := max(1, int(float64(height)*shrink))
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
	horizontal, err := gaussianAxis(ctx, small, min(gaussianMaxSigma, sigma*xScale), true, mode)
	if err != nil {
		return nil, err
	}
	return gaussianAxis(ctx, horizontal, min(gaussianMaxSigma, sigma*yScale), false, mode)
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
	return paint.gradientAt(px/scale, py/scale).pixel(gradientNoise(x-origin.X, y-origin.Y), coverage)
}

type gradientColor struct {
	level, weight [4]float64
	alpha         float64
}

func (paint *fillSource) gradientAt(x, y float64) gradientColor {
	m := paint.ramp.matrix
	position := x*m.M00 + y*m.M01 + m.M02 + 1e-5
	r, g, b, a := interpolateStops(paint.ramp.stops, position)
	shade := gradientColor{alpha: math.Round(float64(float32(paint.alpha) * 255))}
	for c, v := range [4]float64{r, g, b, 255} {
		level := a * v / 255
		perceptual := math.Pow(level, 1/2.2)
		shade.level[c] = level
		shade.weight[c] = 0.5 + 2*perceptual*(1-perceptual)
	}
	return shade
}

func (shade *gradientColor) channel(c int, dither float64) float64 {
	level := shade.level[c]
	shift := dither*shade.weight[c] + level - 0.5
	if c == 3 {
		shift += 255 * 1e-5
	}
	return paintClamp01(level + shift/255)
}

func (shade gradientColor) blendOpaque(dst []byte, dither, coverage float64) {
	// 保留着色器对 alpha 的微小偏置，直到预乘颜色与背景完成混合。
	strength := shade.alpha * coverage
	back := 1 - shade.channel(3, dither)*strength/255
	for c := range 3 {
		dst[c] = paintClampByte(float64(dst[c])*back + shade.channel(c, dither)*strength)
	}
}

func (shade gradientColor) pixel(dither, coverage float64) [4]byte {
	var result [4]byte
	alpha := shade.alpha * coverage
	for c := range shade.level {
		result[c] = byte(math.Round(shade.channel(c, dither) * alpha))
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
	return sampleTexture(src, x, y, 0)
}

func sampleTexture(src *image.RGBA, x, y float64, firstChannel int) [4]byte {
	x = max(0, min(x, float64(src.Rect.Dx()-1)))
	y = max(0, min(y, float64(src.Rect.Dy()-1)))
	x0, y0 := int(x), int(y)
	x1, y1 := min(x0+1, src.Rect.Dx()-1), min(y0+1, src.Rect.Dy()-1)
	// 纹理坐标的小数部分使用 8 位定点，双线性滤波保留 4 位小数再写入八位通道。
	u, v := int((x-float64(x0))*256+.5), int((y-float64(y0))*256+.5)
	i, j := y0*src.Stride, y1*src.Stride
	var out [4]byte
	for c := firstChannel; c < 4; c++ {
		top := int(src.Pix[i+x0*4+c])*(256-u) + int(src.Pix[i+x1*4+c])*u
		bottom := int(src.Pix[j+x0*4+c])*(256-u) + int(src.Pix[j+x1*4+c])*u
		value := (top*(256-v) + bottom*v + 2048) >> 12
		// 正好位于两个整数之间时，纹理回写向通道中点取整。
		if value > 2040 {
			value--
		}
		out[c] = byte((value + 8) >> 4)
	}
	return out
}

func blurResize(src *image.RGBA, width, height int, border *image.RGBA) *image.RGBA {
	pad := 0
	if border != nil {
		pad = 1
	}
	result := image.NewRGBA(image.Rect(0, 0, width+2*pad, height+2*pad))
	// 精确二分时采样中心固定在四个相邻像素之间，直接在预乘整数通道上求均值。
	if pad == 0 && src.Rect.Dx() == 2*width && src.Rect.Dy() == 2*height {
		for y := range height {
			top := src.Pix[2*y*src.Stride:][:width*8]
			bottom := src.Pix[(2*y+1)*src.Stride:][:width*8]
			row := result.Pix[y*result.Stride:][:width*4]
			for x := range width {
				for c := range 4 {
					i := 8*x + c
					sum := int(top[i]) + int(top[i+4]) + int(bottom[i]) + int(bottom[i+4])
					row[4*x+c] = averageFour(sum)
				}
			}
		}
		return result
	}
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

func averageFour(sum int) byte {
	// 纹理采样在恰好半格时向 127.5 收敛。
	if sum > 510 {
		return byte((sum + 1) / 4)
	}
	return byte((sum + 2) / 4)
}

func gaussianAxis(ctx context.Context, src *image.RGBA, sigma float64, horizontal bool, mode gaussianMode) (*image.RGBA, error) {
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
	// 奇数半径的核将中心权重均分给左右两次采样，保持两侧采样位置对称。
	for distance := radius; distance > 0; distance -= 2 {
		outer, inner := weights[radius-distance], weights[radius-distance+1]
		if distance == 1 {
			inner *= .5
		}
		weight := outer + inner
		taps = append(taps, tap{-distance, math.Round(inner/weight*256) / 256, weight})
	}
	leftCount := len(taps)
	if radius%2 == 0 {
		taps = append(taps, tap{0, 0, weights[radius]})
	}
	for i := leftCount - 1; i >= 0; i-- {
		t := taps[i]
		taps = append(taps, tap{-t.offset - 1, 1 - t.fraction, t.weight})
	}
	result := image.NewRGBA(src.Rect)
	width, height := src.Rect.Dx(), src.Rect.Dy()
	length, stride := width, 4
	if !horizontal {
		length, stride = height, src.Stride
	}
	// 背景采样在有效纹理边界镜像，前景采样复制最外一圈颜色。
	indices := make([]int, length+2*radius+1)
	for i := range indices {
		index := i - radius
		if mode == gaussianBackground {
			span := length - 2
			p := (index - 1) % (span * 2)
			if p < 0 {
				p += span * 2
			}
			index = 1 + min(p, span*2-1-p)
		}
		indices[i] = max(0, min(length-1, index)) * stride
	}
	firstChannel := 0
	if mode == gaussianShadow {
		firstChannel = 3
	}
	for y := range height {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for x := range width {
			var values [4]float64
			base, pos := y*src.Stride, x+radius
			if !horizontal {
				base, pos = x*4, y+radius
			}
			for _, tap := range taps {
				i, j := base+indices[pos+tap.offset], base+indices[pos+tap.offset+1]
				for c := firstChannel; c < 4; c++ {
					p := paintMix(float64(src.Pix[i+c]), float64(src.Pix[j+c]), tap.fraction)
					values[c] += math.Round(p*16) / 16 * tap.weight
				}
			}
			for c := firstChannel; c < 4; c++ {
				result.Pix[y*result.Stride+4*x+c] = byte(math.Round(values[c] / sum))
			}
		}
	}
	return result, nil
}
