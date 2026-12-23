package modao

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

func (a *Automation) ExpandTree(ctx context.Context, expandIDs ...string) error {
	if err := a.waitTreeListReady(ctx, treeListReadyTimeout); err != nil {
		return err
	}
	expandedAny := false
	pageKey := a.activePage
	if a.legacyExpandedPages == nil {
		a.legacyExpandedPages = map[string]bool{}
	}
	if !a.legacyExpandedPages[pageKey] {
		// Single virtual-tree walk to find any folded legacy container rows instead of
		// 6 full top-to-bottom scroll passes on every target.
		legacyNames := map[string]bool{"AI TOOL": true, "1440": true, "1280": true}
		var foldedLegacyIDs []string
		_, scanErr := a.findTreeRowID(ctx, func(row treeRowSnapshot) bool {
			if row.Folded && legacyNames[row.Name] {
				foldedLegacyIDs = append(foldedLegacyIDs, row.ID)
			}
			return false
		})
		if scanErr != nil {
			return scanErr
		}
		for _, legacyID := range foldedLegacyIDs {
			found, err := a.expandRow(ctx, legacyID, "", 0)
			if err != nil {
				return err
			}
			if found {
				expandedAny = true
			}
		}
		a.legacyExpandedPages[pageKey] = true
	}
	for _, id := range expandIDs {
		if strings.TrimSpace(id) == "" {
			continue
		}
		found, err := a.expandRow(ctx, id, "", 0)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("图层树里找不到待展开父图层 %s", id)
		}
		expandedAny = true
	}
	if expandedAny {
		if err := a.waitTreeListReady(ctx, treeListReadyTimeout); err != nil {
			return err
		}
	}
	return nil
}

