package modao

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"

	"golang.org/x/image/math/f64"
)

// resolveDirectGlass 解析继承的效果/填充样式，判断该节点是否可以走“玻璃背景 + 顺序填充”的直绘路径。
// 液体玻璃需要先读取父画布背景并写回，随后每层填充直接按各自混合模式叠到已有结果上，
// 不能把所有填充先在一张透明层里预混后再整体 NORMAL 盖到玻璃上。
func (scene *kiwiScene) resolveDirectGlass(child *KiwiNode, matrix KiwiMatrix, sx, sy float64, active *image.Alpha) (*KiwiNode, []KiwiEffect, bool) {
	if child == nil || active != nil || child.Mask || child.SymbolData != nil || len(child.DerivedSymbolData) != 0 {
		return nil, nil, false
	}
	if !isNormalBlendMode(child.BlendMode) || child.EffectiveOpacity() != 1 {
		return nil, nil, false
	}
	if sx != 1 || sy != 1 || matrix.M01 != 0 || matrix.M10 != 0 {
		return nil, nil, false
	}
	if len(scene.doc.Children[child.ID()]) != 0 || hasVisibleStroke(child) {
		return nil, nil, false
	}
	switch child.Type {
	case "FRAME", "RECTANGLE", "ROUNDED_RECTANGLE", "ELLIPSE", "VECTOR", "BOOLEAN_OPERATION", "STAR", "REGULAR_POLYGON":
	default:
		return nil, nil, false
	}
	local := *child
	if !local.InheritEffectStyle.IsUnset() {
		style := scene.doc.ByID[local.InheritEffectStyle.String()]
		if style == nil {
			return nil, nil, false
		}
		local.Effects = style.Effects
	}
	if !local.InheritFillStyle.IsUnset() {
		style := scene.doc.ByID[local.InheritFillStyle.String()]
		if style == nil || len(style.FillPaints) == 0 {
			return nil, nil, false
		}
		local.FillPaints = style.FillPaints
	}
	if len(local.FillPaints) == 0 {
		local.FillPaints = local.BackgroundPaints
	}
	if len(local.FillPaints) == 0 {
		return nil, nil, false
	}
	for _, paint := range local.FillPaints {
		if paint.Type == "IMAGE" || paint.Type == "GIF" {
			return nil, nil, false
		}
		if !isSupportedBlendMode(paint.BlendMode) {
			return nil, nil, false
		}
	}
	hasGlass := false
	for _, effect := range local.Effects {
		if effect.HasVisible && !effect.Visible {
			continue
		}
		switch effect.Type {
		case effectGlass:
			hasGlass = true
		case effectDropShadow:
			if effect.BlendMode != "" && !isNormalBlendMode(effect.BlendMode) {
				return nil, nil, false
			}
		default:
			// 内阴影、模糊等仍交给通用图层路径处理。
			return nil, nil, false
		}
	}
	if !hasGlass {
		return nil, nil, false
	}
	return &local, local.Effects, true
}

