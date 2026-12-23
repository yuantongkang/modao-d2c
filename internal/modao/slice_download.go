package modao

import (
	"context"
	"fmt"
	"math"
	"time"
)

type sliceDownloadCandidate struct {
	Index    int     `json:"index"`
	Semantic bool    `json:"semantic"`
	Disabled bool    `json:"disabled"`
	Contains []int   `json:"contains"`
	X        float64 `json:"x"`
	Y        float64 `json:"y"`
	Width    float64 `json:"width"`
	Height   float64 `json:"height"`
}

type sliceDownloadButtonState struct {
	PanelFound bool                     `json:"panelFound"`
	Candidates []sliceDownloadCandidate `json:"candidates"`
}

func (a *Automation) waitSlicePreviewReady(ctx context.Context, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for {
		ready, err := a.evaluateBool(ctx, a.Editor, `(() => {
		  const visible = (node) => {
		    if (!node) return false;
		    const r = node.getBoundingClientRect();
		    return r.width > 0 && r.height > 0;
		  };
		  const panel = [...document.querySelectorAll('.right-panel-wrapper, .right-panel')].find(visible);
		  if (!panel) return false;
		  const previewImg = [...panel.querySelectorAll('img')].find((node) => {
		    const r = node.getBoundingClientRect();
		    return r.width >= 16 && r.height >= 16 && node.complete && node.naturalWidth > 0;
		  });
		  if (previewImg) return true;
		  const previewCanvas = [...panel.querySelectorAll('canvas')].find((node) => {
		    const r = node.getBoundingClientRect();
		    return r.width >= 16 && r.height >= 16;
		  });
		  if (previewCanvas) return true;
		  const btn = panel.querySelector('button.export-panel--export-btn');
		  if (btn && btn.getBoundingClientRect().y >= 280) return true;
		  return false;
		})()`)
		if err == nil && ready {
			return
		}
		if time.Now().After(deadline) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (a *Automation) waitStableSliceDownloadButton(ctx context.Context, timeout time.Duration) (Point, error) {
	a.waitSlicePreviewReady(ctx, 20*time.Second)
	deadline := time.Now().Add(timeout)
	var prev Point
	hasPrev := false
	stableCount := 0
	var lastErr error
	for {
		pt, err := a.findSliceDownloadButton(ctx)
		if err == nil {
			lastErr = nil
			if hasPrev && math.Abs(pt.X-prev.X) < 1 && math.Abs(pt.Y-prev.Y) < 1 {
				stableCount++
				if stableCount >= 2 {
					return pt, nil
				}
			} else {
				prev, hasPrev, stableCount = pt, true, 0
			}
		} else {
			lastErr = err
			hasPrev, stableCount = false, 0
		}
		if time.Now().After(deadline) {
			if hasPrev {
				return prev, nil
			}
			return Point{}, lastErr
		}
		select {
		case <-ctx.Done():
			return Point{}, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (a *Automation) findSliceDownloadButton(ctx context.Context) (Point, error) {
	var state sliceDownloadButtonState
	if err := a.evaluateInto(ctx, a.Editor, `(() => {
	  const visible = (node) => {
	    if (!node) return false;
	    const rect = node.getBoundingClientRect();
	    return rect.width > 0 && rect.height > 0;
	  };
	  const clean = (value) => (value || '').replace(/\s+/g, ' ').trim();
	  const panel = [...document.querySelectorAll('.right-panel-wrapper, .right-panel')].find(visible);
	  if (!panel) return {panelFound:false,candidates:[]};
	  const matches = [...panel.querySelectorAll('button, [role="button"], .px-button, [class*="button"]')]
	    .filter((node) => visible(node) && /下载|导出/.test(clean(node.textContent)));
	  const candidates = matches.map((node, index) => {
	    const rect = node.getBoundingClientRect();
	    return {
	      index,
	      semantic:node.matches('button, [role="button"], .px-button'),
	      disabled:node.disabled === true ||
	        node.getAttribute('aria-disabled') === 'true' ||
	        Boolean(node.closest?.('[aria-disabled="true"], [disabled]')),
	      contains:[],
	      x:rect.x,
	      y:rect.y,
	      width:rect.width,
	      height:rect.height
	    };
	  });
	  for (const candidate of candidates) {
	    candidate.contains = candidates
	      .filter((other) => other !== candidate && matches[candidate.index].contains(matches[other.index]))
	      .map((other) => other.index);
	  }
	  return {panelFound:true,candidates};
	})()`, &state); err != nil {
		return Point{}, err
	}
	if !state.PanelFound {
		return Point{}, fmt.Errorf("找不到可见的右侧面板，无法定位下载按钮")
	}
	return selectSliceDownloadButton(state)
}

func selectSliceDownloadButton(state sliceDownloadButtonState) (Point, error) {
	if !state.PanelFound {
		return Point{}, fmt.Errorf("找不到可见的右侧面板，无法定位下载按钮")
	}
	hasSemantic := false
	for _, candidate := range state.Candidates {
		if candidate.Semantic {
			hasSemantic = true
			break
		}
	}
	pool := make([]sliceDownloadCandidate, 0, len(state.Candidates))
	for _, candidate := range state.Candidates {
		if candidate.Disabled || (hasSemantic && !candidate.Semantic) {
			continue
		}
		pool = append(pool, candidate)
	}
	if len(pool) == 0 {
		return Point{}, fmt.Errorf("切图面板没有可用且唯一的下载按钮")
	}
	innermost := pool[:0]
	for _, candidate := range pool {
		containsAnother := false
		for _, other := range pool {
			if other.Index == candidate.Index {
				continue
			}
			if slicesContainsInt(candidate.Contains, other.Index) {
				containsAnother = true
				break
			}
		}
		if !containsAnother {
			innermost = append(innermost, candidate)
		}
	}
	if len(innermost) != 1 {
		return Point{}, fmt.Errorf("切图面板下载按钮必须唯一，实际命中 %d 个", len(innermost))
	}
	button := innermost[0]
	if button.Width <= 0 || button.Height <= 0 {
		return Point{}, fmt.Errorf("切图面板下载按钮尺寸无效")
	}
	return Point{X: button.X + button.Width/2, Y: button.Y + button.Height/2}, nil
}

func slicesContainsInt(values []int, wanted int) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}
