package modao

import (
	"image"
	"image/color"

	"github.com/go-text/typesetting/di"
	tfont "github.com/go-text/typesetting/font"
	"github.com/go-text/typesetting/shaping"
	"golang.org/x/image/math/fixed"
)

func protoTextFace(size int) *tfont.Face {
	if size <= 0 {
		return nil
	}
	for _, path := range goTextSystemFontPaths() {
		base, err := parsedFonts.load(path)
		if err != nil || base == nil {
			continue
		}
		face := tfont.NewFace(base)
		ppem := uint16(size)
		if ppem == 0 {
			ppem = 1
		}
		face.SetPpem(ppem, ppem)
		return face
	}
	return nil
}

func drawProtoText(dst *image.NRGBA, text string, clr color.NRGBA, x, y, size int) bool {
	face := protoTextFace(size)
	if face == nil {
		return false
	}
	runes := []rune(text)
	if len(runes) == 0 {
		return false
	}
	var shaper shaping.HarfbuzzShaper
	output := shaper.Shape(shaping.Input{
		Text:      runes,
		RunEnd:    len(runes),
		Direction: di.DirectionLTR,
		Face:      face,
		Size:      fixed.Int26_6(size * 64),
	})
	if output.Face == nil {
		return false
	}
	paint := KiwiPaint{
		Type:       "SOLID",
		Visible:    true,
		HasVisible: true,
		Opacity:    1,
		HasOpacity: true,
		Color: &KiwiColor{
			R: float64(clr.R) / 255,
			G: float64(clr.G) / 255,
			B: float64(clr.B) / 255,
			A: float64(clr.A) / 255,
		},
	}
	if err := drawShapedOutput(dst, output, float64(x), float64(y+size), []KiwiPaint{paint}, &KiwiNode{}, 1, glyphSampling{grid: 1, levels: 255, regular: true}); err != nil {
		return false
	}
	return true
}
