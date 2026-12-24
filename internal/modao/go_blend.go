package modao

import (
	"image"
	"math"

	"golang.org/x/image/draw"
	"golang.org/x/image/math/f64"
)

func isNormalBlendMode(mode string) bool {
	return mode == "" || mode == "NORMAL" || mode == "PASS_THROUGH"
}

func isSupportedBlendMode(mode string) bool {
	switch mode {
	case "", "NORMAL", "PASS_THROUGH",
		"DARKEN", "MULTIPLY", "COLOR_BURN", "LINEAR_BURN",
		"LIGHTEN", "SCREEN", "COLOR_DODGE", "LINEAR_DODGE",
		"OVERLAY", "SOFT_LIGHT", "HARD_LIGHT",
		"DIFFERENCE", "EXCLUSION",
		"HUE", "SATURATION", "COLOR", "LUMINOSITY":
		return true
	default:
		return false
	}
}

func blendHardLight(cb, cs float64) float64 {
	if cs <= 0.5 {
		return cb * (2 * cs)
	}
	s := 2*cs - 1
	return cb + s - cb*s
}

func blendSoftLight(cb, cs float64) float64 {
	if cs <= 0.5 {
		return cb - (1-2*cs)*cb*(1-cb)
	}
	var d float64
	if cb <= 0.25 {
		d = ((16*cb-12)*cb + 4) * cb
	} else {
		d = math.Sqrt(cb)
	}
	return cb + (2*cs-1)*(d-cb)
}

func blendChannel(mode string, cb, cs float64) float64 {
	switch mode {
	case "DARKEN":
		return min(cb, cs)
	case "MULTIPLY":
		return cb * cs
	case "COLOR_BURN":
		// 对齐 FusionCore 自定义平滑版 Color Burn SkSL 着色器（epsilon=0.02 防止分母趋零断层）。
		if cb >= 1 {
			return 1
		}
		return 1 - min(1.0, (1-cb)/max(cs, 0.02))
	case "LINEAR_BURN":
		return max(0, cb+cs-1)
	case "LIGHTEN":
		return max(cb, cs)
	case "SCREEN":
		return cb + cs - cb*cs
	case "COLOR_DODGE":
		// 对齐 FusionCore 自定义平滑版 Color Dodge SkSL 着色器（epsilon=0.03 防止高光断层）。
		if cb <= 0 {
			return 0
		}
		return min(1.0, cb/max(1-cs, 0.03))
	case "LINEAR_DODGE":
		return min(1.0, cb+cs)
	case "OVERLAY":
		return blendHardLight(cs, cb)
	case "HARD_LIGHT":
		return blendHardLight(cb, cs)
	case "SOFT_LIGHT":
		return blendSoftLight(cb, cs)
	case "DIFFERENCE":
		return math.Abs(cb - cs)
	case "EXCLUSION":
		return cb + cs - 2*cb*cs
	default:
		return cs
	}
}

func blendLum(r, g, b float64) float64 {
	return 0.3*r + 0.59*g + 0.11*b
}

func blendSat(r, g, b float64) float64 {
	return max(r, g, b) - min(r, g, b)
}

func blendClipColor(r, g, b float64) (float64, float64, float64) {
	l := blendLum(r, g, b)
	n := min(r, g, b)
	x := max(r, g, b)
	if n < 0 {
		denom := l - n
		if denom > 1e-12 {
			r = l + ((r-l)*l)/denom
			g = l + ((g-l)*l)/denom
			b = l + ((b-l)*l)/denom
		}
	}
	if x > 1 {
		denom := x - l
		if denom > 1e-12 {
			r = l + ((r-l)*(1-l))/denom
			g = l + ((g-l)*(1-l))/denom
			b = l + ((b-l)*(1-l))/denom
		}
	}
	return r, g, b
}

func blendSetLum(r, g, b, l float64) (float64, float64, float64) {
	d := l - blendLum(r, g, b)
	return blendClipColor(r+d, g+d, b+d)
}

