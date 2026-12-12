package modao

import (
	"context"
	"image"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/image/font/gofont/goregular"
)

func TestTextStyledRunesUsesUTF16StyleOffsets(t *testing.T) {
	node := &KiwiNode{
		FontSize: 18,
		TextData: &KiwiTextData{
			Characters:        "A😀中",
			CharacterStyleIDs: []int32{0, 1, 1, 1},
			StyleOverrideTable: []KiwiTextStyleOverride{{
				StyleID:        1,
				FontSize:       28,
				TextCase:       "UPPER",
				TextDecoration: "UNDERLINE",
			}},
		},
	}
	runes, styles, err := textStyledRunes(node)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(runes); got != "A😀中" {
		t.Fatalf("runes = %q", got)
	}
	if len(styles) != 3 || styles[1].fontSize != 28 || styles[2].fontSize != 28 {
		t.Fatalf("UTF-16 style offsets not mapped: %#v", styles)
	}
	if styles[0].decoration != "" || styles[1].decoration != "UNDERLINE" || styles[1].textCase != "UPPER" {
		t.Fatalf("style decoration mismatch: %#v", styles)
	}
}

func TestRenderTextShapesMixedCJKAndLatinIgnoringNodeOpacity(t *testing.T) {
	node := &KiwiNode{
		Size:       &KiwiVec2{X: 220, Y: 64},
		Opacity:    0.01,
		HasOpacity: true,
		FontSize:   20,
		FontName:   &KiwiFontName{Family: "Go", Style: "Regular"},
		FillPaints: []KiwiPaint{{
			Type: "SOLID", Color: &KiwiColor{R: 32, G: 100, B: 200, A: 1},
			Visible: true, HasVisible: true, Opacity: 1, HasOpacity: true,
		}},
		TextAlignHorizontal: "CENTER",
		TextAlignVertical:   "CENTER",
		TextData: &KiwiTextData{
			Characters: "设计系统 Design System 400/500",
			FontMetaData: []KiwiFontMetaData{{
				Key: KiwiFontName{Family: "Go", Style: "Regular"}, FontWeight: 500,
			}},
		},
	}
	scene := testTextScene(t, 2)
	scene.fonts.init()
	runes, styles, err := textStyledRunes(node)
	if err != nil {
		t.Fatal(err)
	}
	runs := splitTextStyleRuns(styles)
	maps, err := scene.textFontMaps(context.Background(), node, runs)
	if err != nil {
		t.Fatal(err)
	}
	outputs, err := scene.shapeTextParagraph(runes, 0, runs, maps)
	if err != nil {
		t.Fatal(err)
	}
	glyphCount := 0
	for _, output := range outputs {
		glyphCount += len(output.Glyphs)
	}
	if len(maps) == 0 || glyphCount == 0 {
		t.Fatalf("shaping returned no glyphs: runs=%d maps=%d outputs=%d", len(runs), len(maps), len(outputs))
	}
	canvas, err := scene.renderText(context.Background(), node)
	if err != nil {
		t.Fatal(err)
	}
	if canvas.Bounds() != image.Rect(0, 0, 440, 128) {
		t.Fatalf("canvas = %v", canvas.Bounds())
	}
	opaque := 0
	for y := 0; y < canvas.Bounds().Dy(); y++ {
		for x := 0; x < canvas.Bounds().Dx(); x++ {
			if canvas.NRGBAAt(x, y).A > 0 {
				opaque++
			}
		}
	}
	if opaque < 100 {
		t.Fatalf("text pixels = %d, want at least 100", opaque)
	}
}

