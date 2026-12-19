package modao

import (
	"image"
	"image/color"
	"testing"
)

func TestDrawProtoIcon(t *testing.T) {
	node := map[string]any{
		"icVB": "0 0 10 10",
		"icP":  `<path d="M0 0H10V10H0Z" />`,
	}
	dst := image.NewNRGBA(image.Rect(0, 0, 64, 64))
	fill := color.NRGBA{R: 10, G: 20, B: 30, A: 255}
	if !drawProtoIcon(dst, image.Rect(32, 33, 42, 43), node, fill) {
		t.Fatal("drawProtoIcon returned false")
	}
	center := dst.NRGBAAt(37, 38)
	if center != fill {
		t.Fatalf("unexpected center pixel: %+v", center)
	}
	if dst.NRGBAAt(19, 19).A != 0 {
		t.Fatal("icon drew outside target rectangle")
	}
}

func TestDrawProtoIconRejectsMissingPath(t *testing.T) {
	dst := image.NewNRGBA(image.Rect(0, 0, 10, 10))
	if drawProtoIcon(dst, image.Rect(0, 0, 10, 10), map[string]any{}, color.NRGBA{A: 255}) {
		t.Fatal("expected false for missing icP")
	}
}

func TestDrawProtoIconSupportsCurves(t *testing.T) {
	node := map[string]any{
		"icVB": "0 0 32 32",
		"icP":  `<path d="M16 2C25 2 30 9 30 16C30 24 24 30 16 30C8 30 2 24 2 16C2 9 8 2 16 2Z" />`,
	}
	dst := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	if !drawProtoIcon(dst, dst.Bounds(), node, color.NRGBA{R: 255, G: 0, B: 0, A: 255}) {
		t.Fatal("drawProtoIcon returned false for curve path")
	}
}

func TestDrawProtoIconRealFilledPath(t *testing.T) {
	node := map[string]any{
		"icVB": "64 64 896 896",
		"icP":  `<path d="M10 20v-6h4v6h5v-8h3L12 3 2 12h3v8z"/>`,
	}
	dst := image.NewNRGBA(image.Rect(0, 0, 64, 64))
	if !drawProtoIcon(dst, dst.Bounds(), node, color.NRGBA{R: 16, G: 16, B: 16, A: 255}) {
		t.Fatal("real filled icon path did not render")
	}
	total := 0
	for i := 3; i < len(dst.Pix); i += 4 {
		total += int(dst.Pix[i])
	}
	if total == 0 {
		t.Fatal("rendered icon has no visible alpha")
	}
}
