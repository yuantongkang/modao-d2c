package modao

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/browser/cdp"
)

type LiveProbe struct {
	URL          string             `json:"url"`
	Title        string             `json:"title"`
	BodyPreview  string             `json:"bodyPreview"`
	LoginMarkers []string           `json:"loginMarkers"`
	IframeCount  int                `json:"iframeCount"`
	IframeSrcs   []string           `json:"iframeSrcs"`
	Targets      []ProbeTarget      `json:"targets"`
	Editor       *EditorProbe       `json:"editor,omitempty"`
	AttachEvents []AttachEvent      `json:"attachEvents"`
	IframeRect   map[string]float64 `json:"iframeRect,omitempty"`
}

type ProbeTarget struct {
	ID          string `json:"id"`
	Type        string `json:"type"`
	URL         string `json:"url"`
	ObservedURL string `json:"observedUrl,omitempty"`
}

type EditorProbe struct {
	URL            string   `json:"url"`
	Title          string   `json:"title"`
	LoginMarkers   []string `json:"loginMarkers"`
	ObjectRows     int      `json:"objectRows"`
	Canvases       int      `json:"canvases"`
	Loading        []string `json:"loading"`
	EngineError    bool     `json:"engineError"`
	FontsStatus    string   `json:"fontsStatus"`
	ReadinessError string   `json:"readinessError,omitempty"`
	DevControls    []string `json:"devControls"`
	D2CArrows      int      `json:"d2cArrows"`
	BodyPreview    string   `json:"bodyPreview"`
}

type devControl struct {
	Label   string `json:"label"`
	Tag     string `json:"tag"`
	Text    string `json:"text"`
	Visible bool   `json:"visible"`
	Rect    struct {
		X      float64 `json:"x"`
		Y      float64 `json:"y"`
		Width  float64 `json:"width"`
		Height float64 `json:"height"`
	} `json:"rect"`
}

type AttachEvent struct {
	Method    string `json:"method"`
	SessionID string `json:"sessionId,omitempty"`
	TargetID  string `json:"targetId"`
	Type      string `json:"type"`
	URL       string `json:"url"`
}

