package modao

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"
)

const (
	effectMaxRadius       = 1024
	effectMaxPixels       = 16_777_216
	effectBlurPasses      = 3
	effectColorTolerance  = 1.0 / 255.0
	effectLumaRed         = 0.213
	effectLumaGreen       = 0.715
	effectLumaBlue        = 0.072
	effectDropShadow      = "DROP_SHADOW"
	effectGlass           = "GLASS"
	effectInnerShadow     = "INNER_SHADOW"
	effectForegroundBlur  = "FOREGROUND_BLUR"
	effectLayerBlur       = "LAYER_BLUR"
	effectBackdropBlur    = "BACKGROUND_BLUR"
	effectSaturation      = "SATURATION"
	effectNormalBlur      = "NORMAL"
	effectProgressiveBlur = "PROGRESSIVE"
)

func applyGoEffects(ctx context.Context, img *image.NRGBA, effects []KiwiEffect, scale float64) (*image.NRGBA, error) {
	return applyGoEffectsShape(ctx, img, effects, scale, nil)
}

// applyGoEffectsShape 在已知几何轮廓时用完整形状覆盖率作为内阴影遮罩，
// 避免半透明填充降低轮廓 Alpha 后把整块内阴影染到内部。
func applyGoEffectsShape(ctx context.Context, img *image.NRGBA, effects []KiwiEffect, scale float64, shape *image.Alpha) (*image.NRGBA, error) {
	if ctx == nil {
		return nil, errors.New("缺少渲染上下文")
	}
	if img == nil {
		return nil, errors.New("缺少前景像素")
	}
	if err := validateEffectCanvas(img); err != nil {
		return nil, err
	}
	if !effectFinite(scale) || scale <= 0 || scale > 1024 {
		return nil, errors.New("渲染倍率必须是有限正数")
	}
	result := cloneEffectImage(img)
	for index, effect := range effects {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if effect.HasVisible && !effect.Visible {
			continue
		}
		switch effect.Type {
		case effectDropShadow, effectInnerShadow:
			if err := applyEffectShadow(ctx, result, effect, scale, nil, shape); err != nil {
				return nil, fmt.Errorf("效果 %d：%w", index, err)
			}
		case effectGlass:
			// GLASS 是背景液体玻璃效果，统一在合成阶段读取父画布背景后处理。
		case effectForegroundBlur, effectLayerBlur:
			if err := validateEffectRadius(effect.Radius, scale); err != nil {
				return nil, fmt.Errorf("效果 %d：%w", index, err)
			}
			if err := validateEffectBlurOp(effect.BlurOpType); err != nil {
				return nil, fmt.Errorf("效果 %d：%w", index, err)
			}
			sigma := effectRadiusSigma(effect.Radius, scale)
			blurred, err := blurEffectLayer(ctx, result, sigma)
			if err != nil {
				return nil, fmt.Errorf("效果 %d：%w", index, err)
			}
			result = blurred
		case effectBackdropBlur:
			continue
		case effectSaturation:
			saturation := normalizedEffectSaturation(effect.Saturation)
			if !effectFinite(saturation) || saturation < -1 {
				return nil, fmt.Errorf("效果 %d：饱和度调整无效", index)
			}
			if err := adjustForegroundSaturation(ctx, result, saturation); err != nil {
				return nil, fmt.Errorf("效果 %d：%w", index, err)
			}
		default:
			return nil, fmt.Errorf("%w：效果 %s", ErrGoRenderUnsupported, effect.Type)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

func applyGoBackdrop(ctx context.Context, dst *image.NRGBA, mask *image.Alpha, effects []KiwiEffect, scale float64) error {
	if ctx == nil {
		return errors.New("缺少渲染上下文")
	}
	if dst == nil || mask == nil {
		return errors.New("缺少背景像素或遮罩")
	}
	if err := validateEffectCanvas(dst); err != nil {
		return err
	}
	if dst.Rect.Min != (image.Point{}) || mask.Bounds() != dst.Bounds() || mask.Rect.Min != (image.Point{}) {
		return errors.New("背景遮罩必须与画布同尺寸且零原点")
	}
	if mask.Stride < mask.Rect.Dx() || len(mask.Pix) < (mask.Rect.Dy()-1)*mask.Stride+mask.Rect.Dx() {
		return errors.New("背景遮罩缓冲被截断")
	}
	if !effectFinite(scale) || scale <= 0 || scale > 1024 {
		return errors.New("渲染倍率必须是有限正数")
	}
	for index, effect := range effects {
		if err := ctx.Err(); err != nil {
			return err
		}
		if effect.HasVisible && !effect.Visible {
			continue
		}
		if effect.Type != effectBackdropBlur && effect.Type != effectGlass {
			continue
		}
		if err := validateEffectRadius(effect.Radius, scale); err != nil {
			return fmt.Errorf("效果 %d：%w", index, err)
		}
		if err := validateEffectBlurOp(effect.BlurOpType); err != nil {
			return fmt.Errorf("效果 %d：%w", index, err)
		}
		sigma := effect.Radius * scale * gaussianSigmaFactor
		saturation := normalizedEffectSaturation(effect.Saturation)
		if !effectFinite(saturation) || saturation < -1 {
			return fmt.Errorf("效果 %d：饱和度调整无效", index)
		}
		if emptyBackdropMask(mask) {
			continue
		}
		if err := applyGaussianBackdrop(ctx, dst, mask, sigma, saturation); err != nil {
			return fmt.Errorf("效果 %d：%w", index, err)
		}
	}
	return nil
}

func applyGaussianBackdrop(ctx context.Context, dst *image.NRGBA, mask *image.Alpha, sigma, saturation float64) error {
	if gpuGaussianBackdrop(dst, mask, sigma, saturation) {
		return ctx.Err()
	}
	blurred, err := blurPremultipliedGaussian(ctx, dst, sigma, gaussianBackground)
	if err != nil {
		return err
	}
	defer releaseNRGBA(blurred)
	if math.Abs(saturation) > effectColorTolerance {
		if err := adjustBlurSaturation(ctx, blurred, mask, saturation); err != nil {
			return err
		}
	}
	return compositeBackdrop(ctx, dst, blurred, mask)
}

// Kiwi 效果中的饱和度字段使用百分数（如 20 表示 +20%），而底层滤镜接口使用归一化值。
// 兼容旧测试直接传入 [-1,1] 归一化值。
func normalizedEffectSaturation(value float64) float64 {
	if math.Abs(value) > 1 {
		return value / 100
	}
	return value
}

func validateEffectCanvas(img *image.NRGBA) error {
	if img.Bounds().Dx() <= 0 || img.Bounds().Dy() <= 0 {
		return errors.New("画布必须非空")
	}
	if img.Stride < img.Rect.Dx()*4 || len(img.Pix) < img.Stride*img.Rect.Dy() {
		return errors.New("画布像素缓冲被截断")
	}
	if uint64(img.Bounds().Dx())*uint64(img.Bounds().Dy()) > effectMaxPixels {
		return fmt.Errorf("%w：画布面积超出限制", ErrGoRenderUnsupported)
	}
	return nil
}

func effectFinite(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}

func validateEffectRadius(radius, scale float64) error {
	if !effectFinite(radius) || radius < 0 {
		return errors.New("模糊半径必须是有限非负数")
	}
	if radius*scale > effectMaxRadius {
		return fmt.Errorf("%w：模糊半径超出限制", ErrGoRenderUnsupported)
	}
	return nil
}

func validateEffectBlurOp(kind string) error {
	switch kind {
	case "", effectNormalBlur, effectProgressiveBlur:
		return nil
	default:
		return fmt.Errorf("%w：模糊算法 %s", ErrGoRenderUnsupported, kind)
	}
}

func effectRadiusSigma(radius, scale float64) float64 {
	return radius * scale / 3
}

func effectBoxRadius(sigma float64) int {
	if sigma <= 0 {
		return 0
	}
	return max(1, int(math.Round(sigma*3*math.Sqrt(2*math.Pi)/4)))
}

func cloneEffectImage(img *image.NRGBA) *image.NRGBA {
	clone := allocNRGBARaw(img.Bounds())
	copy(clone.Pix, img.Pix)
	return clone
}

func blurEffectLayer(ctx context.Context, img *image.NRGBA, sigma float64) (*image.NRGBA, error) {
	padding := int(math.Ceil(sigma * 3))
	if padding <= 0 {
		return cloneEffectImage(img), nil
	}
	bounds := image.Rect(img.Bounds().Min.X-padding, img.Bounds().Min.Y-padding, img.Bounds().Max.X+padding, img.Bounds().Max.Y+padding)
	if uint64(bounds.Dx())*uint64(bounds.Dy()) > effectMaxPixels {
		return nil, fmt.Errorf("%w：模糊画布面积超出限制", ErrGoRenderUnsupported)
	}
	expanded := image.NewNRGBA(bounds)
	copyPass := pixelParams{op: pixelComposite, flags: pixelReplace}
	if !copyPass.submit(colorPlane(expanded, img.Rect), colorPlane(img, img.Rect), pixelPlane{}) {
		copyNRGBARect(expanded, img, img.Rect, img.Rect.Min)
	}
	return blurPremultiplied(ctx, expanded, sigma)
}

func applyEffectShadow(ctx context.Context, target *image.NRGBA, effect KiwiEffect, scale float64, outline *image.Alpha, shape *image.Alpha) error {
	if err := validateEffectRadius(effect.Radius, scale); err != nil {
		return err
	}
	if effect.Color == nil {
		return errors.New("阴影缺少颜色")
	}
	if err := validateEffectColor(effect.Color); err != nil {
		return err
	}
	red, green, blue := normalizeKiwiRGB(*effect.Color)
	alpha := effect.Color.A
	if alpha > 1 {
		alpha /= 255
	}
	if alpha < 0 || alpha > 1 {
		return errors.New("阴影透明度超出范围")
	}
	offsetX := 0.0
	offsetY := 0.0
	if effect.Offset != nil {
		offsetX, offsetY = effect.Offset.X, effect.Offset.Y
	}
	if !effectFinite(offsetX) || !effectFinite(offsetY) || math.Abs(offsetX) > 1e6 || math.Abs(offsetY) > 1e6 {
		return errors.New("阴影偏移无效")
	}
	if !effectFinite(effect.Spread) || math.Abs(effect.Spread) > 1e6 {
		return errors.New("阴影扩散无效")
	}
	spread := effect.Spread * scale
	alphaMask := outline
	independentOutline := outline != nil
	if effect.Type == effectInnerShadow && outline == nil && shape != nil && shape.Bounds() == target.Bounds() {
		alphaMask = shape
		independentOutline = false
	}
	if alphaMask == nil {
		alphaMask = effectAlphaMask(target)
	}
	shiftX := int(math.Round(offsetX * scale))
	shiftY := int(math.Round(offsetY * scale))
	targetBounds := target.Bounds()
	if effect.Type == effectDropShadow {
		morphed, err := applyEffectMaskSpread(ctx, alphaMask, spread)
		if err != nil {
			return err
		}
		if effect.Radius*scale*gaussianSigmaFactor > gaussianMaxSigma {
			return drawGaussianShadow(ctx, target, morphed, image.Pt(shiftX, shiftY), effect.Radius*scale, scale, [3]float64{red, green, blue}, alpha)
		}
		shadowAlpha, err := expandPremultipliedMask(ctx, morphed, effectRadiusSigma(effect.Radius, scale), alpha)
		if err != nil {
			return err
		}
		shadowBounds := shadowAlpha.Bounds().Add(image.Pt(shiftX, shiftY))
		outputBounds := targetBounds.Union(shadowBounds)
		if uint64(outputBounds.Dx())*uint64(outputBounds.Dy()) > effectMaxPixels {
			return fmt.Errorf("%w：阴影画布面积超出限制", ErrGoRenderUnsupported)
		}
		output := image.NewNRGBA(outputBounds)
		for y := shadowBounds.Min.Y; y < shadowBounds.Max.Y; y++ {
			sourceY := y - shiftY
			for x := shadowBounds.Min.X; x < shadowBounds.Max.X; x++ {
				sourceX := x - shiftX
				shade := effectSampleMaskAlpha(shadowAlpha, sourceX, sourceY)
				if shade <= 0 {
					continue
				}
				blendNRGBA(output, x, y, red, green, blue, shade)
			}
		}
		compositePixels(output, target, targetBounds)
		*target = *output
		return nil
	}
	if effect.Radius*scale >= 1 && spread == 0 {
		return gaussianInnerShadow(ctx, target, alphaMask, independentOutline, image.Pt(shiftX, shiftY), effect.Radius*scale, scale, [3]float64{red, green, blue}, alpha, effect.BlendMode)
	}
	if outline != nil {
		// 先模糊完整轮廓再反相，边界以外也是阴影的采样区域。
		mask, err := applyEffectMaskSpread(ctx, outline, -spread)
		if err != nil {
			return err
		}
		blurred, err := expandPremultipliedMask(ctx, mask, effectRadiusSigma(effect.Radius, scale), 1)
		if err != nil {
			return err
		}
		area := outline.Rect.Intersect(targetBounds)
		for y := area.Min.Y; y < area.Max.Y; y++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			for x := area.Min.X; x < area.Max.X; x++ {
				shade := 1 - effectSampleMaskAlpha(blurred, x-shiftX, y-shiftY)
				if shade > 0 {
					blendInnerShadowTarget(target, x, y, [3]float64{red, green, blue}, shade*alpha*effectSampleMaskAlpha(outline, x, y), effect.BlendMode, false)
				}
			}
		}
		return nil
	}
	inverse := effectInnerShadowMask(alphaMask, shiftX, shiftY)
	morphed, err := applyEffectMaskSpread(ctx, inverse, spread)
	if err != nil {
		return err
	}
	shadowAlpha, err := expandPremultipliedMask(ctx, morphed, effectRadiusSigma(effect.Radius, scale), 1)
	if err != nil {
		return err
	}
	for y := targetBounds.Min.Y; y < targetBounds.Max.Y; y++ {
		for x := targetBounds.Min.X; x < targetBounds.Max.X; x++ {
			shade := effectSampleMaskAlpha(shadowAlpha, x, y)
			if shade <= 0 {
				continue
			}
			offset := target.PixOffset(x, y)
			if target.Pix[offset+3] == 0 {
				continue
			}
			// 内阴影只在原有覆盖范围内着色，不能给半透明渐变额外叠加不透明度。
			_ = offset
			blendInnerShadowTarget(target, x, y, [3]float64{red, green, blue}, shade*alpha, effect.BlendMode, true)
		}
	}
	return nil
}

func validateEffectColor(value *KiwiColor) error {
	for _, component := range []float64{value.R, value.G, value.B, value.A} {
		if !effectFinite(component) || component < 0 || component > 255 {
			return errors.New("阴影颜色分量无效")
		}
	}
	return nil
}

func effectAlphaMask(img *image.NRGBA) *image.Alpha {
	bounds := img.Bounds()
	mask := image.NewAlpha(bounds)
	if gpuExtractMask(mask, img, false) {
		return mask
	}
	for row := bounds.Min.Y; row < bounds.Max.Y; row++ {
		for column := bounds.Min.X; column < bounds.Max.X; column++ {
			mask.Pix[mask.PixOffset(column, row)] = img.Pix[img.PixOffset(column, row)+3]
		}
	}
	return mask
}

func applyEffectMaskSpread(ctx context.Context, mask *image.Alpha, spread float64) (*image.Alpha, error) {
	switch {
	case spread > 0:
		if spread > effectMaxRadius {
			return nil, fmt.Errorf("%w：阴影扩散超出限制", ErrGoRenderUnsupported)
		}
		return dilateEffectMask(ctx, mask, int(math.Ceil(spread)))
	case spread < 0:
		if -spread > effectMaxRadius {
			return nil, fmt.Errorf("%w：阴影扩散超出限制", ErrGoRenderUnsupported)
		}
		return erodeEffectMask(ctx, mask, int(math.Floor(-spread)))
	default:
		return mask, nil
	}
}

func effectInnerShadowMask(source *image.Alpha, shiftX, shiftY int) *image.Alpha {
	bounds := source.Bounds()
	inverse := image.NewAlpha(bounds)
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			alpha := effectSampleMaskAlpha(source, x-shiftX, y-shiftY)
			inverse.Pix[inverse.PixOffset(x, y)] = uint8(math.Round((1 - alpha) * 255))
		}
	}
	return inverse
}

