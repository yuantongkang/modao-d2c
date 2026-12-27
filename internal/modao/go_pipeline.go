package modao

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"

	"golang.org/x/image/math/f64"
)

// canDrawDirectOnCanvas 判断节点是否无需 SaveLayer 隔离，可直接按 FusionCore/Skia 的
// 7 阶段管线直接绘制到父画布 dst：
//  1. Backdrop (BACKGROUND_BLUR / GLASS Pass 0)
//  2. DropShadow
//  3. FillPaints（每层按自身 BlendMode 直接与父画布混合）
//  4. Children
//  5. InnerShadows（每个内阴影以完整几何轮廓为遮罩，按自身 BlendMode 直接与父画布混合）
//  6. StrokePaints（每层按自身 BlendMode 直接与父画布混合）
//  7. Glass Pass 1（高光覆盖层，不经 ColorMatrix）
//
// 仅当节点不透明、图层混合模式为 NORMAL/PASS_THROUGH、无前景滤镜（LAYER_BLUR/SATURATION）、
// 非遮罩节点、非纯文本、且不是依赖父组轮廓的内阴影 GROUP 时，直接绘制到父画布。
func (scene *kiwiScene) canDrawDirectOnCanvas(res *resolvedNode, depth int, childWindow renderWindow) bool {
	if res == nil || res.emptyInstance {
		return false
	}
	local := &res.node
	if res.opacity != 1 || !isNormalBlendMode(local.BlendMode) || len(res.foregroundEffects) > 0 || local.Mask {
		return false
	}
	if local.Type == "TEXT" {
		return false
	}
	// GROUP 内阴影依赖组内所有子图层的合并轮廓，仍走隔离路径。
	if local.Type == "GROUP" && len(res.innerShadows) > 0 {
		return false
	}
	// 椭圆融合模糊组保留专用高精度路径。
	if len(scene.ellipseLayers(local, res.children, res.overrides, childWindow)) > 0 && depth < 64 {
		return false
	}
	// 只有需要与父画布直接交互（背景滤镜、玻璃、内阴影、非 NORMAL 填充/描边或多层混合）的节点，
	// 才必须走 7 阶段直绘管线；简单单层纯色/渐变且无混合需求仍可按需参与并行预渲染。
	if res.hasBackdrop() || len(res.innerShadows) > 0 || res.hasNonNormalFillBlend() {
		return true
	}
	for _, p := range local.StrokePaints {
		if (!p.HasVisible || p.Visible) && !isNormalBlendMode(p.BlendMode) {
			return true
		}
	}
	for _, e := range res.dropShadows {
		if !isNormalBlendMode(e.BlendMode) {
			return true
		}
	}
	return false
}

// expandCanvasForBounds 在 canExpand 允许时扩展父画布 dst 以容纳目标区域。
func (scene *kiwiScene) expandCanvasForBounds(dst *image.NRGBA, needed image.Rectangle) error {
	if needed.Empty() || needed.In(dst.Rect) {
		return nil
	}
	rect := dst.Rect.Union(needed)
	if rect == dst.Rect {
		return nil
	}
	if rect.Dx() > 32768 || rect.Dy() > 32768 || rect.Dx()*rect.Dy() > maxRasterPixels {
		return fmt.Errorf("%w：图层合成外扩过大", ErrGoRenderUnsupported)
	}
	if scene.consumePixels(rect.Dx()*rect.Dy()) < 0 {
		return fmt.Errorf("%w：图层合成面积超限", ErrGoRenderUnsupported)
	}
	larger := scene.pool.allocNRGBA(rect)
	copyNRGBARect(larger, dst, dst.Rect, dst.Rect.Min)
	oldPix := dst.Pix
	*dst = *larger
	scene.pool.releaseBytes(oldPix)
	return nil
}

