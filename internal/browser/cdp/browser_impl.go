package cdp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"sync"
	"time"
)

const targetInitTimeout = 15 * time.Second

type browser struct {
	conn         *connection
	process      *chromeProcess
	endpoint     string
	websocketURL string
	options      LaunchOptions
	ctx          context.Context
	cancel       context.CancelFunc
	events       *eventStream
	done         chan struct{}
	loopDone     chan struct{}
	closeOnce    sync.Once
	closeErr     error
	initWG       sync.WaitGroup

	mu            sync.RWMutex
	byTarget      map[string]*page
	bySession     map[string]*page
	targetErrors  map[string]error
	sessionErrors map[string]error
	changed       chan struct{}
	extensions    []ExtensionInfo
	failure       error

	injectionMu sync.Mutex
	injection   injectionState

	emulationMu    sync.Mutex
	emulationReady bool
}

type targetInitError struct {
	TargetID           string
	TargetType         string
	ParentSession      bool
	WaitingForDebugger bool
	OwnerReused        bool
	Stage              string
	Method             string
	Err                error
}

func (e *targetInitError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf(
		"target 初始化失败 [id=%s type=%s waiting=%t parent=%t ownerReused=%t stage=%s method=%s]：%v",
		e.TargetID, e.TargetType, e.WaitingForDebugger, e.ParentSession, e.OwnerReused, e.Stage, e.Method, e.Err,
	)
}

