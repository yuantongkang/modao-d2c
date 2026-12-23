package modao

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

type sliceScaleControlState struct {
	PanelFound     bool `json:"panelFound"`
	CandidateCount int  `json:"candidateCount"`
	PageSlices     bool `json:"pageSlices"`
	ExportButton   bool `json:"exportButton"`
}

const sliceScaleCandidateFilter = `
  const candidates = [...panel.querySelectorAll('input')].filter((input) => {
    if (!visible(input) || input.disabled || input.readOnly) return false;
    if (!['', 'text', 'number'].includes(String(input.type || '').toLowerCase())) return false;
    const semantics = [
      input.getAttribute('aria-label'), input.getAttribute('placeholder'),
      input.getAttribute('title'), input.getAttribute('name'), input.labels?.[0]?.innerText
    ].join(' ');
    return input.classList.contains('export-panel--input__size') ||
      /^\d+(?:\.\d+)?x$/i.test(clean(input.value)) ||
      /(?:倍率|缩放|(?:^|[^a-z])scale(?:[^a-z]|$))/i.test(semantics);
  });`

const missingSlicePresetMessage = "已打开切图面板，但当前图层没有导出预设：只有「查看当前页面所有切图」，没有倍率行或图层导出按钮；请优先检查 D2C raw.css 中的内联 SVG / content-id 原图，或让设计师为该图层添加导出预设"

