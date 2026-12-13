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