func transformedRectBounds(m f64.Aff3, width, height float64) image.Rectangle {
	minX := m[2] + min(0.0, m[0]*width) + min(0.0, m[1]*height)
	minY := m[5] + min(0.0, m[3]*width) + min(0.0, m[4]*height)
	maxX := m[2] + max(0.0, m[0]*width) + max(0.0, m[1]*height)
	maxY := m[5] + max(0.0, m[3]*width) + max(0.0, m[4]*height)
	if !paintFinite(minX) || !paintFinite(minY) || !paintFinite(maxX) || !paintFinite(maxY) {
		return image.Rectangle{}
	}
	return image.Rect(int(math.Floor(minX)), int(math.Floor(minY)), int(math.Ceil(maxX)), int(math.Ceil(maxY)))
}

func decodeEffectColor(effect KiwiEffect) ([3]float64, float64, error) {
	if effect.Color == nil {
		return [3]float64{}, 0, errors.New("阴影缺少颜色")
	}
	if err := validateEffectColor(effect.Color); err != nil {
		return [3]float64{}, 0, err
	}
	r, g, b := normalizeKiwiRGB(*effect.Color)
	a := effect.Color.A
	if a > 1 {
		a /= 255
	}
	if !effectFinite(a) || a < 0 || a > 1 {
		return [3]float64{}, 0, errors.New("阴影透明度超出范围")
	}
	return [3]float64{r, g, b}, a, nil
}

func decodeEffectOffset(effect KiwiEffect) (float64, float64, error) {
	if effect.Offset == nil {
		return 0, 0, nil
	}
	ox, oy := effect.Offset.X, effect.Offset.Y
	if !effectFinite(ox) || !effectFinite(oy) || math.Abs(ox) > 1e6 || math.Abs(oy) > 1e6 {
		return 0, 0, errors.New("阴影偏移无效")
	}
	return ox, oy, nil
}

