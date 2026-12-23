package modao

import (
	"image"
	"image/color"
	"sync"
	"testing"
)

func TestPixelPoolReuseAndZeroing(t *testing.T) {
	pool := &pixelPool{}
	rect := image.Rect(0, 0, 64, 64)
	img := pool.allocNRGBA(rect)
	for i := range img.Pix {
		img.Pix[i] = 0xAB
	}
	origCap := cap(img.Pix)
	pool.releaseNRGBA(img)
	if img.Pix != nil {
		t.Fatal("releaseNRGBA 未清空 Pix 引用")
	}

	reused := pool.allocNRGBA(rect)
	if cap(reused.Pix) != origCap {
		t.Fatalf("未复用同桶缓冲：got cap=%d want %d", cap(reused.Pix), origCap)
	}
	for i, b := range reused.Pix {
		if b != 0 {
			t.Fatalf("复用缓冲在偏移 %d 未清零：%d", i, b)
		}
	}
	pool.releaseNRGBA(reused)

	// 并发竞态验证
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 32 {
				a := pool.allocAlpha(image.Rect(0, 0, 128, 128))
				n := pool.allocNRGBARaw(image.Rect(0, 0, 64, 64))
				a.Pix[0] = 255
				n.Pix[0] = 123
				pool.releaseAlpha(a)
				pool.releaseNRGBA(n)
			}
		}()
	}
	wg.Wait()
}

func TestCompositeMaskedPixelsMatchesRoundedOver(t *testing.T) {
	rect := image.Rect(0, 0, 4, 2)
	dst := image.NewNRGBA(rect)
	src := image.NewNRGBA(rect)
	mask := image.NewAlpha(rect)

	dst.SetNRGBA(0, 0, color.NRGBA{R: 200, G: 100, B: 50, A: 255})
	src.SetNRGBA(0, 0, color.NRGBA{R: 40, G: 180, B: 220, A: 200})
	mask.SetAlpha(0, 0, color.Alpha{A: 128})

	dst.SetNRGBA(1, 0, color.NRGBA{R: 10, G: 20, B: 30, A: 0})
	src.SetNRGBA(1, 0, color.NRGBA{R: 100, G: 150, B: 200, A: 255})
	mask.SetAlpha(1, 0, color.Alpha{A: 100})

	dst.SetNRGBA(2, 0, color.NRGBA{R: 50, G: 60, B: 70, A: 120})
	src.SetNRGBA(2, 0, color.NRGBA{R: 200, G: 100, B: 50, A: 180})
	mask.SetAlpha(2, 0, color.Alpha{A: 0})

	compositeMaskedPixels(dst, src, mask, rect)

	// (0,0): effective alpha = round(200*128/255) = 100
	got0 := dst.NRGBAAt(0, 0)
	wantA := (200*128 + 127) / 255
	wantR := byte((40*wantA+127)/255 + (200*(255-wantA)+127)/255)
	if got0.R != wantR || got0.A != 255 {
		t.Fatalf("(0,0) 蒙版合成结果错误：got=%+v wantR=%d", got0, wantR)
	}
	// (1,0): transparent dst -> keeps src RGB with effective alpha 100
	got1 := dst.NRGBAAt(1, 0)
	if got1 != (color.NRGBA{R: 100, G: 150, B: 200, A: 100}) {
		t.Fatalf("(1,0) 透明底蒙版合成错误：got=%+v", got1)
	}
	// (2,0): mask=0 -> dst unchanged
	got2 := dst.NRGBAAt(2, 0)
	if got2 != (color.NRGBA{R: 50, G: 60, B: 70, A: 120}) {
		t.Fatalf("(2,0) 零蒙版不应改写目标：got=%+v", got2)
	}
}