func (scene *kiwiScene) compositeDirectGlass(ctx context.Context, dst *image.NRGBA, local *KiwiNode, effects []KiwiEffect, matrix KiwiMatrix, active *image.Alpha, window renderWindow, canExpand bool) error {
	mask, left, top, err := scene.mask(ctx, local)
	if err != nil {
		return err
	}
	defer scene.pool.releaseAlpha(mask)
	base := f64.Aff3{
		matrix.M00, 0, matrix.M02 * scene.scale,
		0, matrix.M11, matrix.M12 * scene.scale,
	}
	if matrix.M01 != 0 || matrix.M10 != 0 {
		return errors.New("直绘玻璃仅支持无旋转矩阵")
	}
	layerTransform := base
	layerTransform[2] += (base[0]*left + base[1]*top) * scene.scale
	layerTransform[5] += (base[3]*left + base[4]*top) * scene.scale
	if canExpand {
		padding := 0.0
		for _, effect := range effects {
			if effect.HasVisible && !effect.Visible {
				continue
			}
			if effect.Type == effectDropShadow {
				extra := (math.Abs(effect.Radius)*scene.scale*3 + math.Abs(effect.Spread)) * 1.5
				if effect.Offset != nil {
					extra += math.Abs(effect.Offset.X)*scene.scale + math.Abs(effect.Offset.Y)*scene.scale
				}
				padding = max(padding, extra)
			}
		}
		w, h := float64(mask.Rect.Dx()), float64(mask.Rect.Dy())
		pad := image.Pt(int(math.Ceil(padding)), int(math.Ceil(padding)))
		minX := int(math.Floor(layerTransform[2] - float64(pad.X)))
		minY := int(math.Floor(layerTransform[5] - float64(pad.Y)))
		maxX := int(math.Ceil(layerTransform[2] + layerTransform[0]*w + float64(pad.X)))
		maxY := int(math.Ceil(layerTransform[5] + layerTransform[4]*h + float64(pad.Y)))
		needed := image.Rect(minX, minY, maxX, maxY)
		if !needed.In(dst.Rect) {
			rect := dst.Rect.Union(needed)
			if rect != dst.Rect {
				if rect.Dx() > 32768 || rect.Dy() > 32768 || rect.Dx()*rect.Dy() > maxRasterPixels {
					return fmt.Errorf("%w：玻璃阴影外扩过大", ErrGoRenderUnsupported)
				}
				if scene.consumePixels(rect.Dx()*rect.Dy()) < 0 {
					return fmt.Errorf("%w：玻璃阴影合成超限", ErrGoRenderUnsupported)
				}
				larger := scene.pool.allocNRGBA(rect)
				copyNRGBARect(larger, dst, dst.Rect, dst.Rect.Min)
				oldPix := dst.Pix
				*dst = *larger
				scene.pool.releaseBytes(oldPix)
			}
		}
	}

	// 1) 玻璃效果读取父画布背景并写回。
	if err := scene.applyBackdrop(ctx, dst, local, layerTransform, active, left, top, window.canvas); err != nil {
		return err
	}
	// 2) 每层填充按声明顺序直接叠到玻璃结果上。
	for _, paint := range local.FillPaints {
		if paint.HasVisible && !paint.Visible {
			continue
		}
		single := *local
		single.FillPaints = []KiwiPaint{paint}
		layer, err := scene.fill(ctx, &single, mask, left, top, window)
		if err != nil {
			return err
		}
		drawLayerBlended(dst, layer, layerTransform, active, window.clip, paint.BlendMode, scene.pool)
		scene.pool.releaseNRGBA(layer)
	}
	// 3) 投影在玻璃/填充之后按外部轮廓绘制，玻璃内部遮挡由形状蒙版排除。
	for _, effect := range effects {
		if effect.HasVisible && !effect.Visible {
			continue
		}
		if effect.Type != effectDropShadow {
			continue
		}
		shadowTarget := image.NewNRGBA(image.Rect(0, 0, mask.Rect.Dx(), mask.Rect.Dy()))
		if err := applyEffectShadow(ctx, shadowTarget, effect, scene.scale, mask, nil); err != nil {
			return fmt.Errorf("玻璃投影：%w", err)
		}
		// 投影不应盖到玻璃内部，只保留形状外的阴影。通过把内部像素清零实现。
		inner := image.Rect(0, 0, mask.Rect.Dx(), mask.Rect.Dy())
		for y := inner.Min.Y; y < inner.Max.Y; y++ {
			for x := inner.Min.X; x < inner.Max.X; x++ {
				if mask.AlphaAt(x, y).A >= 255 {
					off := shadowTarget.PixOffset(x, y)
					shadowTarget.Pix[off] = 0
					shadowTarget.Pix[off+1] = 0
					shadowTarget.Pix[off+2] = 0
					shadowTarget.Pix[off+3] = 0
				}
			}
		}
		drawLayerBlended(dst, shadowTarget, layerTransform, active, window.clip, "NORMAL", scene.pool)
	}
	return nil
}
