package modao

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/browser/cdp"
	"github.com/yuantongkang/modao-d2c/internal/report"
	versioninfo "github.com/yuantongkang/modao-d2c/internal/version"
)

type HistoryVersion struct {
	Index   int     `json:"index"`
	Title   *string `json:"title"`
	Date    *string `json:"date"`
	Author  *string `json:"author"`
	Current bool    `json:"current"`
	Raw     string  `json:"raw"`
}

type HistoryPanel struct {
	Title        *string  `json:"title"`
	Container    string   `json:"containerClass,omitempty"`
	SelectorHits []string `json:"selectorHits"`
	PanelText    string   `json:"panelText,omitempty"`
}

type HistoryReport struct {
	SchemaVersion   int                     `json:"schemaVersion"`
	ToolVersion     string                  `json:"toolVersion"`
	MetricVersion   int                     `json:"metricVersion"`
	Board           string                  `json:"board"`
	CapturedAt      string                  `json:"capturedAt"`
	Reachable       bool                    `json:"reachable"`
	Panel           HistoryPanel            `json:"panel"`
	Versions        []HistoryVersion        `json:"versions"`
	Preview         string                  `json:"preview,omitempty"`
	PreviewVersion  string                  `json:"previewVersion,omitempty"`
	PreviewEvidence *HistoryPreviewEvidence `json:"previewEvidence,omitempty"`
}

type HistoryPreviewEvidence struct {
	VersionText   string `json:"versionText"`
	BackToCurrent bool   `json:"backToCurrent"`
	Switching     bool   `json:"switching"`
	MatchedItems  int    `json:"matchedItems"`
	MatchedClass  string `json:"matchedClass,omitempty"`
	SelectedClass string `json:"selectedClass,omitempty"`
}

func (a *Automation) HistoryList(ctx context.Context, board Target, outDir string) (HistoryReport, error) {
	// Selecting a board enters D2C+ and hides the document-level history
	// entries. History is file-scoped, so list it before any board capture.
	if err := a.ensureHistoryEditor(ctx); err != nil {
		return HistoryReport{}, err
	}
	if err := a.ensureCurrentHistoryVersion(ctx); err != nil {
		return HistoryReport{}, err
	}
	if err := a.openHistoryPanel(ctx); err != nil {
		return HistoryReport{}, err
	}
	var panel struct {
		PanelHits int    `json:"panelHits"`
		Title     string `json:"title"`
		Container string `json:"containerClass"`
		PanelText string `json:"panelText"`
		Items     []struct {
			Text    string `json:"text"`
			Title   string `json:"title"`
			Date    string `json:"date"`
			Author  string `json:"author"`
			Current bool   `json:"current"`
		} `json:"items"`
	}
	if err := a.historyEvaluateInto(ctx, `(() => {
	  const panel = document.querySelector('.right-history--container, .right-history-coder--container');
	  const title = document.querySelector('.right-history--title, .right-history--header');
	  const items = [...document.querySelectorAll('.history-item')].map(el => ({
	    text: (el.innerText || '').trim().slice(0, 4000),
	    title: (el.querySelector('.history-item--title, .history-item--auto-time, .history-item--time')?.innerText || '').trim(),
	    date: (el.querySelector('.history-item--auto-time, .history-item--time')?.innerText || '').trim(),
	    author: (el.querySelector('.history-item--user')?.innerText || '').trim(),
	    current: String(el.className || '').includes('history-item-is-current')
	  }));
	  return {
	    panelHits: document.querySelectorAll('.right-history--container, .right-history-coder--container').length,
	    title: (title?.innerText || '').trim().slice(0, 80),
	    containerClass: String(panel?.className || '').slice(0, 160),
	    panelText: (panel?.innerText || '').trim().slice(0, 4000),
	    items
	  };
	})()`, &panel); err != nil {
		return HistoryReport{}, err
	}
	if panel.PanelHits == 0 {
		return HistoryReport{}, fmt.Errorf("历史面板不可达")
	}
	if len(panel.Items) == 0 {
		return HistoryReport{}, fmt.Errorf("历史面板已打开但没有版本条目")
	}
	title := panel.Title
	itemContainer := panel.Container
	reportValue := HistoryReport{
		SchemaVersion: versioninfo.SchemaVersion, ToolVersion: versioninfo.Version, MetricVersion: versioninfo.MetricVersion,
		Board: board.Name, CapturedAt: time.Now().UTC().Format(time.RFC3339Nano), Reachable: true,
		Panel: HistoryPanel{Title: &title, Container: itemContainer,
			SelectorHits: []string{"right-history--container"}, PanelText: panel.PanelText},
		Versions: make([]HistoryVersion, 0, len(panel.Items)),
	}
	for index, item := range panel.Items {
		var itemTitle, itemDate, itemAuthor *string
		if strings.TrimSpace(item.Title) != "" {
			value := item.Title
			itemTitle = &value
		}
		if strings.TrimSpace(item.Date) != "" {
			value := item.Date
			itemDate = &value
		}
		if strings.TrimSpace(item.Author) != "" {
			value := item.Author
			itemAuthor = &value
		}
		reportValue.Versions = append(reportValue.Versions, HistoryVersion{
			Index: index, Title: itemTitle, Date: itemDate, Author: itemAuthor,
			Current: item.Current, Raw: item.Text,
		})
	}
	if outDir != "" {
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			return HistoryReport{}, err
		}
		if err := a.ensureHistoryEditor(ctx); err != nil {
			return HistoryReport{}, fmt.Errorf("历史面板截图前重新确认编辑器失败：%w", err)
		}
		preview := filepath.Join(outDir, "history-panel.png")
		data, err := a.stableScreenshot(ctx, 3*time.Second)
		if err != nil {
			return HistoryReport{}, err
		}
		if err := saveScreenshot(preview, data); err != nil {
			return HistoryReport{}, err
		}
		reportValue.Preview = preview
		if err := report.WriteJSON(filepath.Join(outDir, "history.json"), reportValue); err != nil {
			return HistoryReport{}, err
		}
	}
	return reportValue, nil
}

