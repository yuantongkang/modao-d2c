package modao

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/browser/cdp"
)

func (a *Automation) Boards(ctx context.Context, filter string) ([]Board, error) {
	expression := `(async () => {` + treeScrollerLookup + `
	  if (scroller) scroller.scrollTop = 0;
	  await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
	  const found = new Map();
	  for (let i = 0; i < 500; i++) {
	    for (const row of document.querySelectorAll('.object-row')) {
	      const name = (row.querySelector('.object-row--layername')?.innerText || '').trim();
	      if (!row.id || !name) continue;
	      found.set(row.id, { id: row.id, name, layer: String(row.className || '') });
	    }
	    if (!scroller) break;
	    const before = scroller.scrollTop;
	    scroller.scrollTop = before + 350;
	    await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
	    if (scroller.scrollTop === before) break;
	  }
	  return [...found.values()];
	})()`
	var boards []Board
	if err := a.evaluateInto(ctx, a.Editor, expression, &boards); err != nil {
		return nil, err
	}
	if len(boards) == 0 {
		return nil, fmt.Errorf("没有枚举到任何图层行")
	}
	filter = strings.TrimSpace(filter)
	if filter != "" {
		total := len(boards)
		filtered := boards[:0]
		for _, board := range boards {
			if strings.Contains(board.Name, filter) || strings.Contains(board.ID, filter) {
				filtered = append(filtered, board)
			}
		}
		boards = filtered
		if len(boards) == 0 {
			return nil, fmt.Errorf("已枚举 %d 个图层，但没有匹配 %q 的名称或节点 id", total, filter)
		}
	}
	return boards, nil
}

