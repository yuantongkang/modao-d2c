package modao

import (
	"context"
	"fmt"
	"image"
	"math"
	"os"
	"strings"
	"sync"
	"time"
)

// GoGPUInfo describes the active GPU hardware acceleration backend used by the
// pure Go Kiwi renderer (Metal on macOS, Direct3D 11 on Windows, CPU fallback elsewhere).
type GoGPUInfo struct {
	Enabled   bool   `json:"enabled"`
	Available bool   `json:"available"`
	Backend   string `json:"backend"`
	Device    string `json:"device,omitempty"`
	Error     string `json:"error,omitempty"`
}

// GoGPUProbe reports the result of a live GPU compute self-test against CPU reference.
type GoGPUProbe struct {
	OK                bool      `json:"ok"`
	Info              GoGPUInfo `json:"info"`
	BoxBlurMaxDiff    int       `json:"boxBlurMaxDiff"`
	GaussianMaxDiff   int       `json:"gaussianMaxDiff"`
	CompositeMaxDiff  int       `json:"compositeMaxDiff"`
	BackdropMaxDiff   int       `json:"backdropMaxDiff"`
	MaskedDrawMaxDiff int       `json:"maskedDrawMaxDiff"`
	BoxBlurMs         float64   `json:"boxBlurMs"`
	GaussianMs        float64   `json:"gaussianMs"`
	CompositeMs       float64   `json:"compositeMs"`
	Error             string    `json:"error,omitempty"`
}

type goGPUTap struct {
	offset  int32
	frac256 int32
	weight  float32
}

type goGPUGaussianParams struct {
	// 解析椭圆在设备内生成卷积源图。此时输入数据是色标表。
	ellipse *pixelParams
	// 原始 NRGBA 在首轮采样时预乘；背景模糊还会在输出时按遮罩合成。
	inputNRGBA   bool
	backdropMask *image.Alpha
	saturation   float32
	smallW       int
	smallH       int
	mode         gaussianMode
	firstChannel int
	hTaps        []goGPUTap
	hRadius      int
	vTaps        []goGPUTap
	vRadius      int
}

// 编号与 Metal / D3D11 的 image_resample 内核一致。SSAA、纹理和普通图片
// 的预乘方式和半格取整规则各不相同。
type gpuImageMode int32

const (
	gpuImageSSAA gpuImageMode = iota
	gpuImageMipmap
	gpuImageStretch
	gpuImageFill
	gpuImageFit
)

type goGPUBackend interface {
	Info() GoGPUInfo
	DrawPixels(p pixelParams, dst, src, mask pixelPlane) error
	Resample(src *image.NRGBA, dst []byte, width, height int, mode gpuImageMode) error
	BoxBlur3Pass(srcPix []byte, srcStride, width, height, radius int, dstPix []byte, dstStride int) error
	BackdropBlurComposite(dstPix []byte, dstStride int, maskPix []byte, maskStride int, width, height, radius int) error
	GaussianFilter(inputPix []byte, inputStride, width, height int, params goGPUGaussianParams, outPix []byte, outStride int) error
	GaussianOutput(inputPix []byte, inputStride, width, height int, params goGPUGaussianParams, dstPix []byte, dstStride, outOffsetX, outOffsetY, outW, outH int) error
	CompositeOver(dstPix []byte, dstStride int, srcPix []byte, srcStride int, dstX, dstY, srcX, srcY, width, height int) error
	CompositeBackdrop(dstPix []byte, dstStride int, blurPix []byte, blurStride int, maskPix []byte, maskStride int, width, height int) error
}

var (
	goGPUOnce    sync.Once
	goGPUEngine  goGPUBackend
	goGPUStatus  GoGPUInfo
)

func goGPUEnvMode() string {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("MODAO_GO_GPU")))
	switch v {
	case "0", "false", "off", "cpu", "disable", "disabled":
		return "off"
	case "1", "true", "on", "force":
		return "on"
	default:
		return "auto"
	}
}

func initGoGPU() {
	goGPUOnce.Do(func() {
		backend, info := newPlatformGoGPU()
		goGPUEngine = backend
		goGPUStatus = info
	})
}

func activeGoGPU() goGPUBackend {
	if goGPUEnvMode() == "off" {
		return nil
	}
	initGoGPU()
	return goGPUEngine
}

