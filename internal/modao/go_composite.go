package modao

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"

	"golang.org/x/image/draw"
	"golang.org/x/image/math/f64"
)

func multiplyAlpha(img *image.NRGBA, mask *image.Alpha, opacity float64) {
	for y := 0; y < img.Rect.Dy(); y++ {
		for x := 0; x < img.Rect.Dx(); x++ {
			index := y*img.Stride + 4*x + 3
			alpha := float64(img.Pix[index]) * opacity
			if mask != nil {
				alpha *= float64(mask.AlphaAt(x, y).A) / 255
			}
			img.Pix[index] = paintClampByte(alpha)
		}
	}
}

func rotateRoot(src *image.NRGBA, m KiwiMatrix) (*image.NRGBA, error) {
	if !paintMatrixFinite(m) || math.Abs(m.M00*m.M11-m.M01*m.M10) < 1e-12 {
		return nil, errors.New("无效的图层变换矩阵")
	}
	width, height := float64(src.Rect.Dx()), float64(src.Rect.Dy())
	minX, minY := min(0.0, m.M00*width)+min(0.0, m.M01*height), min(0.0, m.M10*width)+min(0.0, m.M11*height)
	w := math.Ceil(math.Abs(m.M00)*width + math.Abs(m.M01)*height)
	h := math.Ceil(math.Abs(m.M10)*width + math.Abs(m.M11)*height)
	if !(w*h <= maxRasterPixels && w >= 1 && h >= 1) {
		return nil, fmt.Errorf("%w：旋转后画布过大", ErrGoRenderUnsupported)
	}
	out := image.NewNRGBA(image.Rect(0, 0, int(w), int(h)))
	draw.ApproxBiLinear.Transform(out, f64.Aff3{m.M00, m.M01, -minX, m.M10, m.M11, -minY}, src, src.Rect, draw.Src, nil)
	return out, nil
}

// 逐级消费实例覆盖路径，同一母版的兄弟实例可以拥有不同的文案和样式。
func instanceChild(base *KiwiNode, overrides []*KiwiNode) (*KiwiNode, []*KiwiNode) {
	child := base
	var nested []*KiwiNode
	for _, override := range overrides {
		if override == nil {
			continue
		}
		path := override.GUIDPath
		if len(path) > 0 {
			if path[0] != base.GUID {
				nested = append(nested, override)
				continue
			}
			if len(path) > 1 {
				copy := *override
				copy.GUIDPath = path[1:]
				nested = append(nested, &copy)
				continue
			}
		} else if override.GUID != base.GUID {
			nested = append(nested, override)
			continue
		}
		child = mergeNodeOverride(child, override)
		if override.Transform != nil {
			child.Transform = override.Transform
		}
		if override.SymbolData != nil {
			child.SymbolData = override.SymbolData
		}
		if override.TextData != nil && override.TextData.Characters == "" {
			child.TextData = override.TextData
		}
		if override.HasCornerRadius {
			child.CornerRadius, child.HasCornerRadius = override.CornerRadius, true
		}
		if override.HasStrokeWeight {
			child.StrokeWeight, child.HasStrokeWeight = override.StrokeWeight, true
		}
		if override.Effects != nil {
			child.Effects = override.Effects
		}
	}
	return child, nested
}

func drawLayer(dst draw.Image, src image.Image, matrix f64.Aff3, mask *image.Alpha) {
	if matrix[0] == 1 && matrix[1] == 0 && matrix[3] == 0 && matrix[4] == 1 && matrix[2] == math.Round(matrix[2]) && matrix[5] == math.Round(matrix[5]) {
		rect := src.Bounds().Add(image.Pt(int(matrix[2]), int(matrix[5])))
		if mask == nil {
			draw.Draw(dst, rect, src, src.Bounds().Min, draw.Over)
		} else {
			draw.DrawMask(dst, rect, src, src.Bounds().Min, mask, rect.Min, draw.Over)
		}
		return
	}
	var options *draw.Options
	if mask != nil {
		options = &draw.Options{DstMask: mask}
	}
	draw.ApproxBiLinear.Transform(dst, matrix, src, src.Bounds(), draw.Over, options)
}

func layerMask(part *image.NRGBA, kind string) *image.Alpha {
	mask := image.NewAlpha(part.Rect)
	for i := range mask.Pix {
		pixel := part.Pix[i*4 : i*4+4]
		alpha := pixel[3]
		if kind == "LUMINANCE" {
			alpha = paintClampByte((0.2126*float64(pixel[0]) + 0.7152*float64(pixel[1]) + 0.0722*float64(pixel[2])) * float64(alpha) / 255)
		}
		mask.Pix[i] = alpha
	}
	return mask
}