func blendSetSat(r, g, b, s float64) (float64, float64, float64) {
	c := [3]float64{r, g, b}
	idx := [3]int{0, 1, 2}
	if c[idx[0]] > c[idx[1]] {
		idx[0], idx[1] = idx[1], idx[0]
	}
	if c[idx[1]] > c[idx[2]] {
		idx[1], idx[2] = idx[2], idx[1]
	}
	if c[idx[0]] > c[idx[1]] {
		idx[0], idx[1] = idx[1], idx[0]
	}
	minI, midI, maxI := idx[0], idx[1], idx[2]
	if c[maxI] > c[minI] {
		c[midI] = ((c[midI] - c[minI]) * s) / (c[maxI] - c[minI])
		c[maxI] = s
	} else {
		c[midI] = 0
		c[maxI] = 0
	}
	c[minI] = 0
	return c[0], c[1], c[2]
}

func blendRGB(mode string, br, bg, bb, sr, sg, sb float64) (float64, float64, float64) {
	switch mode {
	case "HUE":
		r, g, b := blendSetSat(sr, sg, sb, blendSat(br, bg, bb))
		return blendSetLum(r, g, b, blendLum(br, bg, bb))
	case "SATURATION":
		r, g, b := blendSetSat(br, bg, bb, blendSat(sr, sg, sb))
		return blendSetLum(r, g, b, blendLum(br, bg, bb))
	case "COLOR":
		return blendSetLum(sr, sg, sb, blendLum(br, bg, bb))
	case "LUMINOSITY":
		return blendSetLum(br, bg, bb, blendLum(sr, sg, sb))
	default:
		return blendChannel(mode, br, sr), blendChannel(mode, bg, sg), blendChannel(mode, bb, sb)
	}
}

// blendNRGBAMode 按 W3C Compositing & Blending Level 1 规范将单个源像素混合到非预乘目标像素。
func blendNRGBAMode(dst []byte, sr255, sg255, sb255, sa float64, mode string) {
	if sa <= 0 {
		return
	}
	if isNormalBlendMode(mode) {
		da := float64(dst[3]) / 255
		outA := sa + da*(1-sa)
		if outA <= 0 {
			return
		}
		inv := da * (1 - sa)
		dst[0] = paintClampByte((sr255*sa + float64(dst[0])*inv) / outA)
		dst[1] = paintClampByte((sg255*sa + float64(dst[1])*inv) / outA)
		dst[2] = paintClampByte((sb255*sa + float64(dst[2])*inv) / outA)
		dst[3] = paintClampByte(outA * 255)
		return
	}
	da := float64(dst[3]) / 255
	outA := sa + da*(1-sa)
	if outA <= 0 {
		return
	}
	if da == 0 {
		dst[0] = paintClampByte(sr255)
		dst[1] = paintClampByte(sg255)
		dst[2] = paintClampByte(sb255)
		dst[3] = paintClampByte(sa * 255)
		return
	}
	sr, sg, sb := sr255/255, sg255/255, sb255/255
	dr, dg, db := float64(dst[0])/255, float64(dst[1])/255, float64(dst[2])/255
	// FusionCore/Skia 将 LINEAR_DODGE / LINEAR_BURN 实现为预乘色直接加减，
	// 不能按 W3C 的非预乘可分公式计算，否则白色 LINEAR_DODGE 会变成按 (1-dst) 衰减的插值。
	if mode == "LINEAR_DODGE" {
		outAlpha := min(1, sa+da)
		if outAlpha <= 0 {
			return
		}
		r := clamp01(min(1, sr*sa+dr*da) / outAlpha)
		g := clamp01(min(1, sg*sa+dg*da) / outAlpha)
		b := clamp01(min(1, sb*sa+db*da) / outAlpha)
		dst[0] = paintClampByte(r * 255)
		dst[1] = paintClampByte(g * 255)
		dst[2] = paintClampByte(b * 255)
		dst[3] = paintClampByte(outAlpha * 255)
		return
	}
	if mode == "LINEAR_BURN" {
		outAlpha := max(0, sa+da-sa*da)
		if outAlpha <= 0 {
			dst[0], dst[1], dst[2], dst[3] = 0, 0, 0, 0
			return
		}
		r := clamp01(max(0, sr*sa+dr*da-sa*da) / outAlpha)
		g := clamp01(max(0, sg*sa+dg*da-sa*da) / outAlpha)
		b := clamp01(max(0, sb*sa+db*da-sa*da) / outAlpha)
		dst[0] = paintClampByte(r * 255)
		dst[1] = paintClampByte(g * 255)
		dst[2] = paintClampByte(b * 255)
		dst[3] = paintClampByte(outAlpha * 255)
		return
	}
	br, bg, bb := blendRGB(mode, dr, dg, db, sr, sg, sb)
	wSrc := (1 - da) * sa
	wDst := (1 - sa) * da
	wBld := sa * da
	dst[0] = paintClampByte(((wSrc*sr + wDst*dr + wBld*br) / outA) * 255)
	dst[1] = paintClampByte(((wSrc*sg + wDst*dg + wBld*bg) / outA) * 255)
	dst[2] = paintClampByte(((wSrc*sb + wDst*db + wBld*bb) / outA) * 255)
	dst[3] = paintClampByte(outA * 255)
}