func effectSampleMaskAlpha(img *image.Alpha, x, y int) float64 {
	if !image.Pt(x, y).In(img.Bounds()) {
		return 0
	}
	return float64(img.AlphaAt(x, y).A) / 255
}

func expandPremultipliedMask(ctx context.Context, mask *image.Alpha, sigma, opacity float64) (*image.Alpha, error) {
	padding := int(math.Ceil(sigma * 3))
	sourceBounds := mask.Bounds()
	resultBounds := sourceBounds.Inset(-padding)
	if int64(resultBounds.Dx())*int64(resultBounds.Dy()) > effectMaxPixels {
		return nil, fmt.Errorf("%w：阴影范围过大", ErrGoRenderUnsupported)
	}
	result := image.NewAlpha(resultBounds)
	for row := sourceBounds.Min.Y; row < sourceBounds.Max.Y; row++ {
		if row&31 == sourceBounds.Min.Y&31 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		for column := sourceBounds.Min.X; column < sourceBounds.Max.X; column++ {
			result.Pix[result.PixOffset(column, row)] = mask.AlphaAt(column, row).A
		}
	}
	if sigma <= 0 {
		scaleShadowMask(result, opacity)
		return result, nil
	}
	radius := effectBoxRadius(sigma / math.Sqrt(float64(effectBlurPasses)))
	if radius <= 0 {
		scaleShadowMask(result, opacity)
		return result, nil
	}
	blurWidth, blurHeight := result.Bounds().Dx(), result.Bounds().Dy()
	source := make([]float64, blurWidth*blurHeight)
	for row := 0; row < blurHeight; row++ {
		for column := 0; column < blurWidth; column++ {
			source[row*blurWidth+column] = float64(result.AlphaAt(resultBounds.Min.X+column, resultBounds.Min.Y+row).A) / 255
		}
	}
	horizontal, err := effectBlurPlane(ctx, source, blurWidth, blurHeight, sigma, true)
	if err != nil {
		return nil, err
	}
	plane, err := effectBlurPlane(ctx, horizontal, blurWidth, blurHeight, sigma, false)
	if err != nil {
		return nil, err
	}
	for row := 0; row < blurHeight; row++ {
		for column := 0; column < blurWidth; column++ {
			result.Pix[result.PixOffset(resultBounds.Min.X+column, resultBounds.Min.Y+row)] = uint8(math.Round(effectClamp01(plane[row*blurWidth+column]) * opacity * 255))
		}
	}
	return result, nil
}

