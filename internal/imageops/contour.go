package imageops

import (
	"fmt"
	"image"
	"image/color"
	"math"
)

type ContourOptions struct {
	Background color.NRGBA
	Tolerance  uint8
	ROI        image.Rectangle
	MaxDelta   int
}

type AxisContour struct {
	Compared   int `json:"compared"`
	Mismatches int `json:"mismatches"`
	MaxDelta   int `json:"maxDelta"`
}

type ContourMetrics struct {
	Width      int         `json:"width"`
	Height     int         `json:"height"`
	MaxDelta   int         `json:"maxDelta"`
	Mismatches int         `json:"mismatches"`
	Passed     bool        `json:"passed"`
	Left       AxisContour `json:"left"`
	Right      AxisContour `json:"right"`
	Top        AxisContour `json:"top"`
	Bottom     AxisContour `json:"bottom"`
}

// ContourCompareFiles compares same-resolution images by their per-row and
// per-column ink extents. It deliberately rejects size mismatch; scaling must
// be an explicit, separately verified preparation step.
func ContourCompareFiles(leftPath, rightPath string, options ContourOptions) (ContourMetrics, error) {
	left, err := ReadPNGFile(leftPath)
	if err != nil {
		return ContourMetrics{}, err
	}
	right, err := ReadPNGFile(rightPath)
	if err != nil {
		return ContourMetrics{}, err
	}
	return ContourCompareImages(left, right, options)
}

func ContourCompareImages(left, right image.Image, options ContourOptions) (ContourMetrics, error) {
	if left == nil || right == nil {
		return ContourMetrics{}, fmt.Errorf("轮廓比较图像不能为空")
	}
	lb, rb := left.Bounds(), right.Bounds()
	if lb.Empty() || rb.Empty() {
		return ContourMetrics{}, fmt.Errorf("轮廓比较图像尺寸不能为零")
	}
	if lb.Dx() != rb.Dx() || lb.Dy() != rb.Dy() {
		return ContourMetrics{}, fmt.Errorf("轮廓比较要求同尺寸：%dx%d vs %dx%d", lb.Dx(), lb.Dy(), rb.Dx(), rb.Dy())
	}
	if err := checkImageSize(lb.Dx(), lb.Dy(), MaxComparePixels); err != nil {
		return ContourMetrics{}, err
	}
	if options.MaxDelta < 0 {
		return ContourMetrics{}, fmt.Errorf("MaxDelta 不能为负")
	}
	localBounds := image.Rect(0, 0, lb.Dx(), lb.Dy())
	roi := options.ROI
	if roi == (image.Rectangle{}) {
		roi = localBounds
	} else if roi.Empty() || !roi.In(localBounds) {
		return ContourMetrics{}, fmt.Errorf("轮廓区域 %v 超出图像边界 %v 或为空", roi, localBounds)
	}

	background := options.Background
	if background == (color.NRGBA{}) {
		return ContourMetrics{}, fmt.Errorf("轮廓比较需要显式背景色，禁止从内容角落猜测背景")
	}
	leftAxis, rightAxis := compareHorizontalContours(left, right, background, options.Tolerance, roi)
	top, bottom := compareVerticalContours(left, right, background, options.Tolerance, roi)
	maxDelta := maxInt(maxInt(leftAxis.MaxDelta, rightAxis.MaxDelta), maxInt(top.MaxDelta, bottom.MaxDelta))
	mismatches := leftAxis.Mismatches + rightAxis.Mismatches + top.Mismatches + bottom.Mismatches
	compared := leftAxis.Compared + rightAxis.Compared + top.Compared + bottom.Compared
	return ContourMetrics{
		Width:      lb.Dx(),
		Height:     lb.Dy(),
		MaxDelta:   maxDelta,
		Mismatches: mismatches,
		Passed:     maxDelta <= options.MaxDelta && compared > 0 && mismatches == 0,
		Left:       leftAxis,
		Right:      rightAxis,
		Top:        top,
		Bottom:     bottom,
	}, nil
}

func compareHorizontalContours(left, right image.Image, background color.NRGBA, tolerance uint8, roi image.Rectangle) (AxisContour, AxisContour) {
	var leftAxis, rightAxis AxisContour
	for y := roi.Min.Y; y < roi.Max.Y; y++ {
		leftMin, leftMax, leftOK := horizontalInkExtent(left, background, tolerance, y, roi.Min.X, roi.Max.X)
		rightMin, rightMax, rightOK := horizontalInkExtent(right, background, tolerance, y, roi.Min.X, roi.Max.X)
		if leftOK != rightOK {
			leftAxis.Mismatches++
			rightAxis.Mismatches++
			continue
		}
		if !leftOK {
			continue
		}
		leftAxis.Compared++
		rightAxis.Compared++
		leftAxis.MaxDelta = maxInt(leftAxis.MaxDelta, absInt(leftMin-rightMin))
		rightAxis.MaxDelta = maxInt(rightAxis.MaxDelta, absInt(leftMax-rightMax))
	}
	return leftAxis, rightAxis
}

func compareVerticalContours(left, right image.Image, background color.NRGBA, tolerance uint8, roi image.Rectangle) (AxisContour, AxisContour) {
	var topAxis, bottomAxis AxisContour
	for x := roi.Min.X; x < roi.Max.X; x++ {
		leftMin, leftMax, leftOK := verticalInkExtent(left, background, tolerance, x, roi.Min.Y, roi.Max.Y)
		rightMin, rightMax, rightOK := verticalInkExtent(right, background, tolerance, x, roi.Min.Y, roi.Max.Y)
		if leftOK != rightOK {
			topAxis.Mismatches++
			bottomAxis.Mismatches++
			continue
		}
		if !leftOK {
			continue
		}
		topAxis.Compared++
		bottomAxis.Compared++
		topAxis.MaxDelta = maxInt(topAxis.MaxDelta, absInt(leftMin-rightMin))
		bottomAxis.MaxDelta = maxInt(bottomAxis.MaxDelta, absInt(leftMax-rightMax))
	}
	return topAxis, bottomAxis
}

func horizontalInkExtent(img image.Image, background color.NRGBA, tolerance uint8, y, x0, x1 int) (int, int, bool) {
	minimum, maximum := -1, -1
	origin := img.Bounds().Min
	for x := x0; x < x1; x++ {
		if !isInk(img.At(origin.X+x, origin.Y+y), background, tolerance) {
			continue
		}
		if minimum < 0 {
			minimum = x
		}
		maximum = x
	}
	return minimum, maximum, minimum >= 0
}

func verticalInkExtent(img image.Image, background color.NRGBA, tolerance uint8, x, y0, y1 int) (int, int, bool) {
	minimum, maximum := -1, -1
	origin := img.Bounds().Min
	for y := y0; y < y1; y++ {
		if !isInk(img.At(origin.X+x, origin.Y+y), background, tolerance) {
			continue
		}
		if minimum < 0 {
			minimum = y
		}
		maximum = y
	}
	return minimum, maximum, minimum >= 0
}

func isInk(value color.Color, background color.NRGBA, tolerance uint8) bool {
	pixel := toNRGBA(value)
	alpha := float64(pixel.A) / 255
	visible := color.NRGBA{
		R: uint8(math.Round(float64(pixel.R)*alpha + float64(background.R)*(1-alpha))),
		G: uint8(math.Round(float64(pixel.G)*alpha + float64(background.G)*(1-alpha))),
		B: uint8(math.Round(float64(pixel.B)*alpha + float64(background.B)*(1-alpha))),
		A: 255,
	}
	return colorDistance(visible, background) > float64(tolerance)
}
