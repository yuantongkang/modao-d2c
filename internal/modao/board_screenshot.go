package modao

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	"math"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/imageops"
)

const boardSampleInterval = 250 * time.Millisecond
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

func (a *Automation) stableBoardScreenshot(ctx context.Context, target Target, width, height int, timeout time.Duration) (boardScreenshot, error) {
	missingBlueBorderStreak := 0
	shift2Retries := 0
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
		if state.LayerSelected == nil || state.LayerSelected.ID != target.ID {
			return boardScreenshot{}, fmt.Errorf("截图选中节点与目标 %s 不一致", target.ID)
		}
		raw, err := a.Page.Screenshot(ctx, false)
		if err != nil {
			return boardScreenshot{}, err
		}
		frame, err := decodeBoardScreenshot(raw, width, height)
		if err != nil {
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