// InspectGoGPU returns the current GPU hardware acceleration status for the pure Go renderer.
func InspectGoGPU() GoGPUInfo {
	mode := goGPUEnvMode()
	if mode == "off" {
		return GoGPUInfo{
			Enabled:   false,
			Available: false,
			Backend:   "cpu",
			Error:     "MODAO_GO_GPU=0 已禁用 GPU 加速",
		}
	}
	initGoGPU()
	return goGPUStatus
}

func buildGoGPUTaps(sigma float64) ([]goGPUTap, int) {
	radius := int(math.Ceil(3 * sigma))
	weights := make([]float64, 2*radius+1)
	var sum float64
	for i := range weights {
		d := float64(i-radius) / sigma
		weights[i] = math.Exp(-0.5 * d * d)
		sum += weights[i]
	}
	type rawTap struct {
		offset           int
		frac256          int
		weight           float64
	}
	var raw []rawTap
	for distance := radius; distance > 0; distance -= 2 {
		outer, inner := weights[radius-distance], weights[radius-distance+1]
		if distance == 1 {
			inner *= .5
		}
		weight := outer + inner
		raw = append(raw, rawTap{
			offset:  -distance,
			frac256: int(math.Round(inner / weight * 256)),
			weight:  weight,
		})
	}
	leftCount := len(raw)
	if radius%2 == 0 {
		raw = append(raw, rawTap{offset: 0, frac256: 0, weight: weights[radius]})
	}
	for i := leftCount - 1; i >= 0; i-- {
		t := raw[i]
		raw = append(raw, rawTap{offset: -t.offset - 1, frac256: 256 - t.frac256, weight: t.weight})
	}
	taps := make([]goGPUTap, len(raw))
	for i, t := range raw {
		taps[i] = goGPUTap{
			offset:  int32(t.offset),
			frac256: int32(t.frac256),
			weight:  float32(t.weight / sum),
		}
	}
	return taps, radius
}

func makeGoGPUGaussianParams(width, height int, sigma float64, mode gaussianMode) goGPUGaussianParams {
	shrink := min(1.0, gaussianMaxSigma/sigma)
	smallW := max(1, int(float64(width)*shrink))
	smallH := max(1, int(float64(height)*shrink))
	xScale, yScale := float64(smallW)/float64(width), float64(smallH)/float64(height)
	hTaps, hRadius := buildGoGPUTaps(min(gaussianMaxSigma, sigma*xScale))
	vTaps, vRadius := buildGoGPUTaps(min(gaussianMaxSigma, sigma*yScale))
	firstChannel := 0
	if mode == gaussianShadow {
		firstChannel = 3
	}
	return goGPUGaussianParams{
		smallW:       smallW,
		smallH:       smallH,
		mode:         mode,
		firstChannel: firstChannel,
		hTaps:        hTaps,
		hRadius:      hRadius,
		vTaps:        vTaps,
		vRadius:      vRadius,
	}
}

func gpuImageResample(src *image.NRGBA, dst []byte, width, height int, mode gpuImageMode) bool {
	sw, sh := src.Rect.Dx(), src.Rect.Dy()
	// 整数采样坐标有界，小图与大图共用同一采样核。
	if min(sw, sh, width, height) <= 0 || max(sw, sh, width, height) > 16384 || sw*sh > maxRasterPixels {
		return false
	}
	if len(dst) != 4*width*height || src.Stride < 4*sw || len(src.Pix) < (sh-1)*src.Stride+sw*4 {
		return false
	}
	if (mode == gpuImageSSAA || mode == gpuImageMipmap) && (width != sw/2 || height != sh/2) {
		return false
	}
	backend := activeGoGPU()
	return backend != nil && backend.Resample(src, dst, width, height, mode) == nil
}

func gpuBlurPremultiplied(img *image.NRGBA, radius int) (*image.NRGBA, bool) {
	bounds := img.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if radius <= 0 || bounds.Empty() {
		return nil, false
	}
	backend := activeGoGPU()
	if backend == nil {
		return nil, false
	}
	result := image.NewNRGBA(bounds)
	srcStart := img.PixOffset(bounds.Min.X, bounds.Min.Y)
	if err := backend.BoxBlur3Pass(img.Pix[srcStart:], img.Stride, width, height, radius, result.Pix, result.Stride); err != nil {
		return nil, false
	}
	return result, true
}

