package modao

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"testing"
	"time"
)

func boardScreenshotFixture(t testing.TB, sidebar, content uint8, offset int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 200, 160))
	draw.Draw(img, img.Bounds(), image.NewUniform(color.NRGBA{R: sidebar, A: 255}), image.Point{}, draw.Src)
	rect := image.Rect(20+offset, 20, 124+offset, 124)
	draw.Draw(img, rect, image.NewUniform(color.NRGBA{R: 51, G: 111, B: 255, A: 255}), image.Point{}, draw.Src)
	draw.Draw(img, rect.Inset(1), image.NewUniform(color.NRGBA{R: content, G: content, B: content, A: 255}), image.Point{}, draw.Src)
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, img); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func TestBoardScreenshotIgnoresSidebarButDetectsBoardChanges(t *testing.T) {
	firstRaw := boardScreenshotFixture(t, 1, 200, 0)
	sidebarRaw := boardScreenshotFixture(t, 2, 200, 0)
	if sha256.Sum256(firstRaw) == sha256.Sum256(sidebarRaw) {
		t.Fatal("测试侧栏应当实际变化")
	}
	first, err := decodeBoardScreenshot(firstRaw, 100, 100)
	if err != nil {
		t.Fatal(err)
	}
	sidebar, err := decodeBoardScreenshot(sidebarRaw, 100, 100)
	if err != nil || first.hash != sidebar.hash || first.rect != sidebar.rect {
		t.Fatalf("侧栏变化不应影响画板判定：%v", err)
	}
	changed, err := decodeBoardScreenshot(boardScreenshotFixture(t, 1, 201, 0), 100, 100)
	if err != nil || changed.hash == first.hash {
		t.Fatalf("必须检测画板内容变化：%v", err)
	}
	moved, err := decodeBoardScreenshot(boardScreenshotFixture(t, 1, 200, 1), 100, 100)
	if err != nil || moved.rect == first.rect {
		t.Fatalf("必须检测裁切位置变化：%v", err)
	}
}

func TestSameBoardContentAllowsGuidesButRejectsReplacement(t *testing.T) {
	selected := image.NewNRGBA(image.Rect(0, 0, 100, 80))
	clean := image.NewNRGBA(selected.Rect)
	draw.Draw(selected, image.Rect(0, 35, 100, 36), image.NewUniform(color.NRGBA{B: 255, A: 255}), image.Point{}, draw.Src)
	if !sameBoardContent(selected, clean) {
		t.Fatal("选框消失应通过")
	}
	draw.Draw(clean, clean.Rect, image.White, image.Point{}, draw.Src)
	if sameBoardContent(selected, clean) {
		t.Fatal("不应接受画布替换")
	}
}

func TestBoardScreenshotRejectsInvalidEvidence(t *testing.T) {
	raw := boardScreenshotFixture(t, 1, 200, 0)
	for _, test := range []struct {
		name   string
		raw    []byte
		width  int
		height int
	}{
		{"invalid-png", []byte("invalid"), 100, 100},
		{"truncated-png", raw[:len(raw)-12], 100, 100},
		{"undersampled", raw, 200, 200},
		{"wrong-aspect", raw, 100, 50},
		{"missing-border", pngWithoutBorder(t), 100, 100},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := decodeBoardScreenshot(test.raw, test.width, test.height); err == nil {
				t.Fatal("不能接受无效截图证据")
			}
		})
	}
}

func pngWithoutBorder(t testing.TB) []byte {
	t.Helper()
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, image.NewNRGBA(image.Rect(0, 0, 200, 160))); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func TestBoardStabilityRequiresThreeSamplesAndTimeWindow(t *testing.T) {
	frame := boardScreenshot{rect: image.Rect(0, 0, 100, 100), hash: sha256.Sum256([]byte("画板"))}
	started := time.Now()
	var state boardStability
	if state.observe(frame, started) || state.observe(frame, started.Add(250*time.Millisecond)) {
		t.Fatal("不足三帧不能通过")
	}
	if !state.observe(frame, started.Add(500*time.Millisecond)) {
		t.Fatal("三帧且稳定 500ms 应通过")
	}
	var rapid boardStability
	for index := 0; index < 10; index++ {
		if rapid.observe(frame, started.Add(time.Duration(index)*time.Millisecond)) {
			t.Fatal("不能用快速连续截图绕过稳定窗口")
		}
	}
	for _, change := range []string{"pixels", "position", "size"} {
		t.Run(change, func(t *testing.T) {
			changed := frame
			switch change {
			case "pixels":
				changed.hash = sha256.Sum256([]byte("变化"))
			case "position":
				changed.rect = changed.rect.Add(image.Pt(1, 0))
			case "size":
				changed.rect.Max.X++
			}
			state := boardStability{}
			state.observe(frame, started)
			state.observe(frame, started.Add(250*time.Millisecond))
			if state.observe(changed, started.Add(time.Second)) {
				t.Fatal("变化后必须重新计算稳定窗口")
			}
		})
	}
}

