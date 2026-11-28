package imageops

import (
	"fmt"
	"image"
	"strconv"
	"strings"
)

// ParseROI parses local image coordinates x,y,width,height. It deliberately
// does not use image.Rect to normalize reversed or overflowing coordinates.
// CompareImages additionally checks the rectangle against the actual image.
func ParseROI(value string) (image.Rectangle, error) {
	parts := strings.Split(value, ",")
	if len(parts) != 4 {
		return image.Rectangle{}, fmt.Errorf("--roi 必须形如 x,y,w,h")
	}
	var values [4]int
	for i, part := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil {
			return image.Rectangle{}, fmt.Errorf("--roi 含非法整数：%q", part)
		}
		values[i] = n
	}
	x, y, width, height := values[0], values[1], values[2], values[3]
	if x < 0 || y < 0 || width <= 0 || height <= 0 {
		return image.Rectangle{}, fmt.Errorf("--roi 的 x/y 不能为负，宽高必须为正")
	}
	maxInt := int(^uint(0) >> 1)
	if width > maxInt-x || height > maxInt-y {
		return image.Rectangle{}, fmt.Errorf("--roi 坐标相加超出整数范围")
	}
	return image.Rectangle{Min: image.Pt(x, y), Max: image.Pt(x+width, y+height)}, nil
}
