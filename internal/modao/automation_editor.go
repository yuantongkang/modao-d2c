package modao

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/browser/cdp"
)

func (a *Automation) attachEditor(ctx context.Context, timeout time.Duration) (cdp.Page, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	freshAttacher, hasFresh := a.Browser.(cdp.FreshAttacher)
	attacher, hasAttacher := a.Browser.(cdp.Attacher)
	frameAttacher, hasFrame := a.Page.(cdp.FrameAttacher)
	if !hasFresh && !hasAttacher && !hasFrame {
		return nil, fmt.Errorf("共享 CDP 实现没有提供 Attacher，无法附着跨站编辑器 iframe")
	}
	deadline := time.Now().Add(timeout)
	for {
		if hasFrame {
			if editor, err := frameAttacher.AttachFrame(ctx, "ps.modao.cc"); err == nil {
				if isEditorURL(editor.URL()) {
					return editor, nil
				}
			}
		}
		var targets []cdp.TargetInfo
		if lister, ok := a.Browser.(cdp.TargetLister); ok {
			targets = lister.Targets()
		} else {
			var response struct {
				TargetInfos []cdp.TargetInfo `json:"targetInfos"`
			}
			if err := a.Browser.Call(ctx, "Target.getTargets", nil, &response); err == nil {
				targets = response.TargetInfos
			}
		}
		{
			for _, target := range targets {
				if !isEditorURL(target.URL) {
					continue
				}
				if target.Type != "iframe" && target.Type != "page" {
					continue
				}
				var page cdp.Page
				var attachErr error
				if hasFresh {
					page, attachErr = freshAttacher.AttachFresh(ctx, target.ID)
				} else {
					page, attachErr = attacher.Attach(ctx, target.ID)
				}
				if attachErr == nil {
					return page, nil
				}
			}
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%s 内没有附着到 ps.modao.cc 编辑器 iframe", timeout)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func isEditorURL(rawURL string) bool {
	parsed, err := url.Parse(rawURL)
	return err == nil && parsed.Scheme == "https" && parsed.Hostname() == "ps.modao.cc" &&
		strings.HasPrefix(parsed.Path, "/app/design/")
}

func (a *Automation) waitEditorReady(ctx context.Context, timeout time.Duration) error {
	_, err := waitEditorDocumentReady(ctx, a.Editor, timeout)
	return err
}

type editorReadiness struct {
	URL           string   `json:"url"`
	Title         string   `json:"title"`
	ReadyState    string   `json:"readyState"`
	ObjectRows    int      `json:"objectRows"`
	Canvases      int      `json:"canvases"`
	Loading       []string `json:"loading"`
	LoginMarkers  []string `json:"loginMarkers"`
	EngineError   bool     `json:"engineError"`
	BodyLength    int      `json:"bodyLength"`
	BodyPreview   string   `json:"bodyPreview"`
	FontsStatus   string   `json:"fontsStatus"`
	LayerSelected *struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"layerSelected"`
}

func (state editorReadiness) Ready() bool {
	return state.ObjectRows > 0 && len(state.Loading) == 0 &&
		len(state.LoginMarkers) == 0 && !state.EngineError
}

func readEditorReadiness(ctx context.Context, editor cdp.Page) (editorReadiness, error) {
	raw, err := editor.Evaluate(ctx, `JSON.stringify((() => {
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
	  const leafText = all
	    .filter((node) => node.children.length === 0)
	    .map((node) => ({text:(node.textContent || '').trim(), visible:visible(node)}))
	    .filter((item) => item.text);
	  const body = document.body?.innerText || '';
	  const selected =
	    all.find((node) => String(node.className || '').split(/\s+/).includes('object-row__selected')) ||
	    all.find((node) => String(node.className || '').includes('tree-node-selected'));
	  return {
	    url: location.origin + location.pathname,
	    title: document.title,
	    readyState: document.readyState,
	    objectRows: all.filter((node) => String(node.className || '').split(/\s+/).includes('object-row')).length,
	    canvases: all.filter((node) => node.tagName === 'CANVAS').length,
	    loading: leafText.filter((item) =>
	      item.visible && /^(文档初始化|加载用户配置|文档数据解析|字体数据加载|首次绘制)$/.test(item.text))
	      .map((item) => item.text),
	    loginMarkers: ['注册或登录','登录墨刀','扫码登录','手机号登录','立即登录','您还没有登录']
	      .filter((text) => body.includes(text)),
	    engineError: /遇到未知异常|F_Get cmdNum timed out/.test(body),
	    bodyLength: body.length,
	    bodyPreview: body.replace(/\s+/g, ' ').slice(0, 600),
	    fontsStatus: document.fonts?.status || '',
		    layerSelected: selected
		      ? {id:selected.id || '', name:(selected.querySelector?.('.object-row--layername')?.innerText || '').trim()}
		      : null
	  };
	})())`)
	if err != nil {
		return editorReadiness{}, err
	}
	var payload string
	if err := json.Unmarshal(raw, &payload); err != nil {
		return editorReadiness{}, err
	}
	var state editorReadiness
	if err := json.Unmarshal([]byte(payload), &state); err != nil {
		return editorReadiness{}, err
	}
	state.URL = redactURL(state.URL)
	state.BodyPreview = sanitizeProbeText(state.BodyPreview)
	return state, nil
}

func waitEditorDocumentReady(ctx context.Context, editor cdp.Page, timeout time.Duration) (editorReadiness, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	deadline := time.Now().Add(timeout)
	var last editorReadiness
	var lastErr error
	readyStreak := 0
	for {
		state, err := readEditorReadiness(ctx, editor)
		if err == nil {
			last, lastErr = state, nil
			if len(state.LoginMarkers) > 0 {
				return state, fmt.Errorf("墨刀登录态失效：%s", strings.Join(state.LoginMarkers, " / "))
			}
			if state.EngineError {
				return state, fmt.Errorf("墨刀文档引擎报错或命令超时：%s", state.BodyPreview)
			}
			if state.Ready() {
				readyStreak++
				if readyStreak >= 2 {
					return state, nil
				}
			} else {
				readyStreak = 0
			}
		} else {
			lastErr = err
			readyStreak = 0
		}
		if time.Now().After(deadline) {
			if lastErr != nil && last.Title == "" {
				return last, fmt.Errorf("编辑器 frame 未就绪：%w", lastErr)
			}
			return last, fmt.Errorf(
				"文档未就绪：title=%q rows=%d loading=%v body=%q",
				last.Title, last.ObjectRows, last.Loading, snippet(last.BodyPreview, 240),
			)
		}
		select {
		case <-ctx.Done():
			return last, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func snippet(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	return value[:limit] + "..."
}