func TestCollectStableBoardFailsOnTimeoutAndCancellation(t *testing.T) {
	t.Run("unstable", func(t *testing.T) {
		calls := 0
		_, err := collectStableBoard(context.Background(), 30*time.Millisecond, time.Millisecond, func(context.Context) (boardScreenshot, error) {
			calls++
			return boardScreenshot{hash: sha256.Sum256([]byte{byte(calls)})}, nil
		})
		if !errors.Is(err, ErrEvidenceInsufficient) || calls < 2 {
			t.Fatalf("不稳定画板不能在超时后成功：calls=%d err=%v", calls, err)
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		calls := 0
		_, err := collectStableBoard(ctx, time.Second, time.Second, func(context.Context) (boardScreenshot, error) {
			calls++
			return boardScreenshot{}, nil
		})
		if !errors.Is(err, context.Canceled) || calls != 0 {
			t.Fatalf("取消后不能继续截图：calls=%d err=%v", calls, err)
		}
	})
	t.Run("blocked-sample", func(t *testing.T) {
		_, err := collectStableBoard(context.Background(), 20*time.Millisecond, time.Millisecond, func(ctx context.Context) (boardScreenshot, error) {
			<-ctx.Done()
			return boardScreenshot{}, ctx.Err()
		})
		if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, ErrEvidenceInsufficient) {
			t.Fatalf("超时必须传递到采集调用：%v", err)
		}
	})
}

func TestCollectStableBoardRejectsPersistentInvalidFrames(t *testing.T) {
	failure := errors.New("没有蓝框")
	_, err := collectStableBoard(context.Background(), 20*time.Millisecond, time.Millisecond, func(context.Context) (boardScreenshot, error) {
		return boardScreenshot{}, failure
	})
	if !errors.Is(err, failure) || !errors.Is(err, ErrEvidenceInsufficient) {
		t.Fatalf("必须保留失败原因：%v", err)
	}
}

func TestCollectStableBoardPreservesEvidenceErrorWhenFinalSampleTimesOut(t *testing.T) {
	failure := errors.New("原图裁剪尺寸小于画板，禁止上采样")
	calls := 0
	_, err := collectStableBoard(context.Background(), 30*time.Millisecond, time.Millisecond, func(ctx context.Context) (boardScreenshot, error) {
		calls++
		if calls == 1 {
			return boardScreenshot{}, failure
		}
		<-ctx.Done()
		return boardScreenshot{}, ctx.Err()
	})
	if calls != 2 || !errors.Is(err, failure) || !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, ErrEvidenceInsufficient) {
		t.Fatalf("必须同时保留截图证据失败原因与超时：calls=%d err=%v", calls, err)
	}
}

type boardScreenshotTestPage struct {
	*automationTestPage
	raw         []byte
	screenshots int
}

func (page *boardScreenshotTestPage) Screenshot(context.Context, bool) ([]byte, error) {
	page.screenshots++
	return page.raw, nil
}

