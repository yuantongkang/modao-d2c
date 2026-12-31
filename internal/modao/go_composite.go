package modao

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"math"
	"runtime"
	"sync"

	"golang.org/x/image/draw"
	"golang.org/x/image/math/f64"
)

func multiplyAlpha(img *image.NRGBA, mask *image.Alpha, opacity float64) {
	if mask == nil && opacity == 1 || gpuOpacity(img, mask, opacity, false) {
		return
	}
	if mask == nil {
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
		if mask != nil && mask.Rect.Min == (image.Point{}) && img.Rect.Dx() == mask.Rect.Dx() && y < mask.Rect.Dy() {
			mRow := mask.Pix[y*mask.Stride : y*mask.Stride+mask.Rect.Dx()]
			if opacity == 1 && len(mRow) > 0 && mRow[0] == 255 && bytes.Equal(mRow[1:], mRow[:len(mRow)-1]) {
				continue
			}
			dRow := img.Pix[y*img.Stride : y*img.Stride+4*img.Rect.Dx()]
			if opacity == 1 {
				for x, m := range mRow {
					if m == 255 {
						continue
					}
					idx := 4*x + 3
					if m == 0 {
						dRow[idx] = 0
						continue
					}
					dRow[idx] = byte(div255Round(int(dRow[idx]) * int(m)))
				}
			} else {
				for x, m := range mRow {
					idx := 4*x + 3
					if m == 0 {
						dRow[idx] = 0
						continue
					}
					dRow[idx] = paintClampByte((float64(dRow[idx]) * opacity) * (float64(m) / 255))
				}
			}
			continue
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
	out := allocNRGBA(image.Rect(0, 0, int(w), int(h)))
	transformSource(out, src, f64.Aff3{m.M00, m.M01, -minX, m.M10, m.M11, -minY})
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
		if override.HasCornerTopLeft {
			child.CornerTopLeft, child.HasCornerTopLeft = override.CornerTopLeft, true
		}
		if override.HasCornerTopRight {
			child.CornerTopRight, child.HasCornerTopRight = override.CornerTopRight, true
		}
		if override.HasCornerBottomLeft {
			child.CornerBottomLeft, child.HasCornerBottomLeft = override.CornerBottomLeft, true
		}
		if override.HasCornerBottomRight {
			child.CornerBottomRight, child.HasCornerBottomRight = override.CornerBottomRight, true
		}
		if override.CornerIndependent {
			child.CornerIndependent = true
		}
		if override.CornerToolIndependent {
			child.CornerToolIndependent = true
		}
		if override.HasStrokeWeight {
			child.StrokeWeight, child.HasStrokeWeight = override.StrokeWeight, true
		}
		if override.BorderIndep {
			child.BorderIndep = true
		}
		if override.BorderTop != 0 || override.BorderBottom != 0 || override.BorderLeft != 0 || override.BorderRight != 0 {
			child.BorderTop, child.BorderBottom = override.BorderTop, override.BorderBottom
			child.BorderLeft, child.BorderRight = override.BorderLeft, override.BorderRight
		}
		if override.StrokeAlign != "" {
			child.StrokeAlign = override.StrokeAlign
		}
		if override.StrokeCap != "" {
			child.StrokeCap = override.StrokeCap
		}
		if override.StrokeJoin != "" {
			child.StrokeJoin = override.StrokeJoin
		}
		if len(override.DashPattern) > 0 {
			child.DashPattern = override.DashPattern
		}
		if len(override.FillGeometry) > 0 {
			child.FillGeometry = override.FillGeometry
		}
		if len(override.StrokeGeometry) > 0 {
			child.StrokeGeometry = override.StrokeGeometry
		}
		if override.Effects != nil {
			child.Effects = override.Effects
		}
		if override.ArcData != nil {
			child.ArcData = override.ArcData
		}
	}
	return child, nested
}

func transformSource(dst, src *image.NRGBA, matrix f64.Aff3) {
	if !gpuTransform(dst, src, matrix, nil, image.Rectangle{}, true, false) {
		draw.BiLinear.Transform(dst, matrix, src, src.Bounds(), draw.Src, nil)
	}
}

func drawLayer(dst draw.Image, src image.Image, matrix f64.Aff3, mask *image.Alpha) {
	drawLayerClipped(dst, src, matrix, mask, image.Rectangle{})
}

func drawLayerClipped(dst draw.Image, src image.Image, matrix f64.Aff3, mask *image.Alpha, clip image.Rectangle) {
	if matrix[0] == 1 && matrix[1] == 0 && matrix[3] == 0 && matrix[4] == 1 && matrix[2] == math.Round(matrix[2]) && matrix[5] == math.Round(matrix[5]) {
		rect := src.Bounds().Add(image.Pt(int(matrix[2]), int(matrix[5])))
		target, dstNRGBA := dst.(*image.NRGBA)
		pixels, srcNRGBA := src.(*image.NRGBA)
		switch {
		case mask != nil && dstNRGBA && srcNRGBA:
			compositeMaskedPixelsClipped(target, pixels, mask, rect, clip)
		case mask != nil:
			if gpuTransform(dst, src, matrix, mask, clip, false, false) {
				return
			}
			if !clip.Empty() {
				if sub, ok := dst.(interface {
					SubImage(image.Rectangle) image.Image
				}); ok {
					if clipped, ok := sub.SubImage(dst.Bounds().Intersect(clip)).(draw.Image); ok {
						dst = clipped
					}
				}
			}
			draw.DrawMask(dst, rect, src, src.Bounds().Min, mask, rect.Min, draw.Over)
		case dstNRGBA && srcNRGBA:
			compositePixelsClipped(target, pixels, rect, clip)
		default:
			if gpuTransform(dst, src, matrix, nil, clip, false, false) {
				return
			}
			if dstAlpha, ok1 := dst.(*image.Alpha); ok1 {
				if srcAlpha, ok2 := src.(*image.Alpha); ok2 {
					compositeAlphaOver(dstAlpha, srcAlpha, rect)
					return
				}
			}
			draw.Draw(dst, rect, src, src.Bounds().Min, draw.Over)
		}
		return
	}
	if gpuTransform(dst, src, matrix, mask, clip, false, false) {
		return
	}
	if !clip.Empty() {
		if target, ok := dst.(*image.NRGBA); ok {
			clipped := target.Rect.Intersect(clip)
			if clipped.Empty() {
				return
			}
			dst = target.SubImage(clipped).(*image.NRGBA)
		}
	}
	var options *draw.Options
	if mask != nil {
		options = &draw.Options{DstMask: mask}
	}
	draw.BiLinear.Transform(dst, matrix, src, src.Bounds(), draw.Over, options)
}

func compositeAlphaOver(dst, src *image.Alpha, rect image.Rectangle) {
	area := rect.Intersect(dst.Rect)
	if area.Empty() {
		return
	}
	w := area.Dx()
	for y := area.Min.Y; y < area.Max.Y; y++ {
		si := src.PixOffset(src.Rect.Min.X+area.Min.X-rect.Min.X, src.Rect.Min.Y+y-rect.Min.Y)
		di := dst.PixOffset(area.Min.X, y)
		sRow := src.Pix[si : si+w]
		dRow := dst.Pix[di : di+w]
		for x, sa := range sRow {
			if sa == 0 {
				continue
			}
			if sa == 255 || dRow[x] == 0 {
				dRow[x] = sa
				continue
			}
			dRow[x] = byte((int(sa)*255 + int(dRow[x])*(255-int(sa)) + 127) / 255)
		}
	}
}

// compositeMaskedPixels 使用与 compositeRows 一致的 8-bit 舍入 Porter-Duff Over 合成带蒙版图层，
// 既避免 image/draw.DrawMask 的通用接口分派开销，也消除 16-bit 截断偏差。
func compositeMaskedPixels(dst, src *image.NRGBA, mask *image.Alpha, rect image.Rectangle) {
	compositeMaskedPixelsClipped(dst, src, mask, rect, image.Rectangle{})
}

func compositeMaskedPixelsClipped(dst, src *image.NRGBA, mask *image.Alpha, rect, clip image.Rectangle) {
	area := rect.Intersect(dst.Rect).Intersect(mask.Rect)
	if !clip.Empty() {
		area = area.Intersect(clip)
	}
	if area.Empty() || gpuCompositeLayer(dst, src, mask, rect, area, "NORMAL") {
		return
	}
	if area.Dx()*area.Dy() >= 256<<10 {
		_ = parallelRanges(area.Dy(), func(start, end int) error {
			rows := area
			rows.Min.Y, rows.Max.Y = area.Min.Y+start, area.Min.Y+end
			compositeMaskedRows(dst, src, mask, rect, rows)
			return nil
		})
		return
	}
	compositeMaskedRows(dst, src, mask, rect, area)
}

func compositeMaskedRows(dst, src *image.NRGBA, mask *image.Alpha, rect, area image.Rectangle) {
	w := area.Dx()
	for y := area.Min.Y; y < area.Max.Y; y++ {
		si := src.PixOffset(src.Rect.Min.X+area.Min.X-rect.Min.X, src.Rect.Min.Y+y-rect.Min.Y)
		di := dst.PixOffset(area.Min.X, y)
		mi := mask.PixOffset(area.Min.X, y)
		mRow := mask.Pix[mi : mi+w]
		for _, ma := range mRow {
			if ma == 0 {
				si += 4
				di += 4
				continue
			}
			s, d := src.Pix[si:si+4], dst.Pix[di:di+4]
			si += 4
			di += 4
			sa := int(s[3])
			if sa == 0 {
				continue
			}
			a := sa
			if ma != 255 {
				a = div255Round(sa * int(ma))
				if a == 0 {
					continue
				}
			}
			if a == 255 {
				copy(d, s)
				continue
			}
			if d[3] == 0 {
				d[0], d[1], d[2], d[3] = s[0], s[1], s[2], byte(a)
				continue
			}
			if d[3] == 255 {
				inv := 255 - a
				d[0] = byte(div255Round(int(s[0])*a) + div255Round(int(d[0])*inv))
				d[1] = byte(div255Round(int(s[1])*a) + div255Round(int(d[1])*inv))
				d[2] = byte(div255Round(int(s[2])*a) + div255Round(int(d[2])*inv))
				continue
			}
			back := int(d[3]) * (255 - a)
			alpha := a*255 + back
			for c := range 3 {
				d[c] = byte((int(s[c])*a*255 + int(d[c])*back + alpha/2) / alpha)
			}
			d[3] = byte(div255Round(alpha))
		}
	}
}

// 无缩放的图层直接合成。每层按八位预乘颜色舍入，避免浅色背景累积截断误差。
func compositePixels(dst, src *image.NRGBA, rect image.Rectangle) {
	compositePixelsClipped(dst, src, rect, image.Rectangle{})
}

func compositePixelsClipped(dst, src *image.NRGBA, rect, clip image.Rectangle) {
	area := rect.Intersect(dst.Rect)
	if !clip.Empty() {
		area = area.Intersect(clip)
	}
	if area.Empty() {
		return
	}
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
				inv := 255 - a
				d[0] = byte(div255Round(int(s[0])*a) + div255Round(int(d[0])*inv))
				d[1] = byte(div255Round(int(s[1])*a) + div255Round(int(d[1])*inv))
				d[2] = byte(div255Round(int(s[2])*a) + div255Round(int(d[2])*inv))
				continue
			}
			back := int(d[3]) * (255 - a)
			alpha := a*255 + back
			for c := range 3 {
				d[c] = byte((int(s[c])*a*255 + int(d[c])*back + alpha/2) / alpha)
			}
			d[3] = byte(div255Round(alpha))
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
	mask := allocAlpha(part.Rect)
	if gpuExtractMask(mask, part, kind == "LUMINANCE") {
		return mask
	}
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
	textKey         *layerKey
	canvas, clip    image.Rectangle
	offset          pathPoint
	textInk         bool
	supersampled    bool
	derivedInstance bool
	backdrop        *image.NRGBA
	backdropOrigin  image.Point
	batch           *canvasBatch
	canExpand       bool
}

