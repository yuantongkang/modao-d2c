package modao

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"

	"golang.org/x/image/math/f64"
)

// glassColorMatrix 对齐 FusionCore/Skia 的 SkColorFilter::Matrix（Rec.709 0.213/0.715/0.072）。
// 仅在 Liquid Glass Pass 0 末尾作用于反预乘颜色；Pass 1 高光覆盖层不经过该矩阵。
func glassColorMatrix(red, green, blue, saturation, brightness float64) (float64, float64, float64) {
	gain := 1 + brightness*0.0085
	factor := 1 + saturation/100
	const (
		lumaR = 0.213
		lumaG = 0.715
		lumaB = 0.072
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
			if inside[y*width+x] == targetInside {
				rows[y*width+x] = 0
			} else {
				rows[y*width+x] = inf
			}
		}
	}
	lineIn := make([]float64, max(width, height))
	lineOut := make([]float64, max(width, height))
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
	bounds := mask.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		return 0
	}
	fx := x - 0.5
	fy := y - 0.5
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
	} else if x0 > maxX {
		x0 = maxX
		dx = 0
	}
	if y0 < 0 {
		y0 = 0
		dy = 0
	} else if y0 > maxY {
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
	analytic bool
	halfW    float64
	halfH    float64
	// corners 按 FusionCore shader 顺时针顺序存放：[TL, TR, BR, BL]。
	corners [4]float64
}

func glassGeometryForNode(node *KiwiNode) glassBoxGeometry {
	if node == nil || node.Size == nil || !isFinitePositive(node.Size.X) || !isFinitePositive(node.Size.Y) {
		return glassBoxGeometry{}
	}
	if node.CornerSmoothing != 0 {
		return glassBoxGeometry{}
	}
	halfW, halfH := node.Size.X*0.5, node.Size.Y*0.5
	switch node.Type {
	case "FRAME", "RECTANGLE", "ROUNDED_RECTANGLE":
		r := max(0.0, node.CornerRadius)
		radii := [4]float64{r, r, r, r}
		if node.CornerIndependent || node.CornerToolIndependent {
			radii = [4]float64{}
		}
		if node.HasCornerTopLeft {
			radii[0] = max(0.0, node.CornerTopLeft)
		}
		if node.HasCornerTopRight {
			radii[1] = max(0.0, node.CornerTopRight)
		}
		if node.HasCornerBottomLeft {
			radii[2] = max(0.0, node.CornerBottomLeft)
		}
		if node.HasCornerBottomRight {
			radii[3] = max(0.0, node.CornerBottomRight)
		}
		// Kiwi 顺序 [TL, TR, BL, BR] -> shader 顺时针 [TL, TR, BR, BL]。
		return glassBoxGeometry{
			analytic: true,
			halfW:    halfW,
			halfH:    halfH,
			corners:  [4]float64{radii[0], radii[1], radii[3], radii[2]},
		}
	case "ELLIPSE":
		if math.Abs(node.Size.X-node.Size.Y) > 1e-2 || hasActiveArcData(node.ArcData) {
			return glassBoxGeometry{}
		}
		r := min(halfW, halfH)
		return glassBoxGeometry{
			analytic: true,
			halfW:    halfW,
			halfH:    halfH,
			corners:  [4]float64{r, r, r, r},
		}
	default:
		return glassBoxGeometry{}
	}
}

func glassSelectCorner(pX, pY float64, corners [4]float64) float64 {
	if pX > 0 {
		if pY > 0 {
			return corners[2]
		}
		return corners[1]
	}
	if pY > 0 {
		return corners[3]
	}
	return corners[0]
}