func screenshotReadiness(t *testing.T, selectedID string) json.RawMessage {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"objectRows": 1, "fontsStatus": "loaded",
		"layerSelected": map[string]string{"id": selectedID},
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(string(payload))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestStableBoardScreenshotAcceptsStableTarget(t *testing.T) {
	page := &boardScreenshotTestPage{automationTestPage: newAutomationTestPage(), raw: boardScreenshotFixture(t, 1, 200, 0)}
	page.evaluate = func(context.Context, string) (json.RawMessage, error) {
		return screenshotReadiness(t, "1:2"), nil
	}
	automation := &Automation{Page: page, Editor: page}
	frame, err := automation.stableBoardScreenshot(context.Background(), Target{ID: "1:2"}, 100, 100, 2*time.Second)
	if err != nil || frame.board == nil || page.screenshots < 3 {
		t.Fatalf("稳定画板应通过：screens=%d err=%v", page.screenshots, err)
	}
}

func TestStableBoardScreenshotRejectsSelectionChangedDuringCapture(t *testing.T) {
	page := &boardScreenshotTestPage{automationTestPage: newAutomationTestPage(), raw: boardScreenshotFixture(t, 1, 200, 0)}
	page.evaluate = func(context.Context, string) (json.RawMessage, error) {
		if page.screenshots > 0 {
			return screenshotReadiness(t, "1:3"), nil
		}
		return screenshotReadiness(t, "1:2"), nil
	}
	automation := &Automation{Page: page, Editor: page}
	if _, err := automation.stableBoardScreenshot(context.Background(), Target{ID: "1:2"}, 100, 100, 30*time.Millisecond); !errors.Is(err, ErrEvidenceInsufficient) {
		t.Fatalf("截图过程中切换画板不能通过：%v", err)
	}
}

func TestStableBoardScreenshotRejectsUnreadyEditor(t *testing.T) {
	for _, test := range []struct {
		name  string
		state string
	}{
		{"wrong-node", `{"objectRows":1,"fontsStatus":"loaded","layerSelected":{"id":"1:3"}}`},
		{"fonts-loading", `{"objectRows":1,"fontsStatus":"loading","layerSelected":{"id":"1:2"}}`},
		{"empty-tree", `{"objectRows":0,"fontsStatus":"loaded","layerSelected":{"id":"1:2"}}`},
		{"engine-error", `{"objectRows":1,"engineError":true,"fontsStatus":"loaded","layerSelected":{"id":"1:2"}}`},
		{"login-expired", `{"objectRows":1,"loginMarkers":["扫码登录"],"fontsStatus":"loaded","layerSelected":{"id":"1:2"}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			page := &boardScreenshotTestPage{automationTestPage: newAutomationTestPage()}
			page.evaluate = func(context.Context, string) (json.RawMessage, error) {
				raw, err := json.Marshal(test.state)
				return raw, err
			}
			automation := &Automation{Page: page, Editor: page}
			_, err := automation.stableBoardScreenshot(context.Background(), Target{ID: "1:2"}, 100, 100, 20*time.Millisecond)
			if !errors.Is(err, ErrEvidenceInsufficient) || page.screenshots != 0 {
				t.Fatalf("编辑器未就绪不能截图：screens=%d err=%v", page.screenshots, err)
			}
		})
	}
}

func BenchmarkDecodeBoardScreenshot(b *testing.B) {
	raw := boardScreenshotFixture(b, 1, 200, 0)
	b.ReportAllocs()
	b.ResetTimer()
	for index := 0; index < b.N; index++ {
		if _, err := decodeBoardScreenshot(raw, 100, 100); err != nil {
			b.Fatal(err)
		}
	}
}

func TestCollectStableBoardFailsFastOnStableGeometryMismatch(t *testing.T) {
	raw := boardScreenshotFixture(t, 1, 200, 0) // inner board is 102x102 (1:1)
	started := time.Now()
	_, err := collectStableBoard(context.Background(), 30*time.Second, 260*time.Millisecond, func(context.Context) (boardScreenshot, error) {
		return decodeBoardScreenshot(raw, 200, 80) // wrong aspect ratio
	})
	elapsed := time.Since(started)
	if !errors.Is(err, ErrEvidenceInsufficient) {
		t.Fatalf("期望证据不足错误，实际：%v", err)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("稳定几何不匹配应快速失败而非耗尽 30s 超时，实际耗时 %s", elapsed)
	}
}

func TestExtractDSLAndCSSRootSizeAndAutoSizePack(t *testing.T) {
	dslPayload := multipartDSL(t, `{"pixTreeDslNodes":[{"guid":"1933:47771","size":{"x":600,"y":180.001}}]}`)
	if w, h := extractDSLNodeSize(dslPayload, "1933:47771"); w != 600 || h != 180 {
		t.Fatalf("DSL 尺寸推导错误：%dx%d", w, h)
	}
	svgCSS := `.Pixso-frame-1933_47771 { width: 100%; height: 180.001022px; background-image: url("data:image/svg+xml;utf8,%3Csvg%20viewBox%3D'0%200%20600%20180.001022'%3E"); }`
	if w, h := extractCSSRootSize(svgCSS, "1933:47771"); w != 600 || h != 180 {
		t.Fatalf("CSS viewBox 尺寸推导错误：%dx%d", w, h)
	}
	noViewBoxCSS := `
.scroll-container { width: 100%; height: 100%; }
.Pixso-frame-1553_8911 { width: 100%; height: 900px; overflow: hidden; background-color: rgba(246,249,255,1); }
.Pixso-glow-1553_8910 { width: 1920px; height: 600px; position: absolute; left: -240px; top: -100px; }
.Pixso-rectangle-1553_8912 { width: 1440px; height: 400px; position: absolute; left: 0px; right: 0px; top: 0px; }
.Pixso-frame-1553_8913 { width: 1440px; height: 52px; position: absolute; left: 0px; top: 0px; }
.Pixso-frame-1553_8917 { width: 24px; height: 24px; }
.Pixso-frame-1553_9000 { width: 1200px; height: 720px; }
`
	if w, h := extractCSSRootSize(noViewBoxCSS, "1553:8911"); w != 1440 || h != 900 {
		t.Fatalf("无 viewBox 的 width:100%% 根画板宽度推导错误：got %dx%d, want 1440x900", w, h)
	}
	singleTopBarCSS := `
.Pixso-frame-684_33324 { width: 100%; height: 812px; }
.Pixso-frame-684_33325 { width: 375px; height: 44px; position: absolute; left: 0px; top: 0px; }
.Pixso-frame-684_33326 { width: 343px; height: 120px; }
.Pixso-frame-684_33327 { width: 48px; height: 48px; }
`
	if w, h := extractCSSRootSize(singleTopBarCSS, "684:33324"); w != 375 || h != 812 {
		t.Fatalf("移动端无 viewBox 根画板宽度推导错误：got %dx%d, want 375x812", w, h)
	}
	reqW, reqH := RequiredCaptureViewport(2880, 1800, 1440, 1710)
	if reqW < 2900 || reqH < 2500 {
		t.Fatalf("高画板采集视口未自动扩充：%dx%d", reqW, reqH)
	}
}
