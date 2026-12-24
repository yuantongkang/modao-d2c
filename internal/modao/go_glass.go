package modao

import (
	"context"
	"os"
	"errors"
	"fmt"
	"image"
	"math"

	"golang.org/x/image/math/f64"
)

// glassBlurSigma converts the Kiwi GLASS blur radius to a Gaussian sigma.
// FusionCore derives the backdrop snapshot blur from Skia's radius-to-sigma
// conversion (roughly radius*0.57735 + 0.5) and the snapshot is sampled at
// half density when composited back to the export scale.
func glassBlurSigma(effect KiwiEffect, scale float64) float64 {
	radius := math.Abs(effect.Radius)
	if radius <= 0 {
		return 0
	}
	return (radius*0.5773502691896258 + 0.5) * 0.5 * scale
}

func glassColorMatrix(red, green, blue, saturation, brightness float64) (float64, float64, float64) {
	gain := 1 + brightness*0.0085
	factor := 1 + saturation/100
	const (
		lumaR = 0.2126
		lumaG = 0.7152
		lumaB = 0.0722
	)
	r := gain * ((lumaR+factor*(1-lumaR))*red + lumaG*(1-factor)*green + lumaB*(1-factor)*blue)
	g := gain * (lumaR*(1-factor)*red + (lumaG+factor*(1-lumaG))*green + lumaB*(1-factor)*blue)
	b := gain * (lumaR*(1-factor)*red + lumaG*(1-factor)*green + (lumaB+factor*(1-lumaB))*blue)
	return r, g, b
}

type glassSDF struct {
	width  int
	height int
	pad    int
	values []float32
	nx     []float32
	ny     []float32
}

func (sdf *glassSDF) lookup(gridX, gridY float64) (value, nx, ny float64) {
	gx := gridX + float64(sdf.pad)
	gy := gridY + float64(sdf.pad)
	maxX := float64(len(sdf.values)/sdf.height - 1)
	maxY := float64(sdf.height - 1)
	gx = max(0, min(maxX, gx))
	gy = max(0, min(maxY, gy))
	x0, y0 := int(math.Floor(gx)), int(math.Floor(gy))
	x1, y1 := min(x0+1, int(maxX)), min(y0+1, int(maxY))
	fx, fy := gx-float64(x0), gy-float64(y0)
	gridW := int(maxX) + 1
	i00 := y0*gridW + x0
	i10 := y0*gridW + x1
	i01 := y1*gridW + x0
	i11 := y1*gridW + x1
	w00 := (1 - fx) * (1 - fy)
	w10 := fx * (1 - fy)
	w01 := (1 - fx) * fy
	w11 := fx * fy
	value = float64(sdf.values[i00])*w00 + float64(sdf.values[i10])*w10 + float64(sdf.values[i01])*w01 + float64(sdf.values[i11])*w11
	nx = float64(sdf.nx[i00])*w00 + float64(sdf.nx[i10])*w10 + float64(sdf.nx[i01])*w01 + float64(sdf.nx[i11])*w11
	ny = float64(sdf.ny[i00])*w00 + float64(sdf.ny[i10])*w10 + float64(sdf.ny[i01])*w01 + float64(sdf.ny[i11])*w11
	return value, nx, ny
}

const glassSDFPad = 4

