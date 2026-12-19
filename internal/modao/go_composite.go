package modao

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"math"

	"golang.org/x/image/draw"
	"golang.org/x/image/math/f64"
)

func multiplyAlpha(img *image.NRGBA, mask *image.Alpha, opacity float64) {
	if mask == nil {
		if opacity == 1 {
			return
		}
		// 大图层的透明度保持不变，只需对 256 种输入各舍入一次。
		if img.Rect.Dx()*img.Rect.Dy() >= 1024 {
			var alpha [256]byte
			for i := range alpha {
				alpha[i] = paintClampByte(float64(i) * opacity)
			}
			for y := range img.Rect.Dy() {
				row := img.Pix[y*img.Stride:][:4*img.Rect.Dx()]
				for i := 3; i < len(row); i += 4 {
					row[i] = alpha[row[i]]
				}
			}
			return
		}
	}
	for y := 0; y < img.Rect.Dy(); y++ {
		if opacity == 1 && mask != nil && mask.Rect.Min == (image.Point{}) && img.Rect.Dx() == mask.Rect.Dx() && y < mask.Rect.Dy() {
			row := mask.Pix[y*mask.Stride:][:mask.Rect.Dx()]
			if len(row) > 0 && row[0] == 255 && bytes.Equal(row[1:], row[:len(row)-1]) {
				continue
			}
		}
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

func rotateRoot(src *image.NRGBA, m KiwiMatrix) (*image.NRGBA, float64, float64, error) {
	if !paintMatrixFinite(m) || math.Abs(m.M00*m.M11-m.M01*m.M10) < 1e-12 {
		return nil, 0, 0, errors.New("无效的图层变换矩阵")
	}
	width, height := float64(src.Rect.Dx()), float64(src.Rect.Dy())
	minX, minY := min(0.0, m.M00*width)+min(0.0, m.M01*height), min(0.0, m.M10*width)+min(0.0, m.M11*height)
	w := math.Ceil(math.Abs(m.M00)*width + math.Abs(m.M01)*height)
	h := math.Ceil(math.Abs(m.M10)*width + math.Abs(m.M11)*height)
	if !(w*h <= maxRasterPixels && w >= 1 && h >= 1) {
		return nil, 0, 0, fmt.Errorf("%w：旋转后画布过大", ErrGoRenderUnsupported)
	}
	out := image.NewNRGBA(image.Rect(0, 0, int(w), int(h)))
	draw.ApproxBiLinear.Transform(out, f64.Aff3{m.M00, m.M01, -minX, m.M10, m.M11, -minY}, src, src.Rect, draw.Src, nil)
	return out, minX, minY, nil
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
		target, dstNRGBA := dst.(*image.NRGBA)
		pixels, srcNRGBA := src.(*image.NRGBA)
		switch {
		case mask != nil:
			draw.DrawMask(dst, rect, src, src.Bounds().Min, mask, rect.Min, draw.Over)
		case dstNRGBA && srcNRGBA:
			compositePixels(target, pixels, rect)
		default:
			draw.Draw(dst, rect, src, src.Bounds().Min, draw.Over)
		}
		return
	}
	var options *draw.Options
	if mask != nil {
		options = &draw.Options{DstMask: mask}
	}
	draw.ApproxBiLinear.Transform(dst, matrix, src, src.Bounds(), draw.Over, options)
}

// 无缩放的图层直接合成。每层按八位预乘颜色舍入，避免浅色背景累积截断误差。
func compositePixels(dst, src *image.NRGBA, rect image.Rectangle) {
	area := rect.Intersect(dst.Rect)
	if gpuCompositePixels(dst, src, rect, area) {
		return
	}
	if area.Dx()*area.Dy() >= 256<<10 {
		_ = parallelRanges(area.Dy(), func(start, end int) error {
			rows := area
			rows.Min.Y, rows.Max.Y = area.Min.Y+start, area.Min.Y+end
			compositeRows(dst, src, rect, rows)
			return nil
		})
		return
	}
	compositeRows(dst, src, rect, area)
}

func compositeRows(dst, src *image.NRGBA, rect, area image.Rectangle) {
	for y := area.Min.Y; y < area.Max.Y; y++ {
		si := src.PixOffset(src.Rect.Min.X+area.Min.X-rect.Min.X, src.Rect.Min.Y+y-rect.Min.Y)
		di := dst.PixOffset(area.Min.X, y)
		if area.Dx() >= 64 {
			row := src.Pix[si : si+4*area.Dx()]
			if opaqueRow(row) {
				copy(dst.Pix[di:], row)
				continue
			}
		}
		for x := area.Min.X; x < area.Max.X; x++ {
			s, d := src.Pix[si:si+4], dst.Pix[di:di+4]
			si += 4
			di += 4
			a := int(s[3])
			if a == 0 {
				continue
			}
			if a == 255 || d[3] == 0 {
				copy(d, s)
				continue
			}
			if d[3] == 255 {
				for c := range 3 {
					d[c] = byte((int(s[c])*a+127)/255 + (int(d[c])*(255-a)+127)/255)
				}
				continue
			}
			back := int(d[3]) * (255 - a)
			alpha := a*255 + back
			for c := range 3 {
				d[c] = byte((int(s[c])*a*255 + int(d[c])*back + alpha/2) / alpha)
			}
			d[3] = byte((alpha + 127) / 255)
		}
	}
}

func opaqueRow(row []byte) bool {
	const alpha = 0xff000000ff000000
	for len(row) >= 16 {
		pairs := binary.LittleEndian.Uint64(row) & binary.LittleEndian.Uint64(row[8:])
		if pairs&alpha != alpha {
			return false
		}
		row = row[16:]
	}
	for offset := 3; offset < len(row); offset += 4 {
		if row[offset] != 255 {
			return false
		}
	}
	return true
}

func layerMask(part *image.NRGBA, kind string) *image.Alpha {
	mask := image.NewAlpha(part.Rect)
	for y := range part.Rect.Dy() {
		src := part.Pix[y*part.Stride:][:4*part.Rect.Dx()]
		dst := mask.Pix[y*mask.Stride:][:part.Rect.Dx()]
		if kind != "LUMINANCE" {
			for x := range dst {
				dst[x] = src[4*x+3]
			}
			continue
		}
		for x := range dst {
			pixel := src[4*x : 4*x+4]
			dst[x] = paintClampByte((0.2126*float64(pixel[0]) + 0.7152*float64(pixel[1]) + 0.0722*float64(pixel[2])) * float64(pixel[3]) / 255)
		}
	}
	return mask
}

// 在当前图层的像素坐标系中记录导出画布和最近的裁剪画框。
type renderWindow struct {
	canvas, clip   image.Rectangle
	offset         pathPoint
	textInk        bool
	supersampled   bool
	backdrop       *image.NRGBA
	backdropOrigin image.Point
}

func (w renderWindow) child(m KiwiMatrix, sx, sy, scale float64) renderWindow {
	tx, ty := m.M02*scale, m.M12*scale
	if sx != 1 || sy != 1 || m.M00 != 1 || m.M11 != 1 || m.M01 != 0 || m.M10 != 0 ||
		math.Abs(tx) > 1e8 || math.Abs(ty) > 1e8 {
		return renderWindow{}
	}
	// 即使子层位于半像素位置，也必须在卷积前裁掉画框外的源像素。
	origin := image.Pt(int(math.Round(tx)), int(math.Round(ty)))
	return renderWindow{canvas: w.canvas.Sub(origin), clip: w.clip.Sub(origin), supersampled: w.supersampled}
}

func (scene *kiwiScene) composite(ctx context.Context, dst *image.NRGBA, parent *KiwiNode, children []*KiwiNode, depth int, overrides []*KiwiNode, sx, sy float64, window renderWindow) error {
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
		// 子像素平移随布局层向下传递，文字在最终落点栅格化，避免层层插值。
		matrix.M02 += window.offset.x / scene.scale
		matrix.M12 += window.offset.y / scene.scale
		var offset pathPoint
		if sx == 1 && sy == 1 && matrix.M00 == 1 && matrix.M11 == 1 && matrix.M01 == 0 && matrix.M10 == 0 && !child.Mask {
			tx, ty := matrix.M02*scene.scale, matrix.M12*scene.scale
			switch child.Type {
			case "TEXT", "FRAME", "GROUP":
				offset = pathPoint{tx - math.Round(tx), ty - math.Round(ty)}
			case "RECTANGLE":
				if largeForegroundBlur(child.Effects, scene.scale) && !hasVisibleStroke(child) && len(child.FillGeometry) == 0 && len(scene.doc.Children[child.ID()]) == 0 {
					offset = pathPoint{tx - math.Floor(tx), ty - math.Floor(ty)}
				}
			}
			if offset != (pathPoint{}) {
				matrix.M02 = (tx - offset.x) / scene.scale
				matrix.M12 = (ty - offset.y) / scene.scale
			}
		}
		childWindow := window.child(matrix, sx, sy, scene.scale)
		childWindow.offset = offset
		// 矩阵已对齐整数落点，分数偏移由子层在栅格化时消化。
		textBackdrop := child.Type == "TEXT" && len(child.Effects) == 0
		gradientBackdrop := child.Type == "FRAME" && child.FrameMaskDisabled && len(child.FillPaints) == 1 && child.FillPaints[0].Type == "GRADIENT_LINEAR" && !hasForegroundEffect(child.Effects)
		if (child.Type == "GROUP" || textBackdrop || gradientBackdrop) && active == nil && !child.Mask && child.EffectiveOpacity() == 1 && !childWindow.canvas.Empty() {
			childWindow.backdrop = dst
			childWindow.backdropOrigin = window.canvas.Min.Sub(childWindow.canvas.Min)
		}
		// 透明渐变直接混合底色时，先准备背景滤镜的输出。
		blurBeforePaint := gradientBackdrop && childWindow.backdrop != nil
		if blurBeforePaint {
			pos := childWindow.backdropOrigin
			placement := f64.Aff3{1, 0, float64(pos.X), 0, 1, float64(pos.Y)}
			if err := scene.applyBackdrop(ctx, dst, child, placement, nil, 0, 0, window.canvas); err != nil {
				return err
			}
		}
		part, x, y, err := scene.renderClipped(ctx, child, depth+1, nested, childWindow)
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
		if !blurBeforePaint {
			if err := scene.applyBackdrop(ctx, dst, child, transform, active, x, y, window.canvas); err != nil {
				return err
			}
		}
		drawLayer(dst, part, transform, active)
	}
	return nil
}

