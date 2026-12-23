package modao

import (
	"context"
	"fmt"
	"strings"
	"time"
)

type sliceFormatCandidate struct {
	Tag   string `json:"tag"`
	Value string `json:"value"`
}

type sliceFormatState struct {
	PanelFound     bool                   `json:"panelFound"`
	CandidateCount int                    `json:"candidateCount"`
	Current        string                 `json:"current"`
	Candidates     []sliceFormatCandidate `json:"candidates"`
}

func (a *Automation) requireSlicePanelFormat(ctx context.Context, expected string) (string, error) {
	var state sliceFormatState
	if err := a.evaluateInto(ctx, a.Editor, `(() => {
	  const visible = (node) => {
	    if (!node) return false;
	    const rect = node.getBoundingClientRect();
	    return rect.width > 0 && rect.height > 0;
	  };
	  const clean = (value) => (value || '').replace(/\s+/g, ' ').trim();
	  const format = (value) => {
	    const normalized = clean(value).toUpperCase();
	    return normalized === 'PNG' || normalized === 'SVG' ? normalized : '';
	  };
	  const panel = [...document.querySelectorAll('.right-panel-wrapper, .right-panel')].find(visible);
	  if (!panel) return {panelFound:false,candidateCount:0,current:'',candidates:[]};
	  const controls = new Map();
	  const add = (control, value) => {
	    if (!control || !panel.contains(control) || !visible(control)) return;
	    const current = format(value);
	    if (!current) return;
	    controls.set(control, {control, tag:String(control.tagName || '').toLowerCase(), value:current});
	  };
	  for (const input of panel.querySelectorAll('input, select')) {
	    const selected = input.tagName === 'SELECT'
	      ? (input.selectedOptions?.[0]?.textContent || input.value)
	      : input.value;
	    add(input, selected);
	  }
	  for (const control of panel.querySelectorAll(
	    '[role="combobox"], [aria-haspopup], [class*="select"], [class*="dropdown"]'
	  )) {
	    add(control, control.innerText || control.textContent || '');
	  }
	  const entries = [...controls.values()];
	  const distinct = entries.filter((entry) =>
	    !entries.some((other) =>
	      other !== entry && entry.control.contains(other.control) && entry.value === other.value
	    )
	  );
	  distinct.sort((left, right) => (left.tag + left.value).localeCompare(right.tag + right.value));
	  return {
	    panelFound:true,
	    candidateCount:distinct.length,
	    current:distinct.length === 1 ? distinct[0].value : '',
	    candidates:distinct.map((entry) => ({tag:entry.tag,value:entry.value}))
	  };
	})()`, &state); err != nil {
		return "", err
	}
	return validateSlicePanelFormat(state, expected)
}

func validateSlicePanelFormat(state sliceFormatState, expected string) (string, error) {
	if !state.PanelFound {
		return "", fmt.Errorf("找不到可见的右侧面板，无法确认切图格式")
	}
	if state.CandidateCount != 1 || len(state.Candidates) != 1 || state.Current == "" {
		return "", fmt.Errorf("无法唯一确认切图面板格式控件（命中 %d 个），已停止导出", state.CandidateCount)
	}
	if !strings.EqualFold(state.Current, expected) {
		return "", fmt.Errorf("切图面板当前格式为 %s，请求为 %s，已停止导出", state.Current, strings.ToUpper(expected))
	}
	return state.Current, nil
}

type sliceNodeState struct {
	SelectedCount int      `json:"selectedCount"`
	MatchingCount int      `json:"matchingCount"`
	SelectedIDs   []string `json:"selectedIds"`
}

func (a *Automation) waitForSliceNodeSelected(ctx context.Context, layerID string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		state, err := a.readSliceNodeState(ctx, layerID)
		if err == nil {
			lastErr = validateSliceNodeState(state, layerID)
			if lastErr == nil {
				return nil
			}
		} else {
			lastErr = err
		}
		if time.Now().After(deadline) {
			if lastErr == nil {
				lastErr = fmt.Errorf("等待超时")
			}
			return lastErr
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (a *Automation) requireSliceNodeSelected(ctx context.Context, layerID string) error {
	state, err := a.readSliceNodeState(ctx, layerID)
	if err != nil {
		return err
	}
	return validateSliceNodeState(state, layerID)
}

func (a *Automation) readSliceNodeState(ctx context.Context, layerID string) (sliceNodeState, error) {
	var state sliceNodeState
	err := a.evaluateInto(ctx, a.Editor, fmt.Sprintf(`(() => {
	  const wanted = %q;
	  const rows = [...document.querySelectorAll('.object-row')];
	  const selected = rows.filter((row) =>
	    row.classList.contains('object-row__selected') ||
	    [...row.classList].some((name) => name.includes('selected'))
	  );
	  return {
	    selectedCount:selected.length,
	    matchingCount:selected.filter((row) => row.id === wanted).length,
	    selectedIds:selected.map((row) => row.id || '')
	  };
	})()`, layerID), &state)
	return state, err
}

func validateSliceNodeState(state sliceNodeState, layerID string) error {
	if state.SelectedCount != 1 || state.MatchingCount != 1 ||
		len(state.SelectedIDs) != 1 || state.SelectedIDs[0] != layerID {
		return fmt.Errorf(
			"当前选中图层不是唯一精确目标 %s（选中 %d 个，命中目标 %d 个）",
			layerID, state.SelectedCount, state.MatchingCount,
		)
	}
	return nil
}