func (w renderWindow) child(m KiwiMatrix, sx, sy, scale float64) renderWindow {
	tx, ty := m.M02*scale, m.M12*scale
	if sx != 1 || sy != 1 || m.M00 != 1 || m.M11 != 1 || m.M01 != 0 || m.M10 != 0 ||
		math.Abs(tx) > 1e8 || math.Abs(ty) > 1e8 {
		return renderWindow{derivedInstance: w.derivedInstance}
	}
	// 即使子层位于半像素位置，也必须在卷积前裁掉画框外的源像素。
	origin := image.Pt(int(math.Round(tx)), int(math.Round(ty)))
	return renderWindow{canvas: w.canvas.Sub(origin), clip: w.clip.Sub(origin), supersampled: w.supersampled, derivedInstance: w.derivedInstance}
}

func childClippedOut(scene *kiwiScene, child *KiwiNode, matrix KiwiMatrix, sx, sy float64, clip image.Rectangle) bool {
	if clip.Empty() || child.Mask || child.Size == nil {
		return false
	}
	// 只对有明确尺寸裁剪或叶子矩形/文本做视锥裁剪，避免误裁外扩的编组或任意矢量路径。
	switch child.Type {
	case "FRAME", "RECTANGLE", "ROUNDED_RECTANGLE", "ELLIPSE", "TEXT":
	default:
		return false
	}
	if child.Type == "FRAME" && child.FrameMaskDisabled && len(scene.doc.Children[child.ID()]) > 0 {
		return false
	}
	if child.Type == "TEXT" {
		// 文本字形可能略微超出排版框，保留保守安全边。
	}
	w, h := child.Size.X, child.Size.Y
	if !paintFinite(w) || !paintFinite(h) || w < 0 || h < 0 {
		return false
	}
	marginX, marginY := 2.0, 2.0
	if child.Type == "TEXT" {
		marginX += max(8.0, child.FontSize*scene.scale)
		marginY += max(8.0, child.FontSize*scene.scale)
	}
	if hasVisibleStroke(child) {
		sw := child.StrokeWeight
		if !child.HasStrokeWeight && sw == 0 {
			sw = 1
		}
		marginX += math.Abs(sw) * scene.scale
		marginY += math.Abs(sw) * scene.scale
	}
	for _, effect := range child.Effects {
		if effect.HasVisible && !effect.Visible {
			continue
		}
		if effect.Type == effectBackdropBlur {
			return false
		}
		pad := math.Abs(effect.Radius)*scene.scale*3 + math.Abs(effect.Spread)*scene.scale
		ox, oy := 0.0, 0.0
		if effect.Offset != nil {
			ox = math.Abs(effect.Offset.X) * scene.scale
			oy = math.Abs(effect.Offset.Y) * scene.scale
		}
		marginX += pad + ox
		marginY += pad + oy
	}
	m00, m01, m02 := matrix.M00*scene.scale*sx, matrix.M01*scene.scale*sx, matrix.M02*scene.scale*sx
	m10, m11, m12 := matrix.M10*scene.scale*sy, matrix.M11*scene.scale*sy, matrix.M12*scene.scale*sy
	minX := m02 + min(0.0, m00*w) + min(0.0, m01*h) - marginX
	maxX := m02 + max(0.0, m00*w) + max(0.0, m01*h) + marginX
	minY := m12 + min(0.0, m10*w) + min(0.0, m11*h) - marginY
	maxY := m12 + max(0.0, m10*w) + max(0.0, m11*h) + marginY
	aabb := image.Rect(int(math.Floor(minX)), int(math.Floor(minY)), int(math.Ceil(maxX)), int(math.Ceil(maxY)))
	return aabb.Intersect(clip).Empty()
}