func (e *targetInitError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func targetInitContext(item *page, owner *page, stage, method string, err error) error {
	if err == nil {
		return nil
	}
	return &targetInitError{
		TargetID: item.targetID, TargetType: item.targetType,
		ParentSession: item.parentSessionID != "", WaitingForDebugger: item.waitingForDebugger,
		OwnerReused: owner != nil, Stage: stage, Method: method, Err: err,
	}
}

func launchBrowser(ctx context.Context, options LaunchOptions) (Browser, error) {
	if options.Viewport != nil {
		viewport := *options.Viewport
		if err := validateViewport(viewport); err != nil {
			return nil, err
		}
		options.Viewport = &viewport
	}
	options.AllowedOrigins = append([]string(nil), options.AllowedOrigins...)
	options.Extensions = append([]string(nil), options.Extensions...)
	options.ExtraArgs = append([]string(nil), options.ExtraArgs...)
	injection, err := buildInjection(options.Session, options.AllowedOrigins)
	if err != nil {
		return nil, err
	}
	options.Session = nil // Keep only the private, immutable snapshot.
	chromePath, err := findChrome(options.ChromePath)
	if err != nil {
		return nil, err
	}
	process, endpoint, address, err := startChrome(ctx, options, chromePath)
	if err != nil {
		return nil, err
	}
	conn, err := dial(ctx, address)
	if err != nil {
		process.Close()
		return nil, err
	}
	lifeCtx, cancel := context.WithCancel(ctx)
	b := &browser{
		conn: conn, process: process, endpoint: endpoint, websocketURL: address, options: options,
		ctx: lifeCtx, cancel: cancel, events: newEventStream(8192, false),
		done: make(chan struct{}), loopDone: make(chan struct{}),
		byTarget: make(map[string]*page), bySession: make(map[string]*page),
		targetErrors: make(map[string]error), sessionErrors: make(map[string]error),
		changed: make(chan struct{}), injection: injection,
	}
	go b.eventLoop()
	go func() {
		select {
		case <-lifeCtx.Done():
		case <-conn.done:
		case <-process.ctx.Done():
		}
		_ = b.Close()
	}()
	if options.DownloadDir != "" {
		if err := os.MkdirAll(options.DownloadDir, 0o700); err != nil {
			b.Close()
			return nil, err
		}
		if err := b.Call(ctx, "Browser.setDownloadBehavior", map[string]any{
			"behavior": "allow", "downloadPath": options.DownloadDir, "eventsEnabled": true,
		}, nil); err != nil {
			b.Close()
			return nil, err
		}
	}
	// Cookies must exist before even an externally created target can navigate.
	if err := b.setCookies(ctx, injection.cookies); err != nil {
		b.Close()
		return nil, err
	}
	if err := b.Call(ctx, "Target.setDiscoverTargets", map[string]any{"discover": true}, nil); err != nil {
		b.Close()
		return nil, err
	}
	if err := b.Call(ctx, "Target.setAutoAttach", autoAttachParams(), nil); err != nil {
		b.Close()
		return nil, fmt.Errorf("开启 target 自动附着失败：%w", err)
	}
	if len(options.Extensions) > 0 && !options.DisableExtensions {
		if err := b.loadExtensions(ctx); err != nil {
			b.Close()
			return nil, err
		}
	}
	if err := b.Err(); err != nil {
		b.Close()
		return nil, err
	}
	b.mu.Lock()
	if err := b.ctx.Err(); err != nil {
		b.mu.Unlock()
		b.Close()
		return nil, err
	}
	b.mu.Unlock()
	return b, nil
}

func autoAttachParams() map[string]any {
	return map[string]any{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true}
}

func (b *browser) eventLoop() {
	defer close(b.loopDone)
	defer func() {
		b.events.close()
		for _, item := range b.pageSnapshot() {
			item.shutdown(b.conn.failure())
		}
	}()
	for {
		select {
		case <-b.conn.done:
			return
		case event, ok := <-b.conn.events:
			if !ok {
				return
			}
			switch event.Method {
			case "Target.attachedToTarget":
				b.handleAttached(event)
			case "Target.detachedFromTarget":
				b.handleDetached(event)
			case "Target.targetInfoChanged":
				b.handleTargetInfo(event)
			case "Page.frameNavigated":
				b.handleFrameNavigated(event)
			}
			if err := b.events.push(event); err != nil {
				b.fail(err)
				return
			}
			if event.SessionID != "" {
				b.mu.RLock()
				item := b.bySession[event.SessionID]
				b.mu.RUnlock()
				if item != nil {
					if err := item.events.push(event); err != nil {
						b.fail(err)
						return
					}
				}
			}
		}
	}
}

func (b *browser) notifyLocked() {
	close(b.changed)
	b.changed = make(chan struct{})
}

func (b *browser) handleAttached(event Event) {
	var payload struct {
		SessionID          string `json:"sessionId"`
		WaitingForDebugger bool   `json:"waitingForDebugger"`
		TargetInfo         struct {
			TargetID string `json:"targetId"`
			Type     string `json:"type"`
			URL      string `json:"url"`
			Title    string `json:"title"`
		} `json:"targetInfo"`
	}
	if json.Unmarshal(event.Params, &payload) != nil || payload.SessionID == "" || payload.TargetInfo.TargetID == "" {
		b.fail(errors.New("target 附着事件无效，无法安全恢复 renderer"))
		return
	}
	b.mu.Lock()
	if b.bySession[payload.SessionID] != nil {
		b.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(b.ctx)
	item := &page{
		browser: b, targetID: payload.TargetInfo.TargetID, sessionID: payload.SessionID,
		parentSessionID: event.SessionID, targetType: payload.TargetInfo.Type,
		waitingForDebugger: payload.WaitingForDebugger,
		currentURL:         payload.TargetInfo.URL, title: payload.TargetInfo.Title,
		events: newEventStream(4096, true), ready: make(chan struct{}), ctx: ctx, cancel: cancel,
	}
	// Register synchronously before processing the next wire event. Initializing
	// in this loop would deadlock command replies; registering in a goroutine
	// would lose the first Runtime/Network events and race detach.
	b.bySession[item.sessionID] = item
	if b.byTarget[item.targetID] == nil {
		b.byTarget[item.targetID] = item
	}
	delete(b.targetErrors, item.targetID)
	b.notifyLocked()
	b.initWG.Add(1)
	b.mu.Unlock()
	go func() {
		defer b.initWG.Done()
		ctx, cancel := context.WithTimeout(item.ctx, targetInitTimeout)
		defer cancel()
		owner := b.healthyOwnerSession(item.targetID, item.sessionID)
		ownerReused := owner != nil && !item.waitingForDebugger
		if !ownerReused {
			owner = nil
		}
		err := b.initializeTarget(ctx, item, owner)
		b.completeTargetInit(item, err)
	}()
}

func (b *browser) completeTargetInit(item *page, err error) {
	item.finishInit(err)
	if err == nil || item.ctx.Err() != nil || b.ctx.Err() != nil {
		return
	}
	if b.targetInitFailureFatal(item, err) {
		b.fail(fmt.Errorf("启动 target 初始化失败，已关闭独立浏览器：%w", err))
	}
}

func (b *browser) targetInitFailureFatal(item *page, err error) bool {
	if b.options.TolerateTargetFailures {
		return false
	}
	if item.waitingForDebugger {
		// A paused service worker that cannot complete Runtime.enable stays
		// paused. Keeping it paused is fail-closed: it cannot execute before its
		// debugger session is configured. Resume failures are still fatal.
		var initErr *targetInitError
		if item.targetType == "service_worker" && errors.As(err, &initErr) && initErr.Stage != "resume" {
			return false
		}
		return true
	}
	return b.healthyOwnerSession(item.targetID, item.sessionID) == nil
}

func (b *browser) initializeTarget(ctx context.Context, item *page, owner *page) error {
	if err := b.preparePage(ctx, item, owner); err != nil {
		return err
	}
	if owner != nil {
		return nil
	}
	b.injectionMu.Lock()
	defer b.injectionMu.Unlock()
	if item.isDocument() {
		if err := item.applyInjection(ctx, b.injection.script); err != nil {
			return targetInitContext(item, owner, "injection", "Page.addScriptToEvaluateOnNewDocument", err)
		}
	}
	if item.waitingForDebugger {
		if err := item.Call(ctx, "Runtime.runIfWaitingForDebugger", nil, nil); err != nil {
			return targetInitContext(item, owner, "resume", "Runtime.runIfWaitingForDebugger", err)
		}
	}
	return nil
}

func (b *browser) healthyOwnerSession(targetID, excludeSessionID string) *page {
	b.mu.RLock()
	owner := b.byTarget[targetID]
	b.mu.RUnlock()
	if owner == nil || owner.sessionID == excludeSessionID {
		return nil
	}
	if !owner.initialized() {
		return nil
	}
	b.injectionMu.Lock()
	configured := owner.injectedSource == b.injection.script
	b.injectionMu.Unlock()
	if !configured {
		return nil
	}
	return owner
}

func (b *browser) handleDetached(event Event) {
	var payload struct {
		SessionID string `json:"sessionId"`
	}
	if json.Unmarshal(event.Params, &payload) != nil || payload.SessionID == "" {
		return
	}
	b.mu.Lock()
	item := b.bySession[payload.SessionID]
	if item != nil {
		delete(b.bySession, item.sessionID)
		b.sessionErrors[item.sessionID] = errPageClosed
		if b.byTarget[item.targetID] == item {
			delete(b.byTarget, item.targetID)
			for _, candidate := range b.bySession {
				if candidate.targetID == item.targetID {
					b.byTarget[item.targetID] = candidate
					break
				}
			}
			b.targetErrors[item.targetID] = errPageClosed
		}
		b.notifyLocked()
	}
	b.mu.Unlock()
	if item != nil {
		item.shutdown(errPageClosed)
	}
}

func (b *browser) handleTargetInfo(event Event) {
	var payload struct {
		TargetInfo struct{ TargetID, URL, Title string } `json:"targetInfo"`
	}
	if json.Unmarshal(event.Params, &payload) != nil {
		return
	}
	for _, item := range b.pageSnapshot() {
		if item.targetID == payload.TargetInfo.TargetID {
			item.setURL(payload.TargetInfo.URL)
			item.setTitle(payload.TargetInfo.Title)
		}
	}
}

func (b *browser) handleFrameNavigated(event Event) {
	var payload struct {
		Frame struct{ ID, URL, ParentID string } `json:"frame"`
	}
	if json.Unmarshal(event.Params, &payload) != nil {
		return
	}
	b.mu.RLock()
	item := b.bySession[event.SessionID]
	b.mu.RUnlock()
	if item != nil && payload.Frame.URL != "" && (payload.Frame.ParentID == "" || payload.Frame.ID == item.targetID) {
		item.setURL(payload.Frame.URL)
	}
}

func (b *browser) preparePage(ctx context.Context, item *page, owner *page) error {
	// Auto-attachment is recursive, including worker-created workers. Install
	// it on every target before that target is allowed to execute any script.
	// A secondary session must not replace the healthy owner's recursive setup.
	if owner == nil {
		if err := item.Call(ctx, "Target.setAutoAttach", autoAttachParams(), nil); err != nil {
			return targetInitContext(item, nil, "configure", "Target.setAutoAttach", err)
		}
	}
	commands := []string{"Runtime.enable", "Network.enable"}
	if item.isDocument() {
		commands = []string{"Page.enable", "Runtime.enable", "Network.enable", "Log.enable", "DOM.enable"}
	}
	for _, command := range commands {
		if err := item.Call(ctx, command, nil, nil); err != nil {
			return targetInitContext(item, owner, "enable", command, err)
		}
	}
	if !item.isDocument() {
		return nil
	}
	if owner != nil {
		return nil
	}
	if b.options.Viewport != nil && item.targetType == "page" {
		if err := item.SetViewport(ctx, *b.options.Viewport); err != nil {
			return targetInitContext(item, nil, "configure", "Emulation.setDeviceMetricsOverride", err)
		}
	}
	return b.overrideEmulation(ctx, item)
}

// overrideEmulation applies the locale and timezone override once per browser.
// Chrome stores both overrides at browser scope and rejects a second attempt on
// a later page with "Another locale override is already in effect"; repeating
// the call used to abort the whole session when a design opened in a new tab.
func (b *browser) overrideEmulation(ctx context.Context, item *page) error {
	b.emulationMu.Lock()
	defer b.emulationMu.Unlock()
	if b.emulationReady {
		return nil
	}
	if b.options.Timezone != "" {
		if err := item.Call(ctx, "Emulation.setTimezoneOverride", map[string]any{"timezoneId": b.options.Timezone}, nil); err != nil {
			return targetInitContext(item, nil, "configure", "Emulation.setTimezoneOverride", err)
		}
	}
	if b.options.Locale != "" {
		if err := item.Call(ctx, "Emulation.setLocaleOverride", map[string]any{"locale": b.options.Locale}, nil); err != nil {
			return targetInitContext(item, nil, "configure", "Emulation.setLocaleOverride", err)
		}
	}
	b.emulationReady = true
	return nil
}

func (b *browser) Endpoint() string     { return b.endpoint }
func (b *browser) Events() <-chan Event { return b.events.events() }
func (b *browser) Call(ctx context.Context, method string, params, result any) error {
	return b.conn.call(ctx, "", method, params, result)
}

func (b *browser) waitPage(ctx context.Context, targetID, sessionID string) (Page, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	for {
		b.mu.RLock()
		item, err := b.byTarget[targetID], b.targetErrors[targetID]
		if sessionID != "" {
			item, err = b.bySession[sessionID], b.sessionErrors[sessionID]
		}
		changed := b.changed
		b.mu.RUnlock()
		if item != nil {
			if err := item.waitReady(ctx); err != nil {
				return nil, err
			}
			return item, nil
		}
		if err != nil {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("等待 target 就绪失败：%w", ctx.Err())
		case <-b.conn.done:
			return nil, b.conn.failure()
		case <-changed:
		}
	}
}

func (b *browser) NewPage(ctx context.Context) (Page, error) {
	var response struct {
		TargetID string `json:"targetId"`
	}
	if err := b.Call(ctx, "Target.createTarget", map[string]any{"url": "about:blank"}, &response); err != nil {
		return nil, err
	}
	item, err := b.waitPage(ctx, response.TargetID, "")
	if err != nil {
		closeCtx, cancel := context.WithTimeout(b.ctx, 2*time.Second)
		defer cancel()
		_ = b.Call(closeCtx, "Target.closeTarget", map[string]any{"targetId": response.TargetID}, nil)
	}
	return item, err
}

func (b *browser) Attach(ctx context.Context, targetID string) (Page, error) {
	b.mu.RLock()
	existing := b.byTarget[targetID]
	b.mu.RUnlock()
	if existing != nil {
		if err := existing.waitReady(ctx); err != nil {
			return nil, err
		}
		return existing, nil
	}
	return b.AttachFresh(ctx, targetID)
}

func (b *browser) AttachFresh(ctx context.Context, targetID string) (Page, error) {
	var response struct {
		SessionID string `json:"sessionId"`
	}
	if err := b.Call(ctx, "Target.attachToTarget", map[string]any{"targetId": targetID, "flatten": true}, &response); err != nil {
		return nil, err
	}
	item, err := b.waitPage(ctx, targetID, response.SessionID)
	if err != nil {
		cleanupCtx, cancel := context.WithTimeout(b.ctx, 2*time.Second)
		defer cancel()
		_ = b.Call(cleanupCtx, "Target.detachFromTarget", map[string]any{"sessionId": response.SessionID}, nil)
	}
	return item, err
}

func (b *browser) Pages(ctx context.Context) ([]TargetInfo, error) {
	var response struct {
		TargetInfos []struct {
			TargetID string `json:"targetId"`
			Type     string `json:"type"`
			URL      string `json:"url"`
			Title    string `json:"title"`
		} `json:"targetInfos"`
	}
	if err := b.Call(ctx, "Target.getTargets", nil, &response); err != nil {
		return nil, err
	}
	result := make([]TargetInfo, 0, len(response.TargetInfos))
	for _, item := range response.TargetInfos {
		if item.Type == "page" {
			result = append(result, TargetInfo{ID: item.TargetID, Type: item.Type, URL: item.URL, Title: item.Title})
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result, nil
}

func (b *browser) Close() error {
	b.closeOnce.Do(func() {
		b.cancel()
		b.mu.Lock()
		b.mu.Unlock()
		b.conn.close()
		b.closeErr = b.process.Close()
		<-b.loopDone // No more initWG.Add calls are possible after this point.
		b.initWG.Wait()
		<-b.conn.readDone
		if err := b.Err(); err != nil {
			b.closeErr = err
		}
		close(b.done)
	})
	return b.closeErr
}

// Err reports terminal asynchronous errors without changing Browser's API.
func (b *browser) Err() error {
	b.mu.RLock()
	err := b.failure
	b.mu.RUnlock()
	if err != nil {
		return err
	}
	if err = b.conn.failure(); err != nil && !errors.Is(err, errConnectionClosed) {
		return err
	}
	return nil
}

func (b *browser) fail(err error) {
	b.mu.Lock()
	if b.failure == nil {
		b.failure = err
	}
	b.mu.Unlock()
	b.conn.fail(err)
}

func (b *browser) callSession(ctx context.Context, sessionID, method string, params, result any) error {
	b.mu.RLock()
	item := b.bySession[sessionID]
	b.mu.RUnlock()
	if item == nil {
		return fmt.Errorf("未知 CDP session")
	}
	if err := item.waitReady(ctx); err != nil {
		return err
	}
	return item.Call(ctx, method, params, result)
}

func (b *browser) pageSnapshot() []*page {
	b.mu.RLock()
	defer b.mu.RUnlock()
	result := make([]*page, 0, len(b.bySession))
	for _, item := range b.bySession {
		result = append(result, item)
	}
	return result
}

func (b *browser) sessions() []TargetInfo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	result := make([]TargetInfo, 0, len(b.byTarget))
	for _, item := range b.byTarget {
		result = append(result, TargetInfo{ID: item.targetID, Type: item.targetType, URL: item.URL(), Title: item.titleValue()})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result
}

func (b *browser) Targets() []TargetInfo { return b.sessions() }
func (b *browser) Extensions() []ExtensionInfo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return append([]ExtensionInfo(nil), b.extensions...)
}

func init() { Launch = launchBrowser }
