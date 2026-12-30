package modao

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"math"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/imageops"
)

const boardSampleInterval = 125 * time.Millisecond
const boardStableWindow = 500 * time.Millisecond
const boardScreenshotTimeout = 45 * time.Second

// RequiredCaptureViewport computes a safe DPR=1 browser viewport so Modao's
// left/right sidebars, top/bottom toolbars, and Shift+2 canvas padding still
// leave at least 1x native pixels inside the blue artboard selection border.
func RequiredCaptureViewport(baseWidth, baseHeight, targetWidth, targetHeight int) (int, int) {
	const maxSide = 7680
	neededW := int(math.Ceil(float64(targetWidth)*1.35)) + 960
	neededH := int(math.Ceil(float64(targetHeight)*1.30)) + 300
	if neededW < baseWidth {
		neededW = baseWidth
	}
	if neededH < baseHeight {
		neededH = baseHeight
	}
	if neededW > maxSide {
		neededW = maxSide
	}
	if neededH > maxSide {
		neededH = maxSide
	}
	if neededW > 0 && neededH > 0 && int64(neededW)*int64(neededH) > imageops.MaxImagePixels {
		return baseWidth, baseHeight
	}
	return neededW, neededH
}

type boardGeometryMismatchError struct {
	rect    image.Rectangle
	rawHash [32]byte
	raw     []byte
	cause   error
}

func (e *boardGeometryMismatchError) Error() string {
	return e.cause.Error()
}

func (e *boardGeometryMismatchError) Unwrap() error {
	return e.cause
}

type boardScreenshot struct {
	raw   []byte
	board *image.NRGBA
	rect  image.Rectangle
	hash  [32]byte
}

type boardStability struct {
	hash    [32]byte
	rect    image.Rectangle
	since   time.Time
	samples int
}

func (state *boardStability) observe(frame boardScreenshot, now time.Time) bool {
	if state.samples == 0 || state.hash != frame.hash || state.rect != frame.rect {
		state.hash, state.rect = frame.hash, frame.rect
		state.since, state.samples = now, 1
		return false
	}
	state.samples++
	return state.samples >= 3 && now.Sub(state.since) >= boardStableWindow
}

func decodeBoardScreenshot(raw []byte, width, height int) (boardScreenshot, error) {
	img, err := imageops.DecodePNGBytes(raw)
	if err != nil {
		return boardScreenshot{}, err
	}
	crop, err := imageops.DetectBoard(img, width, height)
	if err != nil {
		return boardScreenshot{}, err
	}
	rect := crop.Rect.Inset(1)
	if _, err := imageops.ValidateBoardAspect(crop.Rect, width, height, imageops.BoardAspectTolerance); err != nil {
		return boardScreenshot{}, &boardGeometryMismatchError{
			rect:    crop.Rect,
			rawHash: sha256.Sum256(raw),
			raw:     raw,
			cause:   fmt.Errorf("%w（实测蓝框内侧 %dx%d，请求 %dx%d）", err, rect.Dx(), rect.Dy(), width, height),
		}
	}
	if rect.Empty() {
		return boardScreenshot{}, fmt.Errorf("蓝框裁切后为空")
	}
	if rect.Dx() < width || rect.Dy() < height {
		return boardScreenshot{}, &boardGeometryMismatchError{
			rect:    rect,
			rawHash: sha256.Sum256(raw),
			raw:     raw,
			cause:   fmt.Errorf("高倍截图证据不足：原图裁剪 %dx%d 小于画板 %dx%d，禁止上采样", rect.Dx(), rect.Dy(), width, height),
		}
	}
	board, err := imageops.CropStrict(img, rect)
	if err != nil {
		return boardScreenshot{}, err
	}
	return boardScreenshot{raw: raw, board: board, rect: rect, hash: sha256.Sum256(board.Pix)}, nil
}

type canvasClipBounds struct {
	clipX, clipY     int
	editorX, editorY int
	width, height    int
	valid            bool
}

