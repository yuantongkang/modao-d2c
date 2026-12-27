package imageops

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"math"
)

var compareBackground = color.RGBA{R: 246, G: 249, B: 255, A: 255}

// MaxComparePixels bounds the working matrices (SSIM uses several float32
// planes and a float64 integral). Decode/crop can handle larger source images.
const MaxComparePixels int64 = 8 * 1024 * 1024

func CompareImageFiles(leftPath, rightPath string, options CompareOptions) (Metrics, error) {
	left, err := ReadPNGFile(leftPath)
	if err != nil {
		return Metrics{}, err
	}
	right, err := ReadPNGFile(rightPath)
	if err != nil {
		return Metrics{}, err
	}
	return CompareImages(left, right, options)
}

func CompareImages(left, right image.Image, options CompareOptions) (Metrics, error) {
	if left == nil || right == nil {
		return Metrics{}, fmt.Errorf("比较图像不能为空")
	}
	lb, rb := left.Bounds(), right.Bounds()
	if lb.Empty() || rb.Empty() {
		return Metrics{}, fmt.Errorf("比较图像尺寸不能为零")
	}
	if err := checkImageSize(lb.Dx(), lb.Dy(), MaxComparePixels); err != nil {
		return Metrics{}, err
	}
	if err := checkImageSize(rb.Dx(), rb.Dy(), MaxComparePixels); err != nil {
		return Metrics{}, err
	}
	if math.IsNaN(options.Threshold) || math.IsInf(options.Threshold, 0) || options.Threshold < 0 || options.Threshold > 255 {
		return Metrics{}, fmt.Errorf("Threshold 必须是 0..1 或 0..255 的有限数")
	}
	if math.IsNaN(options.MaxDiffRatio) || math.IsInf(options.MaxDiffRatio, 0) || options.MaxDiffRatio < 0 || options.MaxDiffRatio > 1 {
		return Metrics{}, fmt.Errorf("MaxDiffRatio 必须是 0..1 的有限数")
	}
	if options.AlignmentRadius < 0 || options.AlignmentRadius > 32 || options.MaskDilate < 0 || options.MaskDilate > 32 {
		return Metrics{}, fmt.Errorf("对齐及遮罩半径必须在 0..32")
	}
	if lb.Dx() != rb.Dx() || lb.Dy() != rb.Dy() {
		if !options.NormalizeSize {
			return Metrics{}, fmt.Errorf("图像尺寸不一致：%dx%d vs %dx%d", lb.Dx(), lb.Dy(), rb.Dx(), rb.Dy())
		}
		// NormalizeSize is an explicit opt-in to changing resolution, so use
		// the exact (including upsampling) resize entrypoint.
		right = ResizeExactImage(right, lb.Dx(), lb.Dy())
		rb = right.Bounds()
		if rb.Dx() != lb.Dx() || rb.Dy() != lb.Dy() {
			return Metrics{}, fmt.Errorf("无法规范化尺寸：%dx%d vs %dx%d", lb.Dx(), lb.Dy(), rb.Dx(), rb.Dy())
		}
	}

	localBounds := image.Rect(0, 0, lb.Dx(), lb.Dy())
	roi := options.ROI
	if roi == (image.Rectangle{}) {
		roi = localBounds
	} else if roi.Empty() || !roi.In(localBounds) {
		return Metrics{}, fmt.Errorf("比较区域 %v 超出图像边界 %v 或为空", roi, localBounds)
	}
	alignROI := options.AlignROI
	if alignROI == (image.Rectangle{}) {
		alignROI = image.Rect(0, 0, lb.Dx(), minInt(260, lb.Dy()))
	} else if alignROI.Empty() || !alignROI.In(localBounds) {
		return Metrics{}, fmt.Errorf("对齐区域 %v 超出图像边界 %v 或为空", alignROI, localBounds)
	}

	threshold := options.Threshold
	if threshold == 0 && !options.ThresholdSet {
		threshold = 0.02
	} else if threshold > 1 {
		threshold /= 255
	}
	if threshold < 0 || threshold > 1 {
		return Metrics{}, fmt.Errorf("Threshold 必须在 0..1 或 0..255")
	}
	channelTolerance := math.Round(threshold * 255)

	dx, dy := 0, 0
	if options.AlignmentRadius > 0 {
		designEdges := sobelMap(grayImage(left))
		currentEdges := sobelMap(grayImage(right))
		dx, dy = alignImages(designEdges, currentEdges, alignROI, options.AlignmentRadius)
		left = shiftOnBackground(left, dx, dy)
		lb = left.Bounds()
	}

	leftGray := grayImage(left)
	rightGray := grayImage(right)
	designEdges := sobelMap(leftGray)
	currentEdges := sobelMap(rightGray)

	var mask [][]bool
	if options.MaskColor != nil {
		mask = buildMask(left, *options.MaskColor, options.MaskTolerance, options.MaskDilate, options.MaskMaxChannel)
	}

	var maeSum, squareSum float64
	var sampleCount int
	var diffCount int
	var edgeDesign, edgeCurrent, edgeIntersection, edgeUnion int
	var deltaValues deltaAccumulator
	for y := roi.Min.Y; y < roi.Max.Y; y++ {
		for x := roi.Min.X; x < roi.Max.X; x++ {
			if mask != nil && mask[y][x] {
				continue
			}
			leftPixel := left.At(lb.Min.X+x, lb.Min.Y+y)
			rightPixel := right.At(rb.Min.X+x, rb.Min.Y+y)
			a, b := toNRGBA(leftPixel), toNRGBA(rightPixel)
			aa, bb := premultiplied(leftPixel), premultiplied(rightPixel)
			d := (math.Abs(float64(aa.R)-float64(bb.R)) +
				math.Abs(float64(aa.G)-float64(bb.G)) +
				math.Abs(float64(aa.B)-float64(bb.B))) / 3
			maeSum += d
			squareSum += d * d

			// DiffRatio is intentionally a separate metric from the frozen
			// audit MAE/SSIM family. It is raw (no blur), includes alpha, and
			// uses the maximum RGBA channel rather than the average RGB.
			maxChannelDiff := math.Max(math.Abs(float64(a.R)-float64(b.R)), math.Abs(float64(a.G)-float64(b.G)))
			maxChannelDiff = math.Max(maxChannelDiff, math.Abs(float64(a.B)-float64(b.B)))
			maxChannelDiff = math.Max(maxChannelDiff, math.Abs(float64(a.A)-float64(b.A)))
			if maxChannelDiff > channelTolerance {
				diffCount++
			}
			sampleCount++

			if (x-roi.Min.X)%2 == 0 && (y-roi.Min.Y)%2 == 0 {
				deltaValues.add(deltaE76(aa, bb))
			}

			designEdge := designEdges[y][x] > 60
			currentEdge := currentEdges[y][x] > 60
			if designEdge {
				edgeDesign++
			}
			if currentEdge {
				edgeCurrent++
			}
			if designEdge && currentEdge {
				edgeIntersection++
			}
			if designEdge || currentEdge {
				edgeUnion++
			}
		}
	}
	if sampleCount == 0 {
		return Metrics{}, fmt.Errorf("比较区域全部被遮罩，不能返回零指标成功")
	}

	mae := maeSum / (float64(sampleCount) * 255)
	rmse := math.Sqrt(squareSum/float64(sampleCount)) / 255
	edgeIoU := 1.0
	if edgeUnion > 0 {
		edgeIoU = float64(edgeIntersection) / float64(edgeUnion)
	}
	meanDeltaE, p95DeltaE, maxDeltaE := deltaValues.result()

	metrics := Metrics{
		DiffRatioVersion:  DiffRatioVersion,
		MAE:               round(mae, 4),
		RMSE:              round(rmse, 4),
		SSIM:              round(ssim(leftGray, rightGray, roi), 4),
		EdgeIoU:           round(edgeIoU, 4),
		EdgePixelsDesign:  edgeDesign,
		EdgePixelsCurrent: edgeCurrent,
		MeanDeltaE:        round(meanDeltaE, 2),
		P95DeltaE:         round(p95DeltaE, 2),
		MaxDeltaE:         round(maxDeltaE, 2),
		DiffRatio:         float64(diffCount) / float64(sampleCount),
		ShiftX:            dx,
		ShiftY:            dy,
	}
	for name, value := range map[string]float64{
		"mae": metrics.MAE, "rmse": metrics.RMSE, "ssim": metrics.SSIM,
		"edgeIou": metrics.EdgeIoU, "meanDeltaE": metrics.MeanDeltaE,
		"p95DeltaE": metrics.P95DeltaE, "maxDeltaE": metrics.MaxDeltaE,
		"diffRatio": metrics.DiffRatio,
	} {
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return Metrics{}, fmt.Errorf("指标 %s 非有限值", name)
		}
	}
	if options.MaxDiffRatio > 0 && metrics.DiffRatio > options.MaxDiffRatio {
		return metrics, fmt.Errorf("差异比例 %.4f 超过上限 %.4f", metrics.DiffRatio, options.MaxDiffRatio)
	}
	return metrics, nil
}