func TestPassThroughGroupBitExactAndClipCulling(t *testing.T) {
	doc := goSceneFixture()
	root := doc.ByID["1:1"]
	rect := doc.ByID["1:2"]
	// 插入透明编组包裹可见矩形，再加一个位于裁剪框外的矩形。
	group := &KiwiNode{
		GUID:              KiwiGUID{SessionID: 1, LocalID: 10},
		Type:              "GROUP",
		Size:              &KiwiVec2{X: 10, Y: 10},
		Transform:         &KiwiMatrix{M00: 1, M11: 1, M02: 1, M12: 1},
		FrameMaskDisabled: true,
	}
	offscreen := &KiwiNode{
		GUID:       KiwiGUID{SessionID: 1, LocalID: 11},
		Type:       "RECTANGLE",
		Size:       &KiwiVec2{X: 4, Y: 4},
		Transform:  &KiwiMatrix{M00: 1, M11: 1, M02: 100, M12: 100},
		FillPaints: []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: 1, A: 1}}},
	}
	doc.ByID[group.ID()] = group
	doc.ByID[offscreen.ID()] = offscreen
	doc.Children[group.ID()] = []*KiwiNode{rect}
	doc.Children[root.ID()] = []*KiwiNode{offscreen, group}

	scene := kiwiScene{doc: doc, scale: 1, remaining: 100000, pool: &pixelPool{}}
	got, _, _, err := scene.render(t.Context(), root, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer scene.pool.releaseNRGBA(got)

	// rect 原位 (2,1) + group 平移 (1,1) = (3,2)，取矩形内部 (4,3) 避开圆角抗锯齿边缘。
	if px := got.NRGBAAt(4, 3); px != (color.NRGBA{R: 255, A: 255}) {
		t.Fatalf("透明编组直绘位置或颜色错误：got=%+v", px)
	}
	// offscreen 应被视锥裁剪跳过
	if !childClippedOut(&scene, offscreen, *offscreen.Transform, 1, 1, image.Rect(0, 0, 10, 10)) {
		t.Fatal("裁剪框外矩形未被视锥裁剪")
	}
	// 带阴影延伸进裁剪框的节点不能被误裁
	shadowed := *offscreen
	shadowed.Transform = &KiwiMatrix{M00: 1, M11: 1, M02: 12, M12: 2}
	shadowed.Effects = []KiwiEffect{{Type: effectDropShadow, Radius: 4, Offset: &KiwiVec2{X: -4, Y: 0}}}
	if childClippedOut(&scene, &shadowed, *shadowed.Transform, 1, 1, image.Rect(0, 0, 10, 10)) {
		t.Fatal("阴影延伸进裁剪框的节点被误裁")
	}
}

func TestDiv255RoundBitExact(t *testing.T) {
	for tVal := 0; tVal <= 255*255; tVal++ {
		want := (tVal + 127) / 255
		if got := div255Round(tVal); got != want {
			t.Fatalf("div255Round(%d) = %d, want %d", tVal, got, want)
		}
	}
}

func TestDirectSolidFrameScissorClip(t *testing.T) {
	// 带纯色底的裁剪 FRAME：子节点超出 FRAME 边界的部分必须被 Scissor 裁掉。
	doc := &KiwiDoc{
		ByID:     map[string]*KiwiNode{},
		Children: map[string][]*KiwiNode{},
	}
	root := &KiwiNode{
		GUID:       KiwiGUID{SessionID: 1, LocalID: 1},
		Type:       "FRAME",
		Size:       &KiwiVec2{X: 10, Y: 10},
		FillPaints: []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{R: 1, G: 1, B: 1, A: 1}}},
	}
	card := &KiwiNode{
		GUID:       KiwiGUID{SessionID: 1, LocalID: 2},
		Type:       "FRAME",
		Size:       &KiwiVec2{X: 4, Y: 4},
		Transform:  &KiwiMatrix{M00: 1, M11: 1, M02: 2, M12: 2},
		FillPaints: []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{G: 1, A: 1}}},
	}
	overflow := &KiwiNode{
		GUID:       KiwiGUID{SessionID: 1, LocalID: 3},
		Type:       "RECTANGLE",
		Size:       &KiwiVec2{X: 6, Y: 6},
		Transform:  &KiwiMatrix{M00: 1, M11: 1, M02: 2, M12: 2},
		FillPaints: []KiwiPaint{{Type: "SOLID", Color: &KiwiColor{B: 1, A: 1}}},
	}
	doc.ByID[root.ID()] = root
	doc.ByID[card.ID()] = card
	doc.ByID[overflow.ID()] = overflow
	doc.Children[root.ID()] = []*KiwiNode{card}
	doc.Children[card.ID()] = []*KiwiNode{overflow}

	scene := kiwiScene{doc: doc, scale: 1, remaining: 100000, pool: &pixelPool{}}
	got, _, _, err := scene.render(t.Context(), root, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer scene.pool.releaseNRGBA(got)

	// card 内 (2,2) 应为绿色，(4,4) 应为蓝色，card 外 (6,6) 应保持白色不被溢出污染。
	if px := got.NRGBAAt(2, 2); px != (color.NRGBA{G: 255, A: 255}) {
		t.Fatalf("card 底色错误：%#v", px)
	}
	if px := got.NRGBAAt(4, 4); px != (color.NRGBA{B: 255, A: 255}) {
		t.Fatalf("card 内子节点错误：%#v", px)
	}
	if px := got.NRGBAAt(6, 6); px != (color.NRGBA{R: 255, G: 255, B: 255, A: 255}) {
		t.Fatalf("Scissor 裁剪失效，card 外像素被溢出污染：%#v", px)
	}
}
