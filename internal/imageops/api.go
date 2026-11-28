package imageops

import (
	"image"
	"image/color"
)

const (
	// BoardAspectTolerance is the maximum relative aspect drift accepted before
	// a crop is considered evidence of a wrong border.
	BoardAspectTolerance = 0.02
)

type PNGInfo struct {
	Width      int   `json:"width"`
	Height     int   `json:"height"`
	ColorType  int   `json:"colorType"`
	Bytes      int   `json:"bytes"`
	Pixels     int64 `json:"pixels"`
	CRC32Valid bool  `json:"crc32Valid"`
	Inflated   bool  `json:"inflated"`
}

type CompareOptions struct {
	// Threshold is normalized 0..1, or a channel value in (1,255]. Zero keeps
	// the historical 0.02 default unless ThresholdSet is true.
	Threshold       float64
	ThresholdSet    bool
	MaxDiffRatio    float64
	AlignmentRadius int
	ROI             image.Rectangle
	AlignROI        image.Rectangle
	MaskColor       *color.NRGBA
	MaskTolerance   uint8
	// MaskMaxChannel opts into the frozen audit's per-RGB-channel mask.
	// The default retains the original Euclidean RGBA mask contract.
	MaskMaxChannel bool
	// MaskDilate expands the mask by this many pixels. The frozen audit
	// implementation used a three-pixel dilation around the selection border.
	MaskDilate    int
	NormalizeSize bool
}

type Metrics struct {
	// DiffRatioVersion identifies the raw, unblurred max-RGBA-channel
	// semantics used by DiffRatio. It is deliberately separate from the
	// historical Python compare-regions blur=1.2 / threshold=18 metric.
	DiffRatioVersion  int     `json:"diffRatioVersion"`
	MAE               float64 `json:"mae"`
	RMSE              float64 `json:"rmse"`
	SSIM              float64 `json:"ssim"`
	EdgeIoU           float64 `json:"edgeIou"`
	EdgePixelsDesign  int     `json:"edgePixelsDesign"`
	EdgePixelsCurrent int     `json:"edgePixelsCurrent"`
	MeanDeltaE        float64 `json:"meanDeltaE"`
	P95DeltaE         float64 `json:"p95DeltaE"`
	MaxDeltaE         float64 `json:"maxDeltaE"`
	DiffRatio         float64 `json:"diffRatio"`
	ShiftX            int     `json:"shiftX,omitempty"`
	ShiftY            int     `json:"shiftY,omitempty"`
}

const (
	// DiffRatioVersion 2 matches pixels.mjs: no blur, max straight RGBA
	// channel > round(threshold*255), and an unrounded count/area ratio.
	// Version 1 used a floating threshold and rounded the ratio to 6 places.
	// Neither version is Python compare-regions' blurred RGB percentage.
	DiffRatioVersion = 2
)

type BoardCrop struct {
	Rect        image.Rectangle `json:"rect"`
	Method      string          `json:"method"`
	AspectDrift float64         `json:"aspectDrift"`
}

// Function variables preserve the shared API established by the migration
// skeleton while allowing focused tests and alternate image providers.
var (
	ValidatePNG  = ValidatePNGFile
	ReadPNG      = ReadPNGFile
	WritePNG     = WritePNGFile
	Crop         = CropImage
	Resize       = ResizeImage
	Compare      = CompareImages
	CompareFiles = CompareImageFiles
	DetectBoard  = DetectBoardCrop
	InkBox       = InkBoundingBox
)