func buildGlassSDF(mask *image.Alpha, scale float64) *glassSDF {
	width, height := mask.Rect.Dx(), mask.Rect.Dy()
	pad := glassSDFPad
	gridW, gridH := width+pad*2, height+pad*2
	total := gridW * gridH
	inside := make([]bool, total)
	hasInside := false
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			if mask.AlphaAt(mask.Rect.Min.X+x, mask.Rect.Min.Y+y).A >= 128 {
				inside[(y+pad)*gridW+(x+pad)] = true
				hasInside = true
			}
		}
	}
	distToOutside := squaredDistanceTransform(inside, gridW, gridH, false)
	distToInside := squaredDistanceTransform(inside, gridW, gridH, true)
	values := make([]float32, total)
	invScale := 1 / scale
	const inf = 1e30
	for i := range values {
		if inside[i] {
			if !hasInside || distToOutside[i] >= inf {
				values[i] = 0
				continue
			}
			// 像素中心到布尔边界中点的距离比中心到最近外部像素少半个像素。
			values[i] = float32(-(math.Sqrt(distToOutside[i]) - 0.5) * invScale)
		} else {
			if distToInside[i] >= inf {
				values[i] = float32(1e6)
				continue
			}
			values[i] = float32((math.Sqrt(distToInside[i]) - 0.5) * invScale)
		}
	}
	nx := make([]float32, total)
	ny := make([]float32, total)
	for y := 0; y < gridH; y++ {
		ym := max(0, y-1)
		yp := min(gridH-1, y+1)
		for x := 0; x < gridW; x++ {
			xm := max(0, x-1)
			xp := min(gridW-1, x+1)
			gx := float64(values[y*gridW+xp] - values[y*gridW+xm])
			gy := float64(values[yp*gridW+x] - values[ym*gridW+x])
			length := math.Hypot(gx, gy)
			if length > 1e-6 {
				nx[y*gridW+x] = float32(gx / length)
				ny[y*gridW+x] = float32(gy / length)
			}
		}
	}
	return &glassSDF{width: gridW, height: gridH, pad: pad, values: values, nx: nx, ny: ny}
}

// squaredDistanceTransform 计算每个像素到最近目标像素（目标值为 true）的平方欧氏距离。
func squaredDistanceTransform(inside []bool, width, height int, targetInside bool) []float64 {
	const inf = 1e30
	total := width * height
	rows := make([]float64, total)
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			isTarget := inside[y*width+x] == targetInside
			if isTarget {
				rows[y*width+x] = 0
			} else {
				rows[y*width+x] = inf
			}
		}
	}
	lineIn := make([]float64, max(width, height))
	lineOut := make([]float64, max(width, height))
	// 先按列做一维距离变换，再按行做第二维。
	for x := 0; x < width; x++ {
		for y := 0; y < height; y++ {
			lineIn[y] = rows[y*width+x]
		}
		dt1dSquared(lineIn[:height], lineOut[:height])
		for y := 0; y < height; y++ {
			rows[y*width+x] = lineOut[y]
		}
	}
	result := make([]float64, total)
	for y := 0; y < height; y++ {
		copy(lineIn[:width], rows[y*width:y*width+width])
		dt1dSquared(lineIn[:width], lineOut[:width])
		copy(result[y*width:y*width+width], lineOut[:width])
	}
	return result
}

func dt1dSquared(source, destination []float64) {
	const inf = 1e30
	n := len(source)
	if n == 0 {
		return
	}
	v := make([]int, n)
	z := make([]float64, n+1)
	k := -1
	for q := 0; q < n; q++ {
		if source[q] >= inf/2 {
			continue
		}
		if k < 0 {
			k = 0
			v[0] = q
			z[0] = -inf
			z[1] = inf
			continue
		}
		var s float64
		for {
			p := v[k]
			s = ((source[q] + float64(q*q)) - (source[p] + float64(p*p))) / float64(2*(q-p))
			if k == 0 || s > z[k] {
				break
			}
			k--
		}
		k++
		v[k] = q
		z[k] = s
		z[k+1] = inf
	}
	if k < 0 {
		for q := range destination {
			destination[q] = inf
		}
		return
	}
	idx := 0
	for q := 0; q < n; q++ {
		for z[idx+1] < float64(q) {
			idx++
		}
		p := v[idx]
		destination[q] = float64((q-p)*(q-p)) + source[p]
	}
}

func sampleMaskBilinear(mask *image.Alpha, x, y float64) float64 {
	// x,y 使用像素中心为 index+0.5 的连续坐标。
	bounds := mask.Bounds()
	maxX, maxY := bounds.Dx()-1, bounds.Dy()-1
	fx := x - 0.5 + float64(bounds.Min.X)
	fy := y - 0.5 + float64(bounds.Min.Y)
	x0, y0 := int(math.Floor(fx)), int(math.Floor(fy))
	x1, y1 := min(max(x0+1, 0), maxX), min(max(y0+1, 0), maxY)
	x0, y0 = min(max(x0, 0), maxX), min(max(y0, 0), maxY)
	dx, dy := fx-float64(int(math.Floor(fx))), fy-float64(int(math.Floor(fy)))
	if fx < 0 {
		dx = 0
	}
	if fy < 0 {
		dy = 0
	}
	a00 := float64(mask.AlphaAt(bounds.Min.X+x0, bounds.Min.Y+y0).A)
	a10 := float64(mask.AlphaAt(bounds.Min.X+x1, bounds.Min.Y+y0).A)
	a01 := float64(mask.AlphaAt(bounds.Min.X+x0, bounds.Min.Y+y1).A)
	a11 := float64(mask.AlphaAt(bounds.Min.X+x1, bounds.Min.Y+y1).A)
	return (a00*(1-dx)*(1-dy) + a10*dx*(1-dy) + a01*(1-dx)*dy + a11*dx*dy) / 255
}

