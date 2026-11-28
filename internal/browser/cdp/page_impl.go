package cdp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/selectors"
	"github.com/yuantongkang/modao-d2c/internal/session"
)

type page struct {
	browser            *browser
	targetID           string
	sessionID          string
	targetType         string
	parentSessionID    string
	waitingForDebugger bool
	ctx                context.Context
	cancel             context.CancelFunc

	mu         sync.RWMutex
	currentURL string
	title      string
	closed     bool

	events         *eventStream
	readyOnce      sync.Once
	ready          chan struct{}
	initErr        error
	scriptID       string
	injectedSource string
}

var errPageClosed = errors.New("CDP 页面或 frame 已分离")

func (p *page) isDocument() bool { return p.targetType == "page" || p.targetType == "iframe" }

func (p *page) finishInit(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.readyOnce.Do(func() { p.initErr = err; close(p.ready) })
}

func (p *page) initialized() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	select {
	case <-p.ready:
		return p.initErr == nil && !p.closed
	default:
		return false
	}
}

func (p *page) Err() error {
	p.mu.RLock()
	err := p.initErr
	closed := p.closed
	p.mu.RUnlock()
	if err != nil {
		return err
	}
	if closed {
		return errPageClosed
	}
	return p.browser.Err()
}

func (p *page) waitReady(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-p.browser.conn.done:
		return p.browser.conn.failure()
	case <-p.ready:
		p.mu.RLock()
		defer p.mu.RUnlock()
		if p.initErr != nil {
			return p.initErr
		}
		if p.closed {
			return errPageClosed
		}
		return nil
	}
}

func (p *page) ID() string { return p.targetID }

func (p *page) SessionID() string { return p.sessionID }

func (p *page) URL() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.currentURL
}

func (p *page) setURL(value string) {
	p.mu.Lock()
	p.currentURL = value
	p.mu.Unlock()
}

func (p *page) setTitle(value string) {
	p.mu.Lock()
	p.title = value
	p.mu.Unlock()
}

func (p *page) titleValue() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.title
}

func (p *page) Call(ctx context.Context, method string, params, result any) error {
	p.mu.RLock()
	closed := p.closed
	p.mu.RUnlock()
	if closed {
		return errPageClosed
	}
	return p.browser.conn.call(ctx, p.sessionID, method, params, result)
}

func (p *page) CallSession(ctx context.Context, sessionID, method string, params, result any) error {
	return p.browser.callSession(ctx, sessionID, method, params, result)
}

func (p *page) Sessions() []TargetInfo {
	return p.browser.sessions()
}

func (p *page) Attach(ctx context.Context, targetID string) (Page, error) {
	return p.browser.Attach(ctx, targetID)
}

func (p *page) Events() <-chan Event { return p.events.events() }

func (p *page) shutdown(err error) {
	if err == nil {
		err = errPageClosed
	}
	p.cancel()
	p.mu.Lock()
	p.closed = true
	p.readyOnce.Do(func() { p.initErr = err; close(p.ready) })
	p.mu.Unlock()
	p.events.close()
}

func (p *page) Navigate(ctx context.Context, rawURL string) error {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Scheme == "" {
		return fmt.Errorf("导航 URL 非法")
	}
	switch parsed.Scheme {
	case "http", "https", "file", "data", "about":
	default:
		return fmt.Errorf("不支持的导航 scheme：%s", parsed.Scheme)
	}
	if parsed.User != nil {
		return fmt.Errorf("导航 URL 不能包含用户信息")
	}
	var response struct {
		ErrorText string `json:"errorText"`
	}
	navigationCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := p.Call(navigationCtx, "Page.navigate", map[string]any{"url": rawURL}, &response); err != nil {
		return err
	}
	if response.ErrorText != "" {
		return fmt.Errorf("导航失败：%s", redactURLs(response.ErrorText))
	}
	p.setURL(rawURL)
	return nil
}

func (p *page) InjectSession(ctx context.Context, document *session.Document) error {
	return p.browser.installSession(ctx, document)
}

func (p *page) Evaluate(ctx context.Context, expression string) (json.RawMessage, error) {
	return evaluate(ctx, p.Call, expression, 0)
}

type protocolCall func(context.Context, string, any, any) error

