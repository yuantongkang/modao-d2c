package modao

import (
	"context"
	"image"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/image/font/gofont/goregular"
)

func TestTextCoverageBeforePaintOpacity(t *testing.T) {
	mask := image.NewAlpha(image.Rect(0, 0, 5, 1))
	copy(mask.Pix, []byte{0, 64, 128, 191, 255})
	canvas := image.NewNRGBA(mask.Rect)
	drawMaskColor(canvas, mask, image.Point{}, KiwiColor{A: 178.5}, 1)
	for x, want := range []byte{0, 45, 90, 134, 178} {
		if got := canvas.NRGBAAt(x, 0).A; got != want {
			t.Fatalf("覆盖率 %d 的透明度为 %d，预期 %d", mask.Pix[x], got, want)
		}
	}
}

func TestGlyphSamplingKeepsCountersAndPartialEdges(t *testing.T) {
	edges := []pathEdge{{0.125, 0, 0.125, 3}, {3, 3, 3, 0}, {1, 2, 1, 1}, {2, 1, 2, 2}}
	for _, tc := range []struct {
		grid int
		edge byte
	}{{1, 255}, {2, 223}} {
		mask := image.NewAlpha(image.Rect(0, 0, 3, 3))
		if err := sampleGlyph(mask, edges, glyphSampling{grid: tc.grid, levels: 255}); err != nil {
			t.Fatal(err)
		}
		if mask.AlphaAt(0, 1).A != tc.edge || mask.AlphaAt(1, 1).A != 0 || mask.AlphaAt(2, 1).A != 255 {
			t.Fatalf("采样倍率 %d 的字腔或边缘覆盖异常 %v", tc.grid, mask.Pix)
		}
	}
}

func TestRenderTextAtAppliesSubpixelOffsets(t *testing.T) {
	node := &KiwiNode{
		Size:       &KiwiVec2{X: 40, Y: 20},
		FontSize:   14,
		FontName:   &KiwiFontName{Family: "Go", Style: "Regular"},
		FillPaints: []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: 1, G: 1, B: 1, A: 1}, HasVisible: true, Visible: true}},
		TextData:   &KiwiTextData{Characters: "MCP"},
	}
	scene := testTextScene(t, 1)
	scene.fonts.init()
	base, err := scene.renderText(t.Context(), node)
	if err != nil {
		t.Fatal(err)
	}
	shifted, err := scene.renderTextAt(t.Context(), node, renderWindow{offset: pathPoint{x: 1.5, y: 2.5}})
	if err != nil {
		t.Fatal(err)
	}
	basePixels, shiftedPixels := 0, 0
	for y := 0; y < base.Rect.Dy(); y++ {
		for x := 0; x < base.Rect.Dx(); x++ {
			if base.NRGBAAt(x, y).A > 0 {
				basePixels++
			}
			if shifted.NRGBAAt(x, y).A > 0 {
				shiftedPixels++
				if x < 1 || y < 2 {
					t.Fatalf("文字未应用正向局部位移 (%d,%d)", x, y)
				}
			}
		}
	}
	if basePixels == 0 || shiftedPixels == 0 {
		t.Fatalf("位移后字形数量异常 %d -> %d", basePixels, shiftedPixels)
	}
	ink, err := scene.renderTextAt(t.Context(), node, renderWindow{textInk: true})
	if err != nil {
		t.Fatal(err)
	}
	if base.Rect != image.Rect(0, 0, 40, 20) || ink.Rect.Dx() >= 40 || ink.Rect.Dy() >= 20 || ink.Rect.Empty() {
		t.Fatalf("排版框或字形边界错误 %v %v", base.Rect, ink.Rect)
	}
}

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