// SelectPage selects an exact page-tree label and verifies the editor has a
// non-empty, stable layer tree before returning. It never falls back to a
// similarly named page.
func (a *Automation) SelectPage(ctx context.Context, pageName string) error {
	pageName = strings.TrimSpace(pageName)
	if pageName == "" {
		return fmt.Errorf("页面名称不能为空")
	}
	var pageState struct {
		Found          bool     `json:"found"`
		Text           string   `json:"text"`
		Selected       bool     `json:"selected"`
		CandidateCount int      `json:"candidateCount"`
		VisiblePages   []string `json:"visiblePages"`
		X              float64  `json:"x"`
		Y              float64  `json:"y"`
	}
	if err := a.evaluateInto(ctx, a.Editor, fmt.Sprintf(`(() => {
	  const wanted = %q;
	  const clean = (value) => (value || '').replace(/\s+/g, ' ').trim();
	  const all = [];
	  const visit = (root) => {
	    for (const node of root.querySelectorAll('*')) {
	      all.push(node);
	      if (node.shadowRoot) visit(node.shadowRoot);
	    }
	  };
	  visit(document);
	  const visible = (node) => {
	    const rect = node.getBoundingClientRect();
	    return rect.width > 0 && rect.height > 0;
	  };
	  const labels = all.filter((node) =>
	    String(node.className || '').includes('label-editable--value') &&
	    clean(node.textContent) === wanted && visible(node));
	  const treeNodes = all.filter((node) =>
	    /(^|\s)tree-node($|\s)|tree-node-selected/.test(String(node.className || '')) &&
	    clean(node.textContent) === wanted && visible(node));
	  const nodes = labels.length > 0 ? labels : treeNodes;
	  const visiblePages = all
	    .filter((node) => String(node.className || '').includes('label-editable--value') && visible(node))
	    .map((node) => clean(node.textContent))
	    .filter(Boolean);
	  if (nodes.length === 0) {
	    return {found:false, text:'', selected:false, candidateCount:0, visiblePages:[...new Set(visiblePages)].slice(0,30)};
	  }
	  nodes.sort((a,b) => {
	    const ar = a.getBoundingClientRect(), br = b.getBoundingClientRect();
	    return ar.width * ar.height - br.width * br.height;
	  });
	  const node = nodes[0];
	  const selectedNode = node.closest('.tree-node-selected, [aria-selected="true"]');
	  node.scrollIntoView({block:'center'});
	  const rect = node.getBoundingClientRect();
	  return {
	    found:true,
	    text:clean(node.textContent),
	    selected:Boolean(selectedNode),
	    candidateCount:nodes.length,
	    visiblePages:[...new Set(visiblePages)].slice(0,30),
	    x:rect.x + rect.width / 2,
	    y:rect.y + rect.height / 2
	  };
	})()`, pageName), &pageState); err != nil {
		return err
	}
	if !pageState.Found {
		return fmt.Errorf("页面树里找不到精确名称 %q；可见页面：%v", pageName, pageState.VisiblePages)
	}
	if pageState.CandidateCount != 1 {
		return fmt.Errorf("页面名称 %q 不唯一（命中 %d 个可见节点），拒绝猜测", pageName, pageState.CandidateCount)
	}
	if !pageState.Selected {
		if err := a.Click(ctx, a.Editor, Point{X: pageState.X, Y: pageState.Y}); err != nil {
			return err
		}
	}
	requiredStreak := 2
	if pageState.Selected {
		// Page is already selected; one live readiness verification confirms no
		// loading overlay or engine error without burning an extra 500ms sleep.
		requiredStreak = 1
	}
	var last editorPageState
	var lastErr error
	readyStreak := 0
	deadline := time.Now().Add(45 * time.Second)
	for {
		state, err := readEditorPageState(ctx, a.Editor)
		last, lastErr = state, err
		if err == nil {
			if pageSelectionMatches(state.SelectedPages, pageName) && state.ObjectRows > 0 && len(state.Loading) == 0 && !state.EngineError {
				readyStreak++
				if readyStreak >= requiredStreak {
					a.activePage = pageName
					return nil
				}
			} else {
				readyStreak = 0
			}
		} else {
			readyStreak = 0
		}
		if time.Now().After(deadline) {
			if lastErr != nil {
				return fmt.Errorf("页面 %q 选择后未就绪：%w", pageName, lastErr)
			}
			return fmt.Errorf(
				"页面 %q 选择后未就绪：selected=%v rows=%d loading=%v",
				pageName, last.SelectedPages, last.ObjectRows, last.Loading,
			)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
}

type editorPageState struct {
	SelectedPages []string `json:"selectedPages"`
	ObjectRows    int      `json:"objectRows"`
	Loading       []string `json:"loading"`
	EngineError   bool     `json:"engineError"`
}

func readEditorPageState(ctx context.Context, editor cdp.Page) (editorPageState, error) {
	raw, err := editor.Evaluate(ctx, `JSON.stringify((() => {
	  const clean = (value) => (value || '').replace(/\s+/g, ' ').trim();
	  const all = [];
	  const visit = (root) => {
	    for (const node of root.querySelectorAll('*')) {
	      all.push(node);
	      if (node.shadowRoot) visit(node.shadowRoot);
	    }
	  };
	  visit(document);
	  const visible = (node) => {
	    const rect = node.getBoundingClientRect();
	    return rect.width > 0 && rect.height > 0;
	  };
	  const body = document.body?.innerText || '';
	  return {
	    selectedPages: all.filter((node) => {
	      const className = String(node.className || '');
	      return (className.split(/\s+/).includes('tree-node-selected') ||
	        node.getAttribute?.('aria-selected') === 'true') && visible(node);
	    }).map((node) => clean(node.textContent)).filter(Boolean),
	    objectRows: all.filter((node) => String(node.className || '').split(/\s+/).includes('object-row')).length,
	    loading: all.filter((node) => node.children.length === 0 && visible(node) &&
	      /^(文档初始化|加载用户配置|文档数据解析|字体数据加载|首次绘制)$/.test(clean(node.textContent)))
	      .map((node) => clean(node.textContent)),
	    engineError: /遇到未知异常|F_Get cmdNum timed out/.test(body)
	  };
	})())`)
	if err != nil {
		return editorPageState{}, err
	}
	var payload string
	if err := json.Unmarshal(raw, &payload); err != nil {
		return editorPageState{}, err
	}
	var state editorPageState
	if err := json.Unmarshal([]byte(payload), &state); err != nil {
		return editorPageState{}, err
	}
	return state, nil
}

func pageSelectionMatches(selected []string, wanted string) bool {
	wanted = strings.TrimSpace(wanted)
	for _, value := range selected {
		if strings.TrimSpace(value) == wanted {
			return true
		}
	}
	return false
}