func scaleShadowMask(mask *image.Alpha, opacity float64) {
	if opacity == 1 {
		return
	}
	for i, value := range mask.Pix {
		mask.Pix[i] = uint8(math.Round(float64(value) * opacity))
	}
}

func dilateEffectMask(ctx context.Context, mask *image.Alpha, radius int) (*image.Alpha, error) {
	return effectMorphology(ctx, mask, radius, true)
}

func erodeEffectMask(ctx context.Context, mask *image.Alpha, radius int) (*image.Alpha, error) {
	return effectMorphology(ctx, mask, radius, false)
}

func effectMorphology(ctx context.Context, mask *image.Alpha, radius int, dilate bool) (*image.Alpha, error) {
	if radius <= 0 {
		return mask, nil
	}
	bounds := mask.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	radius = min(radius, max(width, height))
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if result := gpuMorphology(mask, radius, dilate); result != nil {
		return result, ctx.Err()
	}
	return effectMorphologyCPU(ctx, mask, radius, dilate)
}

func effectMorphologyCPU(ctx context.Context, mask *image.Alpha, radius int, dilate bool) (*image.Alpha, error) {
	bounds := mask.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	source := make([]float64, width*height)
	for row := 0; row < height; row++ {
		for column := 0; column < width; column++ {
			source[row*width+column] = float64(mask.AlphaAt(bounds.Min.X+column, bounds.Min.Y+row).A) / 255
		}
	}
	horizontal := make([]float64, len(source))
	for row := 0; row < height; row++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		effectMorphologyLine(row*width, 1, width, radius, dilate, source, horizontal)
	}
	vertical := make([]float64, len(source))
	for column := 0; column < width; column++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		effectMorphologyLine(column, width, height, radius, dilate, horizontal, vertical)
	}
	result := image.NewAlpha(mask.Bounds())
	for row := 0; row < height; row++ {
		for column := 0; column < width; column++ {
			result.Pix[result.PixOffset(bounds.Min.X+column, bounds.Min.Y+row)] = uint8(math.Round(effectClamp01(vertical[row*width+column]) * 255))
		}
	}
	return result, nil
}