func compositeBlendedPixelsClipped(dst, src *image.NRGBA, mask *image.Alpha, rect, clip image.Rectangle, mode string) {
	area := rect.Intersect(dst.Rect)
	if mask != nil {
		area = area.Intersect(mask.Rect)
	}
	if !clip.Empty() {
		area = area.Intersect(clip)
	}
	if area.Empty() {
		return
	}
	runRows := func(start, end int) error {
		for y := area.Min.Y + start; y < area.Min.Y+end; y++ {
			si := src.PixOffset(src.Rect.Min.X+area.Min.X-rect.Min.X, src.Rect.Min.Y+y-rect.Min.Y)
			di := dst.PixOffset(area.Min.X, y)
			var mi int
			if mask != nil {
				mi = mask.PixOffset(area.Min.X, y)
			}
			for x := 0; x < area.Dx(); x++ {
				sa := float64(src.Pix[si+3]) / 255
				if mask != nil {
					sa *= float64(mask.Pix[mi]) / 255
					mi++
				}
				if sa > 0 {
					blendNRGBAMode(dst.Pix[di:di+4], float64(src.Pix[si]), float64(src.Pix[si+1]), float64(src.Pix[si+2]), sa, mode)
				}
				si += 4
				di += 4
			}
		}
		return nil
	}
	if area.Dx()*area.Dy() >= 128<<10 {
		_ = parallelRanges(area.Dy(), runRows)
	} else {
		_ = runRows(0, area.Dy())
	}
}

func drawLayerBlended(dst *image.NRGBA, src *image.NRGBA, matrix f64.Aff3, mask *image.Alpha, clip image.Rectangle, mode string, pool *pixelPool) {
	if isNormalBlendMode(mode) {
		drawLayerClipped(dst, src, matrix, mask, clip)
		return
	}
	if matrix[0] == 1 && matrix[1] == 0 && matrix[3] == 0 && matrix[4] == 1 && matrix[2] == math.Round(matrix[2]) && matrix[5] == math.Round(matrix[5]) {
		rect := src.Bounds().Add(image.Pt(int(matrix[2]), int(matrix[5])))
		compositeBlendedPixelsClipped(dst, src, mask, rect, clip, mode)
		return
	}
	w, h := float64(src.Rect.Dx()), float64(src.Rect.Dy())
	minX := matrix[2] + min(0.0, matrix[0]*w) + min(0.0, matrix[1]*h)
	minY := matrix[5] + min(0.0, matrix[3]*w) + min(0.0, matrix[4]*h)
	maxX := matrix[2] + max(0.0, matrix[0]*w) + max(0.0, matrix[1]*h)
	maxY := matrix[5] + max(0.0, matrix[3]*w) + max(0.0, matrix[4]*h)
	bounds := image.Rect(int(math.Floor(minX)), int(math.Floor(minY)), int(math.Ceil(maxX)), int(math.Ceil(maxY))).Intersect(dst.Rect)
	if !clip.Empty() {
		bounds = bounds.Intersect(clip)
	}
	if bounds.Empty() {
		return
	}
	shifted := f64.Aff3{matrix[0], matrix[1], matrix[2] - float64(bounds.Min.X), matrix[3], matrix[4], matrix[5] - float64(bounds.Min.Y)}
	warped := pool.allocNRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
	defer pool.releaseNRGBA(warped)
	draw.BiLinear.Transform(warped, shifted, src, src.Bounds(), draw.Src, nil)
	compositeBlendedPixelsClipped(dst, warped, mask, bounds, clip, mode)
}