func (scene *kiwiScene) applyBackdrop(ctx context.Context, dst *image.NRGBA, child *KiwiNode, transform f64.Aff3, active *image.Alpha, x, y float64, canvas image.Rectangle) error {
	for _, effect := range child.Effects {
		if effect.Type != "BACKGROUND_BLUR" || effect.HasVisible && !effect.Visible {
			continue
		}
		shape, left, top, err := scene.mask(ctx, child)
		if err != nil {
			return err
		}
		// 阴影可能改变位图原点，背景模糊依然以原始轮廓为准。
		placement := transform
		placement[2] += (placement[0]*(left-x) + placement[1]*(top-y)) * scene.scale
		placement[5] += (placement[3]*(left-x) + placement[4]*(top-y)) * scene.scale
		if err := blurLayerBackdrop(ctx, dst, shape, placement, active, effect, scene.scale, canvas); err != nil {
			return err
		}
	}
	return nil
}

// 只有完全不透明的底板可以在图层内提前合成，否则会在回写时叠加两次透明度。
func (w renderWindow) copyOpaqueBackdrop(dst *image.NRGBA) {
	if w.backdrop == nil || dst.Rect.Empty() {
		return
	}
	area := dst.Rect.Add(w.backdropOrigin)
	if area.In(w.backdrop.Rect) && w.backdrop.SubImage(area).(*image.NRGBA).Opaque() {
		draw.Draw(dst, dst.Rect, w.backdrop, area.Min, draw.Src)
	}
}