func effectMorphologyLine(offset, stride, length, radius int, dilate bool, source, destination []float64) {
	for position := 0; position < length; position++ {
		start := position - radius
		if start < 0 {
			start = 0
		}
		end := position + radius + 1
		if end > length {
			end = length
		}
		best := source[offset+start*stride]
		for index := start + 1; index < end; index++ {
			value := source[offset+index*stride]
			if dilate && value > best || !dilate && value < best {
				best = value
			}
		}
		destination[offset+position*stride] = best
	}
}

func blurPremultiplied(ctx context.Context, img *image.NRGBA, sigma float64) (*image.NRGBA, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if sigma <= 1e-9 {
		return cloneEffectImage(img), nil
	}
	radius := effectBoxRadius(sigma / math.Sqrt(float64(effectBlurPasses)))
	if radius <= 0 {
		return cloneEffectImage(img), nil
	}
	if out, ok := gpuBlurPremultiplied(img, radius); ok {
		return out, nil
	}
	return blurPremultipliedCPU(ctx, img, radius)
}

func blurPremultipliedCPU(ctx context.Context, img *image.NRGBA, radius int) (*image.NRGBA, error) {
	width, height := img.Bounds().Dx(), img.Bounds().Dy()
	bounds := img.Bounds()
	pixels := make([]uint8, width*height*4)
	for row := 0; row < height; row++ {
		if row&31 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		srcRow := img.Pix[img.PixOffset(bounds.Min.X, bounds.Min.Y+row):]
		dstRow := pixels[row*width*4:]
		for column := 0; column < width; column++ {
			off := column * 4
			alpha := uint32(srcRow[off+3])
			if alpha == 255 {
				dstRow[off] = srcRow[off]
				dstRow[off+1] = srcRow[off+1]
				dstRow[off+2] = srcRow[off+2]
				dstRow[off+3] = 255
			} else if alpha == 0 {
				dstRow[off] = 0
				dstRow[off+1] = 0
				dstRow[off+2] = 0
				dstRow[off+3] = 0
			} else {
				t0 := uint32(srcRow[off])*alpha + 128
				t1 := uint32(srcRow[off+1])*alpha + 128
				t2 := uint32(srcRow[off+2])*alpha + 128
				dstRow[off] = uint8((t0 + (t0 >> 8)) >> 8)
				dstRow[off+1] = uint8((t1 + (t1 >> 8)) >> 8)
				dstRow[off+2] = uint8((t2 + (t2 >> 8)) >> 8)
				dstRow[off+3] = uint8(alpha)
			}
		}
	}
	temporary := acquirePixelBytes(len(pixels), false)
	defer releasePixelBytes(temporary)
	current, next := pixels, temporary
	for pass := 0; pass < effectBlurPasses; pass++ {
		if err := effectBlurPacked(ctx, current, next, width, height, radius, true); err != nil {
			return nil, err
		}
		current, next = next, current
		if err := effectBlurPacked(ctx, current, next, width, height, radius, false); err != nil {
			return nil, err
		}
		current, next = next, current
	}
	result := &image.NRGBA{Pix: current, Stride: width * 4, Rect: bounds}
	for row := 0; row < height; row++ {
		if row&31 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		base := row * width * 4
		for column := 0; column < width; column++ {
			source := base + column*4
			alpha := int(current[source+3])
			if alpha == 255 {
				continue
			}
			if alpha == 0 {
				clear(current[source : source+4])
				continue
			}
			half := alpha / 2
			for channel := 0; channel < 3; channel++ {
				value := (int(current[source+channel])*255 + half) / alpha
				if value > 255 {
					value = 255
				}
				current[source+channel] = uint8(value)
			}
		}
	}
	return result, nil
}

