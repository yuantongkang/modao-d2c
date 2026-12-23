package modao

import (
	"context"
	"fmt"
	"time"
)

func (a *Automation) selectTreeRow(ctx context.Context, id, name string) error {
	row, found, err := a.locateTreeRow(ctx, id, name, 0)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("图层树里找不到 %s (%s)", name, id)
	}
	if !row.Connected {
		return fmt.Errorf("图层 %s 的 DOM 节点已断开，拒绝使用旧坐标", id)
	}
	if row.Selected {
		if err := a.clearTreeSelection(ctx, id); err != nil {
			return err
		}
		row, found, err = a.locateTreeRow(ctx, id, name, 0)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("取消选中后重新定位图层 %s 失败", id)
		}
	}
	if row.SelectPoint == nil {
		return fmt.Errorf("目标图层 %s 已定位但点击坐标不可见", id)
	}
	if err := a.Click(ctx, a.Editor, *row.SelectPoint); err != nil {
		return fmt.Errorf("点击目标图层 %s 失败：%w", id, err)
	}
	if err := a.waitCondition(ctx, 10*time.Second, func() (bool, error) {
		selectedID, err := a.readSelectedTreeRowID(ctx)
		if err != nil {
			return false, err
		}
		return selectedID == id, nil
	}); err != nil {
		return fmt.Errorf(
			"目标画板 %s 未被选中：%w（%s）",
			id, err, a.treeSelectionDiagnostic(ctx),
		)
	}
	return nil
}

func (a *Automation) clearTreeSelection(ctx context.Context, id string) error {
	modeReady, err := a.d2cPlusModeReady(ctx)
	if err != nil {
		return fmt.Errorf("清空图层选择前无法确认 D2C⁺ 模式：%w", err)
	}
	if !modeReady {
		return fmt.Errorf("清空图层选择前 D2C⁺ 模式未就绪")
	}
	if err := a.pressEscape(ctx); err != nil {
		return fmt.Errorf("发送 Escape 清空图层选择失败：%w", err)
	}
	if err := a.waitCondition(ctx, 2*time.Second, func() (bool, error) {
		selectedID, err := a.readSelectedTreeRowID(ctx)
		if err != nil {
			return false, err
		}
		return selectedID == "", nil
	}); err != nil {
		// When shareUrl carried ?item-id=<target>, initial keyboard focus may not
		// be on the canvas, so Escape is ignored. Click a safe corner of the canvas
		// (to hand focus to WebGL canvas and deselect) then press Escape again,
		// only when the parent context is still live (preserving fast unit-test bounds).
		if ctx.Err() == nil {
			if corner, cornerErr := a.findPoint(ctx, a.Editor, `(() => {
			  const canvas = document.querySelector('canvas');
			  if (!canvas) return null;
			  const r = canvas.getBoundingClientRect();
			  if (r.width < 40 || r.height < 40) return null;
			  return {x: r.x + 12, y: r.y + 12};
			})()`); cornerErr == nil && corner != nil {
				_ = a.Click(ctx, a.Editor, *corner)
				time.Sleep(150 * time.Millisecond)
			}
			_, _ = a.Editor.Evaluate(ctx, `(() => {
			  if (document.activeElement && typeof document.activeElement.blur === 'function') {
			    document.activeElement.blur();
			  }
			  const canvas = document.querySelector('canvas');
			  if (canvas) {
			    if (!canvas.hasAttribute('tabindex')) canvas.setAttribute('tabindex', '-1');
			    canvas.focus?.();
			  }
			})()`)
			if escErr := a.pressEscape(ctx); escErr == nil {
				err = a.waitCondition(ctx, 2*time.Second, func() (bool, error) {
					selectedID, readErr := a.readSelectedTreeRowID(ctx)
					if readErr != nil {
						return false, readErr
					}
					return selectedID == "", nil
				})
			}
			if err != nil && ctx.Err() == nil && id != "" {
				if stillSelected, readErr := a.readSelectedTreeRowID(ctx); readErr == nil && stillSelected == id {
					if otherPoint := a.findOtherVisibleTreeRowPoint(ctx, id); otherPoint != nil {
						if clickErr := a.Click(ctx, a.Editor, *otherPoint); clickErr == nil {
							err = a.waitCondition(ctx, 2*time.Second, func() (bool, error) {
								selectedID, selErr := a.readSelectedTreeRowID(ctx)
								if selErr != nil {
									return false, selErr
								}
								return selectedID != id, nil
							})
						}
					}
				}
			}
		}
		if err != nil {
			return fmt.Errorf("Escape 未清空图层选择，拒绝重复点击已选图层：%w（%s）", err, a.treeSelectionDiagnostic(ctx))
		}
	}
	modeReady, err = a.d2cPlusModeReady(ctx)
	if err != nil {
		return fmt.Errorf("清空图层选择后无法确认 D2C⁺ 模式：%w", err)
	}
	if !modeReady {
		return fmt.Errorf("Escape 清空图层选择后 D2C⁺ 模式不再就绪，拒绝继续采稿（%s）", a.treeSelectionDiagnostic(ctx))
	}
	return nil
}