func shiftOnBackground(img image.Image, dx, dy int) *image.RGBA {
	b := img.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	if pixels != nil && pixels.Available() && pixels.Shift(out, img, image.Pt(dx, dy), compareBackground) {
		return out
	}
	draw.Draw(out, out.Bounds(), &image.Uniform{C: compareBackground}, image.Point{}, draw.Src)
	draw.Draw(out, image.Rect(dx, dy, dx+b.Dx(), dy+b.Dy()), img, b.Min, draw.Over)
	return out
}

func alignImages(designEdges, currentEdges [][]float32, roi image.Rectangle, radius int) (int, int) {
	if radius <= 0 || len(designEdges) == 0 || len(designEdges[0]) == 0 ||
		len(currentEdges) == 0 || len(currentEdges[0]) == 0 {
		return 0, 0
	}
	width, height := len(designEdges[0]), len(designEdges)
	bestScore := math.MaxFloat64
	bestDX, bestDY := 0, 0
	area := float64(roi.Dx() * roi.Dy())
	if area <= 0 {
		return 0, 0
	}
	for dy := -radius; dy <= radius; dy++ {
		for dx := -radius; dx <= radius; dx++ {
			if roi.Min.X+dx < 0 || roi.Min.Y+dy < 0 ||
				roi.Max.X+dx > width || roi.Max.Y+dy > height {
				continue
			}
			var sum float64
			for y := roi.Min.Y; y < roi.Max.Y; y++ {
				for x := roi.Min.X; x < roi.Max.X; x++ {
					sum += math.Abs(float64(designEdges[y+dy][x+dx] - currentEdges[y][x]))
				}
			}
			score := sum / area
			if score < bestScore {
				bestScore, bestDX, bestDY = score, dx, dy
			}
		}
	}
	return bestDX, bestDY
}