func gpuBackdropBlurComposite(dst *image.NRGBA, mask *image.Alpha, radius int) bool {
	width, height := dst.Rect.Dx(), dst.Rect.Dy()
	if radius <= 0 || dst.Rect.Empty() {
		return false
	}
	backend := activeGoGPU()
	if backend == nil {
		return false
	}
	dstStart := dst.PixOffset(dst.Rect.Min.X, dst.Rect.Min.Y)
	maskStart := mask.PixOffset(mask.Rect.Min.X, mask.Rect.Min.Y)
	return backend.BackdropBlurComposite(dst.Pix[dstStart:], dst.Stride, mask.Pix[maskStart:], mask.Stride, width, height, radius) == nil
}

func gpuGaussianBackdrop(dst *image.NRGBA, mask *image.Alpha, sigma, saturation float64) bool {
	w, h := dst.Rect.Dx(), dst.Rect.Dy()
	if sigma <= 1e-6 || dst.Rect.Empty() || math.Abs(saturation) > 8 {
		return false
	}
	if mask.Rect != dst.Rect || mask.Stride < w || len(mask.Pix) < (h-1)*mask.Stride+w || dst.Stride < w*4 || len(dst.Pix) < (h-1)*dst.Stride+w*4 {
		return false
	}
	backend := activeGoGPU()
	if backend == nil {
		return false
	}
	params := makeGoGPUGaussianParams(w, h, sigma, gaussianBackground)
	params.inputNRGBA = true
	params.backdropMask = mask
	if math.Abs(saturation) > effectColorTolerance {
		params.saturation = float32(saturation)
	}
	// 两端都在命令成功后才读回，失败时 CPU 仍能读取完整的原始背景。
	return backend.GaussianOutput(dst.Pix, dst.Stride, w, h, params, dst.Pix, dst.Stride, 0, 0, w, h) == nil
}

func gpuFilterGaussian(input *image.RGBA, sigma float64, mode gaussianMode) (*image.RGBA, bool) {
	width, height := input.Rect.Dx(), input.Rect.Dy()
	if input.Rect.Empty() || sigma <= 1e-6 {
		return nil, false
	}
	backend := activeGoGPU()
	if backend == nil {
		return nil, false
	}
	params := makeGoGPUGaussianParams(width, height, sigma, mode)
	if len(params.hTaps) == 0 || len(params.vTaps) == 0 || len(params.hTaps) > 32 || len(params.vTaps) > 32 {
		return nil, false
	}
	out := image.NewRGBA(image.Rect(0, 0, params.smallW+2, params.smallH+2))
	srcStart := input.PixOffset(input.Rect.Min.X, input.Rect.Min.Y)
	if err := backend.GaussianFilter(input.Pix[srcStart:], input.Stride, width, height, params, out.Pix, out.Stride); err != nil {
		return nil, false
	}
	return out, true
}

func gpuGaussianOutput(input *image.RGBA, result *image.NRGBA, bounds, output image.Rectangle, sigma float64, mode gaussianMode) bool {
	return gpuGaussianPixels(input.Pix, input.Stride, false, result, bounds, output, sigma, mode)
}

func gpuGaussianPixels(pix []byte, stride int, inputNRGBA bool, result *image.NRGBA, bounds, output image.Rectangle, sigma float64, mode gaussianMode) bool {
	width, height := bounds.Dx(), bounds.Dy()
	if bounds.Empty() || output.Empty() || sigma <= 1e-6 {
		return false
	}
	if stride < width*4 || len(pix) < (height-1)*stride+width*4 || !output.In(result.Rect) {
		return false
	}
	backend := activeGoGPU()
	if backend == nil {
		return false
	}
	params := makeGoGPUGaussianParams(width, height, sigma, mode)
	if len(params.hTaps) == 0 || len(params.vTaps) == 0 || len(params.hTaps) > 32 || len(params.vTaps) > 32 {
		return false
	}
	params.inputNRGBA = inputNRGBA
	dstStart := result.PixOffset(output.Min.X, output.Min.Y)
	outOffsetX := output.Min.X - bounds.Min.X
	outOffsetY := output.Min.Y - bounds.Min.Y
	err := backend.GaussianOutput(
		pix, stride, width, height,
		params,
		result.Pix[dstStart:], result.Stride,
		outOffsetX, outOffsetY, output.Dx(), output.Dy(),
	)
	return err == nil
}