func samplePremultipliedBilinear(img *image.NRGBA, x, y float64) (r, g, b, a float64) {
	bounds := img.Bounds()
	maxX, maxY := bounds.Dx()-1, bounds.Dy()-1
	fx := x - 0.5 + float64(bounds.Min.X)
	fy := y - 0.5 + float64(bounds.Min.Y)
	x0f, y0f := math.Floor(fx), math.Floor(fy)
	x0, y0 := int(x0f), int(y0f)
	dx, dy := fx-x0f, fy-y0f
	if x0 < 0 {
		x0 = 0
		dx = 0
	}
	if y0 < 0 {
		y0 = 0
		dy = 0
	}
	if x0 > maxX {
		x0 = maxX
		dx = 0
	}
	if y0 > maxY {
		y0 = maxY
		dy = 0
	}
	x1 := min(x0+1, maxX)
	y1 := min(y0+1, maxY)
	sample := func(px, py int, weight float64) {
		off := img.PixOffset(bounds.Min.X+px, bounds.Min.Y+py)
		alpha := float64(img.Pix[off+3]) / 255
		a += alpha * weight
		r += (float64(img.Pix[off]) / 255) * alpha * weight
		g += (float64(img.Pix[off+1]) / 255) * alpha * weight
		b += (float64(img.Pix[off+2]) / 255) * alpha * weight
	}
	sample(x0, y0, (1-dx)*(1-dy))
	sample(x1, y0, dx*(1-dy))
	sample(x0, y1, (1-dx)*dy)
	sample(x1, y1, dx*dy)
	return r, g, b, a
}

func smoothstep(edge0, edge1, value float64) float64 {
	if edge0 == edge1 {
		if value < edge0 {
			return 0
		}
		return 1
	}
	t := (value - edge0) / (edge1 - edge0)
	if t <= 0 {
		return 0
	}
	if t >= 1 {
		return 1
	}
	return t * t * (3 - 2*t)
}

type glassBoxGeometry struct {
	halfW, halfH float64
	corners      [4]float64 // TL, TR, BR, BL，设计坐标单位
	smoothing    float64
	analytic     bool
}

func glassGeometryForNode(node *KiwiNode) glassBoxGeometry {
	if node == nil || node.Size == nil || !isFinitePositive(node.Size.X) || !isFinitePositive(node.Size.Y) {
		return glassBoxGeometry{}
	}
	geom := glassBoxGeometry{halfW: node.Size.X * 0.5, halfH: node.Size.Y * 0.5, smoothing: node.CornerSmoothing}
	switch node.Type {
	case "ELLIPSE":
		r := min(geom.halfW, geom.halfH)
		geom.corners = [4]float64{r, r, r, r}
		geom.analytic = true
		return geom
	case "FRAME", "RECTANGLE", "ROUNDED_RECTANGLE":
	default:
		return geom
	}
	rx := min(node.CornerRadius, min(geom.halfW, geom.halfH))
	radii := [4]float64{rx, rx, rx, rx}
	if node.CornerIndependent || node.CornerToolIndependent {
		radii = [4]float64{}
	}
	for index, has := range []bool{node.HasCornerTopLeft, node.HasCornerTopRight, node.HasCornerBottomLeft, node.HasCornerBottomRight} {
		if has {
			value := [4]float64{node.CornerTopLeft, node.CornerTopRight, node.CornerBottomLeft, node.CornerBottomRight}[index]
			if paintFinite(value) && value >= 0 {
				radii[index] = min(value, min(geom.halfW, geom.halfH))
			}
		}
	}
	// Kiwi 圆角顺序 TL/TR/BL/BR，着色器角点顺序 (x,y) 象限为 TL/TR/BR/BL。
	geom.corners = [4]float64{radii[0], radii[1], radii[3], radii[2]}
	geom.analytic = geom.smoothing == 0
	return geom
}

