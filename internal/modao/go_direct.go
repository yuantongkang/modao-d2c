package modao

import (
	"image"
	"math"
)

// div255Round 对 t ∈ [0, 65025] 计算与 (t + 127) / 255 逐位一致的结果，避免整数除法指令。
func div255Round(t int) int {
	t += 128
	return (t + (t >> 8)) >> 8
}

// canDirectSolidLeaf 判断无子节点的纯色矩形/圆角矩形是否可直接绘制到父 Framebuffer，
// 跳过 shapeMask 和离屏 NRGBA 分配。
func canDirectSolidLeaf(scene *kiwiScene, child *KiwiNode, children []*KiwiNode, matrix KiwiMatrix, sx, sy float64, active *image.Alpha) (image.Point, bool) {
	if active != nil || child.Mask || child.IsStateGroup || len(children) != 0 || child.Size == nil {
		return image.Point{}, false
	}
	switch child.Type {
	case "RECTANGLE", "ROUNDED_RECTANGLE", "FRAME":
	default:
		return image.Point{}, false
	}
	if len(child.FillGeometry) != 0 || hasVisibleStroke(child) || len(child.Effects) != 0 {
		return image.Point{}, false
	}
	if child.BlendMode != "" && child.BlendMode != "NORMAL" && child.BlendMode != "PASS_THROUGH" {
		return image.Point{}, false
	}
	paints := child.FillPaints
	if len(paints) == 0 {
		paints = child.BackgroundPaints
	}
	if len(paints) != 1 || !child.InheritFillStyle.IsUnset() {
		return image.Point{}, false
	}
	paint := paints[0]
	if paint.Type != "" && paint.Type != "SOLID" {
		return image.Point{}, false
	}
	if paint.BlendMode != "" && paint.BlendMode != "NORMAL" {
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
	return image.Pt(int(tx), int(ty)), true
}

// canDirectSolidFrame 判断带纯色背景且无圆角/无描边/无滤镜的 FRAME 容器是否可直接绘制底色并在共享 Framebuffer 上递归子图层。
func canDirectSolidFrame(scene *kiwiScene, child *KiwiNode, children []*KiwiNode, matrix KiwiMatrix, sx, sy float64, active *image.Alpha, depth int, overrides []*KiwiNode, childWindow renderWindow) (image.Point, bool) {
	if depth >= 64 || active != nil || child.Mask || child.IsStateGroup || len(children) == 0 || child.Size == nil {
		return image.Point{}, false
	}
	if child.Type != "FRAME" {
		return image.Point{}, false
	}
	if child.CornerRadius > 0 || child.CornerIndependent || child.CornerToolIndependent {
		return image.Point{}, false
	}
	if len(child.FillGeometry) != 0 || hasVisibleStroke(child) || len(child.Effects) != 0 {
		return image.Point{}, false
	}
	if child.BlendMode != "" && child.BlendMode != "NORMAL" && child.BlendMode != "PASS_THROUGH" {
		return image.Point{}, false
	}
	if child.EffectiveOpacity() != 1 {
		return image.Point{}, false
	}
	paints := child.FillPaints
	if len(paints) == 0 {
		paints = child.BackgroundPaints
	}
	if len(paints) != 1 || !child.InheritFillStyle.IsUnset() {
		return image.Point{}, false
	}
	paint := paints[0]
	if paint.Type != "" && paint.Type != "SOLID" {
		return image.Point{}, false
	}
	if paint.BlendMode != "" && paint.BlendMode != "NORMAL" {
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

// drawDirectSolidNode 将纯色矩形或圆角矩形按解析扫描行直接合成到 dst，零离屏画布与零蒙版分配。
func drawDirectSolidNode(scene *kiwiScene, dst *image.NRGBA, node *KiwiNode, origin image.Point, clip image.Rectangle, canExpand bool) (image.Rectangle, bool, error) {
	width, height := node.Size.X*scene.scale, node.Size.Y*scene.scale
	if math.Abs(width-math.Round(width)) < 1e-4 {
		width = math.Round(width)
	}
	if math.Abs(height-math.Round(height)) < 1e-4 {
		height = math.Round(height)
	}
	limit := maxRasterPixels
	if node.Type == "FRAME" {
		limit = 24 << 20
	}
	if !isFinitePositive(width) || !isFinitePositive(height) || max(width, height) > 32768 || math.Ceil(width)*math.Ceil(height) > float64(limit) {
		return image.Rectangle{}, false, nil
	}
	rx := min(node.CornerRadius*scene.scale, width/2, height/2)
	if math.IsNaN(rx) || rx < 0 {
		return image.Rectangle{}, false, nil
	}
	radii := [4]float64{rx, rx, rx, rx}
	if node.CornerIndependent || node.CornerToolIndependent {
		radii = [4]float64{}
	}
	for index, has := range []bool{node.HasCornerTopLeft, node.HasCornerTopRight, node.HasCornerBottomLeft, node.HasCornerBottomRight} {
		if has {
			value := [4]float64{node.CornerTopLeft, node.CornerTopRight, node.CornerBottomLeft, node.CornerBottomRight}[index]
			if !paintFinite(value) || value < 0 {
				return image.Rectangle{}, false, nil
			}
			radii[index] = min(value*scene.scale, width/2, height/2)
		}
	}
	paints := node.FillPaints
	if len(paints) == 0 {
		paints = node.BackgroundPaints
	}
	paint := paints[0]
	wInt, hInt := int(math.Ceil(width)), int(math.Ceil(height))
	nodeRect := image.Rect(origin.X, origin.Y, origin.X+wInt, origin.Y+hInt)

	if paint.HasVisible && !paint.Visible {
		return nodeRect, true, nil
	}
	source, err := makeFillSource(paint, node)
	if err != nil {
		return image.Rectangle{}, false, err
	}
	opacity := node.EffectiveOpacity()
	if !paintFinite(opacity) || opacity < 0 || opacity > 1 {
		return image.Rectangle{}, false, nil
	}
	totalOpacity := opacity * source.alpha
	if totalOpacity <= 0 {
		return nodeRect, true, nil
	}
	if scene.incNodes(1) > 16384 {
		return image.Rectangle{}, false, nil
	}
	if canExpand {
		union := dst.Rect.Union(nodeRect)
		if union != dst.Rect {
			if union.Dx() > 32768 || union.Dy() > 32768 || union.Dx()*union.Dy() > maxRasterPixels {
				return image.Rectangle{}, false, nil
			}
			if scene.consumePixels(union.Dx()*union.Dy()) < 0 {
				return image.Rectangle{}, false, nil
			}
			larger := scene.pool.allocNRGBA(union)
			copyNRGBARect(larger, dst, dst.Rect, dst.Rect.Min)
			oldPix := dst.Pix
			*dst = *larger
			scene.pool.releaseBytes(oldPix)
		}
	}
	area := nodeRect.Intersect(dst.Rect)
	if !clip.Empty() {
		area = area.Intersect(clip)
	}
	if area.Empty() {
		return nodeRect, true, nil
	}

	fillR, fillG, fillB := source.color.R, source.color.G, source.color.B
	var alphaLUT [256]byte
	for c := range alphaLUT {
		alphaLUT[c] = paintClampByte(float64(c) * totalOpacity)
	}
	fullA := alphaLUT[255]
	rightFrac := width - math.Trunc(width)
	rightA := fullA
	if rightFrac > 0 {
		rightA = alphaLUT[paintClampByte(255*rightFrac)]
	}

	flatStart := int(math.Ceil(max(radii[0], radii[1])))
	flatEnd := int(math.Floor(height - max(radii[2], radii[3])))

	// 预先构建不透明纯色整行模板，避免平直区域逐像素循环写入。
	var opaqueRowTemplate []byte
	xStartLocal := area.Min.X - origin.X
	xEndLocal := area.Max.X - origin.X
	solidEndLocal := xEndLocal
	if rightFrac > 0 && solidEndLocal == wInt {
		solidEndLocal = wInt - 1
	}
	if fullA == 255 && solidEndLocal > xStartLocal && flatEnd > flatStart {
		rowBytes := (solidEndLocal - xStartLocal) * 4
		opaqueRowTemplate = scene.pool.acquire(rowBytes, false)
		defer scene.pool.releaseBytes(opaqueRowTemplate)
		for i := 0; i < rowBytes; i += 4 {
			opaqueRowTemplate[i], opaqueRowTemplate[i+1], opaqueRowTemplate[i+2], opaqueRowTemplate[i+3] = fillR, fillG, fillB, 255
		}
	}

	var coverage []float64
	for y := area.Min.Y; y < area.Max.Y; y++ {
		localY := y - origin.Y
		di := dst.PixOffset(area.Min.X, y)
		if localY >= flatStart && localY < flatEnd {
			if opaqueRowTemplate != nil {
				copy(dst.Pix[di:di+len(opaqueRowTemplate)], opaqueRowTemplate)
				if solidEndLocal < xEndLocal && rightA > 0 {
					blendSolidPixel(dst.Pix[di+len(opaqueRowTemplate):di+len(opaqueRowTemplate)+4], fillR, fillG, fillB, int(rightA))
				}
				continue
			}
			for lx := xStartLocal; lx < xEndLocal; lx++ {
				a := fullA
				if rightFrac > 0 && lx == wInt-1 {
					a = rightA
				}
				if a > 0 {
					blendSolidPixel(dst.Pix[di:di+4], fillR, fillG, fillB, int(a))
				}
				di += 4
			}
			continue
		}
		// 圆角区域按与 shapeMask 完全一致的 16x 垂直子采样解析计算覆盖率。
		if coverage == nil {
			coverage = make([]float64, wInt)
		} else {
			clear(coverage)
		}
		for sample := 0; sample < pathSubSamples; sample++ {
			sy := float64(localY) + (float64(sample)+0.5)/pathSubSamples
			if sy >= height {
				break
			}
			corner := 0
			if sy > height/2 {
				corner = 2
			}
			inset := func(radius float64) float64 {
				edge := min(sy, height-sy)
				if edge >= radius {
					return 0
				}
				dy := radius - edge
				return radius - math.Sqrt(max(0, radius*radius-dy*dy))
			}
			leftEdge := inset(radii[corner])
			rightEdge := width - inset(radii[corner+1])
			if rightEdge <= leftEdge {
				continue
			}
			addCoverage(coverage, leftEdge, rightEdge, 1.0/pathSubSamples)
		}
		for lx := xStartLocal; lx < xEndLocal; lx++ {
			cov := paintClampByte(255 * coverage[lx])
			if a := alphaLUT[cov]; a > 0 {
				blendSolidPixel(dst.Pix[di:di+4], fillR, fillG, fillB, int(a))
			}
			di += 4
		}
	}
	return nodeRect, true, nil
}

func blendSolidPixel(d []byte, r, g, b byte, a int) {
	if a == 255 || d[3] == 0 {
		d[0], d[1], d[2], d[3] = r, g, b, byte(a)
		return
	}
	if d[3] == 255 {
		inv := 255 - a
		d[0] = byte(div255Round(int(r)*a) + div255Round(int(d[0])*inv))
		d[1] = byte(div255Round(int(g)*a) + div255Round(int(d[1])*inv))
		d[2] = byte(div255Round(int(b)*a) + div255Round(int(d[2])*inv))
		return
	}
	back := int(d[3]) * (255 - a)
	alpha := a*255 + back
	d[0] = byte((int(r)*a*255 + int(d[0])*back + alpha/2) / alpha)
	d[1] = byte((int(g)*a*255 + int(d[1])*back + alpha/2) / alpha)
	d[2] = byte((int(b)*a*255 + int(d[2])*back + alpha/2) / alpha)
	d[3] = byte(div255Round(alpha))
}
