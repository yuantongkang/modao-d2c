package modao

import (
	"context"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"testing"
)

func TestBlurUsesClippedSourceAcrossTiles(t *testing.T) {
	// 画框只露出纯蓝色部分。越过 512 像素分块边缘时，颜色应保持一致。
	src := image.NewNRGBA(image.Rect(0, 0, 1200, 48))
	clip := image.Rect(5, 4, 1180, 44)
	blue := color.NRGBA{B: 255, A: 51}
	draw.Draw(src, src.Rect, image.NewUniform(color.NRGBA{R: 255, A: 255}), image.Point{}, draw.Src)
	draw.Draw(src, clip, image.NewUniform(blue), image.Point{}, draw.Src)
	node := &KiwiNode{Type: "RECTANGLE", Effects: []KiwiEffect{{Type: effectForegroundBlur, Radius: 44}}}
	scene := kiwiScene{scale: 1}
	window := renderWindow{canvas: image.Rect(-40, -10, 1320, 60), clip: clip}
	got, err := scene.blurForeground(t.Context(), src, node, window)
	if err != nil {
		t.Fatal(err)
	}
	if got.Rect != clip {
		t.Fatalf("裁剪范围错误 %v", got.Rect)
	}
	for y := clip.Min.Y; y < clip.Max.Y; y++ {
		for x := clip.Min.X; x < clip.Max.X; x++ {
			if p := got.NRGBAAt(x, y); p != blue {
				t.Fatalf("分块或裁剪边缘混色 (%d,%d) %v", x, y, p)
			}
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := scene.blurForeground(ctx, src, node, window); !errors.Is(err, context.Canceled) {
		t.Fatalf("取消渲染返回 %v", err)
	}
}

func TestBlurredEllipseGradientAndTranslation(t *testing.T) {
	doc := goSceneFixture()
	frame, ellipse := doc.ByID["1:1"], doc.ByID["1:2"]
	frame.Size = &KiwiVec2{X: 88, Y: 48}
	doc.Children[frame.ID()] = []*KiwiNode{ellipse}
	ellipse.Size = &KiwiVec2{X: 96, Y: 64}
	ellipse.Transform = &KiwiMatrix{M00: 1, M11: 1, M02: -8, M12: 4}
	ellipse.FillPaints = []KiwiPaint{{Type: "GRADIENT_LINEAR", Stops: []KiwiColorStop{
		{Position: 0, Color: KiwiColor{R: 255, A: 255}},
		{Position: 1, Color: KiwiColor{B: 255, A: 63.75}},
	}}}
	ellipse.Effects = []KiwiEffect{{Type: effectForegroundBlur, Radius: 24}}
	scene := kiwiScene{doc: doc, scale: 1, remaining: 1 << 20}
	got, x, y, err := scene.render(t.Context(), frame, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if x != 0 || y != 0 || got.Rect != image.Rect(0, 0, 88, 48) {
		t.Fatalf("画框或偏移错误 %v %g %g", got.Rect, x, y)
	}
	left, right := got.NRGBAAt(8, 32), got.NRGBAAt(72, 32)
	if left.R <= left.B || right.R >= right.B || left.A <= right.A || right.A == 0 {
		t.Fatalf("渐变方向或透明度错误 %v %v", left, right)
	}
	if ellipse.FillPaints[0].Stops[1].Color.A != 63.75 {
		t.Fatal("模糊修改了共享渐变色标")
	}
}

func TestCompositePixelsRoundsPremultipliedChannels(t *testing.T) {
	base := image.NewNRGBA(image.Rect(1, 0, 3, 1))
	base.SetNRGBA(1, 0, color.NRGBA{R: 247, G: 249, B: 255, A: 255})
	layer := image.NewNRGBA(image.Rect(0, 0, 3, 1))
	layer.SetNRGBA(1, 0, color.NRGBA{R: 60, G: 68, B: 255, A: 51})
	layer.SetNRGBA(2, 0, color.NRGBA{R: 90, A: 3})
	compositePixels(base, layer, layer.Rect)
	if got := base.NRGBAAt(1, 0); got != (color.NRGBA{R: 210, G: 213, B: 255, A: 255}) {
		t.Fatalf("不透明背景混色错误 %v", got)
	}
	if base.NRGBAAt(2, 0) != layer.NRGBAAt(2, 0) {
		t.Fatal("透明背景丢失了源颜色")
	}
}

func TestBlurWindowKeepsFractionalChildClip(t *testing.T) {
	w := renderWindow{canvas: image.Rect(0, 0, 1440, 900), clip: image.Rect(0, 0, 300, 200)}
	child := w.child(KiwiMatrix{M00: 1, M11: 1, M02: 1.5, M12: -0.25}, 1, 1, 1)
	if child.clip != image.Rect(-2, 0, 298, 200) || child.canvas != image.Rect(-2, 0, 1438, 900) {
		t.Fatalf("子像素平移丢失画框 %v", child)
	}
}

func TestGroupInnerShadowUsesBackingFrame(t *testing.T) {
	doc := goSceneFixture()
	group, base := doc.ByID["1:1"], doc.ByID["1:3"]
	group.Type, base.Type = "GROUP", "FRAME"
	group.Effects = []KiwiEffect{{Type: effectInnerShadow, Color: &KiwiColor{R: 255, G: 255, B: 255, A: 127.5}, Offset: &KiwiVec2{Y: -2}}}
	base.BackgroundPaints[0].Color = &KiwiColor{B: 255, A: 51}
	doc.Children[group.ID()] = []*KiwiNode{base}
	scene := kiwiScene{scale: 1, doc: doc, remaining: 10000}
	got, _, _, err := scene.render(t.Context(), group, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.NRGBAAt(4, 1).A != 51 || got.NRGBAAt(4, 5).A != 153 {
		t.Fatalf("内阴影应只加深底边 %v %v", got.NRGBAAt(4, 1), got.NRGBAAt(4, 5))
	}
}

func TestGaussianShadowKeepsOffsetAndForeground(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 40, 40))
	draw.Draw(img, img.Rect, image.White, image.Point{}, draw.Src)
	result, err := applyGoEffects(t.Context(), img, []KiwiEffect{{Type: effectDropShadow, Radius: 16, Color: &KiwiColor{B: 255, A: 51}, Offset: &KiwiVec2{Y: 5}}}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if result.Rect != image.Rect(-16, -11, 56, 61) || result.NRGBAAt(20, 20) != img.NRGBAAt(20, 20) {
		t.Fatalf("外阴影边界或前景异常 %v", result.Rect)
	}
	if p := result.NRGBAAt(20, 41); p.B != 255 || p.A == 0 || p.A > 51 || p.A <= result.NRGBAAt(20, -2).A {
		t.Fatalf("外阴影偏移或着色异常 %v", p)
	}
}

func TestBlurFractionalRectangleKeepsSource(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 41, 14))
	draw.Draw(src, src.Rect, image.White, image.Point{}, draw.Src)
	node := &KiwiNode{Type: "RECTANGLE", Size: &KiwiVec2{X: 41, Y: 14}, Effects: []KiwiEffect{{Type: effectForegroundBlur, Radius: 16}}}
	scene := kiwiScene{scale: 1}
	for _, offset := range []float64{.5, .75} {
		got, err := scene.blurForeground(t.Context(), src, node, renderWindow{offset: pathPoint{x: offset}})
		if err != nil {
			t.Fatal(err)
		}
		if src.Rect != image.Rect(0, 0, 41, 14) || got.Rect != image.Rect(-16, -16, 58, 30) {
			t.Fatalf("半像素模糊的源或输出边界错误 %v %v", src.Rect, got.Rect)
		}
		left, right := got.NRGBAAt(0, 7).A, got.NRGBAAt(41, 7).A
		if left == right || (left > right) != (offset == .5) {
			t.Fatalf("偏移 %g 的两侧透明度为 %d %d", offset, left, right)
		}
	}
}

func TestGaussianBackdropRespectsMaskAcrossTiles(t *testing.T) {
	canvas := image.Rect(0, 0, 1220, 80)
	dst := image.NewNRGBA(canvas)
	draw.Draw(dst, canvas, image.White, image.Point{}, draw.Src)
	draw.Draw(dst, image.Rect(512, 0, 1220, 80), image.Black, image.Point{}, draw.Src)
	mask := image.NewAlpha(image.Rect(442, 8, 574, 72))
	draw.Draw(mask, image.Rect(444, 10, 572, 70), image.Opaque, image.Point{}, draw.Src)
	if err := gaussianBackdrop(t.Context(), dst, mask, canvas, 15); err != nil {
		t.Fatal(err)
	}
	left, right := dst.NRGBAAt(511, 40), dst.NRGBAAt(512, 40)
	if left.R <= right.R || left.R > 150 || right.R < 105 || left.A != 255 || right.A != 255 {
		t.Fatalf("背景分块接缝异常 %v %v", left, right)
	}
	if dst.NRGBAAt(511, 9).R != 255 || dst.NRGBAAt(512, 9).R != 0 || mask.Rect.Min != image.Pt(442, 8) {
		t.Fatal("背景模糊越过遮罩或修改了遮罩位置")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := gaussianBackdrop(ctx, dst, mask, canvas, 15); !errors.Is(err, context.Canceled) {
		t.Fatalf("取消背景模糊返回 %v", err)
	}
}

func TestUniformBackdropChecksOnlyRequestedPixels(t *testing.T) {
	img := image.NewNRGBA(image.Rect(-4, 2, 32, 11))
	region := image.Rect(1, 3, 15, 9)
	draw.Draw(img, region, image.White, image.Point{}, draw.Src)
	if !uniformBackdrop(img, region) {
		t.Fatal("相同底色的非零原点子区应可复用")
	}
	img.SetNRGBA(14, 8, color.NRGBA{R: 34, A: 255})
	if uniformBackdrop(img, region) {
		t.Fatal("末行末列含不同颜色，仍需模糊")
	}
	draw.Draw(img, region, image.NewUniform(color.NRGBA{R: 17, A: 127}), image.Point{}, draw.Src)
	if uniformBackdrop(img, region) {
		t.Fatal("半透明底色仍需预乘取整")
	}
}

func TestBlurredEllipseGroupStrokeAndBudget(t *testing.T) {
	doc := goSceneFixture()
	group, ellipse := doc.ByID["1:1"], doc.ByID["1:2"]
	group.Type, group.FrameMaskDisabled = "GROUP", true
	group.Size = &KiwiVec2{X: 110, Y: 38}
	group.Effects = []KiwiEffect{{Type: effectForegroundBlur, Radius: 16}}
	ellipse.Size = &KiwiVec2{X: 106, Y: 36}
	ellipse.StrokeWeight, ellipse.HasStrokeWeight = 2, true
	ellipse.StrokePaints = []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{B: 255, A: 128}}}
	doc.Children[group.ID()] = []*KiwiNode{ellipse}
	scene := kiwiScene{scale: 1, doc: doc, remaining: 1 << 20}
	got, x, y, err := scene.render(t.Context(), group, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if x != -16 || y != -16 || got.Rect != image.Rect(0, 0, 142, 70) || got.NRGBAAt(71, 17).B == 0 || got.NRGBAAt(71, 35).R < 250 {
		t.Fatalf("椭圆编组位置、描边或填充错误 %v %g %g %v %v", got.Rect, x, y, got.NRGBAAt(71, 17), got.NRGBAAt(71, 35))
	}
	scene.remaining = 100
	if _, _, _, err := scene.render(t.Context(), group, 0, nil); !errors.Is(err, ErrGoRenderUnsupported) {
		t.Fatalf("椭圆编组面积超限返回 %v", err)
	}
	ellipse.Transform.M01 = .5
	if scene.ellipseLayers(group, doc.Children[group.ID()], nil, renderWindow{}) != nil {
		t.Fatal("倾斜椭圆应保留完整的变换合成路径")
	}
}

func TestGaussianOddRadiusAndShadowChannels(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 23, 3))
	src.SetRGBA(11, 1, color.RGBA{R: 255, A: 255})
	// sigma 1.47 的核半径为 5，中心权重需左右均分。
	colorLayer, err := gaussianAxis(t.Context(), src, 1.47, true, gaussianForeground)
	if err != nil {
		t.Fatal(err)
	}
	shadow, err := gaussianAxis(t.Context(), src, 1.47, true, gaussianShadow)
	if err != nil {
		t.Fatal(err)
	}
	for x := range 23 {
		pixel := shadow.RGBAAt(x, 1)
		if pixel.R != 0 || pixel.A != colorLayer.RGBAAt(x, 1).A || pixel.A != shadow.RGBAAt(22-x, 1).A {
			t.Fatalf("阴影通道或对称性错误 x=%d %v", x, pixel)
		}
	}
	if shadow.RGBAAt(11, 1).A <= shadow.RGBAAt(10, 1).A {
		t.Fatal("奇数半径丢失卷积核中心")
	}
}

func TestHalfResizeMatchesFixedPointSample(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 54, 28))
	for i := range src.Pix {
		src.Pix[i] = byte(i*17 + i/7)
	}
	got := blurResize(src, 27, 14, nil)
	for y := range 14 {
		for x := range 27 {
			want := blurSample(src, 2*float64(x)+.5, 2*float64(y)+.5)
			i := got.PixOffset(x, y)
			if [4]byte(got.Pix[i:i+4]) != want {
				t.Fatalf("二分缩小与纹理采样不一致 (%d,%d)", x, y)
			}
		}
	}
}