func effectBlurPacked(ctx context.Context, source, destination []uint8, width, height, radius int, horizontal bool) error {
	lines, length, lineStep, step := height, width, 4*width, 4
	if !horizontal {
		lines, length, lineStep, step = width, height, 4, 4*width
	}
	span := uint32(radius*2 + 1)
	halfSpan := span / 2
	mul := (uint64(1)<<32 + uint64(span) - 1) / uint64(span)
	blur := func(start, end int) error {
		for line := start; line < end; line++ {
			if line&15 == 0 {
				if err := ctx.Err(); err != nil {
					return err
				}
			}
			base := line * lineStep
			var s0, s1, s2, s3 uint32
			for index := -radius; index <= radius; index++ {
				pixel := base + effectClampInt(index, length)*step
				s0 += uint32(source[pixel])
				s1 += uint32(source[pixel+1])
				s2 += uint32(source[pixel+2])
				s3 += uint32(source[pixel+3])
			}
			for pos := range length {
				target := base + pos*step
				destination[target] = uint8((uint64(s0+halfSpan) * mul) >> 32)
				destination[target+1] = uint8((uint64(s1+halfSpan) * mul) >> 32)
				destination[target+2] = uint8((uint64(s2+halfSpan) * mul) >> 32)
				destination[target+3] = uint8((uint64(s3+halfSpan) * mul) >> 32)
				out := base + effectClampInt(pos-radius, length)*step
				in := base + effectClampInt(pos+radius+1, length)*step
				s0 = s0 - uint32(source[out]) + uint32(source[in])
				s1 = s1 - uint32(source[out+1]) + uint32(source[in+1])
				s2 = s2 - uint32(source[out+2]) + uint32(source[in+2])
				s3 = s3 - uint32(source[out+3]) + uint32(source[in+3])
			}
		}
		return nil
	}
	if width*height < 64<<10 {
		return blur(0, lines)
	}
	return parallelRanges(lines, blur)
}