func VerifyLiveSession(ctx context.Context, config Config) (LiveProbe, error) {
	if err := config.validateShareURL(); err != nil {
		return LiveProbe{}, err
	}
	auth, err := LoadAuth(config)
	if err != nil {
		return LiveProbe{}, err
	}
	width, height, err := ParseSize(config.Browser.Viewport)
	if err != nil {
		return LiveProbe{}, err
	}
	browser, err := cdp.Launch(ctx, cdp.LaunchOptions{
		ChromePath: config.Browser.ChromePath, Headless: true,
		Viewport: &cdp.Viewport{Width: width, Height: height, DeviceScaleFactor: 1},
		Locale:   config.Browser.Locale, Timezone: config.Browser.Timezone,
		DisableExtensions: true, Session: auth, AllowedOrigins: config.Browser.Origins,
		AutoInject: true, DownloadDir: config.Paths.Downloads,
	})
	if err != nil {
		return LiveProbe{}, err
	}
	defer browser.Close()
	events := make(chan AttachEvent, 32)
	stopEvents := make(chan struct{})
	go collectAttachEvents(browser, events, stopEvents)
	defer close(stopEvents)
	page, err := browser.NewPage(ctx)
	if err != nil {
		return LiveProbe{}, err
	}
	if err := page.Navigate(ctx, config.Browser.ShareURL); err != nil {
		return LiveProbe{}, err
	}
	if err := page.WaitFor(ctx, "#main-iframe", 30*time.Second); err != nil {
		return LiveProbe{}, diagnoseMissingEditor(ctx, page, err)
	}
	raw, err := page.Evaluate(ctx, `JSON.stringify({
	  url: location.href,
	  title: document.title,
	  body: (document.body?.innerText || '').replace(/\s+/g, ' ').slice(0, 500),
	  markers: ['注册或登录','登录墨刀','扫码登录','手机号登录','立即登录','您还没有登录']
	    .filter((text) => (document.body?.innerText || '').includes(text)),
	  iframes: Array.from(document.querySelectorAll('iframe')).map((node) => node.src || node.getAttribute('src') || '')
	})`)
	if err != nil {
		return LiveProbe{}, err
	}
	var payload string
	if err := json.Unmarshal(raw, &payload); err != nil {
		return LiveProbe{}, err
	}
	var result struct {
		URL     string   `json:"url"`
		Title   string   `json:"title"`
		Body    string   `json:"body"`
		Markers []string `json:"markers"`
		Iframes []string `json:"iframes"`
	}
	if err := json.Unmarshal([]byte(payload), &result); err != nil {
		return LiveProbe{}, err
	}
	for index, src := range result.Iframes {
		result.Iframes[index] = redactURL(src)
	}
	targets := []ProbeTarget{}
	var editorProbe *EditorProbe
	if frameAttacher, ok := page.(cdp.FrameAttacher); ok {
		if editor, attachErr := frameAttacher.AttachFrame(ctx, "ps.modao.cc"); attachErr == nil {
			editorProbe = waitAndInspectEditor(ctx, editor)
		}
	}
	if lister, ok := browser.(cdp.TargetLister); ok {
		for _, target := range lister.Targets() {
			item := ProbeTarget{ID: target.ID, Type: target.Type, URL: redactURL(target.URL)}
			targets = append(targets, item)
			if editorProbe == nil && isEditorURL(target.URL) && (target.Type == "iframe" || target.Type == "page") {
				if attacher, ok := browser.(cdp.FreshAttacher); ok {
					if editor, attachErr := attacher.AttachFresh(ctx, target.ID); attachErr == nil {
						editorProbe = waitAndInspectEditor(ctx, editor)
					}
				}
			}
		}
	}
	iframeRect := map[string]float64{}
	if raw, evalErr := page.Evaluate(ctx, `(() => {
	  const frame = [...document.querySelectorAll('iframe')].find((node) =>
	    (node.src || node.getAttribute('src') || '').includes('ps.modao.cc'));
	  if (!frame) return null;
	  const rect = frame.getBoundingClientRect();
	  return {x:rect.x,y:rect.y,width:rect.width,height:rect.height};
	})()`); evalErr == nil {
		_ = json.Unmarshal(raw, &iframeRect)
	}
	return LiveProbe{
		URL: redactURL(result.URL), Title: result.Title, BodyPreview: sanitizeProbeText(result.Body),
		LoginMarkers: result.Markers, IframeCount: len(result.Iframes), IframeSrcs: result.Iframes,
		Targets:      targets,
		Editor:       editorProbe,
		AttachEvents: drainAttachEvents(events),
		IframeRect:   iframeRect,
	}, nil
}

type shareAccessState struct {
	LoginRequired bool `json:"loginRequired"`
	AccessDenied  bool `json:"accessDenied"`
}

func diagnoseMissingEditor(ctx context.Context, page cdp.Page, cause error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("登录态验证超时或被取消，无法判断分享稿的登录或访问权限：%w", err)
	}
	diagnosticCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	// Report only fixed classifications; page text and URL parameters may contain credentials.
	raw, err := page.Evaluate(diagnosticCtx, `(() => {
	  const text = document.body?.innerText || '';
	  return {
	    loginRequired: /您还没有登录|扫码登录|手机号登录|登录墨刀|请登录后/.test(text),
	    accessDenied: /没有访问权限|无访问权限|无权访问|分享已失效|分享不存在/.test(text)
	  };
	})()`)
	if err == nil {
		var state shareAccessState
		if json.Unmarshal(raw, &state) == nil {
			return missingEditorError(state, cause)
		}
	}
	return missingEditorError(shareAccessState{}, cause)
}

