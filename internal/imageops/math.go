package imageops

import (
	"fmt"
	"math"
)

func checkImageSize(width, height int, maxPixels int64) error {
	if width <= 0 || height <= 0 || int64(width) > maxPixels/int64(height) {
		return fmt.Errorf("图像尺寸 %dx%d 非法或超过 %d 像素上限", width, height, maxPixels)
	}
	return nil
}

func clampInt(value, low, high int) int {
	if value < low {
		return low
	}
	if value > high {
		return high
	}
	return value
}

func round(value float64, places int) float64 {
	factor := math.Pow10(places)
	return math.Round(value*factor) / factor
}