func gpuCompositePixels(dst, src *image.NRGBA, rect, area image.Rectangle) bool {
	if area.Empty() || !area.In(dst.Rect) || !area.Sub(rect.Min).Add(src.Rect.Min).In(src.Rect) {
		return false
	}
	backend := activeGoGPU()
	if backend == nil {
		return false
	}
	srcX := src.Rect.Min.X + area.Min.X - rect.Min.X
	srcY := src.Rect.Min.Y + area.Min.Y - rect.Min.Y
	dstX := area.Min.X - dst.Rect.Min.X
	dstY := area.Min.Y - dst.Rect.Min.Y
	return backend.CompositeOver(dst.Pix, dst.Stride, src.Pix, src.Stride, dstX, dstY, srcX-src.Rect.Min.X, srcY-src.Rect.Min.Y, area.Dx(), area.Dy()) == nil
}

func gpuCompositeBackdrop(dst, blurred *image.NRGBA, mask *image.Alpha) bool {
	width, height := dst.Rect.Dx(), dst.Rect.Dy()
	if dst.Rect.Empty() {
		return false
	}
	backend := activeGoGPU()
	if backend == nil {
		return false
	}
	dstStart := dst.PixOffset(dst.Rect.Min.X, dst.Rect.Min.Y)
	blurStart := blurred.PixOffset(blurred.Rect.Min.X, blurred.Rect.Min.Y)
	maskStart := mask.PixOffset(mask.Rect.Min.X, mask.Rect.Min.Y)
	return backend.CompositeBackdrop(dst.Pix[dstStart:], dst.Stride, blurred.Pix[blurStart:], blurred.Stride, mask.Pix[maskStart:], mask.Stride, width, height) == nil
}