func evaluate(ctx context.Context, call protocolCall, expression string, contextID int64) (json.RawMessage, error) {
	var response struct {
		Result struct {
			Type                string          `json:"type"`
			Value               json.RawMessage `json:"value"`
			UnserializableValue string          `json:"unserializableValue"`
			Description         string          `json:"description"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	params := map[string]any{
		"expression": expression, "returnByValue": true, "awaitPromise": true, "userGesture": true,
	}
	if contextID != 0 {
		params["contextId"] = contextID
	}
	if err := call(ctx, "Runtime.evaluate", params, &response); err != nil {
		return nil, err
	}
	if response.ExceptionDetails != nil {
		message := response.ExceptionDetails.Text
		if response.ExceptionDetails.Exception.Description != "" {
			message = response.ExceptionDetails.Exception.Description
		}
		return nil, fmt.Errorf("页面表达式失败：%s", redactURLs(message))
	}
	if len(response.Result.Value) > 0 {
		return response.Result.Value, nil
	}
	if response.Result.UnserializableValue != "" {
		data, _ := json.Marshal(response.Result.UnserializableValue)
		return data, nil
	}
	return json.RawMessage("null"), nil
}

func (p *page) Screenshot(ctx context.Context, fullPage bool) ([]byte, error) {
	params := map[string]any{
		"format": "png", "fromSurface": true, "captureBeyondViewport": fullPage,
	}
	if fullPage {
		var metrics struct {
			CSSContentSize struct {
				X      float64 `json:"x"`
				Y      float64 `json:"y"`
				Width  float64 `json:"width"`
				Height float64 `json:"height"`
			} `json:"cssContentSize"`
		}
		if err := p.Call(ctx, "Page.getLayoutMetrics", nil, &metrics); err != nil {
			return nil, err
		}
		if metrics.CSSContentSize.Width > 0 && metrics.CSSContentSize.Height > 0 {
			params["clip"] = map[string]any{
				"x": metrics.CSSContentSize.X, "y": metrics.CSSContentSize.Y,
				"width": metrics.CSSContentSize.Width, "height": metrics.CSSContentSize.Height,
				"scale": 1,
			}
		}
	}
	var response struct {
		Data string `json:"data"`
	}
	if err := p.Call(ctx, "Page.captureScreenshot", params, &response); err != nil {
		return nil, err
	}
	if response.Data == "" {
		return nil, fmt.Errorf("Chrome 返回空截图")
	}
	data, err := base64.StdEncoding.DecodeString(response.Data)
	if err != nil {
		return nil, fmt.Errorf("截图 base64 解码失败：%w", err)
	}
	if len(data) < 8 || string(data[:8]) != "\x89PNG\r\n\x1a\n" {
		return nil, fmt.Errorf("截图不是完整 PNG")
	}
	return data, nil
}

func (p *page) SetViewport(ctx context.Context, viewport Viewport) error {
	if err := validateViewport(viewport); err != nil {
		return err
	}
	scale := viewport.DeviceScaleFactor
	if scale <= 0 {
		scale = 1
	}
	return p.Call(ctx, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": viewport.Width, "height": viewport.Height,
		"deviceScaleFactor": scale, "mobile": viewport.Mobile,
		"screenWidth": viewport.Width, "screenHeight": viewport.Height,
	}, nil)
}

func validateViewport(viewport Viewport) error {
	if viewport.Width <= 0 || viewport.Height <= 0 {
		return fmt.Errorf("viewport 必须为正数")
	}
	if math.IsNaN(viewport.DeviceScaleFactor) || math.IsInf(viewport.DeviceScaleFactor, 0) || viewport.DeviceScaleFactor < 0 {
		return fmt.Errorf("viewport 缩放比例必须是有限非负数")
	}
	return nil
}

func (p *page) WaitFor(ctx context.Context, selector string, timeout time.Duration) error {
	if strings.TrimSpace(selector) == "" {
		return fmt.Errorf("等待选择器不能为空")
	}
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	deadlineCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	expression, err := selectors.VisibleExpression(selector)
	if err != nil {
		return err
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		raw, err := p.Evaluate(deadlineCtx, expression)
		if err == nil && string(raw) == "true" {
			return nil
		}
		if err != nil && (p.browser.Err() != nil || errors.Is(err, errPageClosed)) {
			return err
		}
		select {
		case <-deadlineCtx.Done():
			return fmt.Errorf("等待选择器失败（%s）：%w", timeout, deadlineCtx.Err())
		case <-ticker.C:
		}
	}
}

func (p *page) Close(ctx context.Context) error {
	return p.browser.Call(ctx, "Target.closeTarget", map[string]any{"targetId": p.targetID}, nil)
}