func glassSign(v float64) float64 {
	if v > 0 {
		return 1
	}
	if v < 0 {
		return -1
	}
	return 0
}

func glassSelectCorner(pX, pY float64, corners [4]float64) float64 {
	var r0, r1 float64
	if pX > 0 {
		r0, r1 = corners[1], corners[2]
	} else {
		r0, r1 = corners[0], corners[3]
	}
	if pY > 0 {
		return r1
	}
	return r0
}

func glassSafeNormalize(x, y, fallbackX, fallbackY float64) (float64, float64) {
	len2 := x*x + y*y
	if len2 <= 1e-8 {
		return fallbackX, fallbackY
	}
	inv := 1 / math.Sqrt(len2)
	return x * inv, y * inv
}

// glassNormalWithInset 对齐 FusionCore shader 的 getGlassRectNormalWithInset。
func glassNormalWithInset(pX, pY, halfW, halfH float64, corners [4]float64, flatInset, localPixelSize float64) (float64, float64) {
	cornerRad := glassSelectCorner(pX, pY, corners)
	r := min(min(halfW, halfH), cornerRad)
	dx := math.Abs(pX) - (halfW - r)
	dy := math.Abs(pY) - (halfH - r)
	flatScale := 0.0
	if flatInset >= cornerRad {
		flatScale = 1
	}
	if max(dx, dy) <= -flatInset*flatScale {
		return 0, 0
	}
	if cornerRad <= 0.0001 {
		if localPixelSize <= 0.0001 {
			localPixelSize = 0.5
		}
		xWeight := smoothstep(-localPixelSize, localPixelSize, dx-dy)
		return xWeight * glassSign(pX), (1 - xWeight) * glassSign(pY)
	}
	add := max(-min(dx, dy), 0.0)
	nx, ny := glassSafeNormalize(dx+add, dy+add, 0.5, 0.5)
	return nx * glassSign(pX), ny * glassSign(pY)
}

func glassBoxDistance(pX, pY, halfW, halfH float64, corners [4]float64) float64 {
	cornerRad := glassSelectCorner(pX, pY, corners)
	r := min(min(halfW, halfH), cornerRad)
	if r <= 0 {
		dx := math.Abs(pX) - halfW
		dy := math.Abs(pY) - halfH
		return math.Hypot(max(dx, 0), max(dy, 0)) + min(max(dx, dy), 0)
	}
	dx := math.Abs(pX) - (halfW - r)
	dy := math.Abs(pY) - (halfH - r)
	return math.Hypot(max(dx, 0), max(dy, 0)) + min(max(dx, dy), 0) - r
}

func glassSpecularLight(cornerRad, nx, ny, lx, ly, falloff float64) float64 {
	dot := math.Abs(nx*lx + ny*ly)
	spec := smoothstep(falloff, 1, dot)
	if cornerRad > 0.0001 {
		return spec
	}
	normalWeight := math.Abs(nx) + math.Abs(ny)
	if normalWeight <= 0.0001 {
		return spec
	}
	xSpec := smoothstep(falloff, 1, math.Abs(lx))
	ySpec := smoothstep(falloff, 1, math.Abs(ly))
	return ySpec + (xSpec-ySpec)*(math.Abs(nx)/normalWeight)
}

