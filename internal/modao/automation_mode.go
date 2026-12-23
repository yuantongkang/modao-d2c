package modao

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

func (a *Automation) Probe(ctx context.Context) (map[string]any, error) {
	expression := `JSON.stringify({
	  url: location.href,
	  title: document.title,
	  objectRows: document.querySelectorAll('.object-row').length,
	  canvases: document.querySelectorAll('canvas').length,
	  devMode: !!document.querySelector('.right-panel--tab-d2c-arrow'),
	  text: (document.body?.innerText || '').replace(/\s+/g, ' ').slice(0, 800)
	})`
	var payload string
	raw, err := a.Editor.Evaluate(ctx, expression)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(payload), &result); err != nil {
		return nil, err
	}
	if rawURL, ok := result["url"].(string); ok {
		result["url"] = redactURL(rawURL)
	}
	if text, ok := result["text"].(string); ok {
		result["text"] = sanitizeProbeText(text)
	}
	result["pageUrl"] = redactURL(a.Page.URL())
	result["editorTarget"] = a.Editor.ID()
	return result, nil
}

func (a *Automation) ensureDevMode(ctx context.Context) error {
	state, err := readEditorReadiness(ctx, a.Editor)
	if err != nil {
		return err
	}
	if !state.Ready() {
		if err := a.waitEditorReady(ctx, 90*time.Second); err != nil {
			return err
		}
	}
	hasArrow, err := a.hasSelector(ctx, a.Editor, ".right-panel--tab-d2c-arrow")
	if err != nil {
		return err
	}
	if !hasArrow {
		var clicked bool
		if err := a.evaluateInto(ctx, a.Editor, `(() => {
		  const button = document.querySelector('[aria-label="Dev Mode"]');
		  if (!button) return false;
		  const rect = button.getBoundingClientRect();
		  const init = {bubbles:true, cancelable:true, clientX:rect.x+rect.width/2, clientY:rect.y+rect.height/2, button:0};
		  button.dispatchEvent(new PointerEvent('pointerdown', {...init, pointerId:1, isPrimary:true}));
		  button.dispatchEvent(new MouseEvent('mousedown', init));
		  button.dispatchEvent(new PointerEvent('pointerup', {...init, pointerId:1, isPrimary:true}));
		  button.dispatchEvent(new MouseEvent('mouseup', init));
		  button.dispatchEvent(new MouseEvent('click', init));
		  return true;
		})()`, &clicked); err != nil {
			return fmt.Errorf("点击研发模式失败：%w", err)
		}
		if !clicked {
			return fmt.Errorf("找不到研发模式按钮")
		}
		if err := a.waitCondition(ctx, 30*time.Second, func() (bool, error) {
			return a.hasSelector(ctx, a.Editor, ".right-panel--tab-d2c-arrow")
		}); err != nil {
			return fmt.Errorf("研发模式未就绪：%w", err)
		}
	}
	return nil
}

func (a *Automation) EnsureD2CPlus(ctx context.Context) error {
	if err := a.ensureDevMode(ctx); err != nil {
		return err
	}
	modeReady, err := a.d2cPlusModeReady(ctx)
	if err != nil {
		return err
	}
	if modeReady {
		return nil
	}
	if err := a.clickSelector(ctx, a.Editor, ".right-panel--tab-d2c-arrow"); err != nil {
		return fmt.Errorf("打开 D2C 下拉失败：%w", err)
	}
	if err := a.waitCondition(ctx, 10*time.Second, func() (bool, error) {
		return a.evaluateBool(ctx, a.Editor, `[...document.querySelectorAll('.px-select-dropdown--item')].some(e => (e.textContent || '').includes('⁺') && e.getBoundingClientRect().height > 0)`)
	}); err != nil {
		return fmt.Errorf("D2C⁺ 下拉项未出现：%w", err)
	}
	point, err := a.findPoint(ctx, a.Editor, `(() => {
	  const item = [...document.querySelectorAll('.px-select-dropdown--item')].find(e => (e.textContent || '').includes('⁺') && e.getBoundingClientRect().height > 0);
	  if (!item) return null;
	  const r = item.getBoundingClientRect();
	  return {x:r.x+r.width/2,y:r.y+r.height/2};
	})()`)
	if err != nil || point == nil {
		return fmt.Errorf("D2C⁺ 下拉项不可见")
	}
	if err := a.Click(ctx, a.Editor, *point); err != nil {
		return err
	}
	if err := a.waitCondition(ctx, 10*time.Second, func() (bool, error) {
		return a.d2cPlusModeReady(ctx)
	}); err != nil {
		return fmt.Errorf("D2C⁺ 模式未就绪：%w", err)
	}
	return nil
}

func (a *Automation) d2cPlusModeReady(ctx context.Context) (bool, error) {
	return a.evaluateBool(ctx, a.Editor, `(() => {
	  /* modao:d2c-plus-mode-ready */
	  const group = document.querySelector('.right-panel--tab-d2c-group');
	  if (!group) return false;
	  const rect = group.getBoundingClientRect();
	  if (rect.width <= 0 || rect.height <= 0) return false;
	  const text = (group.textContent || '').replace(/\s+/g, ' ').trim();
	  return /D2C\s*⁺/.test(text);
	})()`)
}

const treeListReadyTimeout = 15 * time.Second