func (a *Automation) findOtherVisibleTreeRowPoint(ctx context.Context, excludeID string) *Point {
	pick := func(snapshot treeListSnapshot) *Point {
		for _, row := range snapshot.Rows {
			if row.Connected && row.ID != "" && row.ID != excludeID && row.SelectPoint != nil {
				p := *row.SelectPoint
				return &p
			}
		}
		return nil
	}
	if snapshot, err := a.readTreeListSnapshot(ctx); err == nil {
		if point := pick(snapshot); point != nil {
			return point
		}
	}
	if _, err := a.resetTreeList(ctx); err == nil {
		if snapshot, snapErr := a.readTreeListSnapshot(ctx); snapErr == nil {
			if point := pick(snapshot); point != nil {
				return point
			}
		}
	}
	return nil
}

func (a *Automation) readSelectedTreeRowID(ctx context.Context) (string, error) {
	var selected struct {
		ID string `json:"id"`
	}
	if err := a.evaluateInto(ctx, a.Editor, `(() => {
	  const row = document.querySelector('.object-row__selected') ||
	    document.querySelector('.object-row[class*="selected"]');
	  return {id: row?.id || ''};
	})()`, &selected); err != nil {
		return "", err
	}
	return selected.ID, nil
}

func (a *Automation) treeSelectionDiagnostic(ctx context.Context) string {
	var state struct {
		SelectedID   string  `json:"selectedId"`
		SelectedName string  `json:"selectedName"`
		SelectedPage string  `json:"selectedPage"`
		D2CGroup     string  `json:"d2cGroup"`
		Rows         int     `json:"rows"`
		ScrollTop    float64 `json:"scrollTop"`
	}
	diagnosticCtx, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancel()
	if err := a.evaluateInto(diagnosticCtx, a.Editor, `(() => {
	  const clean = (value) => (value || '').replace(/\s+/g, ' ').trim();
	  const selected = document.querySelector('.object-row__selected') ||
	    document.querySelector('.object-row[class*="selected"]');
	  const scroller = document.querySelector('.virtual-scroller--wrapper') || document.querySelector('.virtual-scroller');
	  return {
	    selectedId: selected?.id || '',
	    selectedName: clean(selected?.querySelector('.object-row--layername')?.innerText).slice(0, 80),
	    selectedPage: clean(document.querySelector('.tree-node-selected')?.textContent).slice(0, 80),
	    d2cGroup: clean(document.querySelector('.right-panel--tab-d2c-group')?.textContent).slice(0, 80),
	    rows: document.querySelectorAll('.object-row').length,
	    scrollTop: scroller?.scrollTop || 0
	  };
	})()`, &state); err != nil {
		return "选择诊断不可用"
	}
	if state.SelectedID == "" {
		state.SelectedID = "none"
	}
	return fmt.Sprintf(
		"selected=%s selectedName=%q page=%q d2c=%q rows=%d scrollTop=%.0f",
		state.SelectedID, state.SelectedName, state.SelectedPage, state.D2CGroup, state.Rows, state.ScrollTop,
	)
}

// prepareCapturePage verifies the requested page after entering D2C⁺, which
// can replace the editor tree or its selected page. It never selects a layer.
func (a *Automation) prepareCapturePage(ctx context.Context, page string) error {
	if err := a.EnsureD2CPlus(ctx); err != nil {
		return err
	}
	if page != "" {
		return a.SelectPage(ctx, page)
	}
	return nil
}

func (a *Automation) prepareTarget(ctx context.Context, target Target) error {
	if err := a.prepareCapturePage(ctx, target.Page); err != nil {
		return err
	}
	expandIDs := target.ExpansionIDs()
	expandErr := a.ExpandTree(ctx, expandIDs...)
	if expandErr != nil && len(expandIDs) > 0 && target.ID != "" && ctx.Err() == nil {
		// If a stale or already-scrolled parent ID wasn't found during ExpandTree,
		// check whether the exact target row is already mounted in the tree.
		if _, found, locErr := a.locateTreeRow(ctx, target.ID, target.Name, 0); locErr == nil && found {
			return nil
		}
	}
	if expandErr != nil {
		return expandErr
	}
	if len(expandIDs) == 0 && target.ID != "" && ctx.Err() == nil {
		if _, found, locErr := a.locateTreeRow(ctx, target.ID, target.Name, 0); locErr == nil && !found && ctx.Err() == nil {
			_ = a.expandFoldedRowsUntilTarget(ctx, target.ID, target.Name, 10)
		}
	}
	return nil
}

func (a *Automation) expandFoldedRowsUntilTarget(ctx context.Context, targetID, targetName string, limit int) error {
	if targetID == "" || limit <= 0 || ctx.Err() != nil {
		return nil
	}
	tried := make(map[string]struct{}, limit)
	for attempt := 0; attempt < limit && ctx.Err() == nil; attempt++ {
		foldedID, found, err := a.nextFoldedTreeRowID(ctx, tried)
		if err != nil || !found || foldedID == "" {
			return err
		}
		tried[foldedID] = struct{}{}
		expanded, expandErr := a.expandRow(ctx, foldedID, "", 0)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if expandErr == nil && expanded {
			if _, hit, locErr := a.locateTreeRow(ctx, targetID, targetName, 0); locErr == nil && hit {
				return nil
			}
		}
	}
	return nil
}

func (a *Automation) nextFoldedTreeRowID(ctx context.Context, skip map[string]struct{}) (string, bool, error) {
	id, err := a.findTreeRowID(ctx, func(row treeRowSnapshot) bool {
		_, skipped := skip[row.ID]
		return row.Folded && !skipped
	})
	return id, id != "", err
}

func (a *Automation) SelectTarget(ctx context.Context, target Target) error {
	if err := a.prepareTarget(ctx, target); err != nil {
		return err
	}
	return a.selectTreeRow(ctx, target.ID, target.Name)
}