func (a *Automation) detectCanvasClip(ctx context.Context, minWidth, minHeight int) canvasClipBounds {
	if a.Browser == nil || a.Page == nil || a.Editor == nil {
		return canvasClipBounds{}
	}
	var canvas struct {
		X int `json:"x"`
		Y int `json:"y"`
		W int `json:"w"`
		H int `json:"h"`
	}
	if raw, err := a.Editor.Evaluate(ctx, `(() => {
	  const c = document.querySelector('#fic-canvas') || document.querySelector('canvas');
	  if (!c) return null;
	  const r = c.getBoundingClientRect();
	  return {x: Math.floor(r.x), y: Math.floor(r.y), w: Math.ceil(r.width), h: Math.ceil(r.height)};
	})()`); err != nil || json.Unmarshal(raw, &canvas) != nil {
		return canvasClipBounds{}
	}
	if canvas.W < minWidth+4 || canvas.H < minHeight+4 || canvas.X < 0 || canvas.Y < 0 {
		return canvasClipBounds{}
	}
	var iframeOffset struct {
		X int `json:"x"`
		Y int `json:"y"`
	}
	if raw, err := a.Page.Evaluate(ctx, `(() => {
	  const f = [...document.querySelectorAll('iframe')].find(n => (n.src || n.getAttribute('src') || '').includes('ps.modao.cc'));
	  if (!f) return {x: 0, y: 0};
	  const r = f.getBoundingClientRect();
	  return {x: Math.round(r.x), y: Math.round(r.y)};
	})()`); err == nil {
		_ = json.Unmarshal(raw, &iframeOffset)
	}
	return canvasClipBounds{
		clipX:   iframeOffset.X + canvas.X,
		clipY:   iframeOffset.Y + canvas.Y,
		editorX: canvas.X,
		editorY: canvas.Y,
		width:   canvas.W,
		height:  canvas.H,
		valid:   true,
	}
}

func (a *Automation) captureBoardRawPNG(ctx context.Context, clip canvasClipBounds) ([]byte, image.Point, error) {
	if clip.valid {
		var resp struct {
			Data string `json:"data"`
		}
		err := a.Page.Call(ctx, "Page.captureScreenshot", map[string]any{
			"format": "png",
			"clip": map[string]any{
				"x":      clip.clipX,
				"y":      clip.clipY,
				"width":  clip.width,
				"height": clip.height,
				"scale":  1,
			},
		}, &resp)
		if err == nil && resp.Data != "" {
			if raw, decErr := base64.StdEncoding.DecodeString(resp.Data); decErr == nil && len(raw) > 0 {
				return raw, image.Pt(clip.editorX, clip.editorY), nil
			}
		}
	}
	raw, err := a.Page.Screenshot(ctx, false)
	return raw, image.Point{}, err
}

func (a *Automation) stableBoardScreenshot(ctx context.Context, target Target, width, height int, timeout time.Duration) (boardScreenshot, error) {
	missingBlueBorderStreak := 0
	shift2Retries := 0
	clip := a.detectCanvasClip(ctx, width, height)
	return collectStableBoard(ctx, timeout, boardSampleInterval, func(ctx context.Context) (boardScreenshot, error) {
		state, err := readEditorReadiness(ctx, a.Editor)
		if err != nil {
			return boardScreenshot{}, err
		}
		if state.EngineError || len(state.LoginMarkers) > 0 {
			return boardScreenshot{}, fmt.Errorf("%w：墨刀编辑器报错或登录态失效", ErrEvidenceInsufficient)
		}
		if !state.Ready() || state.FontsStatus != "loaded" {
			return boardScreenshot{}, fmt.Errorf("画板资源或字体尚未就绪")
		}
		// Guard fallback canvas captures against progressive mipmap blur right after Shift+2
		// while embedded bitmap textures (/api/pix/image-url/) are still landing.
		if settling, _ := a.evaluateBool(ctx, a.Editor, `(() => {
		  const entries = performance.getEntriesByType('resource') || [];
		  const now = performance.now();
		  for (let i = entries.length - 1; i >= 0 && i >= entries.length - 40; i--) {
		    const e = entries[i];
		    if (!e || !e.name || !e.name.includes('/image-url/')) continue;
		    if (e.responseEnd === 0 || (now - e.responseEnd) < 400) return true;
		  }
		  return false;
		})()`); settling {
			return boardScreenshot{}, fmt.Errorf("画板嵌入式图片纹理仍在解码")
		}
		if state.LayerSelected == nil || state.LayerSelected.ID != target.ID {
			return boardScreenshot{}, fmt.Errorf("截图选中节点与目标 %s 不一致", target.ID)
		}
		raw, offset, err := a.captureBoardRawPNG(ctx, clip)
		if err != nil {
			return boardScreenshot{}, err
		}
		frame, err := decodeBoardScreenshot(raw, width, height)
		if err != nil {
			if clip.valid {
				// If a clipped frame ever triggers missing-border or aspect mismatch,
				// immediately disable clipping and re-try full viewport on the next tick.
				clip = canvasClipBounds{}
			}
			if strings.Contains(err.Error(), "找不到画板蓝框") {
				missingBlueBorderStreak++
				if missingBlueBorderStreak >= 4 && shift2Retries < 3 {
					missingBlueBorderStreak = 0
					shift2Retries++
					_ = a.PressShift2(ctx)
				}
			} else {
				missingBlueBorderStreak = 0
			}
			return boardScreenshot{}, err
		}
		if !offset.Eq(image.Point{}) {
			frame.rect = frame.rect.Add(offset)
		}
		missingBlueBorderStreak = 0
		state, err = readEditorReadiness(ctx, a.Editor)
		if err != nil {
			return boardScreenshot{}, err
		}
		if !state.Ready() || state.FontsStatus != "loaded" || state.LayerSelected == nil || state.LayerSelected.ID != target.ID {
			return boardScreenshot{}, fmt.Errorf("截图期间画板状态发生变化")
		}
		return frame, nil
	})
}

