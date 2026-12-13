package modao

import (
	"context"
	"errors"
	"image"
	"testing"
)

func effectTestImage(width, height int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			if x >= 3 && x < 7 && y >= 3 && y < 7 {
				img.Pix[img.PixOffset(x, y)+0] = 255
				img.Pix[img.PixOffset(x, y)+1] = 32
				img.Pix[img.PixOffset(x, y)+2] = 16
				img.Pix[img.PixOffset(x, y)+3] = 255
			}
		}
	}
	return img
}

func TestApplyGoEffectsDropShadowExpandsCanvas(t *testing.T) {
	img := effectTestImage(10, 10)
	shadow := KiwiEffect{
		Type:       "DROP_SHADOW",
		Radius:     3,
		Color:      &KiwiColor{R: 0, G: 0, B: 0, A: 1},
		Offset:     &KiwiVec2{X: 2, Y: 1},
		HasVisible: true,
		Visible:    true,
	}
	result, err := applyGoEffects(t.Context(), img, []KiwiEffect{shadow}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if result.Bounds().Dx() <= 10 || result.Bounds().Dy() <= 10 {
		t.Fatalf("阴影画布未扩展：%v", result.Bounds())
	}
	if img.Bounds().Dx() != 10 {
		t.Fatal("输入画布被原地修改")
	}
	inside := result.NRGBAAt(5, 5)
	if inside.A != 255 || inside.R != 255 {
		t.Fatalf("前景被污染：%v", inside)
	}
	shadowPixels := 0
	for y := result.Bounds().Min.Y; y < result.Bounds().Max.Y; y++ {
		for x := result.Bounds().Min.X; x < result.Bounds().Max.X; x++ {
			if !image.Pt(x, y).In(img.Bounds()) && result.NRGBAAt(x, y).A > 0 {
				shadowPixels++
			}
		}
	}
	if shadowPixels == 0 {
		t.Fatal("原画布外没有阴影像素")
	}
}

func TestApplyGoEffectsInnerShadowStaysInside(t *testing.T) {
	img := effectTestImage(10, 10)
	shadow := KiwiEffect{
		Type:       "INNER_SHADOW",
		Radius:     2,
		Color:      &KiwiColor{R: 0, G: 0, B: 0, A: 1},
		HasVisible: true,
		Visible:    true,
	}
	result, err := applyGoEffects(t.Context(), img, []KiwiEffect{shadow}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if result.Bounds() != img.Bounds() {
		t.Fatalf("内阴影画布变化：%v", result.Bounds())
	}
	if result.NRGBAAt(4, 4).R >= 255 {
		t.Fatalf("内阴影未生效：%v", result.NRGBAAt(4, 4))
	}
	if result.NRGBAAt(1, 1).A != 0 {
		t.Fatalf("内阴影溢出到透明区域：%v", result.NRGBAAt(1, 1))
	}
	img.Pix[img.PixOffset(4, 4)+3] = 128
	result, err = applyGoEffects(t.Context(), img, []KiwiEffect{shadow}, 1)
	if err != nil || result.NRGBAAt(4, 4).A != 128 {
		t.Fatalf("内阴影改变了半透明填充的透明度 %v", err)
	}
}

func TestApplyGoEffectsLayerBlurAndInvisible(t *testing.T) {
	img := effectTestImage(12, 12)
	blur := KiwiEffect{Type: "FOREGROUND_BLUR", Radius: 2, HasVisible: true, Visible: true}
	result, err := applyGoEffects(t.Context(), img, []KiwiEffect{blur}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if result.NRGBAAt(2, 5).A <= 0 || result.NRGBAAt(2, 5).A >= 255 {
		t.Fatalf("模糊边缘 alpha = %d", result.NRGBAAt(2, 5).A)
	}
	if result.NRGBAAt(11, 11).A != 0 {
		t.Fatal("模糊在原画布外产生像素")
	}
	blur.Visible = false
	skipped, err := applyGoEffects(t.Context(), img, []KiwiEffect{blur}, 1)
	if err != nil {
		t.Fatal(err)
	}
	for index, value := range skipped.Pix {
		if value != img.Pix[index] {
			t.Fatalf("隐藏效果改变了像素 %d", index)
		}
	}
}

func TestApplyGoEffectsPreservesPremultipliedAlpha(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 12, 12))
	for index := 0; index < len(img.Pix); index += 4 {
		img.Pix[index+0] = 80
		img.Pix[index+1] = 40
		img.Pix[index+2] = 20
		img.Pix[index+3] = 128
	}
	blur := KiwiEffect{Type: "FOREGROUND_BLUR", Radius: 2, HasVisible: true, Visible: true}
	result, err := applyGoEffects(t.Context(), img, []KiwiEffect{blur}, 1)
	if err != nil {
		t.Fatal(err)
	}
	pixel := result.NRGBAAt(6, 6)
	if pixel.A < 126 || pixel.A > 130 {
		t.Fatalf("半透明 alpha 失真：%v", pixel)
	}
	if pixel.R < 78 || pixel.R > 82 || pixel.G < 38 || pixel.G > 42 || pixel.B < 18 || pixel.B > 22 {
		t.Fatalf("半透明颜色失真：%v", pixel)
	}
}

func TestApplyGoEffectsZeroRadiusPreservesNonZeroOrigin(t *testing.T) {
	img := image.NewNRGBA(image.Rect(7, 9, 12, 14))
	for index := 0; index < len(img.Pix); index += 4 {
		img.Pix[index+0] = 33
		img.Pix[index+1] = 44
		img.Pix[index+2] = 55
		img.Pix[index+3] = 0
	}
	blur := KiwiEffect{Type: "FOREGROUND_BLUR", Radius: 0, HasVisible: true, Visible: true}
	result, err := applyGoEffects(t.Context(), img, []KiwiEffect{blur}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if result.Bounds() != img.Bounds() {
		t.Fatalf("零半径改变边界：%v", result.Bounds())
	}
	for index, value := range result.Pix {
		if value != img.Pix[index] {
			t.Fatalf("零半径改变了透明样本 %d", index)
		}
	}
}

func TestApplyGoEffectsShadowsUseNonZeroOrigin(t *testing.T) {
	img := image.NewNRGBA(image.Rect(10, 20, 20, 30))
	for y := 22; y < 28; y++ {
		for x := 12; x < 18; x++ {
			offset := img.PixOffset(x, y)
			img.Pix[offset+0] = 220
			img.Pix[offset+1] = 180
			img.Pix[offset+2] = 150
			img.Pix[offset+3] = 255
		}
	}
	inner := KiwiEffect{
		Type:       "INNER_SHADOW",
		Radius:     2,
		Color:      &KiwiColor{R: 0, G: 0, B: 0, A: 1},
		HasVisible: true,
		Visible:    true,
	}
	innerResult, err := applyGoEffects(t.Context(), img, []KiwiEffect{inner}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if innerResult.Bounds() != img.Bounds() || innerResult.NRGBAAt(12, 22).R >= 220 {
		t.Fatal("非零原点内阴影位置错误")
	}
	outer := inner
	outer.Type = "DROP_SHADOW"
	outer.Offset = &KiwiVec2{X: 2, Y: 1}
	outerResult, err := applyGoEffects(t.Context(), img, []KiwiEffect{outer}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !outerResult.Bounds().Overlaps(img.Bounds()) || outerResult.Bounds().Dx() <= img.Bounds().Dx() {
		t.Fatalf("非零原点外阴影未扩展：%v", outerResult.Bounds())
	}
	if outerResult.NRGBAAt(15, 25).A != 255 {
		t.Fatal("非零原点前景位置错误")
	}
}

func TestDropShadowCombinesAlphaBeforeQuantization(t *testing.T) {
	source := image.NewNRGBA(image.Rect(0, 0, 10, 10))
	for y := range 10 {
		for x := range 10 {
			source.Pix[source.PixOffset(x, y)+3] = 255
		}
	}
	mask := effectAlphaMask(source)
	candidate, err := expandPremultipliedMask(t.Context(), mask, 0, 25.5/255)
	if err != nil {
		t.Fatal(err)
	}
	baseline, err := expandPremultipliedMask(t.Context(), mask, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if candidate.Pix[candidate.PixOffset(4, 4)] != 26 || baseline.Pix[baseline.PixOffset(4, 4)] != 255 {
		t.Fatalf("阴影透明度量化错误：候选 %d，原值 %d", candidate.Pix[candidate.PixOffset(4, 4)], baseline.Pix[baseline.PixOffset(4, 4)])
	}
	shadow := KiwiEffect{
		Type:       effectDropShadow,
		Color:      &KiwiColor{A: 25.5},
		Radius:     0,
		Offset:     &KiwiVec2{Y: 2},
		HasVisible: true,
		Visible:    true,
	}
	result, err := applyGoEffects(t.Context(), source, []KiwiEffect{shadow}, 1)
	if err != nil {
		t.Fatal(err)
	}
	foundOutside := false
	for y := result.Rect.Min.Y; y < result.Rect.Max.Y; y++ {
		for x := result.Rect.Min.X; x < result.Rect.Max.X; x++ {
			alpha := result.NRGBAAt(x, y).A
			if alpha > 26 && alpha < 255 {
				t.Fatalf("阴影透明度超过颜色 alpha：%v", result.NRGBAAt(x, y))
			}
			if y >= source.Rect.Max.Y && alpha == 26 {
				foundOutside = true
			}
		}
	}
	if !foundOutside {
		t.Fatal("偏移区域没有量化后的阴影")
	}
}

func TestApplyGoBackdropBlursOnlyMaskedArea(t *testing.T) {
	dst := image.NewNRGBA(image.Rect(0, 0, 12, 12))
	for y := 0; y < 12; y++ {
		for x := 0; x < 12; x++ {
			offset := dst.PixOffset(x, y)
			if x == 4 || x == 7 {
				dst.Pix[offset+0] = 255
				dst.Pix[offset+3] = 255
			}
		}
	}
	mask := image.NewAlpha(image.Rect(0, 0, 12, 12))
	for y := 2; y < 10; y++ {
		for x := 4; x < 8; x++ {
			mask.Pix[mask.PixOffset(x, y)] = 255
		}
	}
	before := append([]byte(nil), dst.Pix...)
	blur := KiwiEffect{Type: "BACKGROUND_BLUR", Radius: 2, HasVisible: true, Visible: true}
	if err := applyGoBackdrop(t.Context(), dst, mask, []KiwiEffect{blur}, 1); err != nil {
		t.Fatal(err)
	}
	if dst.Pix[0] != before[0] || dst.Pix[1] != before[1] || dst.Pix[2] != before[2] || dst.Pix[3] != before[3] {
		t.Fatal("遮罩外背景被修改")
	}
	if dst.NRGBAAt(5, 5).A >= 255 {
		t.Fatalf("背景模糊未生效：%v", dst.NRGBAAt(5, 5))
	}
}

func TestApplyGoBackdropSaturation(t *testing.T) {
	dst := image.NewNRGBA(image.Rect(0, 0, 6, 6))
	for y := 0; y < 6; y++ {
		for x := 0; x < 6; x++ {
			offset := dst.PixOffset(x, y)
			dst.Pix[offset+0] = 200
			dst.Pix[offset+1] = 100
			dst.Pix[offset+2] = 50
			dst.Pix[offset+3] = 255
		}
	}
	mask := image.NewAlpha(image.Rect(0, 0, 6, 6))
	for index := range mask.Pix {
		mask.Pix[index] = 255
	}
	gray := KiwiEffect{Type: "BACKGROUND_BLUR", Radius: 0, Saturation: -1, HasVisible: true, Visible: true}
	if err := applyGoBackdrop(t.Context(), dst, mask, []KiwiEffect{gray}, 1); err != nil {
		t.Fatal(err)
	}
	pixel := dst.NRGBAAt(2, 2)
	if pixel.R != pixel.G || pixel.G != pixel.B {
		t.Fatalf("去饱和未生效：%v", pixel)
	}
}

func TestGoEffectsRejectUnsupportedAndInvalidInput(t *testing.T) {
	img := effectTestImage(8, 8)
	unsupported := KiwiEffect{Type: "TEXTURE", HasVisible: true, Visible: true}
	if _, err := applyGoEffects(t.Context(), img, []KiwiEffect{unsupported}, 1); !errors.Is(err, ErrGoRenderUnsupported) {
		t.Fatalf("期望 ErrGoRenderUnsupported，得到 %v", err)
	}
	badRadius := KiwiEffect{Type: "LAYER_BLUR", Radius: -1, HasVisible: true, Visible: true}
	if _, err := applyGoEffects(t.Context(), img, []KiwiEffect{badRadius}, 1); err == nil {
		t.Fatal("负半径被接受")
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := applyGoEffects(canceled, img, nil, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("期望 context.Canceled，得到 %v", err)
	}
}

func testApplyGoSaturationForeground(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	for index := 0; index < len(img.Pix); index += 4 {
		img.Pix[index+0] = 200
		img.Pix[index+1] = 100
		img.Pix[index+2] = 50
		img.Pix[index+3] = 255
	}
	saturation := KiwiEffect{Type: "SATURATION", Saturation: -1, HasVisible: true, Visible: true}
	result, err := applyGoEffects(t.Context(), img, []KiwiEffect{saturation}, 1)
	if err != nil {
		t.Fatal(err)
	}
	pixel := result.NRGBAAt(2, 2)
	if pixel.R != pixel.G || pixel.G != pixel.B {
		t.Fatalf("前景去饱和未生效：%v", pixel)
	}
}

func TestApplyGoBackdropSkipsOtherEffectTypes(t *testing.T) {
	img := effectTestImage(8, 8)
	before := append([]byte(nil), img.Pix...)
	effects := []KiwiEffect{
		{Type: "LAYER_BLUR", Radius: 2, HasVisible: true, Visible: true},
		{Type: "SATURATION", Saturation: -1, HasVisible: true, Visible: true},
	}
	if err := applyGoBackdrop(t.Context(), img, image.NewAlpha(img.Bounds()), effects, 1); err != nil {
		t.Fatalf("背景效果应跳过其他类型：%v", err)
	}
	if string(before) != string(img.Pix) {
		t.Fatal("跳过的背景效果修改了画布")
	}
}

func TestApplyGoBackdropRejectsMismatchedMask(t *testing.T) {
	img := effectTestImage(8, 8)
	badMask := image.NewAlpha(image.Rect(0, 0, 4, 4))
	if err := applyGoBackdrop(t.Context(), img, badMask, nil, 1); err == nil {
		t.Fatal("不同尺寸遮罩被接受")
	}
}

func TestApplyGoSaturationForeground(t *testing.T) {
	testApplyGoSaturationForeground(t)
}

func benchmarkApplyGoBackdrop1440x900Radius144(b *testing.B) {
	base := image.NewNRGBA(image.Rect(0, 0, 1440, 900))
	for y := 0; y < 900; y++ {
		for x := 0; x < 1440; x++ {
			offset := base.PixOffset(x, y)
			base.Pix[offset+0] = uint8((x * 7) & 255)
			base.Pix[offset+1] = uint8((y * 5) & 255)
			base.Pix[offset+2] = uint8((x + y) & 255)
			base.Pix[offset+3] = 255
		}
	}
	mask := image.NewAlpha(base.Bounds())
	for index := range mask.Pix {
		mask.Pix[index] = 255
	}
	effect := KiwiEffect{Type: "BACKGROUND_BLUR", Radius: 144, HasVisible: true, Visible: true}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		canvas := image.NewNRGBA(base.Bounds())
		copy(canvas.Pix, base.Pix)
		if err := applyGoBackdrop(b.Context(), canvas, mask, []KiwiEffect{effect}, 1); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkApplyGoBackdrop1440x900Radius144(b *testing.B) {
	benchmarkApplyGoBackdrop1440x900Radius144(b)
}