// drawNodeDirect 按 FusionCore/Skia 的 7 阶段管线将单个节点直接绘制到目标画布 dst。
func (scene *kiwiScene) drawNodeDirect(ctx context.Context, dst *image.NRGBA, res *resolvedNode, matrix KiwiMatrix, sx, sy float64, active *image.Alpha, depth int, window, childWindow renderWindow, canExpand bool) error {
	if res.emptyInstance {
		return nil
	}
	if scene.incNodes(1) > 16384 {
		return fmt.Errorf("%w：图层结构、可见性或嵌套深度", ErrGoRenderUnsupported)
	}
	local := &res.node

	baseTransform := f64.Aff3{
		matrix.M00 * sx, matrix.M01 * sx, matrix.M02 * scene.scale * sx,
		matrix.M10 * sy, matrix.M11 * sy, matrix.M12 * scene.scale * sy,
	}
	for _, v := range baseTransform {
		if !paintFinite(v) || math.Abs(v) > 1e8 {
			return errors.New("子图层变换超出范围")
		}
	}

	var mask *image.Alpha
	var left, top float64
	vectorStrokeOnly := local.Type == "VECTOR" && !res.hasVisibleFill() && hasVisibleStroke(local) && !res.hasBackdrop() && len(res.dropShadows) == 0 && len(res.innerShadows) == 0 && len(res.children) == 0
	needsMask := local.Type != "LINE" &&
		!vectorStrokeOnly &&
		!(local.Type == "VECTOR" && len(local.FillGeometry) == 0 && len(local.StrokePaints) > 0) &&
		(res.hasBackdrop() || len(res.dropShadows) > 0 || len(res.innerShadows) > 0 || res.hasVisibleFill() || hasVisibleStroke(local) || (!local.FrameMaskDisabled && len(res.children) > 0))
	if needsMask {
		var err error
		mask, left, top, err = scene.mask(ctx, local)
		if err != nil {
			return err
		}
		defer scene.pool.releaseAlpha(mask)
	}

	shapeTransform := baseTransform
	shapeTransform[2] += (baseTransform[0]*left + baseTransform[1]*top) * scene.scale
	shapeTransform[5] += (baseTransform[3]*left + baseTransform[4]*top) * scene.scale

	if canExpand && active == nil && mask != nil {
		if err := scene.expandCanvasForBounds(dst, transformedRectBounds(shapeTransform, float64(mask.Rect.Dx()), float64(mask.Rect.Dy()))); err != nil {
			return err
		}
	}

	// Stage 1: Backdrop（BACKGROUND_BLUR 或 GLASS Pass 0，互斥取首）。
	if res.backdropEffect != nil && mask != nil {
		ef := *res.backdropEffect
		if ef.Type == effectGlass {
			if err := scene.glassBackdropPass0(ctx, dst, mask, shapeTransform, active, ef, scene.scale, local); err != nil {
				return err
			}
		} else if ef.Type == effectBackdropBlur {
			if err := blurLayerBackdrop(ctx, dst, mask, shapeTransform, active, ef, scene.scale, window.canvas); err != nil {
				return err
			}
		}
	}

	// Stage 2: DropShadow（外阴影直接绘制到 dst，非 ShowShadowBehindNode 时剔除形状内部）。
	if len(res.dropShadows) > 0 && mask != nil {
		for _, ef := range res.dropShadows {
			if err := validateEffectRadius(ef.Radius, scene.scale); err != nil {
				return err
			}
			if !effectFinite(ef.Spread) || math.Abs(ef.Spread) > 1e6 {
				return errors.New("阴影扩散无效")
			}
			rgb, alpha, err := decodeEffectColor(ef)
			if err != nil {
				return err
			}
			ox, oy, err := decodeEffectOffset(ef)
			if err != nil {
				return err
			}
			// 节点带玻璃/背景模糊时，投影绝不盖入透明内部。
			showBehind := ef.ShowShadowBehindNode && !res.hasBackdrop()
			shadowLayer, sMinX, sMinY, err := renderDropShadowLayer(ctx, mask, ox, oy, ef.Radius, ef.Spread*scene.scale, scene.scale, rgb, alpha, showBehind)
			if err != nil {
				return err
			}
			if shadowLayer == nil {
				continue
			}
			shadowTransform := shapeTransform
			shadowTransform[2] += shapeTransform[0]*float64(sMinX) + shapeTransform[1]*float64(sMinY)
			shadowTransform[5] += shapeTransform[3]*float64(sMinX) + shapeTransform[4]*float64(sMinY)
			if canExpand && active == nil {
				if err := scene.expandCanvasForBounds(dst, transformedRectBounds(shadowTransform, float64(shadowLayer.Rect.Dx()), float64(shadowLayer.Rect.Dy()))); err != nil {
					releaseNRGBA(shadowLayer)
					return err
				}
			}
			blendMode := ef.BlendMode
			if blendMode == "" {
				blendMode = "NORMAL"
			}
			drawLayerBlended(dst, shadowLayer, shadowTransform, active, window.clip, blendMode, scene.pool)
			releaseNRGBA(shadowLayer)
		}
	}

	// Stage 3: FillPaints（每层填充携带各自的 BlendMode 直接与 dst 混合）。
	if mask != nil && len(local.FillPaints) > 0 {
		for _, paint := range local.FillPaints {
			if paint.HasVisible && !paint.Visible {
				continue
			}
			if !isSupportedBlendMode(paint.BlendMode) {
				return fmt.Errorf("%w：暂不支持混合模式 %s", ErrGoRenderUnsupported, paint.BlendMode)
			}
			if active == nil {
				done, err := scene.drawMaskedSolid(ctx, dst, local, paint, mask, shapeTransform, window.clip)
				if err != nil {
					return err
				}
				if done {
					continue
				}
			}
			var layer *image.NRGBA
			var err error
			if paint.Type == "IMAGE" || paint.Type == "GIF" {
				layer, err = scene.imageFill(ctx, local, paint, mask, left, top)
			} else {
				single := *local
				single.FillPaints = []KiwiPaint{paint}
				fillWin := childWindow
				// 直接合成到父画布时禁止 paintLinearGradient 内部二次拷贝 backdrop。
				fillWin.backdrop = nil
				layer, err = scene.fill(ctx, &single, mask, left, top, fillWin)
			}
			if err != nil {
				return err
			}
			drawLayerBlended(dst, layer, shapeTransform, active, window.clip, paint.BlendMode, scene.pool)
			scene.pool.releaseNRGBA(layer)
		}
	}

	// Stage 4: Children（整数平移且无圆角裁切时直接在 dst 上递归；否则在局部缓冲渲染后按需圆角裁切再合成）。
	if len(res.children) > 0 {
		axisAligned := sx == 1 && sy == 1 && matrix.M00 == 1 && matrix.M11 == 1 && matrix.M01 == 0 && matrix.M10 == 0 &&
			res.childScaleX == 1 && res.childScaleY == 1
		tx, ty := matrix.M02*scene.scale, matrix.M12*scene.scale
		intTranslate := axisAligned && tx == math.Round(tx) && ty == math.Round(ty)
		hasRoundedClip := !local.FrameMaskDisabled && mask != nil && (local.CornerRadius > 0 || local.CornerIndependent || local.CornerToolIndependent || local.Type == "ELLIPSE" || len(local.FillGeometry) > 0)
		if intTranslate && !hasRoundedClip && active == nil {
			delta := image.Pt(int(tx), int(ty))
			subWin := childWindow
			subWin.derivedInstance = res.derivedInstance
			clippedOut := false
			if !local.FrameMaskDisabled && local.Size != nil {
				if !paintFinite(local.Size.X) || !paintFinite(local.Size.Y) || local.Size.X <= 0 || local.Size.Y <= 0 {
					clippedOut = true
				} else {
					nodeRect := image.Rect(delta.X, delta.Y, delta.X+int(math.Ceil(local.Size.X*scene.scale)), delta.Y+int(math.Ceil(local.Size.Y*scene.scale)))
					subClip := window.clip
					if subClip.Empty() {
						subClip = nodeRect
					} else {
						subClip = subClip.Intersect(nodeRect)
					}
					if subClip.Empty() {
						clippedOut = true
					} else {
						subWin.clip = subClip.Sub(delta)
					}
				}
			} else if !window.clip.Empty() {
				subWin.clip = window.clip.Sub(delta)
			}
			if !clippedOut {
				dst.Rect = dst.Rect.Sub(delta)
				err := scene.composite(ctx, dst, local, res.children, depth+1, res.overrides, 1, 1, subWin, canExpand && local.FrameMaskDisabled && local.Type != "INSTANCE")
				dst.Rect = dst.Rect.Add(delta)
				if err != nil {
					return err
				}
			}
		} else {
			var childRect image.Rectangle
			var maskOrigin image.Point
			if mask != nil {
				maskOrigin = image.Pt(int(math.Round(left*scene.scale)), int(math.Round(top*scene.scale)))
				childRect = mask.Rect.Add(maskOrigin)
			} else {
				var err error
				childRect, err = shapeRect(local, scene.scale)
				if err != nil {
					return err
				}
			}
			childBuf := scene.pool.allocNRGBA(childRect)
			defer scene.pool.releaseNRGBA(childBuf)
			subWin := childWindow
			subWin.derivedInstance = res.derivedInstance
			if !local.FrameMaskDisabled {
				subWin.clip = childBuf.Rect
			}
			childCanExpand := local.FrameMaskDisabled && local.Type != "INSTANCE"
			if err := scene.composite(ctx, childBuf, local, res.children, depth+1, res.overrides, res.childScaleX, res.childScaleY, subWin, childCanExpand); err != nil {
				return err
			}
			cLeft := left + float64(childBuf.Rect.Min.X-maskOrigin.X)/scene.scale
			cTop := top + float64(childBuf.Rect.Min.Y-maskOrigin.Y)/scene.scale
			childBuf.Rect = childBuf.Rect.Sub(childBuf.Rect.Min)
			if !local.FrameMaskDisabled && mask != nil && mask.Rect == childBuf.Rect {
				multiplyAlpha(childBuf, mask, 1)
			}
			childTransform := baseTransform
			childTransform[2] += (baseTransform[0]*cLeft + baseTransform[1]*cTop) * scene.scale
			childTransform[5] += (baseTransform[3]*cLeft + baseTransform[4]*cTop) * scene.scale
			if canExpand && active == nil {
				if err := scene.expandCanvasForBounds(dst, transformedRectBounds(childTransform, float64(childBuf.Rect.Dx()), float64(childBuf.Rect.Dy()))); err != nil {
					return err
				}
			}
			drawLayerBlended(dst, childBuf, childTransform, active, window.clip, "NORMAL", scene.pool)
		}
	}

	// Stage 5: InnerShadows（每个内阴影以完整几何轮廓为遮罩，生成独立阴影层后按自身 BlendMode 直接与 dst 混合）。
	if len(res.innerShadows) > 0 && mask != nil {
		for _, ef := range res.innerShadows {
			if err := validateEffectRadius(ef.Radius, scene.scale); err != nil {
				return err
			}
			if !effectFinite(ef.Spread) || math.Abs(ef.Spread) > 1e6 {
				return errors.New("阴影扩散无效")
			}
			rgb, alpha, err := decodeEffectColor(ef)
			if err != nil {
				return err
			}
			ox, oy, err := decodeEffectOffset(ef)
			if err != nil {
				return err
			}
			blendMode := ef.BlendMode
			if blendMode == "" {
				blendMode = "NORMAL"
			}
			if !isSupportedBlendMode(blendMode) {
				blendMode = "NORMAL"
			}
			shadowLayer, err := renderInnerShadowLayer(ctx, mask, ox, oy, ef.Radius, ef.Spread*scene.scale, scene.scale, rgb, alpha)
			if err != nil {
				return err
			}
			if shadowLayer == nil {
				continue
			}
			drawLayerBlended(dst, shadowLayer, shapeTransform, active, window.clip, blendMode, scene.pool)
			releaseNRGBA(shadowLayer)
		}
	}

	// Stage 6: StrokePaints（每层描边按自身 BlendMode 直接与 dst 混合）。
	if hasVisibleStroke(local) {
		outline, strokeLeft, strokeTop, err := scene.strokeMask(ctx, local, mask, left, top)
		if err != nil {
			return fmt.Errorf("描边 %s：%w", local.ID(), err)
		}
		defer scene.pool.releaseAlpha(outline)
		strokeTransform := baseTransform
		strokeTransform[2] += (baseTransform[0]*strokeLeft + baseTransform[1]*strokeTop) * scene.scale
		strokeTransform[5] += (baseTransform[3]*strokeLeft + baseTransform[4]*strokeTop) * scene.scale
		if canExpand && active == nil {
			if err := scene.expandCanvasForBounds(dst, transformedRectBounds(strokeTransform, float64(outline.Rect.Dx()), float64(outline.Rect.Dy()))); err != nil {
				return err
			}
		}
		for _, paint := range local.StrokePaints {
			if paint.HasVisible && !paint.Visible {
				continue
			}
			if !isSupportedBlendMode(paint.BlendMode) {
				return fmt.Errorf("%w：暂不支持混合模式 %s", ErrGoRenderUnsupported, paint.BlendMode)
			}
			if active == nil {
				done, err := scene.drawMaskedSolid(ctx, dst, local, paint, outline, strokeTransform, window.clip)
				if err != nil {
					return err
				}
				if done {
					continue
				}
			}
			var strokeLayer *image.NRGBA
			if paint.Type == "IMAGE" || paint.Type == "GIF" {
				strokeLayer, err = scene.imageFill(ctx, local, paint, outline, strokeLeft, strokeTop)
			} else {
				single := *local
				single.FillPaints = []KiwiPaint{paint}
				strokeWin := childWindow
				strokeWin.backdrop = nil
				strokeLayer, err = scene.fill(ctx, &single, outline, strokeLeft, strokeTop, strokeWin)
			}
			if err != nil {
				return err
			}
			drawLayerBlended(dst, strokeLayer, strokeTransform, active, window.clip, paint.BlendMode, scene.pool)
			scene.pool.releaseNRGBA(strokeLayer)
		}
	}

	// Stage 7: Glass Pass 1（高光覆盖层在填充/子层/内阴影/描边之后叠加，不经 ColorMatrix）。
	if res.hasGlass() && mask != nil {
		if err := scene.glassHighlightPass1(ctx, dst, mask, shapeTransform, active, *res.backdropEffect, scene.scale, local); err != nil {
			return err
		}
	}

	return nil
}