func missingEditorError(state shareAccessState, cause error) error {
	if state.LoginRequired {
		return fmt.Errorf("分享页要求登录，尚未进入墨刀编辑器；请在独立登录窗口完成登录后重试：%w", cause)
	}
	if state.AccessDenied {
		return fmt.Errorf("分享页拒绝访问或分享已失效，尚未进入墨刀编辑器；请核对分享链接与账号权限：%w", cause)
	}
	return fmt.Errorf("分享页未出现墨刀编辑器 iframe：%w", cause)
}

func waitAndInspectEditor(ctx context.Context, editor cdp.Page) *EditorProbe {
	state, readyErr := waitEditorDocumentReady(ctx, editor, 90*time.Second)
	probe := &EditorProbe{
		URL: state.URL, Title: state.Title, ObjectRows: state.ObjectRows,
		Canvases: state.Canvases, Loading: state.Loading, EngineError: state.EngineError,
		FontsStatus: state.FontsStatus, LoginMarkers: state.LoginMarkers,
		BodyPreview: state.BodyPreview,
	}
	if ctx.Err() == nil {
		if inspected, err := inspectEditor(ctx, editor); err == nil {
			probe = inspected
		}
	}
	if readyErr != nil {
		probe.ReadinessError = readyErr.Error()
	}
	return probe
}

func collectAttachEvents(browser cdp.Browser, output chan<- AttachEvent, stop <-chan struct{}) {
	for {
		select {
		case <-stop:
			return
		case event, ok := <-browser.Events():
			if !ok {
				return
			}
			if event.Method != "Target.attachedToTarget" && event.Method != "Target.detachedFromTarget" {
				continue
			}
			var payload struct {
				SessionID  string `json:"sessionId"`
				TargetInfo struct {
					TargetID string `json:"targetId"`
					Type     string `json:"type"`
					URL      string `json:"url"`
				} `json:"targetInfo"`
			}
			_ = json.Unmarshal(event.Params, &payload)
			select {
			case output <- AttachEvent{
				Method: event.Method, SessionID: payload.SessionID,
				TargetID: payload.TargetInfo.TargetID, Type: payload.TargetInfo.Type,
				URL: redactURL(payload.TargetInfo.URL),
			}:
			default:
			}
		}
	}
}

func drainAttachEvents(events <-chan AttachEvent) []AttachEvent {
	result := []AttachEvent{}
	for {
		select {
		case event := <-events:
			result = append(result, event)
		default:
			return result
		}
	}
}

func inspectEditor(ctx context.Context, editor cdp.Page) (*EditorProbe, error) {
	state, stateErr := readEditorReadiness(ctx, editor)
	raw, err := editor.Evaluate(ctx, `JSON.stringify({
	  url: location.href,
	  title: document.title,
	  objectRows: document.querySelectorAll('.object-row').length,
	  canvases: document.querySelectorAll('canvas').length,
	  d2cArrows: document.querySelectorAll('.right-panel--tab-d2c-arrow').length,
	  devControls: [...document.querySelectorAll('[aria-label]')]
	    .filter((node) => /dev|研发/i.test(node.getAttribute('aria-label') || ''))
	    .map((node) => ({
	      label: node.getAttribute('aria-label'),
	      tag: node.tagName,
	      text: (node.textContent || '').trim().slice(0, 80),
	      visible: node.getBoundingClientRect().width > 0 && node.getBoundingClientRect().height > 0,
	      rect: (() => { const r = node.getBoundingClientRect(); return {x:r.x,y:r.y,width:r.width,height:r.height}; })()
	    })),
	  body: (document.body?.innerText || '').replace(/\s+/g, ' ').slice(0, 500),
	  markers: ['注册或登录','登录墨刀','扫码登录','手机号登录','立即登录','您还没有登录']
	    .filter((text) => (document.body?.innerText || '').includes(text))
	})`)
	if err != nil {
		return nil, err
	}
	var payload string
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	var value struct {
		URL         string       `json:"url"`
		Title       string       `json:"title"`
		ObjectRows  int          `json:"objectRows"`
		Canvases    int          `json:"canvases"`
		D2CArrows   int          `json:"d2cArrows"`
		DevControls []devControl `json:"devControls"`
		Body        string       `json:"body"`
		Markers     []string     `json:"markers"`
	}
	if err := json.Unmarshal([]byte(payload), &value); err != nil {
		return nil, err
	}
	probe := &EditorProbe{
		URL: redactURL(value.URL), Title: value.Title, ObjectRows: value.ObjectRows,
		Canvases: value.Canvases, D2CArrows: value.D2CArrows,
		BodyPreview: sanitizeProbeText(value.Body), LoginMarkers: value.Markers,
		DevControls: formatDevControls(value.DevControls),
	}
	if stateErr == nil {
		probe.URL = state.URL
		probe.Title = state.Title
		probe.ObjectRows = state.ObjectRows
		probe.Canvases = state.Canvases
		probe.Loading = state.Loading
		probe.EngineError = state.EngineError
		probe.FontsStatus = state.FontsStatus
		probe.LoginMarkers = state.LoginMarkers
		probe.BodyPreview = state.BodyPreview
	} else {
		probe.ReadinessError = stateErr.Error()
	}
	return probe, nil
}