func effectBlurPlane(ctx context.Context, source []float64, width, height int, sigma float64, horizontal bool) ([]float64, error) {
	if sigma <= 0 {
		return append([]float64(nil), source...), nil
	}
	radius := effectBoxRadius(sigma / math.Sqrt(float64(effectBlurPasses)))
	if radius <= 0 {
		return append([]float64(nil), source...), nil
	}
	current := append([]float64(nil), source...)
	destination := make([]float64, len(source))
	for pass := 0; pass < effectBlurPasses; pass++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		span := radius*2 + 1
		if horizontal {
			for row := 0; row < height; row++ {
				if row&31 == 0 {
					if err := ctx.Err(); err != nil {
						return nil, err
					}
				}
				base := row * width
				sum := 0.0
				for index := -radius; index <= radius; index++ {
					sum += current[base+effectClampInt(index, width)]
				}
				for column := 0; column < width; column++ {
					destination[base+column] = sum / float64(span)
					sum -= current[base+effectClampInt(column-radius, width)]
					sum += current[base+effectClampInt(column+radius+1, width)]
				}
			}
		} else {
			for column := 0; column < width; column++ {
				if column&31 == 0 {
					if err := ctx.Err(); err != nil {
						return nil, err
					}
				}
				sum := 0.0
				for index := -radius; index <= radius; index++ {
					sum += current[effectClampInt(index, height)*width+column]
				}
				for row := 0; row < height; row++ {
					destination[row*width+column] = sum / float64(span)
					sum -= current[effectClampInt(row-radius, height)*width+column]
					sum += current[effectClampInt(row+radius+1, height)*width+column]
				}
			}
		}
		current, destination = destination, current
	}
	return current, nil
}