func grayImage(img image.Image) [][]float32 {
	b := img.Bounds()
	out := make([][]float32, b.Dy())
	for y := 0; y < b.Dy(); y++ {
		out[y] = make([]float32, b.Dx())
		for x := 0; x < b.Dx(); x++ {
			r, g, blue, _ := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
			out[y][x] = float32(0.299*float64(r>>8) + 0.587*float64(g>>8) + 0.114*float64(blue>>8))
		}
	}
	return out
}

// sobelMap mirrors bild/effect.Sobel as used by the frozen visual audit:
// edge-extended 3x3 convolution, uint8 saturation, squared magnitudes, then
// an additive blend capped at 255.
func sobelMap(gray [][]float32) [][]float32 {
	height, width := len(gray), len(gray[0])
	src := make([][]uint8, height)
	out := make([][]float32, height)
	for y := 0; y < height; y++ {
		src[y] = make([]uint8, width)
		out[y] = make([]float32, width)
		for x := 0; x < width; x++ {
			src[y][x] = uint8(clampFloat(float64(gray[y][x]), 0, 255))
		}
	}
	kernelV := [3][3]int{{-1, 0, 1}, {-2, 0, 2}, {-1, 0, 1}}
	kernelH := [3][3]int{{1, 2, 1}, {0, 0, 0}, {-1, -2, -1}}
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			var vValue, hValue float64
			for ky := -1; ky <= 1; ky++ {
				for kx := -1; kx <= 1; kx++ {
					value := float64(src[clampInt(y+ky, 0, height-1)][clampInt(x+kx, 0, width-1)])
					vValue += value * float64(kernelV[ky+1][kx+1])
					hValue += value * float64(kernelH[ky+1][kx+1])
				}
			}
			v8 := uint8(clampFloat(vValue, 0, 255))
			h8 := uint8(clampFloat(hValue, 0, 255))
			vSquared := uint8((float64(v8) / 255) * (float64(v8) / 255) * 255)
			hSquared := uint8((float64(h8) / 255) * (float64(h8) / 255) * 255)
			combined := uint8(clampFloat((float64(vSquared)/255+float64(hSquared)/255)*255, 0, 255))
			out[y][x] = float32(combined)
		}
	}
	return out
}