// 选框只用于定位。保留原始选中帧，交付图从相同视口的未选中画布重新采集。
func (a *Automation) unselectedBoard(ctx context.Context, selected boardScreenshot) (boardScreenshot, error) {
	if err := a.Hover(ctx, a.Editor, Point{X: 2, Y: 2}); err != nil {
		return boardScreenshot{}, err
	}
	// 嵌套画板每按一次 Escape 可能只退到上一层分区。
	previous := ""
	clip := a.detectCanvasClip(ctx, selected.rect.Dx(), selected.rect.Dy())
	return collectStableBoard(ctx, 4*time.Second, boardSampleInterval, func(ctx context.Context) (boardScreenshot, error) {
		state, err := readEditorReadiness(ctx, a.Editor)
		if err != nil {
			return boardScreenshot{}, err
		}
		if !state.Ready() || state.FontsStatus != "loaded" {
			return boardScreenshot{}, fmt.Errorf("画板资源或字体尚未就绪")
		}
		if state.LayerSelected != nil && state.LayerSelected.ID != "" {
			if previous != state.LayerSelected.ID {
				previous = state.LayerSelected.ID
				if err := a.pressEscape(ctx); err != nil {
					return boardScreenshot{}, err
				}
			}
			return boardScreenshot{}, fmt.Errorf("等待图层 %s 取消选中", previous)
		}
		raw, offset, err := a.captureBoardRawPNG(ctx, clip)
		if err != nil {
			return boardScreenshot{}, err
		}
		img, err := imageops.DecodePNGBytes(raw)
		if err != nil {
			return boardScreenshot{}, err
		}
		board, err := imageops.CropStrict(img, selected.rect.Sub(offset))
		if err != nil {
			return boardScreenshot{}, err
		}
		if !sameBoardContent(selected.board, board) {
			return boardScreenshot{}, fmt.Errorf("取消选中后画板内容或位置发生变化")
		}
		return boardScreenshot{board: board, rect: selected.rect, hash: sha256.Sum256(board.Pix)}, nil
	})
}

// 允许局部选框消失，拒绝取消选中时切换页面、画布移位或大面积空白。
func sameBoardContent(before, after *image.NRGBA) bool {
	if before.Bounds() != after.Bounds() || before.Bounds().Empty() {
		return false
	}
	var changed, samples int
	step := max(1, min(before.Rect.Dx(), before.Rect.Dy())/128)
	for y := before.Rect.Min.Y; y < before.Rect.Max.Y; y += step {
		for x := before.Rect.Min.X; x < before.Rect.Max.X; x += step {
			samples++
			if before.NRGBAAt(x, y) != after.NRGBAAt(x, y) {
				changed++
			}
		}
	}
	return changed*4 <= samples
}

func collectStableBoard(ctx context.Context, timeout, interval time.Duration, sample func(context.Context) (boardScreenshot, error)) (boardScreenshot, error) {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var stability boardStability
	var mismatchStability boardStability
	var lastErr error
	for {
		if err := runCtx.Err(); err != nil {
			if ctx.Err() != nil {
				return boardScreenshot{}, ctx.Err()
			}
			if lastErr != nil {
				return boardScreenshot{}, fmt.Errorf("%w：等待画板稳定超时：%w", ErrEvidenceInsufficient, errors.Join(lastErr, err))
			}
			return boardScreenshot{}, fmt.Errorf("%w：等待画板稳定超时：%w", ErrEvidenceInsufficient, err)
		}
		frame, err := sample(runCtx)
		if err != nil {
			if errors.Is(err, ErrEvidenceInsufficient) {
				return boardScreenshot{}, err
			}
			var mismatch *boardGeometryMismatchError
			if errors.As(err, &mismatch) {
				if mismatchStability.observe(boardScreenshot{rect: mismatch.rect, hash: mismatch.rawHash, raw: mismatch.raw}, time.Now()) && runCtx.Err() == nil {
					return boardScreenshot{raw: mismatch.raw}, fmt.Errorf("%w：画板已稳定但尺寸或视口不匹配：%w", ErrEvidenceInsufficient, err)
				}
			} else {
				mismatchStability = boardStability{}
			}
			if runCtx.Err() == nil || lastErr == nil {
				lastErr = err
			}
			stability = boardStability{}
		} else {
			lastErr = nil
			mismatchStability = boardStability{}
			if stability.observe(frame, time.Now()) && runCtx.Err() == nil {
				return frame, nil
			}
		}
		timer := time.NewTimer(interval)
		select {
		case <-runCtx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
}