func effectClampInt(value, maximum int) int {
	if value < 0 {
		return 0
	}
	if value >= maximum {
		return maximum - 1
	}
	return value
}

func effectClamp01(value float64) float64 {
	return math.Max(0, math.Min(1, value))
}

func adjustBlurSaturation(ctx context.Context, img *image.NRGBA, mask *image.Alpha, saturation float64) error {
	if !effectFinite(saturation) || saturation < -1 {
		return errors.New("饱和度调整无效")
	}
	factor := 1 + saturation
	for row := 0; row < img.Rect.Dy(); row++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		for column := 0; column < img.Rect.Dx(); column++ {
			coverage := int(mask.Pix[row*mask.Stride+column]) * int(img.Pix[img.PixOffset(column, row)+3])
			if coverage == 0 {
				continue
			}
			offset := img.PixOffset(column, row)
			red, green, blue := float64(img.Pix[offset]), float64(img.Pix[offset+1]), float64(img.Pix[offset+2])
			luma := effectLumaRed*red + effectLumaGreen*green + effectLumaBlue*blue
			img.Pix[offset] = uint8(math.Round(effectClamp255(luma + (red-luma)*factor)))
			img.Pix[offset+1] = uint8(math.Round(effectClamp255(luma + (green-luma)*factor)))
			img.Pix[offset+2] = uint8(math.Round(effectClamp255(luma + (blue-luma)*factor)))
		}
	}
	return nil
}