func buildMask(img image.Image, target color.NRGBA, tolerance uint8, dilate int, maxChannel bool) [][]bool {
	b := img.Bounds()
	mask := make([][]bool, b.Dy())
	for y := 0; y < b.Dy(); y++ {
		mask[y] = make([]bool, b.Dx())
		for x := 0; x < b.Dx(); x++ {
			pixel := img.At(b.Min.X+x, b.Min.Y+y)
			value := toNRGBA(pixel)
			if maxChannel {
				value = premultiplied(pixel)
				mask[y][x] = absInt(int(value.R)-int(target.R)) <= int(tolerance) &&
					absInt(int(value.G)-int(target.G)) <= int(tolerance) &&
					absInt(int(value.B)-int(target.B)) <= int(tolerance)
			} else {
				mask[y][x] = colorDistance(value, target) <= float64(tolerance)
			}
		}
	}
	if dilate <= 0 {
		return mask
	}
	dilated := make([][]bool, len(mask))
	for y := range mask {
		dilated[y] = make([]bool, len(mask[y]))
	}
	for y := 0; y < len(mask); y++ {
		for x := 0; x < len(mask[y]); x++ {
			if !mask[y][x] {
				continue
			}
			for dy := -dilate; dy <= dilate; dy++ {
				ty := y + dy
				if ty < 0 || ty >= len(mask) {
					continue
				}
				for dx := -dilate; dx <= dilate; dx++ {
					tx := x + dx
					if tx >= 0 && tx < len(mask[ty]) {
						dilated[ty][tx] = true
					}
				}
			}
		}
	}
	return dilated
}

func ssim(a, b [][]float32, roi image.Rectangle) float64 {
	width, height := roi.Dx(), roi.Dy()
	if width <= 0 || height <= 0 || len(a) < roi.Max.Y || len(b) < roi.Max.Y {
		return 0
	}
	ra := cropMatrix(a, roi)
	rb := cropMatrix(b, roi)
	aa := makeLike(ra)
	bb := makeLike(ra)
	ab := makeLike(ra)
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			av, bv := ra[y][x], rb[y][x]
			aa[y][x] = av * av
			bb[y][x] = bv * bv
			ab[y][x] = av * bv
		}
	}
	ma, mb := boxBlur(ra, 4), boxBlur(rb, 4)
	maa, mbb, mab := boxBlur(aa, 4), boxBlur(bb, 4), boxBlur(ab, 4)
	c1 := math.Pow(0.01*255, 2)
	c2 := math.Pow(0.03*255, 2)
	var total float64
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			mua, mub := float64(ma[y][x]), float64(mb[y][x])
			va := float64(maa[y][x]) - mua*mua
			vb := float64(mbb[y][x]) - mub*mub
			cov := float64(mab[y][x]) - mua*mub
			numerator := (2*mua*mub + c1) * (2*cov + c2)
			denominator := (mua*mua + mub*mub + c1) * (va + vb + c2)
			total += numerator / denominator
		}
	}
	return total / float64(width*height)
}

func cropMatrix(source [][]float32, roi image.Rectangle) [][]float32 {
	out := make([][]float32, roi.Dy())
	for y := 0; y < roi.Dy(); y++ {
		out[y] = append([]float32(nil), source[roi.Min.Y+y][roi.Min.X:roi.Max.X]...)
	}
	return out
}

func makeLike(source [][]float32) [][]float32 {
	out := make([][]float32, len(source))
	for y := range source {
		out[y] = make([]float32, len(source[y]))
	}
	return out
}

func boxBlur(input [][]float32, radius int) [][]float32 {
	height, width := len(input), len(input[0])
	padded := make([][]float64, height+2*radius)
	for y := range padded {
		padded[y] = make([]float64, width+2*radius)
		for x := range padded[y] {
			padded[y][x] = float64(input[clampInt(y-radius, 0, height-1)][clampInt(x-radius, 0, width-1)])
		}
	}
	integral := make([][]float64, height+2*radius+1)
	for y := range integral {
		integral[y] = make([]float64, width+2*radius+1)
	}
	for y := 0; y < height+2*radius; y++ {
		for x := 0; x < width+2*radius; x++ {
			integral[y+1][x+1] = padded[y][x] + integral[y][x+1] + integral[y+1][x] - integral[y][x]
		}
	}
	out := makeLike(input)
	kernel := 2*radius + 1
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			total := integral[y+kernel][x+kernel] - integral[y][x+kernel] - integral[y+kernel][x] + integral[y][x]
			out[y][x] = float32(total / float64(kernel*kernel))
		}
	}
	return out
}

func absInt(value int) int {
	if value < 0 {
		return -value
	}
	return value
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