// 只为蒙版及其卷积所需的邻域分配临时画布，避免每张卡片都模糊整张画板。
func blurLayerBackdrop(ctx context.Context, dst *image.NRGBA, shape *image.Alpha, m f64.Aff3, active *image.Alpha, effect KiwiEffect, scale float64, canvas image.Rectangle) error {
	if err := validateEffectRadius(effect.Radius, scale); err != nil {
		return err
	}
	w, h := float64(shape.Rect.Dx()), float64(shape.Rect.Dy())
	x0 := m[2] + min(0.0, m[0]*w) + min(0.0, m[1]*h)
	y0 := m[5] + min(0.0, m[3]*w) + min(0.0, m[4]*h)
	x1 := m[2] + max(0.0, m[0]*w) + max(0.0, m[1]*h)
	y1 := m[5] + max(0.0, m[3]*w) + max(0.0, m[4]*h)
	visible := image.Rect(int(math.Floor(x0)), int(math.Floor(y0)), int(math.Ceil(x1)), int(math.Ceil(y1))).Intersect(dst.Rect)
	if visible.Empty() {
		return nil
	}
	if effect.Radius*scale*gaussianSigmaFactor > gaussianMaxSigma && effect.Saturation == 0 && visible.In(canvas) && m[0] == 1 && m[4] == 1 && m[1] == 0 && m[3] == 0 {
		if err := validateEffectBlurOp(effect.BlurOpType); err != nil {
			return err
		}
		region := visible.Inset(-int(math.Ceil(scale))).Intersect(dst.Rect)
		if int64(region.Dx())*int64(region.Dy()) > effectMaxPixels {
			return fmt.Errorf("%w：背景模糊范围过大", ErrGoRenderUnsupported)
		}
		if uniformBackdrop(dst, region) {
			return ctx.Err()
		}
		area := image.NewAlpha(region)
		drawLayer(area, shape, m, active)
		return gaussianBackdrop(ctx, dst, area, canvas, effect.Radius*scale*gaussianSigmaFactor)
	}
	sigma := effectRadiusSigma(effect.Radius, scale)
	padding := effectBlurPasses * effectBoxRadius(sigma/math.Sqrt(effectBlurPasses))
	region := visible.Inset(-padding).Intersect(dst.Rect)
	if int64(region.Dx())*int64(region.Dy()) > effectMaxPixels {
		return fmt.Errorf("%w：背景模糊范围过大", ErrGoRenderUnsupported)
	}
	if effect.Saturation == 0 && validateEffectBlurOp(effect.BlurOpType) == nil && uniformBackdrop(dst, region) {
		return ctx.Err()
	}
	area := image.NewAlpha(region)
	drawLayer(area, shape, m, active)
	area.Rect = region.Sub(region.Min)
	local := image.NewNRGBA(area.Rect)
	draw.Draw(local, local.Rect, dst, region.Min, draw.Src)
	if err := applyGoBackdrop(ctx, local, area, []KiwiEffect{effect}, scale); err != nil {
		return err
	}
	draw.Draw(dst, visible, local, visible.Min.Sub(region.Min), draw.Src)
	return nil
}

// 核权重归一化时，常量背景经过缩放和卷积仍相同。半透明底色需保留预乘量化。
func uniformBackdrop(dst *image.NRGBA, region image.Rectangle) bool {
	first := dst.PixOffset(region.Min.X, region.Min.Y)
	row := dst.Pix[first : first+region.Dx()*4]
	if row[3] != 255 && (row[3] != 0 || row[0]|row[1]|row[2] != 0) {
		return false
	}
	if !bytes.Equal(row[4:], row[:len(row)-4]) {
		return false
	}
	for y := region.Min.Y + 1; y < region.Max.Y; y++ {
		start := dst.PixOffset(region.Min.X, y)
		if !bytes.Equal(row, dst.Pix[start:start+len(row)]) {
			return false
		}
	}
	return true
}