func adjustForegroundSaturation(ctx context.Context, img *image.NRGBA, saturation float64) error {
	if !effectFinite(saturation) || saturation < -1 {
		return errors.New("饱和度调整无效")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	p := pixelParams{op: pixelFilter, mode: 1}
	p.extra[0] = float32(saturation)
	if !img.Rect.Empty() && saturation <= 8 && p.submit(colorPlane(img, img.Rect), pixelPlane{}, pixelPlane{}) {
		return ctx.Err()
	}
	factor := 1 + saturation
	bounds := img.Bounds()
	for row := bounds.Min.Y; row < bounds.Max.Y; row++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		for column := bounds.Min.X; column < bounds.Max.X; column++ {
			offset := img.PixOffset(column, row)
			if img.Pix[offset+3] == 0 {
				continue
			}
			red, green, blue := float64(img.Pix[offset]), float64(img.Pix[offset+1]), float64(img.Pix[offset+2])
			luma := effectLumaRed*red + effectLumaGreen*green + effectLumaBlue*blue
			img.Pix[offset] = uint8(math.Round(effectClamp255(luma + (red-luma)*factor)))
			img.Pix[offset+1] = uint8(math.Round(effectClamp255(luma + (green-luma)*factor)))
			img.Pix[offset+2] = uint8(math.Round(effectClamp255(luma + (blue-luma)*factor)))
		}
	}
	return nil
}

func effectClamp255(value float64) float64 {
	return math.Max(0, math.Min(255, value))
}

func compositeBackdrop(ctx context.Context, dst, blurred *image.NRGBA, mask *image.Alpha) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if gpuCompositeBackdrop(dst, blurred, mask) {
		return nil
	}
	return compositeBackdropCPU(ctx, dst, blurred, mask)
}

func compositeBackdropCPU(ctx context.Context, dst, blurred *image.NRGBA, mask *image.Alpha) error {
	for row := 0; row < dst.Rect.Dy(); row++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		for column := 0; column < dst.Rect.Dx(); column++ {
			coverage := float64(mask.Pix[row*mask.Stride+column]) / 255
			if coverage <= 0 {
				continue
			}
			offset := dst.PixOffset(column, row)
			destinationAlpha := float64(dst.Pix[offset+3]) / 255
			sourceOffset := blurred.PixOffset(column, row)
			if coverage == 1 && blurred.Pix[sourceOffset+3] != 0 {
				copy(dst.Pix[offset:offset+4], blurred.Pix[sourceOffset:sourceOffset+4])
				continue
			}
			sourceAlpha := float64(blurred.Pix[sourceOffset+3]) / 255
			finalAlpha := destinationAlpha*(1-coverage) + sourceAlpha*coverage
			if finalAlpha <= 0 {
				clear(dst.Pix[offset : offset+4])
				continue
			}
			for channel := 0; channel < 3; channel++ {
				destination := float64(dst.Pix[offset+channel]) / 255 * destinationAlpha
				source := float64(blurred.Pix[sourceOffset+channel]) / 255 * sourceAlpha
				premultiplied := destination*(1-coverage) + source*coverage
				dst.Pix[offset+channel] = uint8(math.Round(255 * effectClamp01(premultiplied/finalAlpha)))
			}
			dst.Pix[offset+3] = uint8(math.Round(255 * finalAlpha))
		}
	}
	return nil
}

// blendInnerShadowTarget 按效果声明的混合模式把阴影色写入目标像素。
// preserveAlpha 用于节点自身填充的内阴影：只染色，不改变原有透明度。
func blendInnerShadowTarget(target *image.NRGBA, x, y int, rgb [3]float64, sa float64, mode string, preserveAlpha bool) {
	if sa <= 0 || target == nil || !image.Pt(x, y).In(target.Rect) {
		return
	}
	offset := target.PixOffset(x, y)
	if !isNormalBlendMode(mode) {
		if !isSupportedBlendMode(mode) {
			mode = "NORMAL"
		}
		oldAlpha := target.Pix[offset+3]
		blendNRGBAMode(target.Pix[offset:offset+4], rgb[0], rgb[1], rgb[2], sa, mode)
		if preserveAlpha {
			target.Pix[offset+3] = oldAlpha
		}
		return
	}
	if preserveAlpha {
		for c, channel := range rgb {
			target.Pix[offset+c] = paintClampByte(paintMix(float64(target.Pix[offset+c]), channel, sa))
		}
		return
	}
	blendNRGBA(target, x, y, rgb[0], rgb[1], rgb[2], sa)
}
