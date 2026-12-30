package modao

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/browser/cdp"
	"github.com/yuantongkang/modao-d2c/internal/imageops"
)

func (a *Automation) CaptureScreenshot(ctx context.Context, target Target, outPath string) (string, error) {
	// Fast path: direct FusionCore Skia/WASM export via ExportInterface.exportLayerWithSettings.
	// Produces pixel-exact, border-free, crisp PNGs in ~200-500ms without page switching,
	// viewport resizing, Shift+2 zooming, or progressive tile blur. Falls back automatically
	// to canvas blue-border capture if unavailable (or on non-mainWorld unit-test stubs).
	if _, hasMainWorld := a.Editor.(mainWorldEvaluator); hasMainWorld && targetIDPattern.MatchString(target.ID) {
		if width, height, sErr := ParseSize(target.Size); sErr == nil {
			if rawPath, wasmErr := a.tryCaptureScreenshotWASM(ctx, target, outPath, width, height); wasmErr == nil {
				return rawPath, nil
			}
		}
	}
	if err := a.prepareCapturePage(ctx, target.Page); err != nil {
		return "", err
	}
	width, height, err := ParseSize(target.Size)
	if err != nil {
		return "", err
	}
	if a.Browser != nil && a.Page != nil {
		baseW, baseH := 2880, 1800
		if cfgW, cfgH, cfgErr := ParseSize(a.Config.Browser.Viewport); cfgErr == nil {
			baseW, baseH = cfgW, cfgH
		}
		reqW, reqH := RequiredCaptureViewport(baseW, baseH, width, height)
		if a.lastViewportW != reqW || a.lastViewportH != reqH {
			if err := a.Page.SetViewport(ctx, cdp.Viewport{Width: reqW, Height: reqH, DeviceScaleFactor: 1}); err == nil {
				a.lastViewportW = reqW
				a.lastViewportH = reqH
				// Wait for the editor iframe & canvas ResizeObserver to reflect the new viewport
				// before Shift+2 zoom and canvas clip detection (usually 50-150ms).
				resizeDeadline := time.Now().Add(900 * time.Millisecond)
				checkExpr := fmt.Sprintf(`(() => {
				  const c = document.querySelector('#fic-canvas') || document.querySelector('canvas');
				  if (window.innerWidth < %d - 24 || window.innerHeight < %d - 24) return false;
				  if (!c) return true;
				  const r = c.getBoundingClientRect();
				  return r.width >= %d + 16 && r.height >= %d + 16 && c.width >= Math.floor(r.width);
				})()`, reqW, reqH, width, height)
				for time.Now().Before(resizeDeadline) {
					if ok, evalErr := a.evaluateBool(ctx, a.Editor, checkExpr); evalErr == nil && ok {
						break
					}
					time.Sleep(35 * time.Millisecond)
				}
				_, _ = a.Editor.Evaluate(ctx, `new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)))`)
			}
		}
	}
	alreadySelected := false
	if selectedID, selErr := a.readSelectedTreeRowID(ctx); selErr == nil && selectedID == target.ID {
		alreadySelected = true
	}
	if !alreadySelected {
		point, err := a.findExpandedRow(ctx, target.ID, target.Name, target.ExpansionIDs(), false)
		if err != nil {
			return "", err
		}
		if err := a.Click(ctx, a.Editor, point); err != nil {
			return "", err
		}
		if err := a.waitCondition(ctx, 10*time.Second, func() (bool, error) {
			expression := fmt.Sprintf(`(() => {
			  const row = document.querySelector('.object-row__selected') || document.querySelector('.object-row[class*="selected"]');
			  return !!row && row.id === %q;
			})()`, target.ID)
			return a.evaluateBool(ctx, a.Editor, expression)
		}); err != nil {
			return "", fmt.Errorf("目标画板未被选中：%w", err)
		}
		time.Sleep(80 * time.Millisecond)
	}
	if err := a.PressShift2(ctx); err != nil {
		return "", err
	}
	frame, err := a.stableBoardScreenshot(ctx, target, width, height, boardScreenshotTimeout)
	if err != nil {
		if len(frame.raw) > 0 && strings.TrimSpace(outPath) != "" {
			failedRaw := strings.TrimSuffix(outPath, filepath.Ext(outPath)) + "-failed-raw.png"
			if mkErr := os.MkdirAll(filepath.Dir(outPath), 0o755); mkErr == nil {
				_ = os.WriteFile(failedRaw, frame.raw, 0o644)
			}
		}
		return "", err
	}
	rawPath := strings.TrimSuffix(outPath, filepath.Ext(outPath)) + "-raw.png"
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(rawPath, frame.raw, 0o644); err != nil {
		return "", err
	}
	if a.Browser != nil {
		clean, cleanErr := a.unselectedBoard(ctx, frame)
		if cleanErr != nil {
			return rawPath, cleanErr
		}
		frame.board = clean.board
	}
	resized := imageops.Resize(frame.board, width, height)
	if err := imageops.WritePNG(outPath, resized); err != nil {
		return "", err
	}
	if _, err := imageops.ValidatePNG(outPath, width, height); err != nil {
		return "", err
	}
	return rawPath, nil
}

func (a *Automation) stableScreenshot(ctx context.Context, timeout time.Duration) ([]byte, error) {
	deadline := time.Now().Add(timeout)
	var previous []byte
	var previousHash [32]byte
	for {
		raw, err := a.Page.Screenshot(ctx, false)
		if err != nil {
			return nil, err
		}
		hash := sha256.Sum256(raw)
		if len(previous) > 0 && hash == previousHash {
			return raw, nil
		}
		previous, previousHash = raw, hash
		if time.Now().After(deadline) {
			// Modao continuously redraws its editor chrome. The blue-border crop
			// remains the final evidence gate, matching the legacy behavior.
			return previous, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}
