package modao

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"

	"github.com/yuantongkang/modao-d2c/internal/imageops"
)

func validateSliceScale(scale float64) error {
	if math.IsNaN(scale) || math.IsInf(scale, 0) || scale <= 0 {
		return fmt.Errorf("scale 必须是有限正数，收到 %v", scale)
	}
	return nil
}

type sliceDimensions struct {
	Width          float64
	Height         float64
	ExpectedWidth  int
	ExpectedHeight int
	Known          bool
	Source         string
}

func resolveSliceDimensions(board Target, layerID, layerSize string, scale float64, requireBoardSize bool) (sliceDimensions, error) {
	if err := validateSliceScale(scale); err != nil {
		return sliceDimensions{}, err
	}
	if layerID == board.ID {
		if strings.TrimSpace(board.Size) == "" {
			if requireBoardSize {
				return sliceDimensions{}, fmt.Errorf("PNG 整板导出必须提供可信 Board.Size")
			}
			return sliceDimensions{Source: SliceSizeSourceUnverified}, nil
		}
		width, height, err := ParseSize(board.Size)
		if err != nil {
			return sliceDimensions{}, fmt.Errorf("Board.Size 无效：%w", err)
		}
		return makeSliceDimensions(float64(width), float64(height), SliceSizeSourceBoard, scale)
	}
	if strings.TrimSpace(layerSize) == "" {
		return sliceDimensions{Source: SliceSizeSourceUnverified}, nil
	}
	width, height, err := ParseSliceLayerSize(layerSize)
	if err != nil {
		return sliceDimensions{}, err
	}
	return makeSliceDimensions(width, height, SliceSizeSourceLayer, scale)
}

// ParseSliceLayerSize parses an explicitly measured logical layer size.
func ParseSliceLayerSize(value string) (float64, float64, error) {
	parts := strings.Split(strings.ToLower(strings.TrimSpace(value)), "x")
	if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
		return 0, 0, fmt.Errorf("layer size 必须形如 96x36.5，收到 %q", value)
	}
	width, err := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
	if err != nil || math.IsNaN(width) || math.IsInf(width, 0) || width <= 0 {
		return 0, 0, fmt.Errorf("layer size 宽度必须是有限正数，收到 %q", value)
	}
	height, err := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
	if err != nil || math.IsNaN(height) || math.IsInf(height, 0) || height <= 0 {
		return 0, 0, fmt.Errorf("layer size 高度必须是有限正数，收到 %q", value)
	}
	return width, height, nil
}

// CheckDeclaredPNGSize checks a measured target before fetching its design.
// An absent measurement leaves size validation to the renderer and PNG reader.
func CheckDeclaredPNGSize(size string, scale float64) error {
	if size == "" {
		return nil
	}
	width, height, err := ParseSliceLayerSize(size)
	if err != nil {
		return err
	}
	return checkSlicePixelBudget(width, height, scale)
}

func checkSlicePixelBudget(width, height, scale float64) error {
	w, h := roundedSlicePixels(width, scale), roundedSlicePixels(height, scale)
	const limit = float64(imageops.MaxImagePixels)
	if w <= limit && h <= limit && w*h <= limit {
		return nil
	}
	message := fmt.Sprintf("逻辑尺寸乘倍率后像素数超限：%.0fx%.0f > %d", w, h, imageops.MaxImagePixels)
	// Leave room for rounding both the displayed scale and the output dimensions.
	maxScale := min(math.Sqrt(limit/width)/math.Sqrt(height), limit/max(width, height))
	hint := strconv.FormatFloat(maxScale*0.96, 'g', 2, 64)
	suggested, _ := strconv.ParseFloat(hint, 64)
	sw, sh := roundedSlicePixels(width, suggested), roundedSlicePixels(height, suggested)
	if sw >= 1 && sh >= 1 && sw*sh <= limit {
		message += fmt.Sprintf("；可尝试 --scale %s（约 %.0fx%.0f 像素）", hint, sw, sh)
	}
	return errors.New(message)
}

func makeSliceDimensions(width, height float64, source string, scale float64) (sliceDimensions, error) {
	if err := checkSlicePixelBudget(width, height, scale); err != nil {
		return sliceDimensions{}, err
	}
	expectedWidth, err := sliceScaledPixels(width, scale)
	if err != nil {
		return sliceDimensions{}, err
	}
	expectedHeight, err := sliceScaledPixels(height, scale)
	if err != nil {
		return sliceDimensions{}, err
	}
	return sliceDimensions{
		Width: width, Height: height, ExpectedWidth: expectedWidth,
		ExpectedHeight: expectedHeight, Known: true, Source: source,
	}, nil
}

func sliceScaledPixels(value, scale float64) (int, error) {
	scaled := value * scale
	if math.IsNaN(scaled) || math.IsInf(scaled, 0) || scaled <= 0 {
		return 0, fmt.Errorf("逻辑尺寸乘倍率后无效：%g * %g", value, scale)
	}
	rounded := roundedSlicePixels(value, scale)
	if rounded < 1 || rounded > float64(imageops.MaxImagePixels) {
		return 0, fmt.Errorf("逻辑尺寸乘倍率后超出范围：%g * %g", value, scale)
	}
	return int(rounded), nil
}

// Multiply the logical size and scale as their round-trip decimal values.
// A binary product can land on either side of an exact half pixel.
func roundedSlicePixels(value, scale float64) float64 {
	product := value * scale
	if value == 1 || scale == 1 || math.IsNaN(product) || math.IsInf(product, 0) ||
		(math.Trunc(value) == value && math.Trunc(scale) == scale) {
		return math.Round(product)
	}
	length, _ := new(big.Rat).SetString(strconv.FormatFloat(value, 'g', -1, 64))
	factor, _ := new(big.Rat).SetString(strconv.FormatFloat(scale, 'g', -1, 64))
	rounded, _ := strconv.ParseFloat(length.Mul(length, factor).FloatString(0), 64)
	return rounded
}