func (scene *kiwiScene) glassBackdrop(ctx context.Context, dst *image.NRGBA, shape *image.Alpha, placement f64.Aff3, active *image.Alpha, effect KiwiEffect, scale float64, canvas image.Rectangle, node *KiwiNode) error {
	if os.Getenv("DEBUG_NO_GLASS") != "" {
		return nil
	}
	if err := validateEffectRadius(effect.Radius, scale); err != nil {
		return err
	}
	if err := validateEffectBlurOp(effect.BlurOpType); err != nil {
		return err
	}
	if effect.HasVisible && !effect.Visible {
		return nil
	}
	if !effectFinite(scale) || scale <= 0 || scale > 1024 {
		return errors.New("渲染倍率必须是有限正数")
	}
	det := placement[0]*placement[4] - placement[1]*placement[3]
	if math.Abs(det) < 1e-12 {
		return errors.New("玻璃图层变换不可逆")
	}
	w, h := float64(shape.Rect.Dx()), float64(shape.Rect.Dy())
	x0 := placement[2] + min(0.0, placement[0]*w) + min(0.0, placement[1]*h)
	y0 := placement[5] + min(0.0, placement[3]*w) + min(0.0, placement[4]*h)
	x1 := placement[2] + max(0.0, placement[0]*w) + max(0.0, placement[1]*h)
	y1 := placement[5] + max(0.0, placement[3]*w) + max(0.0, placement[4]*h)
	visible := image.Rect(int(math.Floor(x0-1e-4)), int(math.Floor(y0-1e-4)), int(math.Ceil(x1+1e-4)), int(math.Ceil(y1+1e-4))).Intersect(dst.Rect)
	if !canvas.Empty() {
		// 画布内部裁剪不改变背景采样，但可减少最终写回范围。
		_ = canvas
	}
	if visible.Empty() {
		return nil
	}
	sigma := glassBlurSigma(effect, scale)
	padding := int(math.Ceil(sigma*3)) + 2
	region := visible.Inset(-padding).Intersect(dst.Rect)
	if region.Empty() {
		return nil
	}
	if uint64(region.Dx())*uint64(region.Dy()) > effectMaxPixels {
		return fmt.Errorf("%w：玻璃背景范围过大", ErrGoRenderUnsupported)
	}
	local := allocNRGBARaw(image.Rect(0, 0, region.Dx(), region.Dy()))
	copyNRGBARect(local, dst, local.Rect, region.Min)
	defer releaseNRGBA(local)
	blurred, err := blurGlassPremultiplied(ctx, local, sigma)
	if err != nil {
		return err
	}

	geom := glassGeometryForNode(node)
	shapeW, shapeH := float64(shape.Rect.Dx()), float64(shape.Rect.Dy())
	halfW, halfH := shapeW*0.5/scale, shapeH*0.5/scale
	if geom.analytic {
		halfW, halfH = geom.halfW, geom.halfH
	} else {
		geom = glassBoxGeometry{halfW: halfW, halfH: halfH}
	}
	minHalf := min(halfW, halfH)
	var sdf *glassSDF
	if !geom.analytic {
		sdf = buildGlassSDF(shape, scale)
	}
	clampedCorners := geom.corners
	for i := range clampedCorners {
		clampedCorners[i] = min(clampedCorners[i], minHalf)
	}

	invDet := 1 / det
	for py := visible.Min.Y; py < visible.Max.Y; py++ {
		if py&7 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		dy := float64(py) + 0.5
		for px := visible.Min.X; px < visible.Max.X; px++ {
			dx := float64(px) + 0.5
			// placement 将形状像素连续坐标映射到目标画布像素连续坐标。
			localPixelX := (placement[4]*(dx-placement[2]) - placement[1]*(dy-placement[5])) * invDet
			localPixelY := (-placement[3]*(dx-placement[2]) + placement[0]*(dy-placement[5])) * invDet
			if localPixelX < 0 || localPixelY < 0 || localPixelX >= shapeW || localPixelY >= shapeH {
				continue
			}
			coverage := sampleMaskBilinear(shape, localPixelX, localPixelY)
			if coverage <= 0 {
				continue
			}
			if active != nil {
				if !image.Pt(px, py).In(active.Rect) {
					continue
				}
				coverage *= float64(active.AlphaAt(px, py).A) / 255
			}
			if coverage <= 0 {
				continue
			}
			localXDesign := localPixelX / scale
			localYDesign := localPixelY / scale
			pBoxX := localXDesign - halfW
			pBoxY := localYDesign - halfH
			var boxDist, edgeNx, edgeNy float64
			if geom.analytic {
				boxDist = glassBoxDistance(pBoxX, pBoxY, halfW, halfH, clampedCorners)
			} else {
				boxDist, edgeNx, edgeNy = sdf.lookup(localPixelX-0.5, localPixelY-0.5)
			}
			depth := math.Abs(effect.RefractionRadius)
			if depth <= 0 {
				depth = 0
			}
			refractionDistance := min(minHalf, depth)
			bevelSize := effect.BevelSize
			if !effectFinite(bevelSize) || bevelSize <= 0 {
				// FusionCore 对未显式设置 bevelSize 的液态玻璃默认按 1 处理。
				bevelSize = 1
			}
			bevelSize = min(bevelSize, max(0, minHalf))
			if geom.analytic {
				effCorners := clampedCorners
				for i := range effCorners {
					effCorners[i] = max(effCorners[i], refractionDistance)
				}
				edgeNx, edgeNy = glassNormalWithInset(pBoxX, pBoxY, halfW, halfH, effCorners, bevelSize, 1/scale)
			} else {
				radialLength := math.Hypot(pBoxX, pBoxY)
				radialNx, radialNy := 0.0, 0.0
				if radialLength > 1e-6 {
					radialNx, radialNy = pBoxX/radialLength, pBoxY/radialLength
				} else {
					radialNx, radialNy = edgeNx, edgeNy
				}
				if edgeNx == 0 && edgeNy == 0 {
					edgeNx, edgeNy = radialNx, radialNy
				}
			}
			radialNx, radialNy := glassSafeNormalize(pBoxX, pBoxY, edgeNx, edgeNy)
			splay := max(0, min(1, effect.Splay))
			glassNx := edgeNx*(1-splay) + radialNx*splay
			glassNy := edgeNy*(1-splay) + radialNy*splay
			refractionStrength := math.Abs(effect.RefractionIntensity)
			refractionSign := 1.0
			if effect.RefractionIntensity < 0 {
				refractionSign = -1
			}
			bevelA := -refractionDistance - bevelSize
			refractionArea := 0.0
			if denom := -bevelSize - bevelA; denom > 0 {
				refractionArea = max(0, min(1, (boxDist-bevelA)/denom))
			}
			dishMult := math.Pow(refractionArea, 3.5) * refractionDistance
			maxOffset := 0.999 * refractionDistance
			dishOffset := max(-maxOffset, min(maxOffset, dishMult*refractionStrength))
			bevelOffset := refractionStrength * 0.2 * maxOffset
			isBevel := 0.0
			if denom := max(0, -bevelSize*0.3-(-bevelSize-0.0001)); denom > 0 {
				isBevel = max(0, min(1, (boxDist-(-bevelSize-0.0001))/denom))
			}
			refractionOffset := dishOffset*(1-isBevel) + bevelOffset*isBevel
			refrDirX := -glassNx * refractionOffset * refractionSign
			refrDirY := -glassNy * refractionOffset * refractionSign

			sampleDesignX := localXDesign + refrDirX
			sampleDesignY := localYDesign + refrDirY
			sampleDstX := placement[0]*(sampleDesignX*scale) + placement[1]*(sampleDesignY*scale) + placement[2]
			sampleDstY := placement[3]*(sampleDesignX*scale) + placement[4]*(sampleDesignY*scale) + placement[5]
			sx := sampleDstX - float64(region.Min.X)
			sy := sampleDstY - float64(region.Min.Y)
			dispersion := math.Abs(effect.ChromaticAberration) * 10
			var sampledR, sampledG, sampledB, sampledA float64
			if dispersion < 0.001 {
				sampledR, sampledG, sampledB, sampledA = samplePremultipliedBilinear(blurred, sx, sy)
			} else {
				chromaAmt := dispersion * 0.02
				const invKernel = 0.142857149
				var accumR, accumG, accumB, accumA, sum float64
				for i := 0; i < 8; i++ {
					fi := float64(i)*invKernel - 0.5
					window := 1 - math.Abs(fi*2)
					rr, _, _, ra := samplePremultipliedBilinear(blurred, sx+((fi+0.5)*chromaAmt)*refrDirX*scale, sy+((fi+0.5)*chromaAmt)*refrDirY*scale)
					_, gg, _, ga := samplePremultipliedBilinear(blurred, sx+(fi*chromaAmt)*refrDirX*scale, sy+(fi*chromaAmt)*refrDirY*scale)
					_, _, bb, ba := samplePremultipliedBilinear(blurred, sx+((fi-0.5)*chromaAmt)*refrDirX*scale, sy+((fi-0.5)*chromaAmt)*refrDirY*scale)
					alpha := max(max(ra, ga), ba)
					if alpha == 0 && (rr+gg+bb) == 0 {
						continue
					}
					accumR += rr * window
					accumG += gg * window
					accumB += bb * window
					accumA += alpha * window
					sum += window
				}
				if sum > 0 {
					sampledR, sampledG, sampledB, sampledA = accumR/sum, accumG/sum, accumB/sum, accumA/sum
				}
			}

			rimStart := -bevelSize - 0.001
			rimEnd := -bevelSize * 0.2
			localPixelSize := 1 / scale
			if bevelSize > 0.0001 {
				rimStart = min(rimStart, rimEnd-1.1*localPixelSize)
			}
			rim := smoothstep(rimStart, rimEnd, boxDist)
			lightIntensity := effect.SpecularIntensity
			highlight := 0.0
			shade := 0.0
			if effect.UniformLight {
				highlight = rim * lightIntensity
			} else {
				frameRot := math.Atan2(placement[3], placement[0])
				specularAngle := effect.SpecularAngle*(2*math.Pi/360) + frameRot + math.Pi/2
				lightDirX, lightDirY := math.Cos(specularAngle), math.Sin(specularAngle)
				dot := glassNx*lightDirX + glassNy*lightDirY
				specularLight := 0.0
				if geom.analytic {
					specularInset := max(bevelSize, -rimStart)
					specNx, specNy := glassNormalWithInset(pBoxX, pBoxY, halfW, halfH, clampedCorners, specularInset, localPixelSize)
					cornerRad := glassSelectCorner(pBoxX, pBoxY, clampedCorners)
					specularLight = glassSpecularLight(cornerRad, specNx, specNy, lightDirX, lightDirY, 0.35)
				} else {
					specularLight = smoothstep(0.35, 1, math.Abs(dot))
				}
				highlight = specularLight * rim * lightIntensity
				shadeSize := refractionDistance
				denom := max(1e-6, (-bevelSize+0.0001)-(-shadeSize))
				shadeMult := math.Pow(max(0, min(1, (boxDist-(-shadeSize))/denom)), 2)
				shadeAmt := dot * refractionSign
				shade = shadeAmt * shadeMult * 0.05 * lightIntensity
			}
			// pass 0: refracted backdrop + dish shade + rim contribution, then color matrix.
			baseR := sampledR + shade + highlight
			baseG := sampledG + shade + highlight
			baseB := sampledB + shade + highlight
			baseA := sampledA
			if baseA < 1e-6 {
				baseR, baseG, baseB = 0, 0, 0
			} else {
				baseR /= baseA
				baseG /= baseA
				baseB /= baseA
			}
			baseR, baseG, baseB = glassColorMatrix(baseR, baseG, baseB, effect.Saturation, effect.Brightness)
			baseR = max(0, min(1, baseR)) * baseA
			baseG = max(0, min(1, baseG)) * baseA
			baseB = max(0, min(1, baseB)) * baseA

			// pass 1: highlight overlay with alpha = max(rgb), blended ONE, ONE_MINUS_SRC_ALPHA.
			overlayRaw := max(0, min(1, highlight))
			overlayA := overlayRaw
			overlayR, overlayG, overlayB := overlayRaw, overlayRaw, overlayRaw
			if overlayA > 1e-6 {
				ur := overlayR / overlayA
				ug := overlayG / overlayA
				ub := overlayB / overlayA
				ur, ug, ub = glassColorMatrix(ur, ug, ub, effect.Saturation, effect.Brightness)
				overlayR = max(0, min(1, ur)) * overlayA
				overlayG = max(0, min(1, ug)) * overlayA
				overlayB = max(0, min(1, ub)) * overlayA
			}
			finalR := overlayR + baseR*(1-overlayA)
			finalG := overlayG + baseG*(1-overlayA)
			finalB := overlayB + baseB*(1-overlayA)
			finalA := overlayA + baseA*(1-overlayA)

			off := dst.PixOffset(px, py)
			dstA := float64(dst.Pix[off+3]) / 255
			dstR := float64(dst.Pix[off]) / 255 * dstA
			dstG := float64(dst.Pix[off+1]) / 255 * dstA
			dstB := float64(dst.Pix[off+2]) / 255 * dstA
			invCov := 1 - coverage
			outA := coverage*finalA + invCov*dstA
			if outA <= 0 {
				dst.Pix[off], dst.Pix[off+1], dst.Pix[off+2], dst.Pix[off+3] = 0, 0, 0, 0
				continue
			}
			outR := (coverage*finalR + invCov*dstR) / outA
			outG := (coverage*finalG + invCov*dstG) / outA
			outB := (coverage*finalB + invCov*dstB) / outA
			dst.Pix[off] = uint8(math.Round(max(0, min(1, outR)) * 255))
			dst.Pix[off+1] = uint8(math.Round(max(0, min(1, outG)) * 255))
			dst.Pix[off+2] = uint8(math.Round(max(0, min(1, outB)) * 255))
			dst.Pix[off+3] = uint8(math.Round(max(0, min(1, outA)) * 255))
		}
	}
	return nil
}