func (a *Automation) openHistoryPanel(ctx context.Context) error {
	already, err := a.historyEvaluateBool(ctx, `!!document.querySelector('.right-history--container, .right-history-coder--container')`)
	if err != nil {
		return err
	}
	if already {
		return nil
	}
	state, err := a.historyMenuState(ctx)
	if err != nil {
		return err
	}
	if !state.MenuOpen {
		// The hamburger is part of the editor frame. Use one real mouse event:
		// repeatedly clicking it toggles an already-open menu closed again.
		point, err := a.historyHamburgerPoint(ctx)
		if err != nil {
			return err
		}
		if err := a.Click(ctx, a.Editor, *point); err != nil {
			return fmt.Errorf("打开顶栏菜单失败：%w", err)
		}
		state, err = a.waitHistoryMenuState(ctx, 5*time.Second, func(value historyMenuState) bool {
			return value.MenuOpen
		})
		if err != nil {
			return err
		}
	}
	if state.History == nil && state.ViewHistory == nil && state.View != nil {
		// Some editor modes expose document history under the View submenu.
		if err := a.Hover(ctx, a.Editor, *state.View); err != nil {
			return fmt.Errorf("展开视图菜单失败：%w", err)
		}
		state, err = a.waitHistoryMenuState(ctx, 5*time.Second, func(value historyMenuState) bool {
			return value.History != nil || value.ViewHistory != nil
		})
		if err != nil {
			return err
		}
	}
	if state.History == nil && state.ViewHistory == nil {
		if state.D2CPlus {
			return fmt.Errorf("历史版本入口不可达：编辑器处于 D2C⁺ 模式，历史列表阶段不得先选择图层（可见菜单=%v）", state.Labels)
		}
		return fmt.Errorf("历史版本入口不可达（可见菜单=%v）", state.Labels)
	}
	if state.ViewHistory == nil {
		if err := a.Hover(ctx, a.Editor, *state.History); err != nil {
			return fmt.Errorf("悬停历史版本菜单失败：%w", err)
		}
		state, err = a.waitHistoryMenuState(ctx, 6*time.Second, func(value historyMenuState) bool {
			return value.ViewHistory != nil
		})
		if err != nil {
			return err
		}
	}
	if state.ViewHistory == nil {
		return fmt.Errorf("查看历史版本入口不可达（可见菜单=%v）", state.Labels)
	}
	if err := a.Click(ctx, a.Editor, *state.ViewHistory); err != nil {
		return fmt.Errorf("打开历史面板失败：%w", err)
	}
	if err := a.waitHistoryPanelReady(ctx, 30*time.Second); err != nil {
		var state struct {
			PanelHits int    `json:"panelHits"`
			Items     int    `json:"items"`
			Text      string `json:"text"`
		}
		_ = a.historyEvaluateInto(ctx, `(() => {
		  const panel = document.querySelector('.right-history--container, .right-history-coder--container');
		  return {
		    panelHits: document.querySelectorAll('.right-history--container, .right-history-coder--container').length,
		    items: document.querySelectorAll('.history-item').length,
		    text: (panel?.innerText || document.body?.innerText || '').replace(/\s+/g, ' ').trim().slice(0, 500)
		  };
		})()`, &state)
		return fmt.Errorf(
			"历史面板未就绪：%w（panelHits=%d items=%d text=%q）",
			err, state.PanelHits, state.Items, state.Text,
		)
	}
	return nil
}

