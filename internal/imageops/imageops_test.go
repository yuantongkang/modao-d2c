package imageops

import (
	"encoding/binary"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"testing"
)

var boardBlue = color.NRGBA{R: 47, G: 124, B: 246, A: 255}

func TestDiffRatioUsesMaxRGBAChannel(t *testing.T) {
	left := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	right := image.NewNRGBA(left.Bounds())
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			left.SetNRGBA(x, y, color.NRGBA{A: 255})
			right.SetNRGBA(x, y, color.NRGBA{R: 64, A: 255})
		}
	}
	metrics, err := Compare(left, right, CompareOptions{Threshold: 0.1})
	if err != nil {
		t.Fatal(err)
	}
	if metrics.DiffRatio != 1 {
		t.Fatalf("single-channel change must be 100%% different: %v", metrics.DiffRatio)
	}
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			right.SetNRGBA(x, y, color.NRGBA{A: 128})
		}
	}
	metrics, err = Compare(left, right, CompareOptions{Threshold: 0.1})
	if err != nil {
		t.Fatal(err)
	}
	if metrics.DiffRatio != 1 {
		t.Fatal("alpha-only changes must not be ignored")
	}
}

func drawBoard(img *image.NRGBA, x0, y0, x1, y1 int, bottomGap [2]int) {
	for x := x0; x < x1; x++ {
		img.SetNRGBA(x, y0, boardBlue)
		if bottomGap == [2]int{} || x < bottomGap[0] || x >= bottomGap[1] {
			img.SetNRGBA(x, y1-1, boardBlue)
		}
	}
	for y := y0; y < y1; y++ {
		img.SetNRGBA(x0, y, boardBlue)
		img.SetNRGBA(x1-1, y, boardBlue)
	}
}

func TestPNGValidationAndCRC(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fixture.png")
	img := image.NewNRGBA(image.Rect(0, 0, 9, 7))
	for y := 0; y < 7; y++ {
		for x := 0; x < 9; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(x * 20), G: uint8(y * 30), B: 80, A: 255})
		}
	}
	if err := WritePNG(path, img); err != nil {
		t.Fatal(err)
	}
	info, err := ValidatePNG(path, 9, 7)
	if err != nil {
		t.Fatal(err)
	}
	if !info.CRC32Valid || !info.Inflated || info.Pixels != 63 || (info.ColorType != 2 && info.ColorType != 6) {
		t.Fatalf("unexpected info: %+v", info)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Flip one IDAT data byte; the chunk CRC must then fail.
	offset := 8
	for offset+12 <= len(raw) {
		length := int(binary.BigEndian.Uint32(raw[offset : offset+4]))
		if string(raw[offset+4:offset+8]) == "IDAT" {
			raw[offset+8] ^= 0xff
			break
		}
		offset += length + 12
	}
	broken := filepath.Join(dir, "broken.png")
	if err := os.WriteFile(broken, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidatePNG(broken, 9, 7); err == nil {
		t.Fatal("corrupt IDAT CRC must fail")
	}
}

func TestCropResizeAndInkBox(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 30, 20))
	white := color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	for y := 0; y < 20; y++ {
		for x := 0; x < 30; x++ {
			img.SetNRGBA(x, y, white)
		}
	}
	ink := color.NRGBA{R: 10, G: 20, B: 30, A: 255}
	for y := 5; y < 13; y++ {
		for x := 7; x < 22; x++ {
			img.SetNRGBA(x, y, ink)
		}
	}
	if got := InkBox(img, white, 8); got != image.Rect(7, 5, 22, 13) {
		t.Fatalf("ink box: %v", got)
	}
	cropped := Crop(img, image.Rect(5, 4, 25, 16))
	if cropped.Bounds().Dx() != 20 || cropped.Bounds().Dy() != 12 {
		t.Fatalf("crop size: %v", cropped.Bounds())
	}
	resized := Resize(cropped, 10, 6)
	if resized.Bounds().Dx() != 10 || resized.Bounds().Dy() != 6 {
		t.Fatalf("resize size: %v", resized.Bounds())
	}
}

func TestCompareMetrics(t *testing.T) {
	left := image.NewNRGBA(image.Rect(0, 0, 32, 24))
	right := image.NewNRGBA(image.Rect(0, 0, 32, 24))
	for y := 0; y < 24; y++ {
		for x := 0; x < 32; x++ {
			c := color.NRGBA{R: uint8(x * 7), G: uint8(y * 9), B: 120, A: 255}
			left.SetNRGBA(x, y, c)
			right.SetNRGBA(x, y, c)
		}
	}
	metrics, err := Compare(left, right, CompareOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if metrics.MAE != 0 || metrics.RMSE != 0 || metrics.SSIM < 0.999 || metrics.DiffRatio != 0 {
		t.Fatalf("identical metrics: %+v", metrics)
	}
	right.SetNRGBA(10, 10, color.NRGBA{R: 255, G: 0, B: 0, A: 255})
	changed, err := Compare(left, right, CompareOptions{Threshold: 0.01})
	if err != nil {
		t.Fatal(err)
	}
	if changed.MAE <= 0 || changed.DiffRatio <= 0 || changed.MaxDeltaE <= 0 {
		t.Fatalf("changed metrics: %+v", changed)
	}
}

func TestDetectBoardLegacyAndEdgeFallback(t *testing.T) {
	legacy := image.NewNRGBA(image.Rect(0, 0, 100, 80))
	drawBoard(legacy, 10, 10, 90, 70, [2]int{})
	got, err := DetectBoard(legacy, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got.Method != "legacy-rows" || got.Rect != image.Rect(10, 10, 90, 69) {
		t.Fatalf("legacy board: %+v", got)
	}

	mobile := image.NewNRGBA(image.Rect(0, 0, 1200, 900))
	for y := 0; y < 900; y++ {
		for x := 0; x < 1200; x++ {
			mobile.SetNRGBA(x, y, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
		}
	}
	drawBoard(mobile, 520, 40, 680, 810, [2]int{})
	got, err = DetectBoard(mobile, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got.Method != "edge-clusters" || got.Rect != image.Rect(520, 40, 680, 809) {
		t.Fatalf("edge board: %+v", got)
	}

	split := image.NewNRGBA(image.Rect(0, 0, 1200, 900))
	for y := 0; y < 900; y++ {
		for x := 0; x < 1200; x++ {
			split.SetNRGBA(x, y, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
		}
	}
	drawBoard(split, 200, 40, 1000, 810, [2]int{540, 660})
	got, err = DetectBoard(split, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got.Method != "edge-clusters" || got.Rect != image.Rect(200, 40, 1000, 809) {
		t.Fatalf("split board: %+v", got)
	}
}
