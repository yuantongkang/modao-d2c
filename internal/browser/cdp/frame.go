package cdp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/selectors"
	"github.com/yuantongkang/modao-d2c/internal/session"
)

type frameInfo struct {
	ID       string `json:"id"`
	URL      string `json:"url"`
	ParentID string `json:"parentId"`
}

type frameTree struct {
	Frame       frameInfo   `json:"frame"`
	ChildFrames []frameTree `json:"childFrames"`
}

func (t frameTree) find(match func(frameInfo) bool) (frameInfo, bool) {
	if match(t.Frame) {
		return t.Frame, true
	}
	for _, child := range t.ChildFrames {
		if result, ok := child.find(match); ok {
			return result, true
		}
	}
	return frameInfo{}, false
}

func (p *page) frameTree(ctx context.Context) (frameTree, error) {
	var response struct {
		FrameTree frameTree `json:"frameTree"`
	}
	err := p.Call(ctx, "Page.getFrameTree", nil, &response)
	return response.FrameTree, err
}

// Keep frame lookup within this page's target subtree, not another open tab
// that happens to contain the same URL.
func (p *page) documentPages() []*page {
	b := p.browser
	b.mu.RLock()
	defer b.mu.RUnlock()
	result := []*page{p}
	for _, item := range b.byTarget {
		if item == p || !item.isDocument() {
			continue
		}
		ancestor := item
		seen := map[string]bool{}
		for ancestor != nil && !seen[ancestor.sessionID] {
			seen[ancestor.sessionID] = true
			if ancestor.targetID == p.targetID {
				result = append(result, item)
				break
			}
			ancestor = b.bySession[ancestor.parentSessionID]
		}
	}
	return result
}

func (p *page) frameExecutor(ctx context.Context, frameID string) (*page, frameInfo, error) {
	candidates := p.documentPages()
	// OOPIFs have their own session. The embedding session knows their frame
	// ID but cannot create an execution context in that renderer.
	for _, item := range candidates {
		if item.targetID == frameID {
			if err := item.waitReady(ctx); err != nil {
				return nil, frameInfo{}, err
			}
			tree, err := item.frameTree(ctx)
			if err == nil {
				return item, tree.Frame, nil
			}
		}
	}
	for _, item := range candidates {
		tree, err := item.frameTree(ctx)
		if err != nil {
			continue
		}
		if frame, ok := tree.find(func(f frameInfo) bool { return f.ID == frameID }); ok {
			return item, frame, nil
		}
	}
	return nil, frameInfo{}, errPageClosed
}

func (p *page) AttachFrame(ctx context.Context, urlContains string) (Page, error) {
	if strings.TrimSpace(urlContains) == "" {
		return nil, fmt.Errorf("frame URL 匹配串不能为空")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		for _, item := range p.documentPages() {
			tree, err := item.frameTree(ctx)
			if err != nil {
				continue
			}
			frame, found := tree.find(func(f frameInfo) bool { return strings.Contains(f.URL, urlContains) })
			if !found {
				continue
			}
			f := &framePage{parent: p, frameID: frame.ID, frameURL: frame.URL}
			if err := f.refreshContext(ctx); err == nil {
				return f, nil
			}
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("等待 frame 附着失败：%w", ctx.Err())
		case <-p.browser.conn.done:
			return nil, p.browser.conn.failure()
		case <-ticker.C:
		}
	}
}

type framePage struct {
	parent    *page
	frameID   string
	mu        sync.Mutex
	frameURL  string
	contextID int64
	executor  *page
}

func (f *framePage) ID() string { return f.parent.ID() + ":" + f.frameID }
func (f *framePage) SessionID() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.executor.SessionID()
}
func (f *framePage) URL() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.frameURL
}
func (f *framePage) Events() <-chan Event {
	f.mu.Lock()
	executor := f.executor
	f.mu.Unlock()
	return executor.Events()
}
func (f *framePage) Err() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.executor.Err(); err != nil {
		return err
	}
	return f.parent.Err()
}