func (a *Automation) waitForSliceScaleControl(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	lastCount := -1
	lastMissingPreset := false
	missingPresetStreak := 0
	var lastErr error
	for {
		var state sliceScaleControlState
		err := a.evaluateInto(ctx, a.Editor, `(() => {
		  const visible = (node) => {
		    if (!node) return false;
		    const rect = node.getBoundingClientRect();
		    return rect.width > 0 && rect.height > 0;
		  };
		  const clean = (value) => (value || '').replace(/\s+/g, ' ').trim();
		  const panel = [...document.querySelectorAll('.right-panel-wrapper, .right-panel')].find(visible);
		  if (!panel) return {panelFound:false,candidateCount:0};
		  `+sliceScaleCandidateFilter+`
		  const pageSlices = [...panel.querySelectorAll('button')].some((node) =>
		    visible(node) && clean(node.textContent) === '查看当前页面所有切图');
		  const exportButton = [...panel.querySelectorAll('button.export-panel--export-btn')].some(visible);
		  return {panelFound:true,candidateCount:candidates.length,pageSlices,exportButton};
		})()`, &state)
		if err == nil {
			lastErr = nil
			lastCount = state.CandidateCount
			lastMissingPreset = state.PanelFound && state.PageSlices && !state.ExportButton && state.CandidateCount == 0
			if state.PanelFound && state.CandidateCount == 1 {
				return nil
			}
			if state.CandidateCount > 1 {
				return fmt.Errorf("倍率输入框必须唯一，实际命中 %d 个", state.CandidateCount)
			}
			if lastMissingPreset {
				missingPresetStreak++
				if missingPresetStreak >= 3 {
					return errors.New(missingSlicePresetMessage)
				}
			} else {
				missingPresetStreak = 0
			}
		} else {
			lastErr = err
			lastCount = -1
			lastMissingPreset = false
			missingPresetStreak = 0
		}
		if time.Now().After(deadline) {
			if lastErr != nil {
				return fmt.Errorf("等待切图面板倍率控件超时：%w", lastErr)
			}
			if lastMissingPreset {
				return errors.New(missingSlicePresetMessage)
			}
			return fmt.Errorf("等待切图面板倍率控件超时（最近命中 %d 个）", lastCount)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (a *Automation) readSlicePanelText(ctx context.Context) (string, error) {
	var state struct {
		Found bool   `json:"found"`
		Text  string `json:"text"`
	}
	if err := a.evaluateInto(ctx, a.Editor, `(() => {
	  const visible = (node) => {
	    if (!node) return false;
	    const rect = node.getBoundingClientRect();
	    return rect.width > 0 && rect.height > 0;
	  };
	  const panel = [...document.querySelectorAll('.right-panel-wrapper, .right-panel')].find(visible);
	  if (!panel) return {found:false,text:''};
	  return {found:true,text:(panel.innerText || '').trim().slice(0, 4000)};
	})()`, &state); err != nil {
		return "", err
	}
	if !state.Found {
		return "", fmt.Errorf("找不到可见的右侧面板")
	}
	return state.Text, nil
}

type sliceScaleMutation struct {
	PanelFound     bool   `json:"panelFound"`
	CandidateCount int    `json:"candidateCount"`
	Before         string `json:"before"`
	InputPoint     *Point `json:"inputPoint"`
	SelectBtnPoint *Point `json:"selectBtnPoint"`
}

func (a *Automation) waitSliceScaleReadback(ctx context.Context, expected float64, timeout time.Duration) (float64, string, error) {
	deadline := time.Now().Add(timeout)
	stable := 0
	var lastValue string
	var lastErr error
	for {
		var readback struct {
			CandidateCount int    `json:"candidateCount"`
			Value          string `json:"value"`
		}
		err := a.evaluateInto(ctx, a.Editor, `(() => {
		  const visible = (node) => {
		    const rect = node.getBoundingClientRect();
		    return rect.width > 0 && rect.height > 0;
		  };
		  const clean = (value) => (value || '').replace(/\s+/g, ' ').trim();
		  const panel = [...document.querySelectorAll('.right-panel-wrapper, .right-panel')].find(visible);
		  if (!panel) return {candidateCount:0,value:''};
		  `+sliceScaleCandidateFilter+`
		  return {candidateCount:candidates.length,value:candidates.length === 1 ? clean(candidates[0].value) : ''};
		})()`, &readback)
		if err != nil {
			lastErr = err
			stable = 0
		} else if readback.CandidateCount != 1 {
			return 0, "", fmt.Errorf("倍率稳定回读时必须唯一，实际命中 %d 个，拒绝继续", readback.CandidateCount)
		} else {
			lastValue = readback.Value
			if valErr := validateSliceScaleReadback(readback.Value, expected); valErr == nil {
				stable++
				if stable >= 2 {
					applied, ok := parseSliceScaleValue(readback.Value)
					if !ok {
						return 0, readback.Value, fmt.Errorf("倍率稳定回读值无法解析：%q", readback.Value)
					}
					return applied, readback.Value, nil
				}
			} else {
				lastErr = valErr
				stable = 0
			}
		}
		if time.Now().After(deadline) {
			if lastErr != nil {
				return 0, lastValue, fmt.Errorf("倍率稳定回读失败：%w", lastErr)
			}
			return 0, lastValue, fmt.Errorf("倍率稳定回读超时")
		}
		select {
		case <-ctx.Done():
			return 0, lastValue, ctx.Err()
		case <-time.After(180 * time.Millisecond):
		}
	}
}

func (a *Automation) applySliceScaleViaCDPInput(ctx context.Context, inputPoint Point, value string) error {
	if err := a.Click(ctx, a.Editor, inputPoint); err != nil {
		return err
	}
	_, _ = a.Editor.Evaluate(ctx, `(() => {
	  const visible = (node) => {
	    if (!node) return false;
	    const rect = node.getBoundingClientRect();
	    return rect.width > 0 && rect.height > 0;
	  };
	  const clean = (v) => (v || '').replace(/\s+/g, ' ').trim();
	  const panel = [...document.querySelectorAll('.right-panel-wrapper, .right-panel')].find(visible);
	  if (!panel) return false;
	  `+sliceScaleCandidateFilter+`
	  if (candidates.length !== 1) return false;
	  const input = candidates[0];
	  input.focus();
	  input.select();
	  return true;
	})()`)
	_ = a.Editor.Call(ctx, "Input.dispatchKeyEvent", map[string]any{
		"type": "keyDown", "key": "Backspace", "code": "Backspace",
		"windowsVirtualKeyCode": 8, "nativeVirtualKeyCode": 8,
	}, nil)
	_ = a.Editor.Call(ctx, "Input.dispatchKeyEvent", map[string]any{
		"type": "keyUp", "key": "Backspace", "code": "Backspace",
		"windowsVirtualKeyCode": 8, "nativeVirtualKeyCode": 8,
	}, nil)
	if err := a.Editor.Call(ctx, "Input.insertText", map[string]any{"text": value}, nil); err != nil {
		return err
	}
	_ = a.Editor.Call(ctx, "Input.dispatchKeyEvent", map[string]any{
		"type": "keyDown", "key": "Enter", "code": "Enter",
		"windowsVirtualKeyCode": 13, "nativeVirtualKeyCode": 13,
	}, nil)
	_ = a.Editor.Call(ctx, "Input.dispatchKeyEvent", map[string]any{
		"type": "keyUp", "key": "Enter", "code": "Enter",
		"windowsVirtualKeyCode": 13, "nativeVirtualKeyCode": 13,
	}, nil)
	_, _ = a.Editor.Evaluate(ctx, `document.activeElement?.blur?.()`)
	return nil
}

func (a *Automation) applySliceScaleViaDropdown(ctx context.Context, selectBtnPoint Point, expected float64) error {
	if err := a.Click(ctx, a.Editor, selectBtnPoint); err != nil {
		return err
	}
	time.Sleep(250 * time.Millisecond)
	var items []struct {
		Text string  `json:"text"`
		X    float64 `json:"x"`
		Y    float64 `json:"y"`
	}
	if err := a.evaluateInto(ctx, a.Editor, fmt.Sprintf(`(() => {
	  const visible = (node) => {
	    if (!node) return false;
	    const rect = node.getBoundingClientRect();
	    return rect.width > 0 && rect.height > 0;
	  };
	  const clean = (v) => (v || '').replace(/\s+/g, ' ').trim();
	  const anchorX = %g, anchorY = %g;
	  const seen = new Set();
	  const out = [];
	  const pushNode = (node) => {
	    if (!node || seen.has(node) || !visible(node)) return;
	    const text = clean(node.textContent);
	    if (!text || text.length > 16) return;
	    const rect = node.getBoundingClientRect();
	    if (rect.width > 260 || rect.height > 60) return;
	    seen.add(node);
	    out.push({text, x: rect.x + rect.width / 2, y: rect.y + rect.height / 2});
	  };
	  for (const node of document.querySelectorAll('.px-select-dropdown--item, .export-panel--select-item, [class*="dropdown"] [class*="item"], [class*="popover"] li, [class*="menu"] [class*="item"], [role="option"]')) {
	    pushNode(node);
	  }
	  if (out.length === 0) {
	    for (const node of document.querySelectorAll('div, li, span')) {
	      if (node.children.length > 1 || !visible(node)) continue;
	      const text = clean(node.textContent);
	      if (!/^\d+(?:\.\d+)?[xX倍]$/.test(text)) continue;
	      const rect = node.getBoundingClientRect();
	      if (Math.abs(rect.x - anchorX) > 220 || rect.y < anchorY - 40 || rect.y > anchorY + 420) continue;
	      pushNode(node);
	    }
	  }
	  return out;
	})()`, selectBtnPoint.X, selectBtnPoint.Y), &items); err != nil {
		return err
	}
	matched := make([]Point, 0, 1)
	for _, item := range items {
		text := strings.TrimSuffix(strings.TrimSpace(item.Text), "倍")
		if parsed, ok := parseSliceScaleValue(text); ok && sliceScaleEqual(parsed, expected) {
			matched = append(matched, Point{X: item.X, Y: item.Y})
		}
	}
	if len(matched) == 0 {
		return fmt.Errorf("倍率下拉菜单中没有匹配 %gx 的选项", expected)
	}
	return a.Click(ctx, a.Editor, matched[0])
}

func (a *Automation) setSliceScale(ctx context.Context, scale float64) (float64, error) {
	if err := validateSliceScale(scale); err != nil {
		return 0, err
	}
	value := strconv.FormatFloat(scale, 'f', -1, 64)
	var mutation sliceScaleMutation
	expression := fmt.Sprintf(`(async () => {
	  const visible = (node) => {
	    if (!node) return false;
	    const rect = node.getBoundingClientRect();
	    return rect.width > 0 && rect.height > 0;
	  };
	  const clean = (value) => (value || '').replace(/\s+/g, ' ').trim();
	  const panel = [...document.querySelectorAll('.right-panel-wrapper, .right-panel')].find(visible);
	  if (!panel) return {panelFound:false,candidateCount:0,before:''};
	  `+sliceScaleCandidateFilter+`
	  if (candidates.length !== 1) {
	    return {panelFound:true,candidateCount:candidates.length,before:''};
	  }
	  const input = candidates[0];
	  const before = clean(input.value);
	  const rect = input.getBoundingClientRect();
	  const row = input.closest('.export-panel--item, .export-panel--row, .export-panel--setting') || input.parentElement;
	  const selectBtn = row?.querySelector('.export-panel--select-btn') || panel.querySelector('.export-panel--select-btn');
	  let selectBtnPoint = null;
	  if (selectBtn && visible(selectBtn)) {
	    const sr = selectBtn.getBoundingClientRect();
	    selectBtnPoint = {x: sr.x + sr.width / 2, y: sr.y + sr.height / 2};
	  }
	  const inputPoint = {x: rect.x + rect.width / 2, y: rect.y + rect.height / 2};
	  // Keep HTMLInputElement setter path when no dropdown button is present (e.g. unit tests or custom inputs).
	  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set;
	  if (setter && !selectBtnPoint) {
	    input.focus();
	    setter.call(input, %q);
	    input.dispatchEvent(new InputEvent('input', {bubbles:true, inputType:'insertText', data:%q}));
	    input.dispatchEvent(new Event('change', {bubbles:true}));
	    input.blur();
	  }
	  return {panelFound:true,candidateCount:1,before,inputPoint,selectBtnPoint};
	})()`, value, value)
	if err := a.evaluateInto(ctx, a.Editor, expression, &mutation); err != nil {
		return 0, err
	}
	if !mutation.PanelFound {
		return 0, fmt.Errorf("找不到可见的右侧面板")
	}
	if mutation.CandidateCount != 1 {
		return 0, fmt.Errorf("倍率输入框必须唯一，实际命中 %d 个", mutation.CandidateCount)
	}
	// If already at target scale (or DOM setter already took effect in mock/simple input), confirm readback.
	if validateSliceScaleReadback(mutation.Before, scale) == nil || mutation.SelectBtnPoint == nil {
		applied, _, rbErr := a.waitSliceScaleReadback(ctx, scale, 900*time.Millisecond)
		if rbErr == nil {
			return applied, nil
		}
	}
	var lastErr error
	// Strategy 1 (preferred for live Modao): Select exact preset from native dropdown (.export-panel--select-btn).
	if mutation.SelectBtnPoint != nil && ctx.Err() == nil {
		if ddErr := a.applySliceScaleViaDropdown(ctx, *mutation.SelectBtnPoint, scale); ddErr == nil {
			if applied, _, err := a.waitSliceScaleReadback(ctx, scale, 1800*time.Millisecond); err == nil {
				return applied, nil
			} else {
				lastErr = err
			}
		} else {
			lastErr = ddErr
		}
	}
	// Strategy 2: Real CDP click + select-all + Backspace + insertText(numeric) + Enter.
	if mutation.InputPoint != nil && ctx.Err() == nil {
		if cdpErr := a.applySliceScaleViaCDPInput(ctx, *mutation.InputPoint, value); cdpErr == nil {
			if applied, _, err := a.waitSliceScaleReadback(ctx, scale, 1800*time.Millisecond); err == nil {
				return applied, nil
			} else {
				lastErr = err
			}
		} else {
			lastErr = cdpErr
		}
	}
	if lastErr != nil {
		return 0, lastErr
	}
	applied, _, err := a.waitSliceScaleReadback(ctx, scale, 1500*time.Millisecond)
	return applied, err
}

func validateSliceScaleReadback(value string, expected float64) error {
	actual, ok := parseSliceScaleValue(value)
	if !ok {
		return fmt.Errorf("输入框值不是有效倍率：%q", value)
	}
	if !sliceScaleEqual(actual, expected) {
		return fmt.Errorf("输入框倍率为 %g，期望 %g", actual, expected)
	}
	return nil
}

func parseSliceScaleValue(value string) (float64, bool) {
	value = strings.TrimSpace(value)
	if strings.HasSuffix(strings.ToLower(value), "x") {
		value = strings.TrimSpace(value[:len(value)-1])
	}
	scale, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(scale) || math.IsInf(scale, 0) || scale <= 0 {
		return 0, false
	}
	return scale, true
}

func sliceScaleEqual(left, right float64) bool {
	diff := math.Abs(left - right)
	if diff <= 1e-9 {
		return true
	}
	return diff <= math.Max(math.Abs(left), math.Abs(right))*1e-9
}