type historyMenuState struct {
	MenuOpen    bool     `json:"menuOpen"`
	D2CPlus     bool     `json:"d2cPlus"`
	History     *Point   `json:"history"`
	ViewHistory *Point   `json:"viewHistory"`
	View        *Point   `json:"view"`
	Labels      []string `json:"labels"`
}

func (a *Automation) historyMenuState(ctx context.Context) (historyMenuState, error) {
	var state historyMenuState
	err := a.historyEvaluateInto(ctx, `(() => {
	  const all = [];
	  const visit = (root) => {
	    for (const node of root.querySelectorAll('*')) {
	      all.push(node);
	      if (node.shadowRoot) visit(node.shadowRoot);
	    }
	  };
	  visit(document);
	  const clean = (value) => (value || '').replace(/\s+/g, ' ').trim();
	  const visible = (node) => {
	    const rect = node.getBoundingClientRect();
	    return rect.width > 0 && rect.height > 0;
	  };
	  const pointFor = (wanted, contains = false) => {
	    const nodes = all.filter((node) => {
	      const text = clean(node.textContent);
	      if (!text || text.length > 200) return false;
	      if (contains ? !text.includes(wanted) : text !== wanted) return false;
	      if (!visible(node)) return false;
	      const rect = node.getBoundingClientRect();
	      return rect.x < 900 && rect.y < 700;
	    });
	    nodes.sort((left, right) => {
	      const lr = left.getBoundingClientRect(), rr = right.getBoundingClientRect();
	      return (left.children.length - right.children.length) ||
	        (lr.width * lr.height - rr.width * rr.height);
	    });
	    const node = nodes[0];
	    if (!node) return null;
	    const rect = node.getBoundingClientRect();
	    return {x:rect.x + rect.width / 2, y:rect.y + rect.height / 2};
	  };
	  const history = pointFor('历史版本');
	  const viewHistory = pointFor('查看历史版本');
	  const view = pointFor('视图');
	  const labels = all
	    .filter((node) => {
	      if (node.children.length !== 0 || !visible(node)) return false;
	      const rect = node.getBoundingClientRect();
	      return rect.x < 900 && rect.y < 700;
	    })
	    .map((node) => clean(node.textContent))
	    .filter((text) => text && text.length <= 40 &&
	      /历史|视图|偏好|导出|快捷键|深度搜索/.test(text));
	  return {
	    menuOpen: !!(history || viewHistory || view || pointFor('深度搜索') ||
	      pointFor('快捷键指南') || pointFor('导出')),
	    d2cPlus: !!document.querySelector('.right-panel--tab-d2c-arrow'),
	    history,
	    viewHistory,
	    view,
	    labels: [...new Set(labels)].slice(0, 40)
	  };
	})()`, &state)
	return state, err
}