func (f *framePage) refreshContext(ctx context.Context) error {
	executor, frame, err := f.parent.frameExecutor(ctx, f.frameID)
	if err != nil {
		return err
	}
	var world struct {
		ExecutionContextID int64 `json:"executionContextId"`
	}
	if err := executor.Call(ctx, "Page.createIsolatedWorld", map[string]any{
		"frameId": f.frameID, "worldName": "modao-d2c", "grantUniveralAccess": false,
	}, &world); err != nil {
		return err
	}
	if world.ExecutionContextID == 0 {
		return fmt.Errorf("Chrome 未返回 frame 执行上下文")
	}
	f.executor, f.contextID, f.frameURL = executor, world.ExecutionContextID, frame.URL
	return nil
}

func staleContext(err error) bool {
	if errors.Is(err, errPageClosed) {
		return true
	}
	var protocol *wireError
	if !errors.As(err, &protocol) {
		return false
	}
	message := strings.ToLower(protocol.Message)
	return strings.Contains(message, "context") &&
		(strings.Contains(message, "destroy") || strings.Contains(message, "find") || strings.Contains(message, "invalid"))
}

func copyParams(params any) (map[string]any, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("CDP 参数无法编码")
	}
	var values map[string]any
	if json.Unmarshal(raw, &values) != nil || values == nil {
		return nil, fmt.Errorf("CDP 参数必须是对象")
	}
	return values, nil
}

func (f *framePage) Call(ctx context.Context, method string, params, result any) error {
	if method == "Input.dispatchMouseEvent" {
		values, err := copyParams(params)
		if err != nil {
			return err
		}
		x, xOK := toFloat(values["x"])
		y, yOK := toFloat(values["y"])
		if !xOK || !yOK {
			return fmt.Errorf("鼠标坐标必须是有限数值")
		}
		f.mu.Lock()
		exec := f.executor
		f.mu.Unlock()
		if values["type"] == "mousePressed" && exec != nil && exec != f.parent {
			_, _ = f.parent.Evaluate(ctx, `new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)))`)
		}
		root, x, y, err := f.parent.mapFramePoint(ctx, f.frameID, x, y)
		if err != nil {
			return err
		}
		values["x"], values["y"] = x, y
		return root.Call(ctx, method, values, result)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if method != "Runtime.evaluate" {
		return f.executor.Call(ctx, method, params, result)
	}
	values, err := copyParams(params)
	if err != nil {
		return err
	}
	for attempt := 0; attempt < 2; attempt++ {
		if f.contextID == 0 {
			if err := f.refreshContext(ctx); err != nil {
				return err
			}
		}
		delete(values, "uniqueContextId")
		values["contextId"] = f.contextID
		err = f.executor.Call(ctx, method, values, result)
		if !staleContext(err) {
			return err
		}
		f.contextID = 0
	}
	return err
}

func (f *framePage) CallSession(ctx context.Context, sessionID, method string, params, result any) error {
	return f.parent.CallSession(ctx, sessionID, method, params, result)
}
func (f *framePage) Sessions() []TargetInfo { return f.parent.Sessions() }
func (f *framePage) Attach(ctx context.Context, targetID string) (Page, error) {
	return f.parent.Attach(ctx, targetID)
}
func (f *framePage) AttachFrame(ctx context.Context, urlContains string) (Page, error) {
	return f.parent.AttachFrame(ctx, urlContains)
}
func (f *framePage) Navigate(context.Context, string) error {
	return fmt.Errorf("frame page 不支持直接导航")
}
func (f *framePage) Evaluate(ctx context.Context, expression string) (json.RawMessage, error) {
	return evaluate(ctx, f.Call, expression, 0)
}
func (f *framePage) Screenshot(ctx context.Context, fullPage bool) ([]byte, error) {
	return f.parent.Screenshot(ctx, fullPage)
}
func (f *framePage) SetViewport(ctx context.Context, viewport Viewport) error {
	return f.parent.SetViewport(ctx, viewport)
}
func (f *framePage) InjectSession(ctx context.Context, document *session.Document) error {
	return f.parent.InjectSession(ctx, document)
}
func (f *framePage) Close(context.Context) error { return nil }

func (f *framePage) WaitFor(ctx context.Context, selector string, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	expression, err := selectors.VisibleExpression(selector)
	if err != nil {
		return err
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		raw, err := f.Evaluate(ctx, expression)
		if err == nil && string(raw) == "true" {
			return nil
		}
		if err != nil && f.parent.browser.Err() != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("等待 frame 选择器失败：%w", ctx.Err())
		case <-f.parent.browser.conn.done:
			return f.parent.browser.conn.failure()
		case <-ticker.C:
		}
	}
}