func canPassThroughGroup(scene *kiwiScene, child *KiwiNode, children []*KiwiNode, matrix KiwiMatrix, sx, sy float64, active *image.Alpha, depth int, overrides []*KiwiNode, childWindow renderWindow) (image.Point, bool) {
	if depth >= 64 || active != nil || child.Mask || child.IsStateGroup {
		return image.Point{}, false
	}
	if child.Type != "GROUP" && (child.Type != "FRAME" || !child.FrameMaskDisabled) {
		return image.Point{}, false
	}
	if child.BlendMode != "" && child.BlendMode != "NORMAL" && child.BlendMode != "PASS_THROUGH" {
		return image.Point{}, false
	}
	if child.EffectiveOpacity() != 1 || len(child.Effects) != 0 || hasVisibleStroke(child) {
		return image.Point{}, false
	}
	if len(child.FillPaints) != 0 || len(child.BackgroundPaints) != 0 || !child.InheritFillStyle.IsUnset() {
		return image.Point{}, false
	}
	if sx != 1 || sy != 1 || matrix.M00 != 1 || matrix.M11 != 1 || matrix.M01 != 0 || matrix.M10 != 0 {
		return image.Point{}, false
	}
	tx, ty := matrix.M02*scene.scale, matrix.M12*scene.scale
	if !paintFinite(tx) || !paintFinite(ty) || math.Abs(tx) > 1e8 || math.Abs(ty) > 1e8 {
		return image.Point{}, false
	}
	if tx != math.Round(tx) || ty != math.Round(ty) {
		return image.Point{}, false
	}
	if len(scene.ellipseLayers(child, children, overrides, childWindow)) > 0 {
		return image.Point{}, false
	}
	return image.Pt(int(tx), int(ty)), true
}