func formatDevControls(values []devControl) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		result = append(result, fmt.Sprintf("%s <%s> text=%q visible=%t rect=%.0f,%.0f,%.0fx%.0f",
			value.Label, value.Tag, value.Text, value.Visible, value.Rect.X, value.Rect.Y, value.Rect.Width, value.Rect.Height))
	}
	return result
}

func (p LiveProbe) Valid() bool {
	if len(p.LoginMarkers) > 0 || p.Editor == nil || len(p.Editor.LoginMarkers) > 0 ||
		p.Editor.ObjectRows == 0 || len(p.Editor.Loading) > 0 || p.Editor.EngineError ||
		p.Editor.ReadinessError != "" || !isEditorURL(p.Editor.URL) {
		return false
	}
	for _, src := range p.IframeSrcs {
		if strings.Contains(src, "ps.modao.cc") {
			return true
		}
	}
	return false
}

var probeTextURL = regexp.MustCompile(`(?:https?|wss?)://[^\s"'<>]+`)

func sanitizeProbeText(value string) string {
	return probeTextURL.ReplaceAllStringFunc(value, redactURL)
}

func redactURL(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return "<invalid-url>"
	}
	if parsed.Scheme == "data" {
		return "data:<redacted>"
	}
	parsed.RawQuery = ""
	parsed.Fragment = ""
	if parsed.User != nil {
		parsed.User = url.User("<redacted>")
	}
	return parsed.String()
}

func (p LiveProbe) Error() string {
	if len(p.LoginMarkers) > 0 {
		return "墨刀登录态失效：" + strings.Join(p.LoginMarkers, " / ")
	}
	if p.Editor != nil && len(p.Editor.LoginMarkers) > 0 {
		return "墨刀登录态失效：" + strings.Join(p.Editor.LoginMarkers, " / ")
	}
	if p.Editor != nil && p.Editor.EngineError {
		return "墨刀编辑器引擎报错，拒绝继续采集"
	}
	if p.Editor != nil && len(p.Editor.Loading) > 0 {
		return "墨刀文档尚未就绪：" + strings.Join(p.Editor.Loading, " / ")
	}
	if p.Editor != nil && p.Editor.ReadinessError != "" {
		return "墨刀编辑器未就绪：" + p.Editor.ReadinessError
	}
	if p.Editor != nil && p.Editor.ObjectRows == 0 {
		return "墨刀编辑器已附着但图层树为空，文档尚未就绪"
	}
	return fmt.Sprintf("未发现 ps.modao.cc 编辑器 iframe（iframe=%d, url=%s）", p.IframeCount, p.URL)
}