// blurGlassPremultiplied 使用精确的可分离高斯核处理玻璃背景快照。
// 整数 box 近似在极小半径下会把 sigma=0.8 放大到 1.4，导致 ultra-thin 材质失去折射细节。
func blurGlassPremultiplied(ctx context.Context, img *image.NRGBA, sigma float64) (*image.NRGBA, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if sigma <= 1e-6 {
		return cloneEffectImage(img), nil
	}
	width, height := img.Bounds().Dx(), img.Bounds().Dy()
	radius := int(math.Ceil(sigma * 3))
	if radius < 1 {
		radius = 1
	}
	if radius > 128 {
		return nil, fmt.Errorf("%w：玻璃模糊半径过大", ErrGoRenderUnsupported)
	}
	kernel := make([]float64, radius*2+1)
	sum := 0.0
	inv2Sigma2 := 1 / (2 * sigma * sigma)
	for i := -radius; i <= radius; i++ {
		w := math.Exp(-float64(i*i) * inv2Sigma2)
		kernel[i+radius] = w
		sum += w
	}
	for i := range kernel {
		kernel[i] /= sum
	}
	bounds := img.Bounds()
	src := make([]float64, width*height*4)
	for y := 0; y < height; y++ {
		row := img.Pix[img.PixOffset(bounds.Min.X, bounds.Min.Y+y):]
		base := y * width * 4
		for x := 0; x < width; x++ {
			off := x * 4
			alpha := float64(row[off+3]) / 255
			src[base+off] = float64(row[off]) / 255 * alpha
			src[base+off+1] = float64(row[off+1]) / 255 * alpha
			src[base+off+2] = float64(row[off+2]) / 255 * alpha
			src[base+off+3] = alpha
		}
	}
	temp := make([]float64, width*height*4)
	horizontal := func(start, end int) error {
		for y := start; y < end; y++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			rowBase := y * width * 4
			for x := 0; x < width; x++ {
				var r, g, b, a float64
				for k := -radius; k <= radius; k++ {
					sx := x + k
					if sx < 0 {
						sx = 0
					} else if sx >= width {
						sx = width - 1
					}
					weight := kernel[k+radius]
					off := rowBase + sx*4
					r += src[off] * weight
					g += src[off+1] * weight
					b += src[off+2] * weight
					a += src[off+3] * weight
				}
				off := rowBase + x*4
				temp[off], temp[off+1], temp[off+2], temp[off+3] = r, g, b, a
			}
		}
		return nil
	}
	if width*height >= 128<<10 {
		if err := parallelRanges(height, horizontal); err != nil {
			return nil, err
		}
	} else if err := horizontal(0, height); err != nil {
		return nil, err
	}
	out := make([]uint8, width*height*4)
	vertical := func(start, end int) error {
		for y := start; y < end; y++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			for x := 0; x < width; x++ {
				var r, g, b, a float64
				for k := -radius; k <= radius; k++ {
					sy := y + k
					if sy < 0 {
						sy = 0
					} else if sy >= height {
						sy = height - 1
					}
					weight := kernel[k+radius]
					off := (sy*width + x) * 4
					r += temp[off] * weight
					g += temp[off+1] * weight
					b += temp[off+2] * weight
					a += temp[off+3] * weight
				}
				off := (y*width + x) * 4
				if a <= 1e-8 {
					out[off], out[off+1], out[off+2], out[off+3] = 0, 0, 0, 0
					continue
				}
				out[off] = byte(math.Round(max(0, min(1, r/a)) * 255))
				out[off+1] = byte(math.Round(max(0, min(1, g/a)) * 255))
				out[off+2] = byte(math.Round(max(0, min(1, b/a)) * 255))
				out[off+3] = byte(math.Round(max(0, min(1, a)) * 255))
			}
		}
		return nil
	}
	if err := vertical(0, height); err != nil {
		return nil, err
	}
	return &image.NRGBA{Pix: out, Stride: width * 4, Rect: bounds}, nil
}