func (a *Automation) waitTreeListReady(ctx context.Context, timeout time.Duration) error {
	if timeout <= 0 {
		return fmt.Errorf("等待 D2C 图层树超时参数无效")
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stable := 0
	var last editorReadiness
	var lastErr error
	for {
		state, err := readEditorReadiness(waitCtx, a.Editor)
		if err == nil {
			last, lastErr = state, nil
			if len(state.LoginMarkers) > 0 {
				return fmt.Errorf("墨刀登录态失效：%s", strings.Join(state.LoginMarkers, " / "))
			}
			if state.EngineError {
				return fmt.Errorf("墨刀文档引擎报错或命令超时：%s", snippet(state.BodyPreview, 240))
			}
			if state.ObjectRows > 0 && len(state.Loading) == 0 {
				if _, resetErr := a.resetTreeList(waitCtx); resetErr != nil {
					lastErr = resetErr
					stable = 0
				} else if snapshot, snapshotErr := a.readTreeListSnapshot(waitCtx); snapshotErr != nil {
					lastErr = snapshotErr
					stable = 0
				} else {
					rows := 0
					for _, row := range snapshot.Rows {
						if row.Connected && row.ID != "" {
							rows++
						}
					}
					if rows > 0 {
						stable++
						if stable >= 2 {
							return nil
						}
					} else {
						stable = 0
					}
				}
			} else {
				stable = 0
			}
		} else {
			lastErr = err
			stable = 0
		}
		if waitCtx.Err() != nil {
			if lastErr != nil {
				return fmt.Errorf("等待 D2C 图层树非空失败：%w", lastErr)
			}
			return fmt.Errorf(
				"等待 D2C 图层树非空超时（%s）：rows=%d loading=%v",
				timeout, last.ObjectRows, last.Loading,
			)
		}
		select {
		case <-waitCtx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (a *Automation) expandRow(ctx context.Context, id, name string, occurrence int) (bool, error) {
	row, found, err := a.locateTreeRow(ctx, id, name, occurrence)
	if err != nil {
		return false, err
	}
	if !found {
		return false, nil
	}
	if !row.Connected {
		return false, fmt.Errorf("父图层 %s 的 DOM 节点已断开，拒绝使用旧坐标", row.ID)
	}
	// exbtn_fold is the folded-state control. A row without it is already
	// expanded (or is a leaf), so it must not be clicked again on a warm run.
	if !row.Folded {
		return true, nil
	}
	if row.FoldPoint == nil {
		return false, fmt.Errorf("父图层 %s 的展开按钮不可见，拒绝使用过期坐标", row.ID)
	}
	if err := a.Click(ctx, a.Editor, *row.FoldPoint); err != nil {
		return false, fmt.Errorf("点击父图层 %s 的展开按钮失败：%w", row.ID, err)
	}
	if err := a.waitCondition(ctx, 3*time.Second, func() (bool, error) {
		current, found, err := a.locateTreeRow(ctx, row.ID, "", 0)
		if err != nil {
			return false, err
		}
		return found && !current.Folded, nil
	}); err != nil {
		return false, fmt.Errorf("父图层 %s 未能展开：%w", row.ID, err)
	}
	return true, nil
}

func (a *Automation) rowCount(ctx context.Context) (int, error) {
	raw, err := a.Editor.Evaluate(ctx, `document.querySelectorAll('.object-row').length`)
	if err != nil {
		return 0, err
	}
	var count int
	if err := json.Unmarshal(raw, &count); err != nil {
		return 0, err
	}
	return count, nil
}

func (a *Automation) FindRow(ctx context.Context, boardID, boardName string) (Point, error) {
	row, found, err := a.locateTreeRow(ctx, boardID, boardName, 0)
	if err != nil {
		return Point{}, err
	}
	if !found {
		return Point{}, fmt.Errorf("图层树里找不到 %s (%s)", boardName, boardID)
	}
	if row.SelectPoint == nil {
		return Point{}, fmt.Errorf("图层树已找到 %s (%s)，但虚拟列表没有给出可视点击坐标", boardName, boardID)
	}
	return *row.SelectPoint, nil
}

// findExpandedRow returns a fresh location for an exact ID after expanding its
// ancestors. Slice keeps its exact-ID recovery on readiness errors; screenshots
// allow recovery only from a stale explicit parent chain.
func (a *Automation) findExpandedRow(ctx context.Context, id, name string, parents []string, recoverWithoutParents bool) (Point, error) {
	expandErr := a.ExpandTree(ctx, parents...)
	if err := ctx.Err(); err != nil {
		return Point{}, err
	}
	if expandErr != nil && (id == "" || (len(parents) == 0 && !recoverWithoutParents)) {
		return Point{}, expandErr
	}
	point, err := a.FindRow(ctx, id, name)
	if err != nil && expandErr != nil {
		return Point{}, expandErr
	}
	if err != nil && id != "" && len(parents) == 0 && ctx.Err() == nil {
		_ = a.expandFoldedRowsUntilTarget(ctx, id, name, 10)
		return a.FindRow(ctx, id, name)
	}
	return point, err
}

type treeRowSnapshot struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Connected   bool   `json:"connected"`
	Selected    bool   `json:"selected"`
	Folded      bool   `json:"folded"`
	SelectPoint *Point `json:"selectPoint"`
	FoldPoint   *Point `json:"foldPoint"`
}

type treeListSnapshot struct {
	Scroller     bool              `json:"scroller"`
	ScrollTop    float64           `json:"scrollTop"`
	ScrollHeight float64           `json:"scrollHeight"`
	ClientHeight float64           `json:"clientHeight"`
	Rows         []treeRowSnapshot `json:"rows"`
}

const treeScrollerLookup = `
  const firstTreeRow = document.querySelector('.object-row');
  const scroller = firstTreeRow?.closest('.virtual-scroller--wrapper') || firstTreeRow?.closest('.virtual-scroller');
`

const treeListSnapshotExpression = `(() => {` + treeScrollerLookup + `
  /* modao:tree-list */
  const rows = [...document.querySelectorAll('.object-row')].map((row) => {
    const rect = row.getBoundingClientRect();
    const fold = row.querySelector('[data-testid="exbtn_fold"]');
    const foldRect = fold?.getBoundingClientRect();
    const inViewport = rect.width > 0 && rect.height > 0 && rect.bottom > 32 && rect.top < innerHeight - 32;
    return {
      id: row.id || '',
      name: (row.querySelector('.object-row--layername')?.innerText || '').replace(/\s+/g, ' ').trim(),
      connected: row.isConnected,
      selected: String(row.className || '').split(/\s+/).some((name) => /selected$/.test(name)),
      folded: !!fold,
      selectPoint: inViewport ? {
        x: rect.x + Math.min(60, rect.width / 2),
        y: (Math.max(rect.top, 32) + Math.min(rect.bottom, innerHeight - 32)) / 2
      } : null,
	      foldPoint: fold && inViewport && foldRect.top >= 0 && foldRect.bottom <= innerHeight &&
	        foldRect.width > 0 && foldRect.height > 0 ? {
        x: foldRect.x + foldRect.width / 2,
        y: foldRect.y + foldRect.height / 2
      } : null
    };
	  }).filter((row) => row.id);
  return {
    scroller: !!scroller,
    scrollTop: scroller?.scrollTop || 0,
    scrollHeight: scroller?.scrollHeight || 0,
    clientHeight: scroller?.clientHeight || 0,
    rows
  };
})()`

func (a *Automation) readTreeListSnapshot(ctx context.Context) (treeListSnapshot, error) {
	var snapshot treeListSnapshot
	if err := a.evaluateInto(ctx, a.Editor, treeListSnapshotExpression, &snapshot); err != nil {
		return treeListSnapshot{}, err
	}
	return snapshot, nil
}

func (a *Automation) resetTreeList(ctx context.Context) (bool, error) {
	return a.evaluateBool(ctx, a.Editor, `(async () => {`+treeScrollerLookup+`
	  /* modao:tree-reset */
	  if (!scroller) return false;
	  scroller.scrollTop = 0;
	  await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
	  return true;
	})()`)
}

func (a *Automation) scrollTreeList(ctx context.Context, top float64) (bool, error) {
	return a.evaluateBool(ctx, a.Editor, fmt.Sprintf(`(async () => {`+treeScrollerLookup+`
	  /* modao:tree-scroll */
	  if (!scroller) return false;
	  scroller.scrollTop = %g;
	  await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
	  return true;
	})()`, top))
}

func (a *Automation) focusTreeRow(ctx context.Context, id string) error {
	focused, err := a.evaluateBool(ctx, a.Editor, fmt.Sprintf(`(async () => {
	  /* modao:tree-focus */
	  const row = [...document.querySelectorAll('.object-row')].find((node) => node.id === %q);
	  if (!row) return false;
	  row.scrollIntoView({block:'center'});
	  await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
	  return true;
	})()`, id))
	if err != nil {
		return err
	}
	if !focused {
		return fmt.Errorf("虚拟列表中找不到待定位图层 %s", id)
	}
	time.Sleep(120 * time.Millisecond)
	return nil
}

// findTreeRowID walks the virtual list without retaining coordinates across scrolls.
func (a *Automation) findTreeRowID(ctx context.Context, match func(treeRowSnapshot) bool) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	hasScroller, err := a.resetTreeList(ctx)
	if err != nil {
		return "", fmt.Errorf("重置图层虚拟列表失败：%w", err)
	}
	seen := map[string]struct{}{}
	var scrollFrom float64
	const maxSnapshots = 500
	for iteration := 0; iteration < maxSnapshots && ctx.Err() == nil; iteration++ {
		snapshot, err := a.readTreeListSnapshot(ctx)
		if err != nil {
			return "", fmt.Errorf("读取图层虚拟列表失败：%w", err)
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		for _, row := range snapshot.Rows {
			if !row.Connected || row.ID == "" {
				continue
			}
			if _, exists := seen[row.ID]; exists {
				continue
			}
			seen[row.ID] = struct{}{}
			if match(row) {
				return row.ID, nil
			}
		}
		maxTop := snapshot.ScrollHeight - snapshot.ClientHeight
		if !hasScroller || !snapshot.Scroller || maxTop-snapshot.ScrollTop <= 1 || iteration+1 == maxSnapshots {
			break
		}
		// scrollTreeList waits for two animation frames, but only the next
		// snapshot can confirm that assigning scrollTop actually moved the list.
		if iteration > 0 && snapshot.ScrollTop <= scrollFrom+1 {
			break
		}
		scrollFrom = snapshot.ScrollTop
		step := max(240, min(600, snapshot.ClientHeight*0.75))
		moved, err := a.scrollTreeList(ctx, min(maxTop, scrollFrom+step))
		if err != nil {
			return "", fmt.Errorf("滚动图层虚拟列表失败：%w", err)
		}
		if !moved {
			break
		}
	}
	return "", ctx.Err()
}

func (a *Automation) locateTreeRow(ctx context.Context, id, name string, occurrence int) (treeRowSnapshot, bool, error) {
	nameOccurrence := 0
	matchedID, err := a.findTreeRowID(ctx, func(row treeRowSnapshot) bool {
		if id != "" {
			return row.ID == id
		}
		if row.Name != name {
			return false
		}
		matches := nameOccurrence == occurrence
		nameOccurrence++
		return matches
	})
	if err != nil || matchedID == "" {
		return treeRowSnapshot{}, false, err
	}
	if err := a.focusTreeRow(ctx, matchedID); err != nil {
		return treeRowSnapshot{}, false, err
	}
	focused, err := a.readTreeListSnapshot(ctx)
	if err != nil {
		return treeRowSnapshot{}, false, err
	}
	for _, candidate := range focused.Rows {
		if candidate.Connected && candidate.ID == matchedID {
			return candidate, true, nil
		}
	}
	return treeRowSnapshot{}, false, fmt.Errorf("图层 %s 已命中但滚动后从虚拟列表消失，拒绝使用过期坐标", matchedID)
}