// ProbeGoGPU executes live GPU compute kernels and validates output against CPU reference.
func ProbeGoGPU(ctx context.Context) GoGPUProbe {
	info := InspectGoGPU()
	probe := GoGPUProbe{Info: info}
	backend := activeGoGPU()
	if backend == nil {
		if info.Error != "" {
			probe.Error = info.Error
		} else {
			probe.Error = "当前环境无可用纯 Go GPU 加速后端"
		}
		return probe
	}
	const w, h = 512, 512
	src := image.NewNRGBA(image.Rect(0, 0, w, h))
	dstCPU := image.NewNRGBA(image.Rect(0, 0, w, h))
	dstGPU := image.NewNRGBA(image.Rect(0, 0, w, h))
	mask := image.NewAlpha(image.Rect(0, 0, w, h))
	gaussIn := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			i := y*src.Stride + x*4
			r := byte((x*3 + y*5) & 255)
			g := byte((x*7 + y*2 + 64) & 255)
			b := byte((x*11 + y*13 + 128) & 255)
			a := byte(40 + ((x + y*3) % 216))
			src.Pix[i], src.Pix[i+1], src.Pix[i+2], src.Pix[i+3] = r, g, b, a
			dstCPU.Pix[i], dstCPU.Pix[i+1], dstCPU.Pix[i+2], dstCPU.Pix[i+3] = byte(255-r), byte(g^0x55), byte(b), byte(100+((x*2+y)%156))
			mask.Pix[y*mask.Stride+x] = byte((x*2 + y) & 255)
			gaussIn.Pix[i] = byte((int(r)*int(a) + 127) / 255)
			gaussIn.Pix[i+1] = byte((int(g)*int(a) + 127) / 255)
			gaussIn.Pix[i+2] = byte((int(b)*int(a) + 127) / 255)
			gaussIn.Pix[i+3] = a
		}
	}
	copy(dstGPU.Pix, dstCPU.Pix)

	// 1. BoxBlur3Pass parity
	t0 := time.Now()
	gpuBlur := image.NewNRGBA(src.Rect)
	if err := backend.BoxBlur3Pass(src.Pix, src.Stride, w, h, 12, gpuBlur.Pix, gpuBlur.Stride); err != nil {
		probe.Error = fmt.Sprintf("BoxBlur3Pass GPU 失败：%v", err)
		return probe
	}
	probe.BoxBlurMs = float64(time.Since(t0).Microseconds()) / 1000.0
	cpuBlur, err := blurPremultipliedCPU(ctx, src, 12)
	if err != nil {
		probe.Error = err.Error()
		return probe
	}
	probe.BoxBlurMaxDiff = maxByteDiff(cpuBlur.Pix, gpuBlur.Pix)

	// 2. GaussianFilter parity
	params := makeGoGPUGaussianParams(w, h, 16.0, gaussianForeground)
	t1 := time.Now()
	gpuGauss := image.NewRGBA(image.Rect(0, 0, params.smallW+2, params.smallH+2))
	if err := backend.GaussianFilter(gaussIn.Pix, gaussIn.Stride, w, h, params, gpuGauss.Pix, gpuGauss.Stride); err != nil {
		probe.Error = fmt.Sprintf("GaussianFilter GPU 失败：%v", err)
		return probe
	}
	probe.GaussianMs = float64(time.Since(t1).Microseconds()) / 1000.0
	cpuGauss, err := filterGaussianCPU(ctx, gaussIn, 16.0, gaussianForeground)
	if err != nil {
		probe.Error = err.Error()
		return probe
	}
	probe.GaussianMaxDiff = maxByteDiff(cpuGauss.Pix, gpuGauss.Pix)

	// 3. CompositeOver parity
	t2 := time.Now()
	if err := backend.CompositeOver(dstGPU.Pix, dstGPU.Stride, src.Pix, src.Stride, 0, 0, 0, 0, w, h); err != nil {
		probe.Error = fmt.Sprintf("CompositeOver GPU 失败：%v", err)
		return probe
	}
	probe.CompositeMs = float64(time.Since(t2).Microseconds()) / 1000.0
	compositeRows(dstCPU, src, src.Rect, src.Rect)
	probe.CompositeMaxDiff = maxByteDiff(dstCPU.Pix, dstGPU.Pix)

	// 4. CompositeBackdrop parity
	bdCPU := cloneEffectImage(dstCPU)
	bdGPU := cloneEffectImage(dstCPU)
	if err := backend.CompositeBackdrop(bdGPU.Pix, bdGPU.Stride, gpuBlur.Pix, gpuBlur.Stride, mask.Pix, mask.Stride, w, h); err != nil {
		probe.Error = fmt.Sprintf("CompositeBackdrop GPU 失败：%v", err)
		return probe
	}
	if err := compositeBackdropCPU(ctx, bdCPU, gpuBlur, mask); err != nil {
		probe.Error = err.Error()
		return probe
	}
	probe.BackdropMaxDiff = maxByteDiff(bdCPU.Pix, bdGPU.Pix)

	// Windows 按需编译绘制内核，设备探测必须实际提交一次，不能用 CPU 回退掩盖编译错误。
	p := pixelParams{op: pixelComposite, width: w, height: h, flags: pixelHasMask}
	if err := backend.DrawPixels(p, colorPlane(dstGPU, dstGPU.Rect), colorPlane(src, src.Rect), alphaPlane(mask, mask.Rect)); err != nil {
		probe.Error = fmt.Sprintf("GPU 遮罩绘制失败：%v", err)
		return probe
	}
	compositeMaskedRows(dstCPU, src, mask, src.Rect, src.Rect)
	probe.MaskedDrawMaxDiff = maxByteDiff(dstCPU.Pix, dstGPU.Pix)
	probe.OK = probe.BoxBlurMaxDiff == 0 && probe.GaussianMaxDiff <= 1 && probe.CompositeMaxDiff == 0 && probe.BackdropMaxDiff <= 1 && probe.MaskedDrawMaxDiff == 0
	if !probe.OK {
		probe.Error = fmt.Sprintf("GPU 像素校验偏差超限：box=%d gaussian=%d composite=%d backdrop=%d maskedDraw=%d",
			probe.BoxBlurMaxDiff, probe.GaussianMaxDiff, probe.CompositeMaxDiff, probe.BackdropMaxDiff, probe.MaskedDrawMaxDiff)
	}
	return probe
}

func maxByteDiff(a, b []byte) int {
	if len(a) != len(b) {
		return 255
	}
	maxD := 0
	for i := range a {
		d := int(a[i]) - int(b[i])
		if d < 0 {
			d = -d
		}
		if d > maxD {
			maxD = d
		}
	}
	return maxD
}