func TestRenderTextWrapsTruncatesAndHandlesRTL(t *testing.T) {
	node := &KiwiNode{
		Size:           &KiwiVec2{X: 90, Y: 30},
		FontSize:       16,
		MaxLines:       1,
		TextTruncation: "ENDING",
		FontName:       &KiwiFontName{Family: "Go", Style: "Regular"},
		FillPaints: []KiwiPaint{{
			Type: "SOLID", Color: &KiwiColor{A: 1},
			Visible: true, HasVisible: true, Opacity: 1, HasOpacity: true,
		}},
		TextData: &KiwiTextData{
			Characters: "مرحبا بالعالم 中文 wrapping",
		},
	}
	scene := testTextScene(t, 1)
	canvas, err := scene.renderText(context.Background(), node)
	if err != nil {
		t.Fatal(err)
	}
	if canvas.Bounds() != image.Rect(0, 0, 90, 30) {
		t.Fatalf("canvas = %v", canvas.Bounds())
	}
	opaque := 0
	for y := 0; y < canvas.Bounds().Dy(); y++ {
		for x := 0; x < canvas.Bounds().Dx(); x++ {
			if canvas.NRGBAAt(x, y).A > 0 {
				opaque++
			}
		}
	}
	if opaque < 20 {
		t.Fatalf("truncated RTL text pixels = %d", opaque)
	}
}

func TestTextPaintOpacityDoesNotMultiplyAlphaTwice(t *testing.T) {
	if got := textPaintOpacity(KiwiPaint{
		Color: &KiwiColor{A: 0.5}, Opacity: 0.5, HasOpacity: true,
	}); got != 1 {
		t.Fatalf("embedded alpha should own paint opacity, got %v", got)
	}
	if got := textPaintOpacity(KiwiPaint{
		Color: &KiwiColor{A: 127.5}, Opacity: 0.5, HasOpacity: true,
	}); got != 1 {
		t.Fatalf("255-scale embedded alpha should own paint opacity, got %v", got)
	}
	if got := textPaintColor(KiwiColor{R: 1, G: 1, B: 1, A: 0.5}, 1).A; got != 128 {
		t.Fatalf("half alpha = %d, want 128", got)
	}
}

func TestTextFontCacheReusesParsedFiles(t *testing.T) {
	scene := testTextScene(t, 1)
	first, err := scene.fonts.cachedTextFaces(scene.fonts.paths["Go"], 400, "Regular")
	if err != nil {
		t.Fatal(err)
	}
	second, err := scene.fonts.cachedTextFaces(scene.fonts.paths["Go"], 400, "Regular")
	if err != nil {
		t.Fatal(err)
	}
	if len(first) == 0 || len(second) == 0 || first[0] != second[0] || len(scene.fonts.files) != 1 {
		t.Fatalf("font cache did not reuse parsed faces: files=%d", len(scene.fonts.files))
	}
}

func TestTextStyleIDsAreNotTreatedAsFontWeights(t *testing.T) {
	node := &KiwiNode{
		FontSize: 16,
		FontName: &KiwiFontName{Family: "HarmonyOS Sans SC", Style: "Regular"},
		TextData: &KiwiTextData{
			Characters:        "abcd",
			CharacterStyleIDs: []int32{400, 400, 500, 500},
			FontMetaData: []KiwiFontMetaData{
				{Key: KiwiFontName{Family: "HarmonyOS Sans SC", Style: "Regular"}, FontWeight: 400},
				{Key: KiwiFontName{Family: "HarmonyOS Sans SC", Style: "Medium"}, FontWeight: 500},
			},
		},
	}
	_, styles, err := textStyledRunes(node)
	if err != nil {
		t.Fatal(err)
	}
	if styles[0].fontWeight != 400 || styles[2].fontWeight != 400 || styles[2].fontName.Style != "Regular" {
		t.Fatalf("style ID was incorrectly treated as font weight: %#v", styles)
	}
}

func testTextScene(t *testing.T, scale float64) *kiwiScene {
	t.Helper()
	path := filepath.Join(t.TempDir(), "goregular.ttf")
	if err := os.WriteFile(path, goregular.TTF, 0o600); err != nil {
		t.Fatal(err)
	}
	return &kiwiScene{
		scale:   scale,
		offline: true,
		fonts: goFontCache{
			paths: map[string]string{"Go": path},
		},
	}
}