func (scene *kiwiScene) composite(ctx context.Context, dst *image.NRGBA, parent *KiwiNode, children []*KiwiNode, depth int, overrides []*KiwiNode, sx, sy float64) error {
	var active *image.Alpha
	for step := range len(children) {
		index := len(children) - 1 - step
		if parent.AutoLayoutReverseDraw {
			index = step
		}
		child, nested := instanceChild(children[index], overrides)
		if !child.IsVisible() || child.InternalOnly {
			continue
		}
		if child.EffectiveOpacity() == 0 && !child.Mask {
			continue
		}
		if (child.Type == "LINE" || child.Type == "VECTOR" && len(child.FillGeometry) == 0) && !hasVisibleStroke(child) && !child.Mask {
			continue
		}
		matrix := KiwiMatrix{M00: 1, M11: 1}
		if child.Transform != nil {
			matrix = *child.Transform
		}
		if !paintMatrixFinite(matrix) || math.Abs(matrix.M00*matrix.M11-matrix.M10*matrix.M01) < 1e-12 {
			return errors.New("子图层变换不可逆")
		}
		part, x, y, err := scene.render(ctx, child, depth+1, nested)
		if err != nil {
			return err
		}
		transform := f64.Aff3{matrix.M00 * sx, matrix.M01 * sx, (matrix.M02 + matrix.M00*x + matrix.M01*y) * scene.scale * sx, matrix.M10 * sy, matrix.M11 * sy, (matrix.M12 + matrix.M10*x + matrix.M11*y) * scene.scale * sy}
		for _, v := range transform {
			if !paintFinite(v) || math.Abs(v) > 1e8 {
				return errors.New("子图层变换超出范围")
			}
		}
		if parent.FrameMaskDisabled && parent.Type != "INSTANCE" && active == nil && !child.Mask {
			width, height := float64(part.Rect.Dx()), float64(part.Rect.Dy())
			minX := transform[2] + min(0.0, transform[0]*width) + min(0.0, transform[1]*height)
			minY := transform[5] + min(0.0, transform[3]*width) + min(0.0, transform[4]*height)
			maxX := transform[2] + max(0.0, transform[0]*width) + max(0.0, transform[1]*height)
			maxY := transform[5] + max(0.0, transform[3]*width) + max(0.0, transform[4]*height)
			rect := dst.Rect.Union(image.Rect(int(math.Floor(minX+1e-4)), int(math.Floor(minY+1e-4)), int(math.Ceil(maxX-1e-4)), int(math.Ceil(maxY-1e-4))))
			if rect != dst.Rect {
				if rect.Dx() > 32768 || rect.Dy() > 32768 || rect.Dx()*rect.Dy() > maxRasterPixels {
					return fmt.Errorf("%w：子图层外扩过大", ErrGoRenderUnsupported)
				}
				scene.remaining -= rect.Dx() * rect.Dy()
				if scene.remaining < 0 {
					return fmt.Errorf("%w：子图层合成超限", ErrGoRenderUnsupported)
				}
				larger := image.NewNRGBA(rect)
				draw.Draw(larger, dst.Rect, dst, dst.Rect.Min, draw.Src)
				*dst = *larger
			}
		}
		if child.Mask {
			active = image.NewAlpha(dst.Rect)
			shape := layerMask(part, child.MaskType)
			if child.MaskIsOutline || child.MaskType == "OUTLINE" {
				shape, _, _, err = scene.mask(ctx, child)
				if err != nil {
					return err
				}
			}
			drawLayer(active, shape, transform, nil)
			if !child.ShowMask {
				continue
			}
		}
		for _, effect := range child.Effects {
			if effect.Type != "BACKGROUND_BLUR" || effect.HasVisible && !effect.Visible {
				continue
			}
			shape, _, _, err := scene.mask(ctx, child)
			if err != nil {
				return err
			}
			area := image.NewAlpha(dst.Rect)
			drawLayer(area, shape, transform, active)
			local := *dst
			local.Rect = local.Rect.Sub(local.Rect.Min)
			area.Rect = local.Rect
			if err := applyGoBackdrop(ctx, &local, area, []KiwiEffect{effect}, scene.scale); err != nil {
				return err
			}
		}
		drawLayer(dst, part, transform, active)
	}
	return nil
}
