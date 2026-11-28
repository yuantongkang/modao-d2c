package imageops

import (
	"image"
	"image/color"
	"testing"
)

func whiteImage(bounds image.Rectangle) *image.NRGBA {
	img := image.NewNRGBA(bounds)
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
		}
	}
	return img
}

// These boxes are the literal assertions in frozen test_crop_board.py, not
// boxes inferred from this Go detector's output.
func TestBoardEdgeFallbackMatchesFrozenPythonCases(t *testing.T) {
	ratioCase := whiteImage(image.Rect(0, 0, 1400, 900))
	drawBoard(ratioCase, 60, 60, 1140, 780, [2]int{60, 1140})
	drawBoard(ratioCase, 700, 300, 900, 780, [2]int{})
	got, err := DetectBoard(ratioCase, 375, 1449)
	if err != nil {
		t.Fatal(err)
	}
	if got.Rect != image.Rect(700, 300, 900, 779) || got.Method != "edge-clusters" {
		t.Fatalf("目标比例选框不一致：%+v", got)
	}

	degenerate := whiteImage(image.Rect(0, 0, 1440, 1000))
	drawBoard(degenerate, 300, 87, 1140, 960, [2]int{700, 780})
	got, err = DetectBoard(degenerate, 1440, 1710)
	if err != nil {
		t.Fatal(err)
	}
	if got.Rect != image.Rect(300, 87, 1140, 959) || got.Method != "edge-clusters" {
		t.Fatalf("退化旧框必须升级成完整画板：%+v", got)
	}
}

func TestBoardThickEdgesDoNotInset(t *testing.T) {
	img := whiteImage(image.Rect(10, 20, 410, 320))
	drawBoard(img, 150, 60, 210, 260, [2]int{})
	drawBoard(img, 151, 61, 209, 259, [2]int{})
	got, err := DetectBoard(img, 60, 200)
	if err != nil {
		t.Fatal(err)
	}
	if got.Rect != image.Rect(150, 60, 210, 259) {
		t.Fatalf("2px 描边不能额外内缩：%+v", got)
	}
}

func TestLegacyAuditArtboardInteriorAndFullImageFallback(t *testing.T) {
	img := whiteImage(image.Rect(10, 20, 110, 100))
	if got := ArtboardInterior(img); got != img.Bounds() {
		t.Fatalf("旧审计缺少蓝框时必须保留整图：%v", got)
	}
	frame := color.NRGBA{R: 51, G: 111, B: 255, A: 255}
	for x := 20; x < 100; x++ {
		img.SetNRGBA(x, 30, frame)
		img.SetNRGBA(x, 89, frame)
	}
	for y := 30; y < 90; y++ {
		img.SetNRGBA(20, y, frame)
		img.SetNRGBA(99, y, frame)
	}
	if got := ArtboardInterior(img); got != image.Rect(22, 32, 99, 89) {
		t.Fatalf("旧审计 +2 内框规则不一致：%v", got)
	}
}