func (a *Automation) waitHistoryMenuState(ctx context.Context, timeout time.Duration, accept func(historyMenuState) bool) (historyMenuState, error) {
	deadline := time.Now().Add(timeout)
	var last historyMenuState
	for {
		state, err := a.historyMenuState(ctx)
		if err != nil {
			return last, err
		}
		last = state
		if accept == nil || accept(state) {
			return state, nil
		}
		if time.Now().After(deadline) {
			return last, nil
		}
		select {
		case <-ctx.Done():
			return last, ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func (a *Automation) historyHamburgerPoint(ctx context.Context) (*Point, error) {
	point, err := a.historyFindPoint(ctx, `(() => {
	  const visible = (node) => {
	    const rect = node.getBoundingClientRect();
	    return rect.width > 0 && rect.height > 0;
	  };
	  const buttons = [...document.querySelectorAll('.px-icon-button')]
	    .filter((node) => visible(node) && node.getBoundingClientRect().x < 160 &&
	      node.getBoundingClientRect().y < 80)
	    .sort((left, right) => left.getBoundingClientRect().x - right.getBoundingClientRect().x);
	  const button = buttons.length > 1 ? buttons[1] : buttons[0];
	  if (!button) return null;
	  const rect = button.getBoundingClientRect();
	  return {x:rect.x + rect.width / 2, y:rect.y + rect.height / 2};
	})()`)
	if err != nil {
		return nil, err
	}
	if point == nil {
		// Keep the verified coordinate as a fallback for UI revisions that drop
		// the px-icon-button class.
		return &Point{X: 52, Y: 24}, nil
	}
	return point, nil
}

func (a *Automation) waitHistoryPanelReady(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		ok, err := a.historyEvaluateBool(ctx, `document.querySelectorAll('.history-item').length > 0`)
		if err == nil && ok {
			return nil
		}
		if err != nil {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("等待历史条目超时（%s）", timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (a *Automation) findTextPoint(ctx context.Context, text string, contains bool) (*Point, error) {
	expression := fmt.Sprintf(`(() => {
	  const wanted = %q, useContains = %t;
	  const all = [];
	  const visit = (root) => {
	    for (const node of root.querySelectorAll('*')) {
	      all.push(node);
	      if (node.shadowRoot) visit(node.shadowRoot);
	    }
	  };
	  visit(document);
	  const nodes = all.filter(el => {
	    const value = (el.textContent || '').trim();
	    if (!value || value.length > 200) return false;
	    if (useContains ? !value.includes(wanted) : value !== wanted) return false;
	    const r = el.getBoundingClientRect();
	    return r.width > 0 && r.height > 0;
	  });
	  nodes.sort((a,b) => a.children.length - b.children.length);
	  const el = nodes[0];
	  if (!el) return null;
	  const r = el.getBoundingClientRect();
	  return {x:r.x+r.width/2,y:r.y+r.height/2};
	})()`, text, contains)
	return a.findPoint(ctx, a.Editor, expression)
}

func (a *Automation) ensureHistoryEditor(ctx context.Context) error {
	if a == nil || a.Editor == nil {
		return fmt.Errorf("历史操作前没有编辑器 frame")
	}
	if _, err := a.Editor.Evaluate(ctx, `true`); err == nil {
		return nil
	} else if !historyFrameDetached(err) {
		return err
	}
	attacher, ok := a.Page.(cdp.FrameAttacher)
	if !ok {
		return fmt.Errorf("编辑器 frame 已分离，且当前页面不支持重新附着")
	}
	editor, err := attacher.AttachFrame(ctx, "ps.modao.cc")
	if err != nil {
		return fmt.Errorf("编辑器 frame 已分离，重新附着失败：%w", err)
	}
	if !isEditorURL(editor.URL()) {
		return fmt.Errorf("编辑器 frame 重新附着后 URL 不属于墨刀设计页")
	}
	a.Editor = editor
	if err := a.waitEditorReady(ctx, 90*time.Second); err != nil {
		return fmt.Errorf("编辑器 frame 已重新附着，但文档未就绪：%w", err)
	}
	return nil
}

func historyFrameDetached(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "页面或 frame 已分离") ||
		strings.Contains(message, "page or frame detached") ||
		strings.Contains(message, "inspector.detached") ||
		strings.Contains(message, "target closed") ||
		strings.Contains(message, "session closed")
}

func (a *Automation) historyEvaluateInto(ctx context.Context, expression string, target any) error {
	err := a.evaluateInto(ctx, a.Editor, expression, target)
	if err == nil || !historyFrameDetached(err) {
		return err
	}
	if attachErr := a.ensureHistoryEditor(ctx); attachErr != nil {
		return fmt.Errorf("%w；%v", err, attachErr)
	}
	return a.evaluateInto(ctx, a.Editor, expression, target)
}

func (a *Automation) historyEvaluateBool(ctx context.Context, expression string) (bool, error) {
	ok, err := a.evaluateBool(ctx, a.Editor, expression)
	if err == nil || !historyFrameDetached(err) {
		return ok, err
	}
	if attachErr := a.ensureHistoryEditor(ctx); attachErr != nil {
		return false, fmt.Errorf("%w；%v", err, attachErr)
	}
	return a.evaluateBool(ctx, a.Editor, expression)
}

func (a *Automation) historyFindPoint(ctx context.Context, expression string) (*Point, error) {
	point, err := a.findPoint(ctx, a.Editor, expression)
	if err == nil || !historyFrameDetached(err) {
		return point, err
	}
	if attachErr := a.ensureHistoryEditor(ctx); attachErr != nil {
		return nil, fmt.Errorf("%w；%v", err, attachErr)
	}
	return a.findPoint(ctx, a.Editor, expression)
}

func (a *Automation) findPanelTextPoint(ctx context.Context, text string, contains bool) (*Point, error) {
	expression := fmt.Sprintf(`(() => {
	  const wanted = %q, useContains = %t;
	  const panel = document.querySelector(
	    '[class*="right-panel"], [class*="design-to-code"], [class*="right-history-coder"]');
	  if (!panel) return null;
	  const nodes = [...panel.querySelectorAll('*')].filter((node) => {
	    if (node.children.length !== 0) return false;
	    const value = (node.textContent || '').replace(/\s+/g, ' ').trim();
	    if (!value || value.length > 120) return false;
	    if (useContains ? !value.includes(wanted) : value !== wanted) return false;
	    const rect = node.getBoundingClientRect();
	    return rect.width > 0 && rect.height > 0;
	  });
	  const node = nodes[0];
	  if (!node) return null;
	  const rect = node.getBoundingClientRect();
	  return {x:rect.x + rect.width / 2, y:rect.y + rect.height / 2};
	})()`, text, contains)
	return a.findPoint(ctx, a.Editor, expression)
}

func historyResponseVersion(body []byte) (string, error) {
	var response map[string]any
	if err := json.Unmarshal(body, &response); err != nil {
		return "", fmt.Errorf("历史响应不是合法 JSON")
	}
	boundVersion := fieldString(response, "versionId", "version_id", "version")
	if data, ok := objectValue(response["data"]); ok {
		dataVersion := fieldString(data, "versionId", "version_id", "version")
		if boundVersion != "" && dataVersion != "" && boundVersion != dataVersion {
			return "", fmt.Errorf("历史响应包含互相冲突的 versionId")
		}
		if boundVersion == "" {
			boundVersion = dataVersion
		}
	}
	return boundVersion, nil
}

func historyVersionBinding(expectedVersionID string, body []byte) error {
	expectedVersionID = strings.TrimSpace(expectedVersionID)
	if expectedVersionID == "" {
		return fmt.Errorf("%w：目标历史版本没有可验证的 versionId", ErrEvidenceInsufficient)
	}
	responseVersion, err := historyResponseVersion(body)
	if err != nil {
		return fmt.Errorf("%w：%v", ErrEvidenceInsufficient, err)
	}
	if responseVersion == "" {
		return fmt.Errorf("%w：dsl2code 响应没有 versionId，禁止导出历史代码", ErrEvidenceInsufficient)
	}
	if responseVersion != expectedVersionID {
		return fmt.Errorf(
			"%w：dsl2code versionId=%q 与目标版本 %q 不一致，禁止导出历史代码",
			ErrEvidenceInsufficient, responseVersion, expectedVersionID,
		)
	}
	return nil
}

func (a *Automation) historyVersionID(ctx context.Context, version string) (string, error) {
	var state struct {
		Count int    `json:"count"`
		ID    string `json:"id"`
	}
	err := a.historyEvaluateInto(ctx, fmt.Sprintf(`(() => {
	  const wanted = %q;
	  const clean = (value) => (value || '').replace(/\s+/g, ' ').trim();
	  const items = [...document.querySelectorAll('.history-item')]
	    .filter((item) => clean(item.innerText).includes(wanted));
	  if (items.length !== 1) return {count:items.length, id:''};
	  const names = [
	    'data-version-id', 'data-versionid', 'data-version',
	    'data-revision-id', 'data-history-id', 'data-history-version-id'
	  ];
	  const nodes = [items[0], ...items[0].querySelectorAll('*')];
	  for (const node of nodes) {
	    for (const name of names) {
	      const value = (node.getAttribute?.(name) || '').trim();
	      if (value) return {count:1, id:value};
	    }
	    const id = (node.getAttribute?.('id') || '').trim();
	    if (id && /version|revision|history/i.test(id)) return {count:1, id};
	  }
	  return {count:1, id:''};
	})()`, version), &state)
	if err != nil {
		return "", err
	}
	if state.Count != 1 {
		return "", fmt.Errorf("%w：历史版本 %q 的面板条目不唯一（命中 %d 条）", ErrEvidenceInsufficient, version, state.Count)
	}
	if strings.TrimSpace(state.ID) == "" {
		return "", fmt.Errorf("%w：历史版本 %q 的面板条目没有 versionId，禁止导出历史代码", ErrEvidenceInsufficient, version)
	}
	return strings.TrimSpace(state.ID), nil
}

func uniqueHistorySelector(versions []HistoryVersion) (string, error) {
	candidates := make([]string, 0, len(versions)*2)
	for _, version := range versions {
		if version.Current {
			continue
		}
		if version.Date != nil {
			if value := strings.Join(strings.Fields(*version.Date), " "); value != "" {
				candidates = append(candidates, value)
			}
		}
		if version.Title != nil {
			if value := strings.Join(strings.Fields(*version.Title), " "); value != "" {
				candidates = append(candidates, value)
			}
		}
	}
	for _, candidate := range candidates {
		count := 0
		for _, version := range versions {
			if version.Current {
				continue
			}
			if strings.Contains(strings.Join(strings.Fields(version.Raw), " "), candidate) {
				count++
			}
		}
		if count == 1 {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("历史版本列表里没有唯一可选的标题或时间")
}

type historyPreviewState struct {
	Back          bool   `json:"back"`
	Switching     bool   `json:"switching"`
	MatchedItems  int    `json:"matchedItems"`
	MatchedClass  string `json:"matchedClass"`
	SelectedClass string `json:"selectedClass"`
}

func validateHistoryPreviewState(version string, state historyPreviewState) error {
	if state.Switching {
		return fmt.Errorf("仍在切换历史版本 %q", version)
	}
	if !state.Back {
		return fmt.Errorf("历史版本 %q 预览未生效：没有返回当前版本入口", version)
	}
	if state.MatchedItems != 1 {
		return fmt.Errorf("历史版本 %q 预览绑定不唯一（面板命中 %d 条）", version, state.MatchedItems)
	}
	return nil
}

func (a *Automation) historyPreviewState(ctx context.Context, version string) (historyPreviewState, error) {
	var state historyPreviewState
	err := a.historyEvaluateInto(ctx, fmt.Sprintf(`(() => {
	  const wanted = %q;
	  const clean = (value) => (value || '').replace(/\s+/g, ' ').trim();
	  const text = document.body?.innerText || '';
	  const items = [...document.querySelectorAll('.history-item')];
	  const matched = items.filter((item) => clean(item.innerText).includes(wanted));
	  const selected = items.find((item) => {
	    const className = String(item.className || '');
	    return !/history-item-is-current/.test(className) &&
	      (/selected|active|preview/i.test(className) || item.getAttribute('aria-selected') === 'true');
	  });
	  return {
	    back: /返回当前版本/.test(text),
	    switching: /正在切换历史版本/.test(text),
	    matchedItems: matched.length,
	    matchedClass: String(matched[0]?.className || ''),
	    selectedClass: String(selected?.className || '')
	  };
	})()`, version), &state)
	return state, err
}

func (a *Automation) HistoryVersionPreview(ctx context.Context, version, outPath string) (HistoryReport, error) {
	version = strings.TrimSpace(version)
	if version == "" {
		return HistoryReport{}, fmt.Errorf("历史版本匹配文本不能为空")
	}
	if err := a.ensureHistoryEditor(ctx); err != nil {
		return HistoryReport{}, err
	}
	if err := a.ensureCurrentHistoryVersion(ctx); err != nil {
		return HistoryReport{}, err
	}
	if err := a.openHistoryPanel(ctx); err != nil {
		return HistoryReport{}, err
	}
	var matches struct {
		Count int `json:"count"`
		Items []struct {
			Index int    `json:"index"`
			Text  string `json:"text"`
		} `json:"items"`
	}
	if err := a.historyEvaluateInto(ctx, fmt.Sprintf(`(() => {
	  const wanted = %q;
	  const clean = (value) => (value || '').replace(/\s+/g, ' ').trim();
	  const items = [...document.querySelectorAll('.history-item')];
	  const matched = items
	    .map((item, index) => ({index, text:clean(item.innerText)}))
	    .filter((item) => item.text.includes(wanted));
	  matched.forEach((match) => items[match.index].scrollIntoView({block:'center'}));
	  return {count:matched.length, items:matched.slice(0, 8)};
	})()`, version), &matches); err != nil {
		return HistoryReport{}, err
	}
	if matches.Count == 0 {
		return HistoryReport{}, fmt.Errorf("历史面板里找不到版本 %q", version)
	}
	if matches.Count != 1 {
		return HistoryReport{}, fmt.Errorf("历史版本匹配 %q 不唯一（命中 %d 条），请提供更完整的版本时间", version, matches.Count)
	}
	itemPoint, err := a.historyFindPoint(ctx, fmt.Sprintf(`(() => {
	  const item = [...document.querySelectorAll('.history-item')]
	    .find((node) => ((node.innerText || '').replace(/\s+/g, ' ').trim()).includes(%q));
	  if (!item) return null;
	  item.scrollIntoView({block:'center'});
	  const rect = item.getBoundingClientRect();
	  return {x:rect.x + Math.min(80, rect.width / 2), y:rect.y + rect.height / 2};
	})()`, version))
	if err != nil {
		return HistoryReport{}, err
	}
	if itemPoint == nil {
		return HistoryReport{}, fmt.Errorf("历史面板里找不到版本 %q", version)
	}
	if err := a.Hover(ctx, a.Editor, *itemPoint); err != nil {
		return HistoryReport{}, err
	}
	time.Sleep(300 * time.Millisecond)
	point, err := a.historyFindPoint(ctx, fmt.Sprintf(`(() => {
	  const item = [...document.querySelectorAll('.history-item')]
	    .find((node) => ((node.innerText || '').replace(/\s+/g, ' ').trim()).includes(%q));
	  const more = item?.querySelector('.history-item--auto-more, [class*="more"]');
	  if (!more) return null;
	  const rect = more.getBoundingClientRect();
	  if (rect.width <= 0 || rect.height <= 0) return null;
	  return {x:rect.x + rect.width / 2, y:rect.y + rect.height / 2};
	})()`, version))
	if err != nil {
		return HistoryReport{}, err
	}
	if point == nil {
		return HistoryReport{}, fmt.Errorf("版本 %q 没有可见的更多操作", version)
	}
	if err := a.Click(ctx, a.Editor, *point); err != nil {
		return HistoryReport{}, err
	}
	time.Sleep(500 * time.Millisecond)
	view, err := a.findTextPoint(ctx, "查看该版本", true)
	if err != nil {
		return HistoryReport{}, err
	}
	if view == nil {
		return HistoryReport{}, fmt.Errorf("版本 %q 的查看入口不可见", version)
	}
	if err := a.Click(ctx, a.Editor, *view); err != nil {
		return HistoryReport{}, err
	}
	previewDeadline := time.Now().Add(30 * time.Second)
	var previewState historyPreviewState
	for {
		previewState, err = a.historyPreviewState(ctx, version)
		if err == nil && validateHistoryPreviewState(version, previewState) == nil {
			break
		}
		if time.Now().After(previewDeadline) {
			if err != nil {
				return HistoryReport{}, fmt.Errorf("历史版本预览未生效：%w", err)
			}
			return HistoryReport{}, fmt.Errorf("历史版本预览未生效：%w", validateHistoryPreviewState(version, previewState))
		}
		select {
		case <-ctx.Done():
			return HistoryReport{}, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	time.Sleep(6 * time.Second)
	if err := a.ensureHistoryEditor(ctx); err != nil {
		return HistoryReport{}, fmt.Errorf("历史版本预览重绘后编辑器不可用：%w", err)
	}
	previewState, err = a.historyPreviewState(ctx, version)
	if err != nil {
		return HistoryReport{}, err
	}
	if err := validateHistoryPreviewState(version, previewState); err != nil {
		return HistoryReport{}, err
	}
	if outPath == "" {
		outPath = filepath.Join(a.Config.Paths.OutRoot, "history-"+SafeName(version)+".png")
	}
	data, err := a.stableScreenshot(ctx, 3*time.Second)
	if err != nil {
		return HistoryReport{}, err
	}
	if err := saveScreenshot(outPath, data); err != nil {
		return HistoryReport{}, err
	}
	return HistoryReport{
		SchemaVersion: versioninfo.SchemaVersion, ToolVersion: versioninfo.Version, MetricVersion: versioninfo.MetricVersion,
		Board: "", CapturedAt: time.Now().UTC().Format(time.RFC3339Nano), Reachable: true,
		Panel:          HistoryPanel{SelectorHits: []string{"right-history--container"}},
		Preview:        outPath,
		PreviewVersion: version,
		PreviewEvidence: &HistoryPreviewEvidence{
			VersionText: version, BackToCurrent: previewState.Back, Switching: previewState.Switching,
			MatchedItems: previewState.MatchedItems, MatchedClass: previewState.MatchedClass,
			SelectedClass: previewState.SelectedClass,
		},
		Versions: []HistoryVersion{{
			Index: 0, Current: false, Raw: version,
		}},
	}, nil
}

func (a *Automation) RestoreCurrentVersion(ctx context.Context) error {
	point, err := a.historyFindPoint(ctx, `(() => {
	  const all = [];
	  const visit = (root) => {
	    for (const node of root.querySelectorAll('*')) {
	      all.push(node);
	      if (node.shadowRoot) visit(node.shadowRoot);
	    }
	  };
	  visit(document);
	  const nodes = all.filter((el) => {
	    const value = (el.textContent || '').trim();
	    if (!value || value.length > 200 || !value.includes('返回当前版本')) return false;
	    const rect = el.getBoundingClientRect();
	    return rect.width > 0 && rect.height > 0;
	  });
	  nodes.sort((a,b) => a.children.length - b.children.length);
	  const el = nodes[0];
	  if (!el) return null;
	  const rect = el.getBoundingClientRect();
	  return {x:rect.x + rect.width / 2, y:rect.y + rect.height / 2};
	})()`)
	if err != nil {
		return err
	}
	if point == nil {
		return fmt.Errorf("返回当前版本入口不可见")
	}
	if err := a.Click(ctx, a.Editor, *point); err != nil {
		return err
	}
	return a.waitCondition(ctx, 30*time.Second, func() (bool, error) {
		return a.historyEvaluateBool(ctx, `(() => {
		  const text = document.body?.innerText || '';
		  return !/返回当前版本|正在切换历史版本/.test(text) &&
		    document.querySelectorAll('.object-row').length > 0;
		})()`)
	})
}

func (a *Automation) ensureCurrentHistoryVersion(ctx context.Context) error {
	previewing, err := a.historyEvaluateBool(ctx, `/返回当前版本/.test(document.body?.innerText || '')`)
	if err != nil {
		return err
	}
	if !previewing {
		return nil
	}
	if err := a.RestoreCurrentVersion(ctx); err != nil {
		return fmt.Errorf("恢复当前版本后继续历史操作失败：%w", err)
	}
	return nil
}

func (a *Automation) HistoryCode(ctx context.Context, board Target, version string, timeout time.Duration) (D2CPackage, error) {
	if timeout <= 0 {
		timeout = time.Duration(a.Config.Capture.TimeoutSeconds) * time.Second
	}
	if err := a.ensureHistoryEditor(ctx); err != nil {
		return D2CPackage{}, err
	}
	active, err := a.historyEvaluateBool(ctx,
		`/返回当前版本/.test(document.body?.innerText || '') && !/正在切换历史版本/.test(document.body?.innerText || '')`)
	if err != nil {
		return D2CPackage{}, err
	}
	if !active {
		return D2CPackage{}, fmt.Errorf("%w：当前没有已生效的历史版本预览", ErrEvidenceInsufficient)
	}
	versionID, err := a.historyVersionID(ctx, version)
	if err != nil {
		return D2CPackage{}, err
	}
	if err := a.EnsureD2CPlus(ctx); err != nil {
		return D2CPackage{}, err
	}
	epoch := "history:" + versionID
	expected := Binding{TargetID: a.Editor.ID(), BoardID: board.ID, CaptureEpoch: epoch}
	if err := enableD2CNetwork(ctx, a.Editor); err != nil {
		return D2CPackage{}, err
	}
	evidenceCh := make(chan D2CResponseEvidence, 1)
	errCh := make(chan error, 1)
	captureCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	diagnostics := &d2cWatchDiagnostics{}
	diagnostics.started = make(chan struct{})
	go a.watchD2C(captureCtx, a.Editor, board.ID, epoch, evidenceCh, errCh, diagnostics)
	select {
	case <-diagnostics.started:
	case <-ctx.Done():
		return D2CPackage{}, ctx.Err()
	}
	point, err := a.findPanelTextPoint(ctx, "重新生成", false)
	if err != nil {
		return D2CPackage{}, err
	}
	if point == nil {
		point, err = a.findPanelTextPoint(ctx, "生成代码", false)
		if err != nil {
			return D2CPackage{}, err
		}
	}
	if point == nil {
		point, err = a.findPanelTextPoint(ctx, "下一步，生成代码", false)
		if err != nil {
			return D2CPackage{}, err
		}
	}
	if point == nil {
		return D2CPackage{}, fmt.Errorf("%w：历史版本没有可触发的 D2C 生成入口", ErrEvidenceInsufficient)
	}
	if err := a.Click(ctx, a.Editor, *point); err != nil {
		return D2CPackage{}, err
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return D2CPackage{}, ctx.Err()
		case <-timer.C:
			return D2CPackage{}, fmt.Errorf(
				"%w：历史版本 %s 未收到绑定版本的 dsl2code 响应；预览截图仍是有效证据（%s）",
				ErrEvidenceInsufficient, version, diagnostics.Summary(),
			)
		case watchErr := <-errCh:
			return D2CPackage{}, watchErr
		case evidence := <-evidenceCh:
			if err := historyVersionBinding(versionID, evidence.Body); err != nil {
				return D2CPackage{}, err
			}
			expected.RequestID = evidence.Binding.RequestID
			return BindD2CResponse(evidence, expected)
		}
	}
}

func historyInfoJSON(value HistoryReport) string {
	raw, _ := json.MarshalIndent(value, "", "  ")
	return string(raw)
}