func hasBackdropBlurEffect(effects []KiwiEffect) bool {
	for _, e := range effects {
		if (e.Type == effectBackdropBlur || e.Type == effectGlass) && (!e.HasVisible || e.Visible) {
			return true
		}
	}
	return false
}

type parallelChildJob struct {
	step        int
	child       *KiwiNode
	resolved    *resolvedNode
	childWindow renderWindow
	ready       chan struct{}
	consumed    chan struct{}
	part        *image.NRGBA
	x, y        float64
	err         error
}

// 预取不读取父画布的子树。每个工作协程最多保留一张待合成图，父层按
// 原顺序消费结果。单个耗时任务不会阻挡前面的直绘、文字塑形或 GPU 提交。
func (scene *kiwiScene) preRenderIndependentChildren(ctx context.Context, parent *KiwiNode, children []*KiwiNode, depth int, overrides []*KiwiNode, sx, sy float64, window renderWindow) ([]*parallelChildJob, func()) {
	if scene.prefetchWorker || depth > 2 || len(children) < 2 {
		return nil, nil
	}
	var jobs []*parallelChildJob
	for step := range len(children) {
		index := len(children) - 1 - step
		if parent.AutoLayoutReverseDraw {
			index = step
		}
		child, nested := instanceChild(children[index], overrides)
		if !child.IsVisible() || child.InternalOnly {
			continue
		}
		if child.Mask {
			// 存在蒙版兄弟层时退回串行，保持 active 蒙版作用域语义简单清晰。
			return nil, nil
		}
		if child.EffectiveOpacity() == 0 {
			continue
		}
		if (child.Type == "LINE" || child.Type == "VECTOR" && len(child.FillGeometry) == 0) && !hasVisibleStroke(child) {
			continue
		}
		if hasBackdropBlurEffect(child.Effects) {
			continue
		}
		matrix := KiwiMatrix{M00: 1, M11: 1}
		if child.Transform != nil {
			matrix = *child.Transform
		}
		if !paintMatrixFinite(matrix) || math.Abs(matrix.M00*matrix.M11-matrix.M10*matrix.M01) < 1e-12 {
			continue
		}
		matrix.M02 += window.offset.x / scene.scale
		matrix.M12 += window.offset.y / scene.scale
		if childClippedOut(scene, child, matrix, sx, sy, window.clip) {
			continue
		}
		var offset pathPoint
		if sx == 1 && sy == 1 && matrix.M00 == 1 && matrix.M11 == 1 && matrix.M01 == 0 && matrix.M10 == 0 {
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
		grandChildren := scene.doc.Children[child.ID()]
		if _, ok := canPassThroughGroup(scene, child, grandChildren, matrix, sx, sy, nil, depth, nested, childWindow); ok {
			continue
		}
		if _, ok := canDirectSolidLeaf(scene, child, grandChildren, matrix, sx, sy, nil); ok {
			continue
		}
		if _, ok := canDirectSolidFrame(scene, child, grandChildren, matrix, sx, sy, nil, depth, nested, childWindow); ok {
			continue
		}
		res, err := scene.resolveNode(ctx, child, depth+1, nested, childWindow)
		if err != nil || scene.canDrawDirectOnCanvas(res, depth+1, childWindow) || res.emptyInstance || res.isPlaceholder() || (len(res.children) == 0 && res.canFuseSolid()) {
			continue
		}
		// 需要读取父画布不透明底色的文字/编组/渐变不参与并行预渲染。
		textBackdrop := child.Type == "TEXT" && len(child.Effects) == 0
		gradientBackdrop := child.Type == "FRAME" && child.FrameMaskDisabled && len(child.FillPaints) == 1 && child.FillPaints[0].Type == "GRADIENT_LINEAR" && !hasForegroundEffect(child.Effects)
		if (child.Type == "GROUP" || textBackdrop || gradientBackdrop) && child.EffectiveOpacity() == 1 && !childWindow.canvas.Empty() {
			continue
		}
		jobs = append(jobs, &parallelChildJob{
			step:        step,
			child:       child,
			resolved:    res,
			childWindow: childWindow,
		})
	}
	if len(jobs) == 0 || len(jobs) == 1 && jobs[0].step == 0 {
		return nil, nil
	}
	scene.ensureSharedCounters()
	byStep := make([]*parallelChildJob, len(children))
	for _, job := range jobs {
		job.ready = make(chan struct{})
		job.consumed = make(chan struct{})
		byStep[job.step] = job
	}
	workCtx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	lanes := min(len(jobs), 3, runtime.GOMAXPROCS(0))
	for lane := range lanes {
		worker := scene.forkWorker()
		worker.prefetchWorker = true
		workers.Go(func() {
			for i := lane; i < len(jobs) && workCtx.Err() == nil; i += lanes {
				job := jobs[i]
				job.part, job.x, job.y, job.err = worker.renderResolved(workCtx, job.child, depth+1, job.resolved, job.childWindow)
				close(job.ready)
				select {
				case <-workCtx.Done():
					return
				case <-job.consumed:
				}
			}
		})
	}
	cleanup := func() {
		cancel()
		workers.Wait()
		for _, job := range jobs {
			if job.part != nil {
				scene.pool.releaseNRGBA(job.part)
				job.part = nil
			}
		}
	}
	return byStep, cleanup
}

func (scene *kiwiScene) composite(ctx context.Context, dst *image.NRGBA, parent *KiwiNode, children []*KiwiNode, depth int, overrides []*KiwiNode, sx, sy float64, window renderWindow, canExpand bool) error {
	var batch *canvasBatch
	if gpu := activeGoGPU(); !scene.disableBatch && gpu != nil {
		batch = acquireCanvasBatch(dst, gpu)
		defer batch.release()
	}
	err := scene.compositeLayers(ctx, dst, parent, children, depth, overrides, sx, sy, window, canExpand, batch)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	batch.flush()
	if batch != nil && batch.failed {
		return errCanvasBatch
	}
	return ctx.Err()
}

func (scene *kiwiScene) compositeLayers(ctx context.Context, dst *image.NRGBA, parent *KiwiNode, children []*KiwiNode, depth int, overrides []*KiwiNode, sx, sy float64, window renderWindow, canExpand bool, batch *canvasBatch) error {
	var active *image.Alpha
	defer func() { scene.pool.releaseAlpha(active) }()
	preRendered, cleanupPre := scene.preRenderIndependentChildren(ctx, parent, children, depth, overrides, sx, sy, window)
	if cleanupPre != nil {
		defer cleanupPre()
	}
	for step := range len(children) {
		var job *parallelChildJob
		if preRendered != nil {
			job = preRendered[step]
		}
		if job != nil {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-job.ready:
				close(job.consumed)
			}
		}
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
		if childClippedOut(scene, child, matrix, sx, sy, window.clip) {
			continue
		}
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
		// 透明且无裁剪/无滤镜/整数平移的 GROUP/FRAME 直接跳过离屏 Render Target，
		// 在父画布坐标系内平移 Rect 后直接绘制子图层（SaveLayer Elision）。
		grandChildren := scene.doc.Children[child.ID()]
		if delta, ok := canPassThroughGroup(scene, child, grandChildren, matrix, sx, sy, active, depth, nested, childWindow); ok {
			if scene.incNodes(1) > 16384 {
				return fmt.Errorf("%w：图层结构、可见性或嵌套深度", ErrGoRenderUnsupported)
			}
			if len(grandChildren) == 0 {
				continue
			}
			dst.Rect = dst.Rect.Sub(delta)
			err := scene.compositeLayers(ctx, dst, child, grandChildren, depth+1, nested, 1, 1, childWindow, canExpand, batch)
			dst.Rect = dst.Rect.Add(delta)
			if err != nil {
				return err
			}
			continue
		}
		// 叶子纯色矩形/圆角矩形直接解析绘制到父 Framebuffer，零离屏画布与蒙版分配。
		if origin, ok := canDirectSolidLeaf(scene, child, grandChildren, matrix, sx, sy, active); ok {
			if _, handled, derr := drawDirectSolidNode(scene, dst, child, origin, window.clip, canExpand, batch); derr != nil {
				return fmt.Errorf("图层 %s：%w", child.ID(), derr)
			} else if handled {
				continue
			}
		}
		// 无圆角/无滤镜的纯色底 FRAME 容器：直绘底色并在共享 Framebuffer 上以 Scissor Clip 递归子图层。
		if delta, ok := canDirectSolidFrame(scene, child, grandChildren, matrix, sx, sy, active, depth, nested, childWindow); ok {
			if nodeRect, handled, derr := drawDirectSolidNode(scene, dst, child, delta, window.clip, canExpand, batch); derr != nil {
				return fmt.Errorf("图层 %s：%w", child.ID(), derr)
			} else if handled {
				subClip := window.clip
				if !child.FrameMaskDisabled {
					if subClip.Empty() {
						subClip = nodeRect
					} else {
						subClip = subClip.Intersect(nodeRect)
					}
					if subClip.Empty() {
						continue
					}
				}
				childWindow.clip = subClip.Sub(delta)
				dst.Rect = dst.Rect.Sub(delta)
				err := scene.compositeLayers(ctx, dst, child, grandChildren, depth+1, nested, 1, 1, childWindow, canExpand && child.FrameMaskDisabled, batch)
				dst.Rect = dst.Rect.Add(delta)
				if err != nil {
					return err
				}
				continue
			}
		}
		var res *resolvedNode
		if job != nil {
			res = job.resolved
		} else {
			var rErr error
			res, rErr = scene.resolveNode(ctx, child, depth+1, nested, childWindow)
			if rErr != nil {
				return rErr
			}
		}
		if active == nil && job == nil {
			done, err := scene.drawSolidLeaf(ctx, dst, res, matrix, sx, sy, window.clip, canExpand, batch)
			if err != nil {
				return fmt.Errorf("图层 %s：%w", child.ID(), err)
			}
			if done {
				continue
			}
		}
		if job == nil && scene.canDrawDirectOnCanvas(res, depth+1, childWindow) {
			batch.flush()
			if err := scene.drawNodeDirect(ctx, dst, res, matrix, sx, sy, active, depth+1, window, childWindow, canExpand); err != nil {
				return fmt.Errorf("图层 %s：%w", child.ID(), err)
			}
			continue
		}
		// 矩阵已对齐整数落点，分数偏移由子层在栅格化时消化。
		textBackdrop := child.Type == "TEXT" && len(child.Effects) == 0
		gradientBackdrop := child.Type == "FRAME" && child.FrameMaskDisabled && len(child.FillPaints) == 1 && child.FillPaints[0].Type == "GRADIENT_LINEAR" && !hasForegroundEffect(child.Effects)
		if (child.Type == "GROUP" || textBackdrop || gradientBackdrop) && active == nil && !child.Mask && isNormalBlendMode(child.BlendMode) && child.EffectiveOpacity() == 1 && !childWindow.canvas.Empty() {
			childWindow.backdrop = dst
			childWindow.backdropOrigin = window.canvas.Min.Sub(childWindow.canvas.Min)
			childWindow.batch = batch
			childWindow.canExpand = canExpand
			if !textBackdrop {
				batch.flush()
			}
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
		var part *image.NRGBA
		var x, y float64
		var err error
		if job != nil {
			part, x, y, err = job.part, job.x, job.y, job.err
			job.part = nil
		} else if textBackdrop && childWindow.backdrop != nil && len(res.node.Effects) == 0 && !hasVisibleStroke(&res.node) &&
			matrix.M02*scene.scale == float64(childWindow.backdropOrigin.X) && matrix.M12*scene.scale == float64(childWindow.backdropOrigin.Y) && activeGoGPU() != nil {
			if scene.incNodes(1) > 16384 {
				return fmt.Errorf("%w：图层结构、可见性或嵌套深度", ErrGoRenderUnsupported)
			}
			if scene.update != nil && scene.atlas != nil && child == scene.doc.ByID[child.ID()] && !childWindow.derivedInstance && len(nested) == 0 {
				if digest, ok := scene.update.plan.trees[child.ID()]; ok {
					childWindow.textKey = &layerKey{digest, childWindow.canvas, childWindow.clip, childWindow.offset, depth + 1, childWindow.supersampled}
					if scene.replayText(childWindow) {
						continue
					}
				}
			}
			part, err = scene.renderTextLayer(ctx, &res.node, childWindow, true)
			if err != nil {
				return fmt.Errorf("图层 %s：%w", child.ID(), err)
			}
			if part == nil {
				continue
			}
		} else {
			part, x, y, err = scene.renderResolved(ctx, child, depth+1, res, childWindow)
		}
		if err != nil {
			scene.pool.releaseNRGBA(part)
			return err
		}
		transform := f64.Aff3{matrix.M00 * sx, matrix.M01 * sx, (matrix.M02 + matrix.M00*x + matrix.M01*y) * scene.scale * sx, matrix.M10 * sy, matrix.M11 * sy, (matrix.M12 + matrix.M10*x + matrix.M11*y) * scene.scale * sy}
		for _, v := range transform {
			if !paintFinite(v) || math.Abs(v) > 1e8 {
				scene.pool.releaseNRGBA(part)
				return errors.New("子图层变换超出范围")
			}
		}
		if canExpand && active == nil && !child.Mask {
			width, height := float64(part.Rect.Dx()), float64(part.Rect.Dy())
			minX := transform[2] + min(0.0, transform[0]*width) + min(0.0, transform[1]*height)
			minY := transform[5] + min(0.0, transform[3]*width) + min(0.0, transform[4]*height)
			maxX := transform[2] + max(0.0, transform[0]*width) + max(0.0, transform[1]*height)
			maxY := transform[5] + max(0.0, transform[3]*width) + max(0.0, transform[4]*height)
			rect := dst.Rect.Union(image.Rect(int(math.Floor(minX+1e-4)), int(math.Floor(minY+1e-4)), int(math.Ceil(maxX-1e-4)), int(math.Ceil(maxY-1e-4))))
			if rect != dst.Rect {
				batch.flush()
				if rect.Dx() > 32768 || rect.Dy() > 32768 || rect.Dx()*rect.Dy() > maxRasterPixels {
					scene.pool.releaseNRGBA(part)
					return fmt.Errorf("%w：子图层外扩过大", ErrGoRenderUnsupported)
				}
				if scene.consumePixels(rect.Dx()*rect.Dy()) < 0 {
					scene.pool.releaseNRGBA(part)
					return fmt.Errorf("%w：子图层合成超限", ErrGoRenderUnsupported)
				}
				larger := scene.pool.allocNRGBA(rect)
				copyNRGBARect(larger, dst, dst.Rect, dst.Rect.Min)
				oldPix := dst.Pix
				*dst = *larger
				scene.pool.releaseBytes(oldPix)
			}
		}
		if child.Mask {
			scene.pool.releaseAlpha(active)
			maskRect := dst.Rect
			if !window.clip.Empty() {
				maskRect = maskRect.Intersect(window.clip)
			}
			active = scene.pool.allocAlpha(maskRect)
			var shape *image.Alpha
			if child.MaskIsOutline || child.MaskType == "OUTLINE" {
				shape, _, _, err = scene.mask(ctx, child)
				if err != nil {
					scene.pool.releaseNRGBA(part)
					return err
				}
			} else {
				shape = layerMask(part, child.MaskType)
			}
			drawLayer(active, shape, transform, nil)
			scene.pool.releaseAlpha(shape)
			if !child.ShowMask {
				scene.pool.releaseNRGBA(part)
				continue
			}
		}
		if !blurBeforePaint {
			if hasBackdropBlurEffect(child.Effects) || !child.InheritEffectStyle.IsUnset() {
				batch.flush()
			}
			if err := scene.applyBackdrop(ctx, dst, child, transform, active, x, y, window.canvas); err != nil {
				scene.pool.releaseNRGBA(part)
				return err
			}
		}
		normal := active == nil && isNormalBlendMode(child.BlendMode)
		if normal && batch.startOver(part, transform, window.clip, scene.pool) {
			continue
		}
		if !normal || !batch.composite(part, transform, window.clip) {
			batch.flush()
			drawLayerBlended(dst, part, transform, active, window.clip, child.BlendMode, scene.pool)
		}
		scene.pool.releaseNRGBA(part)
	}
	return nil
}

func (scene *kiwiScene) applyBackdrop(ctx context.Context, dst *image.NRGBA, child *KiwiNode, transform f64.Aff3, active *image.Alpha, x, y float64, canvas image.Rectangle) error {
	effects := child.Effects
	if !child.InheritEffectStyle.IsUnset() {
		if style := scene.doc.ByID[child.InheritEffectStyle.String()]; style != nil {
			effects = style.Effects
		}
	}
	var shape *image.Alpha
	defer func() { scene.pool.releaseAlpha(shape) }()
	var left, top float64
	for _, effect := range effects {
		if (effect.Type != "BACKGROUND_BLUR" && effect.Type != effectGlass) || effect.HasVisible && !effect.Visible {
			continue
		}
		if shape == nil {
			var err error
			shape, left, top, err = scene.mask(ctx, child)
			if err != nil {
				return err
			}
		}
		// 阴影可能改变位图原点，背景模糊依然以原始轮廓为准。
		placement := transform
		placement[2] += (placement[0]*(left-x) + placement[1]*(top-y)) * scene.scale
		placement[5] += (placement[3]*(left-x) + placement[4]*(top-y)) * scene.scale
		if effect.Type == effectGlass {
			if err := scene.glassBackdropPass0(ctx, dst, shape, placement, active, effect, scene.scale, child); err != nil {
				return err
			}
			if err := scene.glassHighlightPass1(ctx, dst, shape, placement, active, effect, scene.scale, child); err != nil {
				return err
			}
			break
		}
		if err := blurLayerBackdrop(ctx, dst, shape, placement, active, effect, scene.scale, canvas); err != nil {
			return err
		}
		break
	}
	return nil
}

// 只有完全不透明的底板可以在图层内提前合成，否则会在回写时叠加两次透明度。
func (w renderWindow) copyOpaqueBackdrop(dst *image.NRGBA) {
	if w.backdrop == nil || dst.Rect.Empty() {
		return
	}
	area := dst.Rect.Add(w.backdropOrigin)
	w.batch.flush()
	if area.In(w.backdrop.Rect) && w.backdrop.SubImage(area).(*image.NRGBA).Opaque() {
		copyNRGBARect(dst, w.backdrop, dst.Rect, area.Min)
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
		area := allocAlpha(region)
		defer releaseAlpha(area)
		drawLayer(area, shape, m, active)
		return gaussianBackdrop(ctx, dst, area, canvas, effect.Radius*scale*gaussianSigmaFactor)
	}
	sigma := effect.Radius * scale * gaussianSigmaFactor
	padding := int(math.Ceil(sigma*3)) + 2
	region := visible.Inset(-padding).Intersect(dst.Rect)
	if int64(region.Dx())*int64(region.Dy()) > effectMaxPixels {
		return fmt.Errorf("%w：背景模糊范围过大", ErrGoRenderUnsupported)
	}
	if effect.Saturation == 0 && validateEffectBlurOp(effect.BlurOpType) == nil && uniformBackdrop(dst, region) {
		return ctx.Err()
	}
	area := allocAlpha(region)
	defer releaseAlpha(area)
	drawLayer(area, shape, m, active)
	area.Rect = region.Sub(region.Min)
	local := allocNRGBARaw(area.Rect)
	defer releaseNRGBA(local)
	copyNRGBARect(local, dst, local.Rect, region.Min)
	if err := applyGoBackdrop(ctx, local, area, []KiwiEffect{effect}, scale); err != nil {
		return err
	}
	copyNRGBARect(dst, local, visible, visible.Min.Sub(region.Min))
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