// Quads are re-read for every input, so scroll, borders, nested frames and
// CSS transforms cannot leave a cached iframe offset pointing at another UI.
func (p *page) mapFramePoint(ctx context.Context, frameID string, x, y float64) (*page, float64, float64, error) {
	for depth := 0; depth < 32; depth++ {
		executor, frame, err := p.frameExecutor(ctx, frameID)
		if err != nil {
			return nil, 0, 0, err
		}
		if executor.targetType == "page" && frame.ID == executor.targetID {
			return executor, x, y, nil
		}
		var world struct {
			ID int64 `json:"executionContextId"`
		}
		if err := executor.Call(ctx, "Page.createIsolatedWorld", map[string]any{
			"frameId": frameID, "worldName": "modao-d2c", "grantUniveralAccess": false,
		}, &world); err != nil {
			return nil, 0, 0, err
		}
		raw, err := evaluate(ctx, executor.Call, "({width: innerWidth, height: innerHeight})", world.ID)
		if err != nil {
			return nil, 0, 0, err
		}
		var size struct{ Width, Height float64 }
		if json.Unmarshal(raw, &size) != nil || size.Width <= 0 || size.Height <= 0 {
			return nil, 0, 0, fmt.Errorf("无法确认 frame 视口尺寸")
		}
		var container *page
		var quad []float64
		for _, candidate := range p.documentPages() {
			if candidate.targetID == frameID {
				continue
			}
			var owner struct {
				BackendNodeID int64 `json:"backendNodeId"`
			}
			if candidate.Call(ctx, "DOM.getFrameOwner", map[string]any{"frameId": frameID}, &owner) != nil {
				continue
			}
			var quads struct {
				Quads [][]float64 `json:"quads"`
			}
			if candidate.Call(ctx, "DOM.getContentQuads", map[string]any{"backendNodeId": owner.BackendNodeID}, &quads) != nil {
				continue
			}
			if len(quads.Quads) > 0 && len(quads.Quads[0]) == 8 {
				container, quad = candidate, quads.Quads[0]
				break
			}
		}
		if container == nil {
			return nil, 0, 0, fmt.Errorf("无法确认 frame 的实际输入坐标")
		}
		x, y = quad[0]+x/size.Width*(quad[2]-quad[0])+y/size.Height*(quad[6]-quad[0]),
			quad[1]+x/size.Width*(quad[3]-quad[1])+y/size.Height*(quad[7]-quad[1])
		if container.targetType == "page" {
			return container, x, y, nil
		}
		frameID = container.targetID
	}
	return nil, 0, 0, fmt.Errorf("frame 嵌套层级过深")
}

func toFloat(value any) (float64, bool) {
	var result float64
	switch typed := value.(type) {
	case float64:
		result = typed
	case float32:
		result = float64(typed)
	case int:
		result = float64(typed)
	case int64:
		result = float64(typed)
	case json.Number:
		var err error
		result, err = typed.Float64()
		if err != nil {
			return 0, false
		}
	default:
		return 0, false
	}
	return result, !math.IsNaN(result) && !math.IsInf(result, 0)
}