func glassSafeNormalize(vx, vy, fallbackX, fallbackY float64) (float64, float64) {
	len2 := vx*vx + vy*vy
	if len2 <= 1e-8 {
		return fallbackX, fallbackY
	}
	inv := 1 / math.Sqrt(len2)
	return vx * inv, vy * inv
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

// glassNormalWithInset 对齐 FusionCore shader111 中的 getGlassRectNormalWithInset。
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

type glassEvalParams struct {
	visible        image.Rectangle
	geom           glassBoxGeometry
	clampedCorners [4]float64
	sdf            *glassSDF
	shapeW, shapeH float64
	halfW, halfH   float64
	minHalf        float64
	invDet         float64
	localPixelSize float64
	bevelSize      float64
	refractionDist float64
	refractionSign float64
	refractionStr  float64
	splay          float64
	dispersion     float64
	rimStart       float64
	rimEnd         float64
	specularInset  float64
	lightIntensity float64
	lightDirX      float64
	lightDirY      float64
	uniformLight   bool
}

func prepareGlassParams(dst *image.NRGBA, shape *image.Alpha, placement f64.Aff3, effect KiwiEffect, scale float64, node *KiwiNode) (glassEvalParams, error) {
	if err := validateEffectRadius(effect.Radius, scale); err != nil {
		return glassEvalParams{}, err
	}
	if err := validateEffectBlurOp(effect.BlurOpType); err != nil {
		return glassEvalParams{}, err
	}
	if !effectFinite(scale) || scale <= 0 || scale > 1024 {
		return glassEvalParams{}, errors.New("渲染倍率必须是有限正数")
	}
	det := placement[0]*placement[4] - placement[1]*placement[3]
	if math.Abs(det) < 1e-12 {
		return glassEvalParams{}, errors.New("玻璃图层变换不可逆")
	}
	w, h := float64(shape.Rect.Dx()), float64(shape.Rect.Dy())
	x0 := placement[2] + min(0.0, placement[0]*w) + min(0.0, placement[1]*h)
	y0 := placement[5] + min(0.0, placement[3]*w) + min(0.0, placement[4]*h)
	x1 := placement[2] + max(0.0, placement[0]*w) + max(0.0, placement[1]*h)
	y1 := placement[5] + max(0.0, placement[3]*w) + max(0.0, placement[4]*h)
	visible := image.Rect(int(math.Floor(x0-1e-4)), int(math.Floor(y0-1e-4)), int(math.Ceil(x1+1e-4)), int(math.Ceil(y1+1e-4))).Intersect(dst.Rect)

	geom := glassGeometryForNode(node)
	halfW, halfH := w*0.5/scale, h*0.5/scale
	if geom.analytic {
		halfW, halfH = geom.halfW, geom.halfH
	} else {
		geom = glassBoxGeometry{halfW: halfW, halfH: halfH}
	}
	minHalf := min(halfW, halfH)
	clampedCorners := geom.corners
	for i := range clampedCorners {
		clampedCorners[i] = min(clampedCorners[i], minHalf)
	}
	xAxis := math.Hypot(placement[0]*scale, placement[3]*scale)
	yAxis := math.Hypot(placement[1]*scale, placement[4]*scale)
	minDeviceScale := max(min(xAxis, yAxis), 1e-4)
	localPixelSize := 1 / minDeviceScale

	bevelSize := effect.BevelSize
	if !effectFinite(bevelSize) || bevelSize <= 0 {
		// FusionCore 对未显式设置 bevelSize 的液态玻璃默认按 1 处理。
		bevelSize = 1
	}
	bevelSize = min(bevelSize, max(0, minHalf))
	depth := math.Abs(effect.RefractionRadius)
	if !effectFinite(depth) || depth < 0 {
		depth = 0
	}
	refractionDist := min(minHalf, depth)
	refractionSign := 1.0
	if effect.RefractionIntensity < 0 {
		refractionSign = -1
	}
	rimStart := -bevelSize - 0.001
	rimEnd := -bevelSize * 0.2
	if bevelSize > 0.0001 {
		rimStart = min(rimStart, rimEnd-1.1*localPixelSize)
	}
	// 对齐 GLSL 列主序 atan(uinverseMatrix[1].x, uinverseMatrix[0].x) = atan2(M01, M00)。
	frameRot := math.Atan2(placement[1], placement[0])
	specularAngle := effect.SpecularAngle*(2*math.Pi/360) + frameRot + math.Pi/2

	return glassEvalParams{
		visible:        visible,
		geom:           geom,
		clampedCorners: clampedCorners,
		shapeW:         w,
		shapeH:         h,
		halfW:          halfW,
		halfH:          halfH,
		minHalf:        minHalf,
		invDet:         1 / det,
		localPixelSize: localPixelSize,
		bevelSize:      bevelSize,
		refractionDist: refractionDist,
		refractionSign: refractionSign,
		refractionStr:  math.Abs(effect.RefractionIntensity),
		splay:          max(0, min(1, effect.Splay)),
		dispersion:     math.Abs(effect.ChromaticAberration) * 10,
		rimStart:       rimStart,
		rimEnd:         rimEnd,
		specularInset:  max(bevelSize, -rimStart),
		lightIntensity: effect.SpecularIntensity,
		lightDirX:      math.Cos(specularAngle),
		lightDirY:      math.Sin(specularAngle),
		uniformLight:   effect.UniformLight,
	}, nil
}

func (p *glassEvalParams) evalHighlightAndShade(pBoxX, pBoxY, boxDist, glassNx, glassNy float64) (highlight, shade float64) {
	rim := smoothstep(p.rimStart, p.rimEnd, boxDist)
	if p.uniformLight {
		return rim * p.lightIntensity, 0
	}
	dot := glassNx*p.lightDirX + glassNy*p.lightDirY
	specularLight := 0.0
	if p.geom.analytic {
		specNx, specNy := glassNormalWithInset(pBoxX, pBoxY, p.halfW, p.halfH, p.clampedCorners, p.specularInset, p.localPixelSize)
		cornerRad := glassSelectCorner(pBoxX, pBoxY, p.clampedCorners)
		specularLight = glassSpecularLight(cornerRad, specNx, specNy, p.lightDirX, p.lightDirY, 0.35)
	} else {
		specularLight = smoothstep(0.35, 1, math.Abs(dot))
	}
	highlight = specularLight * rim * p.lightIntensity
	shadeSize := p.refractionDist
	denom := max(1e-6, (-p.bevelSize+0.0001)-(-shadeSize))
	shadeMult := math.Pow(max(0, min(1, (boxDist-(-shadeSize))/denom)), 2)
	shade = dot * p.refractionSign * shadeMult * 0.05 * p.lightIntensity
	return highlight, shade
}

// glassBackdropPass0 执行 FusionCore Liquid Glass Pass 0（upassMode=0）：
// 1) 截取父画布背景并用 Skia 精确高斯模糊（radius * scale * gaussianSigmaFactor）；
// 2) 按解析圆角 SDF 或距离场计算折射与矩阵变换后的 8-tap 色散采样；
// 3) 叠加 dish shade 与 rim highlight 后经过 Rec.709 SkColorFilter::Matrix（亮度+饱和度）；
// 4) 按形状覆盖率写回 dst。
// Pass 1（高光覆盖层）在填充、子图层、内阴影与描边全部绘完后由 glassHighlightPass1 单独执行。
func (scene *kiwiScene) glassBackdropPass0(ctx context.Context, dst *image.NRGBA, shape *image.Alpha, placement f64.Aff3, active *image.Alpha, effect KiwiEffect, scale float64, node *KiwiNode) error {
	if effect.HasVisible && !effect.Visible {
		return nil
	}
	params, err := prepareGlassParams(dst, shape, placement, effect, scale, node)
	if err != nil {
		return err
	}
	if params.visible.Empty() {
		return nil
	}
	sigma := math.Abs(effect.Radius) * scale * gaussianSigmaFactor
	extraRefr := 0
	if effect.RefractionIntensity < 0 || params.dispersion >= 0.001 {
		extraRefr = int(math.Ceil(params.refractionDist*scale*0.35)) + 2
	}
	padding := int(math.Ceil(sigma*3)) + extraRefr + 2
	region := params.visible.Inset(-padding).Intersect(dst.Rect)
	if region.Empty() {
		return nil
	}
	if uint64(region.Dx())*uint64(region.Dy()) > effectMaxPixels {
		return fmt.Errorf("%w：玻璃背景范围过大", ErrGoRenderUnsupported)
	}
	local := allocNRGBARaw(image.Rect(0, 0, region.Dx(), region.Dy()))
	copyNRGBARect(local, dst, local.Rect, region.Min)
	defer releaseNRGBA(local)
	blurred, err := blurPremultipliedGaussian(ctx, local, sigma, gaussianForeground)
	if err != nil {
		return err
	}
	defer releaseNRGBA(blurred)

	if !params.geom.analytic {
		params.sdf = buildGlassSDF(shape, scale)
	}
	effCorners := params.clampedCorners
	for i := range effCorners {
		effCorners[i] = max(effCorners[i], params.refractionDist)
	}

	vis := params.visible
	renderRows := func(start, end int) error {
		for row := start; row < end; row++ {
			if row&7 == 0 {
				if err := ctx.Err(); err != nil {
					return err
				}
			}
			py := vis.Min.Y + row
			dy := float64(py) + 0.5
			for px := vis.Min.X; px < vis.Max.X; px++ {
				dx := float64(px) + 0.5
				localPixelX := (placement[4]*(dx-placement[2]) - placement[1]*(dy-placement[5])) * params.invDet
				localPixelY := (-placement[3]*(dx-placement[2]) + placement[0]*(dy-placement[5])) * params.invDet
				if localPixelX < 0 || localPixelY < 0 || localPixelX > params.shapeW || localPixelY > params.shapeH {
					continue
				}
				coverage := sampleMaskBilinear(shape, localPixelX, localPixelY)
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
				pBoxX := localXDesign - params.halfW
				pBoxY := localYDesign - params.halfH

				var boxDist, edgeNx, edgeNy float64
				if params.geom.analytic {
					boxDist = glassBoxDistance(pBoxX, pBoxY, params.halfW, params.halfH, params.clampedCorners)
					edgeNx, edgeNy = glassNormalWithInset(pBoxX, pBoxY, params.halfW, params.halfH, effCorners, params.bevelSize, params.localPixelSize)
				} else {
					boxDist, edgeNx, edgeNy = params.sdf.lookup(localPixelX-0.5, localPixelY-0.5)
					if edgeNx == 0 && edgeNy == 0 {
						edgeNx, edgeNy = glassSafeNormalize(pBoxX, pBoxY, 0, 0)
					}
				}
				radialNx, radialNy := glassSafeNormalize(pBoxX, pBoxY, edgeNx, edgeNy)
				glassNx := edgeNx*(1-params.splay) + radialNx*params.splay
				glassNy := edgeNy*(1-params.splay) + radialNy*params.splay

				bevelA := -params.refractionDist - params.bevelSize
				refractionArea := 0.0
				if denom := -params.bevelSize - bevelA; denom > 0 {
					refractionArea = max(0, min(1, (boxDist-bevelA)/denom))
				}
				dishMult := math.Pow(refractionArea, 3.5) * params.refractionDist
				maxOffset := 0.999 * params.refractionDist
				dishOffset := max(-maxOffset, min(maxOffset, dishMult*params.refractionStr))
				bevelOffset := params.refractionStr * 0.2 * maxOffset
				isBevel := 0.0
				if denom := max(0, -params.bevelSize*0.3-(-params.bevelSize-0.0001)); denom > 0 {
					isBevel = max(0, min(1, (boxDist-(-params.bevelSize-0.0001))/denom))
				}
				refractionOffset := dishOffset*(1-isBevel) + bevelOffset*isBevel
				refrDirX := -glassNx * refractionOffset * params.refractionSign
				refrDirY := -glassNy * refractionOffset * params.refractionSign

				sampleDesignX := localXDesign + refrDirX
				sampleDesignY := localYDesign + refrDirY
				// 将设计空间折射向量通过 placement 仿射矩阵映射到快照空间，兼容旋转/翻转/错切图层。
				refrSnapX := (placement[0]*refrDirX + placement[1]*refrDirY) * scale
				refrSnapY := (placement[3]*refrDirX + placement[4]*refrDirY) * scale
				sx := placement[0]*(sampleDesignX*scale) + placement[1]*(sampleDesignY*scale) + placement[2] - float64(region.Min.X)
				sy := placement[3]*(sampleDesignX*scale) + placement[4]*(sampleDesignY*scale) + placement[5] - float64(region.Min.Y)

				var sampledR, sampledG, sampledB, sampledA float64
				if params.dispersion < 0.001 {
					sampledR, sampledG, sampledB, sampledA = samplePremultipliedBilinear(blurred, sx, sy)
				} else {
					chromaAmt := params.dispersion * 0.02
					const invKernel = 0.142857149
					var accumR, accumG, accumB, accumA, sum float64
					for i := 0; i < 8; i++ {
						fi := float64(i)*invKernel - 0.5
						window := 1 - math.Abs(fi*2)
						rr, _, _, ra := samplePremultipliedBilinear(blurred, sx+((fi+0.5)*chromaAmt)*refrSnapX, sy+((fi+0.5)*chromaAmt)*refrSnapY)
						_, gg, _, ga := samplePremultipliedBilinear(blurred, sx+(fi*chromaAmt)*refrSnapX, sy+(fi*chromaAmt)*refrSnapY)
						_, _, bb, ba := samplePremultipliedBilinear(blurred, sx+((fi-0.5)*chromaAmt)*refrSnapX, sy+((fi-0.5)*chromaAmt)*refrSnapY)
						alpha := max(max(ra, ga), ba)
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

				highlight, shade := params.evalHighlightAndShade(pBoxX, pBoxY, boxDist, glassNx, glassNy)
				// Pass 0：折射背景 + dish shade + highlight，经 Rec.709 SkColorFilter::Matrix 处理。
				baseR := sampledR + shade + highlight
				baseG := sampledG + shade + highlight
				baseB := sampledB + shade + highlight
				baseA := sampledA
				if baseA < 1e-4 {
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

				off := dst.PixOffset(px, py)
				dstA := float64(dst.Pix[off+3]) / 255
				dstR := float64(dst.Pix[off]) / 255 * dstA
				dstG := float64(dst.Pix[off+1]) / 255 * dstA
				dstB := float64(dst.Pix[off+2]) / 255 * dstA
				invCov := 1 - coverage
				outA := coverage*baseA + invCov*dstA
				if outA <= 0 {
					dst.Pix[off], dst.Pix[off+1], dst.Pix[off+2], dst.Pix[off+3] = 0, 0, 0, 0
					continue
				}
				outR := (coverage*baseR + invCov*dstR) / outA
				outG := (coverage*baseG + invCov*dstG) / outA
				outB := (coverage*baseB + invCov*dstB) / outA
				dst.Pix[off] = uint8(math.Round(max(0, min(1, outR)) * 255))
				dst.Pix[off+1] = uint8(math.Round(max(0, min(1, outG)) * 255))
				dst.Pix[off+2] = uint8(math.Round(max(0, min(1, outB)) * 255))
				dst.Pix[off+3] = uint8(math.Round(max(0, min(1, outA)) * 255))
			}
		}
		return nil
	}
	if vis.Dx()*vis.Dy() >= 32<<10 {
		return parallelRanges(vis.Dy(), renderRows)
	}
	return renderRows(0, vis.Dy())
}

// glassHighlightPass1 执行 FusionCore Liquid Glass Pass 1（upassMode=1）：
// 在填充、子图层、内阴影与描边全部绘制完成后，将高光覆盖层（不经过 SkColorFilter::Matrix）
// 经形状遮罩裁切后以 SrcOver (ONE, ONE_MINUS_SRC_ALPHA) 叠加到 dst 顶层。
func (scene *kiwiScene) glassHighlightPass1(ctx context.Context, dst *image.NRGBA, shape *image.Alpha, placement f64.Aff3, active *image.Alpha, effect KiwiEffect, scale float64, node *KiwiNode) error {
	if effect.HasVisible && !effect.Visible {
		return nil
	}
	if effect.SpecularIntensity <= 1e-6 {
		return nil
	}
	params, err := prepareGlassParams(dst, shape, placement, effect, scale, node)
	if err != nil {
		return err
	}
	if params.visible.Empty() {
		return nil
	}
	if !params.geom.analytic {
		params.sdf = buildGlassSDF(shape, scale)
	}
	effCorners := params.clampedCorners
	for i := range effCorners {
		effCorners[i] = max(effCorners[i], params.refractionDist)
	}

	vis := params.visible
	renderRows := func(start, end int) error {
		for row := start; row < end; row++ {
			if row&15 == 0 {
				if err := ctx.Err(); err != nil {
					return err
				}
			}
			py := vis.Min.Y + row
			dy := float64(py) + 0.5
			for px := vis.Min.X; px < vis.Max.X; px++ {
				dx := float64(px) + 0.5
				localPixelX := (placement[4]*(dx-placement[2]) - placement[1]*(dy-placement[5])) * params.invDet
				localPixelY := (-placement[3]*(dx-placement[2]) + placement[0]*(dy-placement[5])) * params.invDet
				if localPixelX < 0 || localPixelY < 0 || localPixelX > params.shapeW || localPixelY > params.shapeH {
					continue
				}
				coverage := sampleMaskBilinear(shape, localPixelX, localPixelY)
				if active != nil {
					if !image.Pt(px, py).In(active.Rect) {
						continue
					}
					coverage *= float64(active.AlphaAt(px, py).A) / 255
				}
				if coverage <= 0 {
					continue
				}
				pBoxX := localPixelX/scale - params.halfW
				pBoxY := localPixelY/scale - params.halfH

				var boxDist, edgeNx, edgeNy float64
				if params.geom.analytic {
					boxDist = glassBoxDistance(pBoxX, pBoxY, params.halfW, params.halfH, params.clampedCorners)
					if boxDist < params.rimStart {
						continue
					}
					edgeNx, edgeNy = glassNormalWithInset(pBoxX, pBoxY, params.halfW, params.halfH, effCorners, params.bevelSize, params.localPixelSize)
				} else {
					boxDist, edgeNx, edgeNy = params.sdf.lookup(localPixelX-0.5, localPixelY-0.5)
					if boxDist < params.rimStart {
						continue
					}
					if edgeNx == 0 && edgeNy == 0 {
						edgeNx, edgeNy = glassSafeNormalize(pBoxX, pBoxY, 0, 0)
					}
				}
				radialNx, radialNy := glassSafeNormalize(pBoxX, pBoxY, edgeNx, edgeNy)
				glassNx := edgeNx*(1-params.splay) + radialNx*params.splay
				glassNy := edgeNy*(1-params.splay) + radialNy*params.splay

				highlight, _ := params.evalHighlightAndShade(pBoxX, pBoxY, boxDist, glassNx, glassNy)
				overlay := max(0, min(1, highlight)) * coverage
				if overlay <= 1e-6 {
					continue
				}
				// Pass 1：白色预乘高光 overlayColor = (overlay, overlay, overlay), overlayA = overlay，
				// 以 SrcOver (ONE, ONE_MINUS_SRC_ALPHA) 直接混合到 dst，不经过 ColorMatrix。
				off := dst.PixOffset(px, py)
				dstA := float64(dst.Pix[off+3]) / 255
				inv := 1 - overlay
				outA := overlay + dstA*inv
				if outA <= 0 {
					continue
				}
				dstR := float64(dst.Pix[off]) / 255 * dstA
				dstG := float64(dst.Pix[off+1]) / 255 * dstA
				dstB := float64(dst.Pix[off+2]) / 255 * dstA
				dst.Pix[off] = uint8(math.Round(max(0, min(1, (overlay+dstR*inv)/outA)) * 255))
				dst.Pix[off+1] = uint8(math.Round(max(0, min(1, (overlay+dstG*inv)/outA)) * 255))
				dst.Pix[off+2] = uint8(math.Round(max(0, min(1, (overlay+dstB*inv)/outA)) * 255))
				dst.Pix[off+3] = uint8(math.Round(max(0, min(1, outA)) * 255))
			}
		}
		return nil
	}
	if vis.Dx()*vis.Dy() >= 32<<10 {
		return parallelRanges(vis.Dy(), renderRows)
	}
	return renderRows(0, vis.Dy())
}