func TestBoardDegenerateRowFallbackAndMissingFrame(t *testing.T) {
	img := whiteImage(image.Rect(0, 0, 100, 60))
	for _, y := range []int{10, 20} {
		for x := 10; x < 90; x++ {
			img.SetNRGBA(x, y, boardBlue)
		}
	}
	got, err := DetectBoard(img, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got.Rect != image.Rect(10, 10, 90, 20) || got.Method != "legacy-rows" {
		t.Fatalf("无竖边证据时必须保留旧法原始退化框：%+v", got)
	}
	if _, err := DetectBoard(whiteImage(image.Rect(0, 0, 100, 60)), 1440, 900); err == nil {
		t.Fatal("缺少蓝框不能根据目标尺寸制造框")
	}
}

func TestBoardEdgeFallbackToleratesWhiteCornerHandles(t *testing.T) {
	img := whiteImage(image.Rect(0, 0, 1400, 900))
	drawBoard(img, 400, 200, 1000, 380, [2]int{})
	// Simulate 6x6 white resize handles at all four corners erasing blue corner pixels.
	white := color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	for _, corner := range [][2]int{{400, 200}, {995, 200}, {400, 375}, {995, 375}} {
		for dy := 0; dy < 6; dy++ {
			for dx := 0; dx < 6; dx++ {
				img.SetNRGBA(corner[0]+dx, corner[1]+dy, white)
			}
		}
	}
	got, err := DetectBoard(img, 600, 180)
	if err != nil {
		t.Fatalf("四角控制柄导致蓝框识别失败：%v", err)
	}
	if got.Rect.Min.X != 400 || got.Rect.Max.X != 1000 || got.Rect.Min.Y != 200 || got.Rect.Max.Y != 379 {
		t.Fatalf("四角控制柄蓝框坐标不准：%+v", got)
	}
}

func TestDetectBoardIgnoresCanvasTopFocusBlueLine(t *testing.T) {
	img := whiteImage(image.Rect(0, 0, 2904, 1800))
	// Canvas top toolbar 1px focus blue line without vertical edges: y=48, x=238..2411.
	for x := 238; x < 2411; x++ {
		img.SetNRGBA(x, 48, boardBlue)
	}
	// Real 1440x900 closed artboard blue border: x=279..2411, y=225..1558 (drawBoard y1 is exclusive -> 1559).
	drawBoard(img, 279, 225, 2411, 1559, [2]int{})

	got, err := DetectBoardCrop(img, 1440, 900)
	if err != nil {
		t.Fatalf("顶栏焦点蓝线干扰下识别失败：%v", err)
	}
	want := image.Rect(279, 225, 2411, 1558)
	if got.Rect != want {
		t.Fatalf("未精确命中四边闭合画板：got=%+v want=%v", got, want)
	}
	drift, err := ValidateBoardAspect(got.Rect, 1440, 900, BoardAspectTolerance)
	if err != nil {
		t.Fatalf("闭合画板比例校验失败：%v", err)
	}
	if drift >= 0.005 {
		t.Fatalf("宽高比偏差应小于 0.5%%，实际 %.4f%%", drift*100)
	}

	// Also verify fallback via DetectBoardCrop aspect guard when 8x8 white corner
	// resize handles clip the horizontal runs at all four corners of the artboard.
	withHandles := whiteImage(image.Rect(0, 0, 2904, 1800))
	for x := 238; x < 2411; x++ {
		withHandles.SetNRGBA(x, 48, boardBlue)
	}
	drawBoard(withHandles, 279, 225, 2411, 1559, [2]int{})
	white := color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	for _, corner := range [][2]int{{279, 225}, {2403, 225}, {279, 1551}, {2403, 1551}} {
		for dy := 0; dy < 8; dy++ {
			for dx := 0; dx < 8; dx++ {
				withHandles.SetNRGBA(corner[0]+dx, corner[1]+dy, white)
			}
		}
	}
	gotHandles, err := DetectBoardCrop(withHandles, 1440, 900)
	if err != nil {
		t.Fatalf("带四角白色缩放手柄与顶栏蓝线时识别失败：%v", err)
	}
	if gotHandles.Rect != want {
		t.Fatalf("带四角白色缩放手柄未命中闭合画板：got=%+v want=%v", gotHandles, want)
	}
	if d, err := ValidateBoardAspect(gotHandles.Rect, 1440, 900, BoardAspectTolerance); err != nil || d >= 0.005 {
		t.Fatalf("带四角手柄画板比例校验未通过：drift=%.4f%% err=%v", d*100, err)
	}
}

func TestBoardAspectGuardRejectsInvalidGeometry(t *testing.T) {
	for _, rect := range []image.Rectangle{{}, image.Rect(0, 0, 160, 769)} {
		if _, err := ValidateBoardAspect(rect, 1440, 900, 0.02); err == nil {
			t.Fatalf("空框/错误比例必须拒绝：%v", rect)
		}
	}
}

func TestBoardBlueThresholds(t *testing.T) {
	for _, tt := range []struct {
		color color.NRGBA
		want  bool
	}{
		{color.NRGBA{R: 47, G: 124, B: 246, A: 255}, true},
		{color.NRGBA{R: 129, G: 51, B: 210, A: 255}, true},
		{color.NRGBA{R: 130, G: 51, B: 255, A: 255}, false},
		{color.NRGBA{R: 0, G: 50, B: 255, A: 255}, false},
		{color.NRGBA{R: 0, G: 180, B: 255, A: 255}, false},
		{color.NRGBA{R: 0, G: 100, B: 190, A: 255}, false},
		{color.NRGBA{R: 110, G: 100, B: 191, A: 255}, true},
		{color.NRGBA{R: 111, G: 100, B: 191, A: 255}, false},
	} {
		if got := isBoardBlue(tt.color); got != tt.want {
			t.Errorf("蓝色边界条件 %v：%t，期望 %t", tt.color, got, tt.want)
		}
	}
}
