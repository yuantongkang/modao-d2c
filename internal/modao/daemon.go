package modao

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/browser/cdp"
	"github.com/yuantongkang/modao-d2c/internal/report"
	"github.com/yuantongkang/modao-d2c/internal/securefs"
	"github.com/yuantongkang/modao-d2c/internal/session"
	"github.com/yuantongkang/modao-d2c/internal/version"
)

const (
	DefaultDaemonBind    = "127.0.0.1:8788"
	DefaultDaemonIdle    = 20 * time.Minute
	DefaultDaemonMaxTabs = 3
	daemonRevCacheTTL    = 3 * time.Second
)

type cachedRevEntry struct {
	rev DocumentRevision
	at  time.Time
}

type DaemonStateFile struct {
	PID         int    `json:"pid"`
	URL         string `json:"url"`
	Bind        string `json:"bind"`
	ToolVersion string `json:"toolVersion"`
	StartedAt   string `json:"startedAt"`
	IdleSeconds int    `json:"idleSeconds"`
	MaxTabs     int    `json:"maxTabs"`
}

type DaemonOptions struct {
	Bind    string
	Idle    time.Duration
	MaxTabs int
	Token   string
}

type warmDocTab struct {
	baseURL    string
	docKey     string
	automation *Automation
	opMu       sync.Mutex
	lastUsed   time.Time
}

// Daemon holds a persistent zero-browser NativeRenderPool + RAM Kiwi cache,
// with an optional lazy LRU Chrome tab pool across multiple documents when Chrome fallback is requested.
type Daemon struct {
	config  Config
	bind    string
	token   string
	idle    time.Duration
	maxTabs int
	started time.Time

	poolMu        sync.Mutex
	browserCtx    context.Context
	browserCancel context.CancelFunc
	browser       cdp.Browser
	auth          *session.Document
	tabs          map[string]*warmDocTab
	nativePool    *NativeRenderPool
	revMu         sync.Mutex
	revCache      map[string]cachedRevEntry
	lastActivity  time.Time
	activeOps    atomic.Int64
	reqTotal     atomic.Int64
	tabHits      atomic.Int64
	cacheHits    atomic.Int64
	errTotal     atomic.Int64

	stopOnce sync.Once
	stopCh   chan struct{}
	server   *http.Server
}

func DaemonStatePath(config Config) string {
	return filepath.Join(daemonHome(config), "daemon.json")
}

func DaemonTokenPath(config Config) string {
	return filepath.Join(daemonHome(config), "daemon-token")
}

func daemonHome(config Config) string {
	if strings.TrimSpace(config.Paths.Home) != "" {
		return config.Paths.Home
	}
	if h, err := os.UserHomeDir(); err == nil {
		return filepath.Join(h, ".modao-d2c-cli")
	}
	return ".modao-d2c-cli"
}

func EnsureDaemonToken(config Config) (string, error) {
	path := DaemonTokenPath(config)
	if raw, err := securefs.ReadPrivateFile(path, 4096); err == nil {
		if tok := strings.TrimSpace(string(raw)); len(tok) >= 32 {
			return tok, nil
		}
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(buf)
	if err := securefs.EnsurePrivateDir(filepath.Dir(path)); err != nil {
		return "", err
	}
	if err := securefs.WriteFileAtomic(path, []byte(tok+"\n"), 0o600); err != nil {
		return "", err
	}
	return tok, nil
}

func NormalizeDaemonBaseURL(rawURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return strings.TrimSpace(rawURL)
	}
	q := parsed.Query()
	q.Del("item-id")
	q.Del("node-id")
	parsed.RawQuery = q.Encode()
	parsed.Fragment = ""
	return parsed.String()
}

func NewDaemon(config Config, opts DaemonOptions) (*Daemon, error) {
	bind := strings.TrimSpace(opts.Bind)
	if bind == "" {
		bind = DefaultDaemonBind
	}
	if !isLoopbackBind(bind) && strings.TrimSpace(opts.Token) == "" {
		return nil, fmt.Errorf("非 loopback daemon 必须配置 token")
	}
	idle := opts.Idle
	if idle <= 0 {
		idle = DefaultDaemonIdle
	}
	maxTabs := opts.MaxTabs
	if maxTabs <= 0 || maxTabs > 8 {
		maxTabs = DefaultDaemonMaxTabs
	}
	tok := strings.TrimSpace(opts.Token)
	if tok == "" {
		var err error
		tok, err = EnsureDaemonToken(config)
		if err != nil {
			return nil, err
		}
	}
	now := time.Now()
	bCtx, bCancel := context.WithCancel(context.Background())
	nativePool, _ := NewNativeRenderPool(config)
	return &Daemon{
		config:        config,
		bind:          bind,
		token:         tok,
		idle:          idle,
		maxTabs:       maxTabs,
		started:       now,
		lastActivity:  now,
		browserCtx:    bCtx,
		browserCancel: bCancel,
		tabs:          map[string]*warmDocTab{},
		nativePool:    nativePool,
		revCache:      map[string]cachedRevEntry{},
		stopCh:        make(chan struct{}),
	}, nil
}

// checkRevisionCached deduplicates /access freshness HTTP calls within daemonRevCacheTTL (3s).
func (d *Daemon) checkRevisionCached(ctx context.Context, cfg Config, shareURL string, noCache bool) (DocumentRevision, error) {
	key := NormalizeDaemonBaseURL(shareURL)
	if !noCache && key != "" {
		d.revMu.Lock()
		if ent, ok := d.revCache[key]; ok && time.Since(ent.at) < daemonRevCacheTTL {
			d.revMu.Unlock()
			return ent.rev, nil
		}
		d.revMu.Unlock()
	}
	rev, err := CheckDocumentRevision(ctx, cfg, nil, shareURL)
	if err == nil && rev.Cacheable() && key != "" {
		d.revMu.Lock()
		if d.revCache == nil {
			d.revCache = map[string]cachedRevEntry{}
		}
		d.revCache[key] = cachedRevEntry{rev: rev, at: time.Now()}
		d.revMu.Unlock()
	}
	return rev, err
}

func (d *Daemon) Handler() http.Handler {
	return http.HandlerFunc(d.handleHTTP)
}

func (d *Daemon) Serve(ctx context.Context, listener net.Listener) error {
	d.server = &http.Server{Handler: d.Handler(), ReadHeaderTimeout: 10 * time.Second}
	addr := listener.Addr().String()
	state := DaemonStateFile{
		PID:         os.Getpid(),
		URL:         "http://" + addr,
		Bind:        addr,
		ToolVersion: version.Version,
		StartedAt:   d.started.UTC().Format(time.RFC3339Nano),
		IdleSeconds: int(d.idle / time.Second),
		MaxTabs:     d.maxTabs,
	}
	if err := report.WritePrivateJSON(DaemonStatePath(d.config), state); err != nil {
		return err
	}
	defer func() {
		d.Close()
		_ = os.Remove(DaemonStatePath(d.config))
	}()

	go d.idleWatchdog()
	go func() {
		select {
		case <-ctx.Done():
			d.Stop()
		case <-d.stopCh:
		}
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = d.server.Shutdown(shutCtx)
	}()

	err := d.server.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (d *Daemon) Stop() {
	d.stopOnce.Do(func() { close(d.stopCh) })
}

func (d *Daemon) Close() {
	d.Stop()
	d.poolMu.Lock()
	defer d.poolMu.Unlock()
	for k, tab := range d.tabs {
		if tab.automation != nil && tab.automation.Page != nil {
			closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = tab.automation.Page.Close(closeCtx)
			cancel()
		}
		delete(d.tabs, k)
	}
	if d.nativePool != nil {
		d.nativePool.Close()
	}
	if d.browser != nil {
		_ = d.browser.Close()
		d.browser = nil
	}
	if d.browserCancel != nil {
		d.browserCancel()
	}
}

func (d *Daemon) idleWatchdog() {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-d.stopCh:
			return
		case <-ticker.C:
			if d.activeOps.Load() > 0 {
				continue
			}
			d.poolMu.Lock()
			idleFor := time.Since(d.lastActivity)
			d.poolMu.Unlock()
			if idleFor >= d.idle {
				d.Stop()
				return
			}
		}
	}
}

func (d *Daemon) touchActivity() {
	d.poolMu.Lock()
	d.lastActivity = time.Now()
	d.poolMu.Unlock()
}

func (d *Daemon) authorized(r *http.Request) bool {
	if d.token == "" {
		return true
	}
	hdr := r.Header.Get("Authorization")
	if !strings.HasPrefix(hdr, "Bearer ") {
		return false
	}
	got := strings.TrimSpace(strings.TrimPrefix(hdr, "Bearer "))
	return subtle.ConstantTimeCompare([]byte(got), []byte(d.token)) == 1
}

// acquireTab returns a warm, ready Automation tab for shareURL, launching Chrome once
// and opening/reusing an LRU tab inside it without cold-starting per request.
func (d *Daemon) acquireTab(ctx context.Context, shareURL string, viewportStr string) (*warmDocTab, bool, error) {
	baseURL := NormalizeDaemonBaseURL(shareURL)
	docKey := documentSHA256(baseURL)

	d.poolMu.Lock()
	defer d.poolMu.Unlock()
	d.lastActivity = time.Now()

	// Check browser health.
	if d.browser != nil {
		if fr, ok := d.browser.(cdp.FailureReporter); ok && fr.Err() != nil {
			_ = d.browser.Close()
			d.browser = nil
			d.tabs = map[string]*warmDocTab{}
		}
	}

	// Return live tab immediately if already warm!
	if tab, ok := d.tabs[baseURL]; ok && tab.automation != nil {
		alive := true
		if fr, ok := tab.automation.Page.(cdp.FailureReporter); ok && fr.Err() != nil {
			alive = false
		}
		if fr, ok := tab.automation.Editor.(cdp.FailureReporter); ok && fr.Err() != nil {
			alive = false
		}
		if alive {
			tab.lastUsed = time.Now()
			d.tabHits.Add(1)
			_ = tab.automation.Page.Call(ctx, "Page.bringToFront", nil, nil)
			return tab, true, nil
		}
		delete(d.tabs, baseURL)
	}

	// Load fresh auth if needed.
	auth, err := LoadAuth(d.config)
	if err != nil {
		return nil, false, fmt.Errorf("daemon 读取墨刀登录态失败：%w", err)
	}
	if err := auth.Validate(SessionPolicy(d.config)); err != nil {
		return nil, false, err
	}
	d.auth = auth

	vpW, vpH := 2880, 1800
	if w, h, err := ParseSize(viewportStr); err == nil {
		vpW, vpH = w, h
	} else if w, h, err := ParseSize(d.config.Browser.Viewport); err == nil {
		vpW, vpH = w, h
	}

	launchOrEnsureBrowser := func() error {
		if d.browser != nil {
			return nil
		}
		profileDir, _, profErr := resolveAutomationProfileDir(d.config.Paths.Profiles, "daemon")
		if profErr != nil {
			return profErr
		}
		browser, launchErr := cdp.Launch(d.browserCtx, cdp.LaunchOptions{
			ChromePath:             d.config.Browser.ChromePath,
			UserDataDir:            profileDir,
			Headless:               true,
			Viewport:               &cdp.Viewport{Width: vpW, Height: vpH, DeviceScaleFactor: 1},
			Locale:                 d.config.Browser.Locale,
			Timezone:               d.config.Browser.Timezone,
			DisableExtensions:      true,
			ExtraArgs: []string{
				"--disable-background-timer-throttling",
				"--disable-renderer-backgrounding",
				"--disable-backgrounding-occluded-windows",
			},
			Session:                auth,
			AllowedOrigins:         d.config.Browser.Origins,
			AutoInject:             true,
			DownloadDir:            d.config.Paths.Downloads,
			TolerateTargetFailures: true,
		})
		if launchErr != nil {
			return launchErr
		}
		d.browser = browser
		return nil
	}
	if err := launchOrEnsureBrowser(); err != nil {
		return nil, false, err
	}

	// Evict least-recently-used tab if pool is full.
	if len(d.tabs) >= d.maxTabs {
		var oldestKey string
		var oldestTime time.Time
		for k, t := range d.tabs {
			if oldestKey == "" || t.lastUsed.Before(oldestTime) {
				oldestKey, oldestTime = k, t.lastUsed
			}
		}
		if oldestKey != "" {
			if evicted := d.tabs[oldestKey]; evicted != nil && evicted.automation != nil && evicted.automation.Page != nil {
				closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				_ = evicted.automation.Page.Close(closeCtx)
				cancel()
			}
			delete(d.tabs, oldestKey)
		}
	}

	page, err := d.browser.NewPage(ctx)
	if err != nil {
		// If the shared Chrome process died externally, cleanly recycle and relaunch once.
		_ = d.browser.Close()
		d.browser = nil
		d.tabs = map[string]*warmDocTab{}
		if relaunchErr := launchOrEnsureBrowser(); relaunchErr != nil {
			return nil, false, relaunchErr
		}
		page, err = d.browser.NewPage(ctx)
		if err != nil {
			return nil, false, err
		}
	}
	if err := page.SetViewport(ctx, cdp.Viewport{Width: vpW, Height: vpH, DeviceScaleFactor: 1}); err != nil {
		_ = page.Close(ctx)
		return nil, false, err
	}
	if err := page.InjectSession(ctx, auth); err != nil {
		_ = page.Close(ctx)
		return nil, false, err
	}
	navURL := strings.TrimSpace(shareURL)
	if navURL == "" {
		navURL = baseURL
	}
	if err := page.Navigate(ctx, navURL); err != nil {
		_ = page.Close(ctx)
		return nil, false, err
	}
	tabCfg := d.config
	tabCfg.Browser.ShareURL = baseURL
	auto := &Automation{
		Config:        tabCfg,
		Auth:          auth,
		Browser:       d.browser,
		Page:          page,
		lastViewportW: vpW,
		lastViewportH: vpH,
	}
	editor, err := auto.attachEditor(ctx, 90*time.Second)
	if err != nil {
		_ = page.Close(ctx)
		return nil, false, err
	}
	auto.Editor = editor
	if err := auto.waitEditorReady(ctx, 180*time.Second); err != nil {
		_ = page.Close(ctx)
		return nil, false, err
	}
	tab := &warmDocTab{
		baseURL:    baseURL,
		docKey:     docKey,
		automation: auto,
		lastUsed:   time.Now(),
	}
	d.tabs[baseURL] = tab
	return tab, false, nil
}

func (d *Daemon) relocateWarmTab(ctx context.Context, tab *warmDocTab, shareURL string) error {
	if tab == nil || tab.automation == nil || tab.automation.Page == nil {
		return fmt.Errorf("tab 不可用")
	}
	navURL := strings.TrimSpace(shareURL)
	if navURL == "" {
		return fmt.Errorf("shareURL 为空")
	}
	_ = tab.automation.Page.Call(ctx, "Page.bringToFront", nil, nil)
	if err := tab.automation.Page.Navigate(ctx, navURL); err != nil {
		return err
	}
	editor, err := tab.automation.attachEditor(ctx, 90*time.Second)
	if err != nil {
		return err
	}
	tab.automation.Editor = editor
	tab.automation.activePage = ""
	tab.automation.legacyExpandedPages = nil
	return tab.automation.waitEditorReady(ctx, 180*time.Second)
}

func (d *Daemon) evictTabIfDead(baseURL string, tab *warmDocTab) {
	if tab == nil || tab.automation == nil {
		return
	}
	dead := false
	if fr, ok := tab.automation.Page.(cdp.FailureReporter); ok && fr.Err() != nil {
		dead = true
	}
	if fr, ok := tab.automation.Editor.(cdp.FailureReporter); ok && fr.Err() != nil {
		dead = true
	}
	if !dead {
		return
	}
	d.poolMu.Lock()
	if cur, ok := d.tabs[baseURL]; ok && cur == tab {
		delete(d.tabs, baseURL)
	}
	d.poolMu.Unlock()
}

// --- Daemon RPC Request/Response Types ---

type DaemonBoardsRequest struct {
	ShareURL   string   `json:"shareUrl"`
	Page       string   `json:"page,omitempty"`
	ExpandPath []string `json:"expandPath,omitempty"`
	ExpandID   string   `json:"expandId,omitempty"`
	Filter     string   `json:"filter,omitempty"`
	NoCache    bool     `json:"noCache,omitempty"`
	AllPages   bool     `json:"allPages,omitempty"`
	Offline    bool     `json:"offline,omitempty"`
	Browser    bool     `json:"browser,omitempty"`
}

type DaemonBoardsResponse struct {
	Total       int               `json:"total"`
	Filter      string            `json:"filter"`
	Page        string            `json:"page"`
	ExpandPath  []string          `json:"expandPath"`
	ExpandID    string            `json:"expandId"`
	Boards      []Board           `json:"boards"`
	Pages       []KiwiPageSummary `json:"pages,omitempty"`
	WarmTabHit  bool              `json:"warmTabHit"`
	CacheHit    bool              `json:"cacheHit"`
	ZeroBrowser bool              `json:"zeroBrowser,omitempty"`
	Revision    *DocumentRevision `json:"revision,omitempty"`
	DurationMS  int64             `json:"durationMs"`
}

type DaemonCaptureRequest struct {
	Manifest       Manifest `json:"manifest"`
	OutRoot        string   `json:"outRoot,omitempty"`
	PackDir        string   `json:"packDir,omitempty"`
	Resume         bool     `json:"resume,omitempty"`
	SkipScreens    bool     `json:"skipScreens,omitempty"`
	Viewport       string   `json:"viewport,omitempty"`
	TimeoutSeconds int      `json:"timeoutSeconds,omitempty"`
	NoCache        bool     `json:"noCache,omitempty"`
	ExpandSection  bool     `json:"expandSection,omitempty"`
	Language       string   `json:"language,omitempty"`
	Browser        bool     `json:"browser,omitempty"`
}

type DaemonCaptureResponse struct {
	Summary     PackSummary       `json:"summary"`
	WarmTabHit  bool              `json:"warmTabHit"`
	CacheHit    bool              `json:"cacheHit"`
	ZeroBrowser bool              `json:"zeroBrowser,omitempty"`
	Revision    *DocumentRevision `json:"revision,omitempty"`
	DurationMS  int64             `json:"durationMs"`
	Error       string            `json:"error,omitempty"`
}

type DaemonInspectRequest struct {
	ShareURL       string   `json:"shareUrl"`
	Page           string   `json:"page,omitempty"`
	BoardID        string   `json:"boardId"`
	Name           string   `json:"name,omitempty"`
	ExpandPath     []string `json:"expandPath,omitempty"`
	ExpandID       string   `json:"expandId,omitempty"`
	OutDir         string   `json:"outDir,omitempty"`
	TimeoutSeconds int      `json:"timeoutSeconds,omitempty"`
	NoCache        bool     `json:"noCache,omitempty"`
	WithCode       bool     `json:"withCode,omitempty"`
	Language       string   `json:"language,omitempty"`
	Offline        bool     `json:"offline,omitempty"`
	Browser        bool     `json:"browser,omitempty"`
}

type DaemonInspectResponse struct {
	BoardID     string            `json:"boardId"`
	Name        string            `json:"name"`
	Page        string            `json:"page,omitempty"`
	ExpandPath  []string          `json:"expandPath,omitempty"`
	OutDir      string            `json:"outDir,omitempty"`
	Spec        *DesignSpec       `json:"spec,omitempty"`
	JSXBytes    int               `json:"jsxBytes"`
	CSSBytes    int               `json:"cssBytes"`
	WarmTabHit  bool              `json:"warmTabHit"`
	CacheHit    bool              `json:"cacheHit"`
	ZeroBrowser bool              `json:"zeroBrowser,omitempty"`
	Revision    *DocumentRevision `json:"revision,omitempty"`
	DurationMS  int64             `json:"durationMs"`
	Error       string            `json:"error,omitempty"`
}

type DaemonSliceRequest struct {
	ShareURL string       `json:"shareUrl"`
	Options  SliceOptions `json:"options"`
	Browser  bool         `json:"browser,omitempty"`
	Offline  bool         `json:"offline,omitempty"`
	NoCache  bool         `json:"noCache,omitempty"`
}

type DaemonSliceResponse struct {
	Result      SliceResult `json:"result"`
	WarmTabHit  bool        `json:"warmTabHit"`
	CacheHit    bool        `json:"cacheHit,omitempty"`
	ZeroBrowser bool        `json:"zeroBrowser,omitempty"`
	DurationMS  int64       `json:"durationMs"`
	Error       string      `json:"error,omitempty"`
}

type DaemonHealthResponse struct {
	OK               bool                  `json:"ok"`
	Service          string                `json:"service"`
	PID              int                   `json:"pid"`
	ToolVersion      string                `json:"toolVersion"`
	UptimeSeconds    int64                 `json:"uptimeSeconds"`
	IdleRemainingSec int64                 `json:"idleRemainingSeconds"`
	MaxTabs          int                   `json:"maxTabs"`
	OpenTabs         []map[string]any      `json:"openTabs"`
	NativeRenderer   *NativeRendererStatus `json:"nativeRenderer,omitempty"`
	Requests         int64                 `json:"requests"`
	WarmTabHits      int64                 `json:"warmTabHits"`
	CacheHits        int64                 `json:"cacheHits"`
	Errors           int64                 `json:"errors"`
}

func (d *Daemon) handleHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/v1/health" && r.Method == http.MethodGet {
		d.handleHealth(w)
		return
	}
	if !d.authorized(r) {
		writeServiceJSON(w, http.StatusUnauthorized, map[string]any{"error": "missing or invalid daemon bearer token"})
		return
	}
	if r.URL.Path == "/v1/shutdown" && r.Method == http.MethodPost {
		writeServiceJSON(w, http.StatusOK, map[string]any{"stopping": true})
		go d.Stop()
		return
	}

	d.activeOps.Add(1)
	d.reqTotal.Add(1)
	defer func() {
		d.activeOps.Add(-1)
		d.touchActivity()
	}()

	switch {
	case r.URL.Path == "/v1/boards" && r.Method == http.MethodPost:
		d.handleBoards(w, r)
	case r.URL.Path == "/v1/capture" && r.Method == http.MethodPost:
		d.handleCapture(w, r)
	case r.URL.Path == "/v1/inspect" && r.Method == http.MethodPost:
		d.handleInspect(w, r)
	case r.URL.Path == "/v1/slice" && r.Method == http.MethodPost:
		d.handleSlice(w, r)
	default:
		writeServiceJSON(w, http.StatusNotFound, map[string]any{"error": "未知 daemon 路由"})
	}
}

func (d *Daemon) handleHealth(w http.ResponseWriter) {
	d.poolMu.Lock()
	idleRem := int64((d.idle - time.Since(d.lastActivity)).Seconds())
	if idleRem < 0 {
		idleRem = 0
	}
	tabs := make([]map[string]any, 0, len(d.tabs))
	for _, tab := range d.tabs {
		activePage := ""
		if tab.automation != nil {
			activePage = tab.automation.activePage
		}
		tabs = append(tabs, map[string]any{
			"docKey":     tab.docKey[:12],
			"baseUrl":    redactURL(tab.baseURL),
			"activePage": activePage,
			"lastUsed":   tab.lastUsed.UTC().Format(time.RFC3339),
		})
	}
	d.poolMu.Unlock()
	var nativeSt *NativeRendererStatus
	if d.nativePool != nil {
		st := d.nativePool.Status()
		nativeSt = &st
	}
	writeServiceJSON(w, http.StatusOK, DaemonHealthResponse{
		OK:               true,
		Service:          "modao-d2c-daemon",
		PID:              os.Getpid(),
		ToolVersion:      version.Version,
		UptimeSeconds:    int64(time.Since(d.started).Seconds()),
		IdleRemainingSec: idleRem,
		MaxTabs:          d.maxTabs,
		OpenTabs:         tabs,
		NativeRenderer:   nativeSt,
		Requests:         d.reqTotal.Load(),
		WarmTabHits:      d.tabHits.Load(),
		CacheHits:        d.cacheHits.Load(),
		Errors:           d.errTotal.Load(),
	})
}

func decodeDaemonBody(r *http.Request, dst any) error {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, dst)
}

func (d *Daemon) handleBoards(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	var req DaemonBoardsRequest
	if err := decodeDaemonBody(r, &req); err != nil {
		d.errTotal.Add(1)
		writeServiceJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	shareURL := strings.TrimSpace(req.ShareURL)
	if shareURL == "" {
		shareURL = d.config.Browser.ShareURL
	}
	expansionIDs := (Target{ExpandPath: req.ExpandPath, ExpandID: req.ExpandID}).ExpansionIDs()

	cache := OpenDocCache(d.config)
	var revPtr *DocumentRevision
	if !req.Offline {
		if rev, err := d.checkRevisionCached(r.Context(), d.config, shareURL, req.NoCache); err == nil && rev.Cacheable() {
			revPtr = &rev
		}
	}

	// Fast path 0 (Zero-Browser, RAM-cached KiwiDoc in daemon process -> <1ms offline / ~200ms live):
	if !req.Browser {
		if docRes, zbErr := FetchDocumentZeroBrowser(r.Context(), d.config, nil, shareURL, ZeroBrowserDocOptions{
			NoCache:       req.NoCache,
			Offline:       req.Offline,
			PrecheckedRev: revPtr,
		}); zbErr == nil && docRes != nil && docRes.Doc != nil {
			boards, resolvedPage, bErr := BoardsFromKiwiDoc(docRes.Doc, req.Page, expansionIDs, req.Filter, req.AllPages)
			if bErr == nil {
				if docRes.CacheHit {
					d.cacheHits.Add(1)
				}
				rev := docRes.Revision
				writeServiceJSON(w, http.StatusOK, DaemonBoardsResponse{
					Total:       len(boards),
					Filter:      req.Filter,
					Page:        resolvedPage,
					ExpandPath:  req.ExpandPath,
					ExpandID:    req.ExpandID,
					Boards:      boards,
					Pages:       ListPagesFromKiwiDoc(docRes.Doc),
					CacheHit:    docRes.CacheHit,
					ZeroBrowser: true,
					Revision:    &rev,
					DurationMS:  time.Since(started).Milliseconds(),
				})
				return
			}
		}
	}

	if !req.NoCache && revPtr != nil {
		if cachedBoards, ok := cache.LookupBoards(*revPtr, req.Page, expansionIDs); ok {
			d.cacheHits.Add(1)
			filtered := filterBoardsSlice(cachedBoards, req.Filter)
			writeServiceJSON(w, http.StatusOK, DaemonBoardsResponse{
				Total: len(filtered), Filter: req.Filter, Page: req.Page,
				ExpandPath: req.ExpandPath, ExpandID: req.ExpandID,
				Boards: filtered, CacheHit: true, Revision: revPtr,
				DurationMS: time.Since(started).Milliseconds(),
			})
			return
		}
	}

	tab, hit, err := d.acquireTab(r.Context(), shareURL, "")
	if err != nil {
		d.errTotal.Add(1)
		writeServiceJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	tab.opMu.Lock()
	defer func() {
		d.evictTabIfDead(tab.baseURL, tab)
		tab.opMu.Unlock()
	}()

	page := strings.TrimSpace(req.Page)
	if page != "" {
		if err := tab.automation.SelectPage(r.Context(), page); err != nil {
			d.errTotal.Add(1)
			writeServiceJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
	}
	if err := tab.automation.EnsureD2CPlus(r.Context()); err != nil {
		d.errTotal.Add(1)
		writeServiceJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if page != "" {
		if err := tab.automation.SelectPage(r.Context(), page); err != nil {
			d.errTotal.Add(1)
			writeServiceJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
	}
	if err := tab.automation.ExpandTree(r.Context(), expansionIDs...); err != nil {
		d.errTotal.Add(1)
		writeServiceJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	boards, err := tab.automation.Boards(r.Context(), "")
	if err != nil {
		d.errTotal.Add(1)
		writeServiceJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if revPtr != nil {
		_ = cache.RecordBoards(*revPtr, page, expansionIDs, boards)
	}
	filtered := filterBoardsSlice(boards, req.Filter)
	writeServiceJSON(w, http.StatusOK, DaemonBoardsResponse{
		Total: len(filtered), Filter: req.Filter, Page: page,
		ExpandPath: req.ExpandPath, ExpandID: req.ExpandID,
		Boards: filtered, WarmTabHit: hit, Revision: revPtr,
		DurationMS: time.Since(started).Milliseconds(),
	})
}

func filterBoardsSlice(boards []Board, filter string) []Board {
	filter = strings.TrimSpace(filter)
	if filter == "" {
		return boards
	}
	out := make([]Board, 0, len(boards))
	for _, b := range boards {
		if strings.Contains(b.Name, filter) || strings.Contains(b.ID, filter) {
			out = append(out, b)
		}
	}
	return out
}

func (d *Daemon) handleCapture(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	var req DaemonCaptureRequest
	if err := decodeDaemonBody(r, &req); err != nil {
		d.errTotal.Add(1)
		writeServiceJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	cfg := d.config
	shareURL := strings.TrimSpace(req.Manifest.ShareURL)
	if shareURL == "" {
		shareURL = cfg.Browser.ShareURL
	}
	cfg.Browser.ShareURL = shareURL
	req.Manifest.ShareURL = shareURL

	zbMode := !req.Browser
	workers := 1
	if zbMode {
		workers = 4
	}
	opts := PackOptions{
		OutRoot:        req.OutRoot,
		PackDir:        req.PackDir,
		Resume:         req.Resume,
		Serial:         !zbMode,
		Workers:        workers,
		TimeoutSeconds: req.TimeoutSeconds,
		SkipScreens:    req.SkipScreens,
		Headless:       true,
		Tag:            "daemon",
		Viewport:       req.Viewport,
		ZeroBrowserD2C: zbMode,
		Language:       req.Language,
		NoCache:        req.NoCache,
	}
	manifest, resolvedCfg, resolvedOpts, err := ResolvePackRequest(cfg, req.Manifest, opts)
	if err != nil {
		d.errTotal.Add(1)
		writeServiceJSON(w, http.StatusBadRequest, DaemonCaptureResponse{Error: err.Error(), DurationMS: time.Since(started).Milliseconds()})
		return
	}

	// 1. Zero-browser version-pinned cache fast path (~84-350ms, deduplicated via 3s rev cache).
	cache := OpenDocCache(resolvedCfg)
	var revPtr *DocumentRevision
	if rev, revErr := d.checkRevisionCached(r.Context(), resolvedCfg, shareURL, req.NoCache); revErr == nil && rev.Cacheable() {
		revPtr = &rev
		resolvedOpts.PrecheckedRev = revPtr
		if !req.NoCache {
			hits := make([]CachedTargetEntry, len(manifest.Targets))
			allHit := len(manifest.Targets) > 0
			for i, target := range manifest.Targets {
				if entry, ok := cache.LookupTarget(rev, target.Page, target, resolvedOpts.SkipScreens); ok {
					hits[i] = entry
				} else {
					allHit = false
					break
				}
			}
			if allHit {
				if summary, matErr := MaterializeCachedPack(manifest, resolvedOpts, shareURL, rev, hits, started); matErr == nil {
					d.cacheHits.Add(1)
					writeServiceJSON(w, http.StatusOK, DaemonCaptureResponse{
						Summary: summary, CacheHit: true, ZeroBrowser: true, Revision: revPtr,
						DurationMS: time.Since(started).Milliseconds(),
					})
					return
				}
			}
		}
	}

	expandSectionTargets := func(secErr *SectionNodesError) []Target {
		sectionID := manifest.Targets[0].ID
		expandedTargets := make([]Target, 0, len(secErr.Children))
		for _, child := range secErr.Children {
			sz := AutoSize
			if child.Width > 0 && child.Height > 0 {
				sz = fmt.Sprintf("%dx%d", child.Width, child.Height)
			}
			name := strings.TrimSpace(child.Name)
			if name == "" {
				name = child.ID
			}
			ep := append([]string(nil), manifest.Targets[0].ExpansionIDs()...)
			ep = append(ep, sectionID)
			expandedTargets = append(expandedTargets, Target{
				Name: name, ID: child.ID, Size: sz,
				Page: manifest.Targets[0].Page, ExpandPath: ep,
			})
		}
		return expandedTargets
	}

	// 1.5. Zero-browser fast-fail for SECTION targets & full zero-browser execution for --skip-screens!
	if !req.Browser {
		if resolvedOpts.SkipScreens {
			summary, capErr := CapturePack(r.Context(), resolvedCfg, manifest, resolvedOpts)
			if capErr != nil && req.ExpandSection && len(manifest.Targets) == 1 {
				var secErr *SectionNodesError
				if errors.As(capErr, &secErr) && len(secErr.Children) > 0 {
					manifest.Targets = expandSectionTargets(secErr)
					summary, capErr = CapturePack(r.Context(), resolvedCfg, manifest, resolvedOpts)
				}
			}
			resp := DaemonCaptureResponse{
				Summary: summary, ZeroBrowser: true, Revision: revPtr,
				DurationMS: time.Since(started).Milliseconds(),
			}
			if capErr != nil {
				d.errTotal.Add(1)
				resp.Error = capErr.Error()
			} else if revPtr != nil && summary.Status == "ok" {
				_ = cache.RecordPackTargets(*revPtr, summary)
			}
			writeServiceJSON(w, http.StatusOK, resp)
			return
		}
		// Pre-fetch RAM-cached KiwiDoc ONCE: used for SECTION fast-fail, revision tracking,
		// AND passed into CapturePack.PreloadedDoc (enables 100% zero-browser native Metal-GL capture!).
		if docRes, zbErr := FetchDocumentZeroBrowser(r.Context(), resolvedCfg, nil, shareURL, ZeroBrowserDocOptions{
			NoCache:       req.NoCache,
			PrecheckedRev: revPtr,
		}); zbErr == nil && docRes != nil && docRes.Doc != nil {
			resolvedOpts.PreloadedDoc = docRes.Doc
			resolvedOpts.PreloadedDocPath = docRes.CachePath
			resolvedOpts.PreloadedFileKey = docRes.Revision.FileKey
			if docRes.Revision.Cacheable() {
				rev := docRes.Revision
				revPtr = &rev
			}
			if !req.ExpandSection && len(manifest.Targets) == 1 {
				if _, dslErr := KiwiToDSL(docRes.Doc, manifest.Targets[0].ID); dslErr != nil {
					var secErr *SectionNodesError
					if errors.As(dslErr, &secErr) {
						d.errTotal.Add(1)
						writeServiceJSON(w, http.StatusOK, DaemonCaptureResponse{
							ZeroBrowser: true, Revision: revPtr,
							DurationMS: time.Since(started).Milliseconds(),
							Error:      dslErr.Error(),
						})
						return
					}
				}
			}
			// 1.75. 100% Zero-Browser Capture (Pure-Go D2C + Native Metal-GL FusionCore PNG)!
			// Never launches Chrome when NativeRenderPool is available.
			if d.nativePool != nil && fileExistsNonEmpty(docRes.CachePath) {
				resolvedOpts.NativePool = d.nativePool
				summary, capErr := CapturePack(r.Context(), resolvedCfg, manifest, resolvedOpts)
				if capErr != nil && req.ExpandSection && len(manifest.Targets) == 1 {
					var secErr *SectionNodesError
					if errors.As(capErr, &secErr) && len(secErr.Children) > 0 {
						manifest.Targets = expandSectionTargets(secErr)
						summary, capErr = CapturePack(r.Context(), resolvedCfg, manifest, resolvedOpts)
					}
				}
				if capErr == nil {
					if revPtr != nil && summary.Status == "ok" {
						_ = cache.RecordPackTargets(*revPtr, summary)
					}
					writeServiceJSON(w, http.StatusOK, DaemonCaptureResponse{
						Summary: summary, ZeroBrowser: true, Revision: revPtr,
						DurationMS: time.Since(started).Milliseconds(),
					})
					return
				}
				// If CapturePack failed with a hard section/auth/cancel error, return immediately.
				if !isNativeRenderFallbackErr(capErr) {
					d.errTotal.Add(1)
					writeServiceJSON(w, http.StatusOK, DaemonCaptureResponse{
						Summary: summary, ZeroBrowser: true, Revision: revPtr,
						DurationMS: time.Since(started).Milliseconds(), Error: capErr.Error(),
					})
					return
				}
				// Otherwise fall through to warm Chrome tab fallback below.
				resolvedOpts.NativePool = nil
			}
		}
	}

	// 2. Warm browser tab capture (D2C still runs zero-browser unless req.Browser is true; Chrome only takes PNGs!).
	tab, hit, err := d.acquireTab(r.Context(), shareURL, resolvedOpts.Viewport)
	if err != nil {
		d.errTotal.Add(1)
		writeServiceJSON(w, http.StatusInternalServerError, DaemonCaptureResponse{Error: err.Error(), DurationMS: time.Since(started).Milliseconds()})
		return
	}
	tab.opMu.Lock()
	defer func() {
		d.evictTabIfDead(tab.baseURL, tab)
		tab.opMu.Unlock()
	}()

	// Align automation config shareURL with normalized document URL for CapturePack's doc check.
	resolvedCfg.Browser.ShareURL = tab.baseURL
	manifest.ShareURL = tab.baseURL
	resolvedOpts.Automation = tab.automation

	summary, capErr := CapturePack(r.Context(), resolvedCfg, manifest, resolvedOpts)
	if capErr != nil && hit && strings.Contains(capErr.Error(), "图层树里找不到") && strings.Contains(shareURL, "item-id=") {
		if relErr := d.relocateWarmTab(r.Context(), tab, shareURL); relErr == nil {
			summary, capErr = CapturePack(r.Context(), resolvedCfg, manifest, resolvedOpts)
		}
	}
	if capErr != nil && req.ExpandSection && len(manifest.Targets) == 1 {
		var secErr *SectionNodesError
		if errors.As(capErr, &secErr) && len(secErr.Children) > 0 {
			manifest.Targets = expandSectionTargets(secErr)
			summary, capErr = CapturePack(r.Context(), resolvedCfg, manifest, resolvedOpts)
		}
	}
	if capErr != nil {
		d.errTotal.Add(1)
		writeServiceJSON(w, http.StatusOK, DaemonCaptureResponse{
			Summary: summary, WarmTabHit: hit, ZeroBrowser: !req.Browser, Revision: revPtr,
			DurationMS: time.Since(started).Milliseconds(), Error: capErr.Error(),
		})
		return
	}
	if revPtr != nil {
		_ = cache.RecordPackTargets(*revPtr, summary)
	}
	writeServiceJSON(w, http.StatusOK, DaemonCaptureResponse{
		Summary: summary, WarmTabHit: hit, ZeroBrowser: !req.Browser, Revision: revPtr,
		DurationMS: time.Since(started).Milliseconds(),
	})
}

func (d *Daemon) handleInspect(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	var req DaemonInspectRequest
	if err := decodeDaemonBody(r, &req); err != nil {
		d.errTotal.Add(1)
		writeServiceJSON(w, http.StatusBadRequest, DaemonInspectResponse{Error: err.Error()})
		return
	}
	shareURL := strings.TrimSpace(req.ShareURL)
	if shareURL == "" {
		shareURL = d.config.Browser.ShareURL
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = req.BoardID
	}
	target := Target{Name: name, ID: req.BoardID, Size: AutoSize, Page: req.Page, ExpandPath: req.ExpandPath, ExpandID: req.ExpandID}

	cache := OpenDocCache(d.config)
	var revPtr *DocumentRevision
	if !req.Offline {
		if rev, err := d.checkRevisionCached(r.Context(), d.config, shareURL, req.NoCache); err == nil && rev.Cacheable() {
			revPtr = &rev
			if !req.NoCache && req.WithCode {
				if entry, ok := cache.LookupTarget(rev, req.Page, target, true); ok {
					if rawDSL, readErr := os.ReadFile(filepath.Join(entry.D2CDir, "dsl.json")); readErr == nil {
						if spec, sErr := BuildDesignSpec(rawDSL); sErr == nil {
							d.cacheHits.Add(1)
							jsxRaw, _ := os.ReadFile(filepath.Join(entry.D2CDir, "raw.txt"))
							cssRaw, _ := os.ReadFile(filepath.Join(entry.D2CDir, "raw.css"))
							writeServiceJSON(w, http.StatusOK, DaemonInspectResponse{
								BoardID: req.BoardID, Name: name, OutDir: entry.D2CDir, Spec: spec,
								JSXBytes: len(jsxRaw), CSSBytes: len(cssRaw), CacheHit: true, ZeroBrowser: true,
								Revision: revPtr, DurationMS: time.Since(started).Milliseconds(),
							})
							return
						}
					}
				}
			}
		}
	}

	// Zero-browser RAM-cached Kiwi inspect (<5ms offline / ~200ms live / ~360ms with --code!).
	if !req.Browser {
		if docRes, zbErr := FetchDocumentZeroBrowser(r.Context(), d.config, nil, shareURL, ZeroBrowserDocOptions{
			NoCache:       req.NoCache,
			Offline:       req.Offline,
			PrecheckedRev: revPtr,
		}); zbErr == nil && docRes != nil && docRes.Doc != nil {
			rev := docRes.Revision
			revPtr = &rev
			dslRes, dslErr := KiwiToDSL(docRes.Doc, req.BoardID)
			if dslErr != nil {
				d.errTotal.Add(1)
				writeServiceJSON(w, http.StatusOK, DaemonInspectResponse{
					BoardID: req.BoardID, Name: name, ZeroBrowser: true, Revision: revPtr,
					DurationMS: time.Since(started).Milliseconds(), Error: dslErr.Error(),
				})
				return
			}
			if name == req.BoardID && dslRes.BoardName != "" {
				name = dslRes.BoardName
				target.Name = name
			}
			if dslRes.PageName != "" && target.Page == "" {
				target.Page = dslRes.PageName
			}
			if dslRes.Width > 0 && dslRes.Height > 0 {
				target.Size = fmt.Sprintf("%dx%d", dslRes.Width, dslRes.Height)
			}
			outDir := strings.TrimSpace(req.OutDir)
			if outDir == "" {
				outDir = filepath.Join(daemonHome(d.config), "out", "inspect", SafeName(req.BoardID))
			}
			var jsxBytes, cssBytes int
			var spec *DesignSpec
			if req.WithCode {
				capRes, cErr := CallDSL2CodeZeroBrowser(r.Context(), d.config, nil, shareURL, req.BoardID, dslRes, ZeroBrowserD2COptions{
					Language: req.Language,
				})
				if cErr != nil {
					d.errTotal.Add(1)
					writeServiceJSON(w, http.StatusOK, DaemonInspectResponse{
						BoardID: req.BoardID, Name: name, Page: dslRes.PageName, ExpandPath: dslRes.ExpandPath,
						ZeroBrowser: true, Revision: revPtr,
						DurationMS: time.Since(started).Milliseconds(), Error: cErr.Error(),
					})
					return
				}
				if err := SaveCaptureDirectory(outDir, target, capRes); err == nil && revPtr != nil && revPtr.Cacheable() {
					_ = cache.RecordInspectTarget(*revPtr, target.Page, target, outDir)
				}
				jsxBytes = capRes.Package.JSXBytes
				cssBytes = capRes.Package.CSSBytes
				spec, _ = BuildDesignSpec(dslRes.DSLBytes)
			} else {
				spec, _ = SaveDesignSpecDirectory(outDir, dslRes.DSLBytes)
			}
			if docRes.CacheHit {
				d.cacheHits.Add(1)
			}
			writeServiceJSON(w, http.StatusOK, DaemonInspectResponse{
				BoardID:     req.BoardID,
				Name:        name,
				Page:        dslRes.PageName,
				ExpandPath:  dslRes.ExpandPath,
				OutDir:      outDir,
				Spec:        spec,
				JSXBytes:    jsxBytes,
				CSSBytes:    cssBytes,
				CacheHit:    docRes.CacheHit,
				ZeroBrowser: true,
				Revision:    revPtr,
				DurationMS:  time.Since(started).Milliseconds(),
			})
			return
		}
	}

	tab, hit, err := d.acquireTab(r.Context(), shareURL, "")
	if err != nil {
		d.errTotal.Add(1)
		writeServiceJSON(w, http.StatusInternalServerError, DaemonInspectResponse{Error: err.Error(), DurationMS: time.Since(started).Milliseconds()})
		return
	}
	tab.opMu.Lock()
	defer func() {
		d.evictTabIfDead(tab.baseURL, tab)
		tab.opMu.Unlock()
	}()

	timeout := time.Duration(req.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 90 * time.Second
	}
	capRes, err := tab.automation.CaptureD2C(r.Context(), target, timeout)
	if err != nil && hit && strings.Contains(err.Error(), "图层树里找不到") && strings.Contains(shareURL, "item-id=") {
		if relErr := d.relocateWarmTab(r.Context(), tab, shareURL); relErr == nil {
			capRes, err = tab.automation.CaptureD2C(r.Context(), target, timeout)
		}
	}
	if err != nil {
		d.errTotal.Add(1)
		writeServiceJSON(w, http.StatusOK, DaemonInspectResponse{
			BoardID: req.BoardID, Name: name, WarmTabHit: hit, Revision: revPtr,
			DurationMS: time.Since(started).Milliseconds(), Error: err.Error(),
		})
		return
	}
	if capRes.InferredWidth > 0 && capRes.InferredHeight > 0 {
		target.Size = fmt.Sprintf("%dx%d", capRes.InferredWidth, capRes.InferredHeight)
	}
	outDir := strings.TrimSpace(req.OutDir)
	if outDir == "" {
		outDir = filepath.Join(daemonHome(d.config), "out", "inspect", SafeName(req.BoardID))
	}
	if err := SaveCaptureDirectory(outDir, target, capRes); err == nil && revPtr != nil {
		_ = cache.RecordInspectTarget(*revPtr, target.Page, target, outDir)
	}
	var spec *DesignSpec
	if len(capRes.RawDSL) > 0 {
		spec, _ = BuildDesignSpec(capRes.RawDSL)
	}
	writeServiceJSON(w, http.StatusOK, DaemonInspectResponse{
		BoardID: req.BoardID, Name: name, OutDir: outDir, Spec: spec,
		JSXBytes: capRes.Package.JSXBytes, CSSBytes: capRes.Package.CSSBytes,
		WarmTabHit: hit, Revision: revPtr, DurationMS: time.Since(started).Milliseconds(),
	})
}

func (d *Daemon) handleSlice(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	var req DaemonSliceRequest
	if err := decodeDaemonBody(r, &req); err != nil {
		d.errTotal.Add(1)
		writeServiceJSON(w, http.StatusBadRequest, DaemonSliceResponse{Error: err.Error(), DurationMS: time.Since(started).Milliseconds()})
		return
	}
	shareURL := strings.TrimSpace(req.ShareURL)
	if shareURL == "" {
		shareURL = d.config.Browser.ShareURL
	}
	// 0. Version-pinned slice cache (<5ms hit with full SHA-256 verification!).
	cache := OpenDocCache(d.config)
	var revPtr *DocumentRevision
	layerID := strings.TrimSpace(req.Options.LayerID)
	if layerID == "" {
		layerID = strings.TrimSpace(req.Options.Board.ID)
	}
	sliceFormat := strings.ToLower(strings.TrimSpace(req.Options.Format))
	if sliceFormat == "" {
		sliceFormat = "svg"
	}
	sliceScale := req.Options.Scale
	if sliceScale <= 0 {
		sliceScale = 1
	}
	if !req.Offline {
		if rev, revErr := d.checkRevisionCached(r.Context(), d.config, shareURL, req.NoCache); revErr == nil && rev.Cacheable() {
			revPtr = &rev
			if !req.NoCache {
				if entry, ok := cache.LookupSlice(rev, layerID, sliceFormat, sliceScale); ok {
					if matRes, matErr := MaterializeCachedSlice(entry, req.Options.Out); matErr == nil {
						d.cacheHits.Add(1)
						writeServiceJSON(w, http.StatusOK, DaemonSliceResponse{
							Result:      matRes,
							CacheHit:    true,
							ZeroBrowser: true,
							DurationMS:  time.Since(started).Milliseconds(),
						})
						return
					}
				}
			}
		}
	}

	// Fetch RAM-cached KiwiDoc (<5ms): enables 100% zero-browser native Metal-GL slice export
	// AND preloads subtree image hashes if Chrome fallback is ever needed.
	var hashes []string
	var docRes *ZeroBrowserDocResult
	if dr, zbErr := FetchDocumentZeroBrowser(r.Context(), d.config, nil, shareURL, ZeroBrowserDocOptions{
		Offline:       req.Offline,
		NoCache:       req.NoCache,
		PrecheckedRev: revPtr,
	}); zbErr == nil && dr != nil && dr.Doc != nil {
		docRes = dr
		if revPtr == nil && dr.Revision.Cacheable() {
			rev := dr.Revision
			revPtr = &rev
		}
		hashes = CollectSubtreeImageHashes(docRes.Doc, req.Options.LayerID)
		if len(hashes) == 0 && req.Options.Board.ID != "" {
			hashes = CollectSubtreeImageHashes(docRes.Doc, req.Options.Board.ID)
		}
	}

	// 1. Primary 100% zero-browser path: persistent warm NativeRenderPool (Metal-GL + FusionCore.wasm, ~50-150ms)!
	if !req.Browser && d.nativePool != nil && docRes != nil && fileExistsNonEmpty(docRes.CachePath) {
		res, nErr := d.nativePool.ExportSlice(r.Context(), nil, docRes, req.Options, req.Offline, nil)
		if nErr == nil {
			if revPtr != nil && revPtr.Cacheable() {
				_ = cache.RecordSlice(*revPtr, res)
			}
			writeServiceJSON(w, http.StatusOK, DaemonSliceResponse{
				Result:      res,
				ZeroBrowser: true,
				DurationMS:  time.Since(started).Milliseconds(),
			})
			return
		}
		if !isNativeRenderFallbackErr(nErr) {
			d.errTotal.Add(1)
			writeServiceJSON(w, http.StatusOK, DaemonSliceResponse{
				ZeroBrowser: true,
				DurationMS:  time.Since(started).Milliseconds(),
				Error:       nErr.Error(),
			})
			return
		}
	}

	// 2. Fallback: warm Chrome tab WASM / UI slice export.
	tab, hit, err := d.acquireTab(r.Context(), shareURL, "")
	if err != nil {
		d.errTotal.Add(1)
		writeServiceJSON(w, http.StatusInternalServerError, DaemonSliceResponse{Error: err.Error(), DurationMS: time.Since(started).Milliseconds()})
		return
	}
	tab.opMu.Lock()
	defer func() {
		d.evictTabIfDead(tab.baseURL, tab)
		tab.opMu.Unlock()
	}()
	if len(hashes) > 0 {
		tab.automation.SetBoardImageHashes(req.Options.LayerID, hashes)
	}
	res, sliceErr := tab.automation.ExportSlice(r.Context(), req.Options)
	if sliceErr == nil && revPtr != nil && revPtr.Cacheable() {
		_ = cache.RecordSlice(*revPtr, res)
	}
	resp := DaemonSliceResponse{
		Result:     res,
		WarmTabHit: hit,
		DurationMS: time.Since(started).Milliseconds(),
	}
	if sliceErr != nil {
		d.errTotal.Add(1)
		resp.Error = sliceErr.Error()
	}
	writeServiceJSON(w, http.StatusOK, resp)
}

// --- Daemon HTTP Client ---

type DaemonClient struct {
	BaseURL string
	Token   string
	Client  *http.Client
}

// DiscoverDaemon checks MODAO_DAEMON_URL or ~/.modao-d2c/daemon.json and verifies
// /v1/health responds within 300ms. Returns nil if no live daemon is available.
func DiscoverDaemon(ctx context.Context, config Config) *DaemonClient {
	baseURL := strings.TrimSpace(os.Getenv("MODAO_DAEMON_URL"))
	if baseURL == "" {
		raw, err := os.ReadFile(DaemonStatePath(config))
		if err != nil {
			return nil
		}
		var state DaemonStateFile
		if json.Unmarshal(raw, &state) != nil || strings.TrimSpace(state.URL) == "" {
			return nil
		}
		baseURL = state.URL
	}
	baseURL = strings.TrimRight(baseURL, "/")
	token := strings.TrimSpace(os.Getenv("MODAO_DAEMON_TOKEN"))
	if token == "" {
		if raw, err := securefs.ReadPrivateFile(DaemonTokenPath(config), 4096); err == nil {
			token = strings.TrimSpace(string(raw))
		}
	}
	client := &DaemonClient{
		BaseURL: baseURL,
		Token:   token,
		Client:  &http.Client{Timeout: 10 * time.Minute},
	}
	pingCtx, cancel := context.WithTimeout(ctx, 400*time.Millisecond)
	defer cancel()
	if _, err := client.Health(pingCtx); err != nil {
		return nil
	}
	return client
}

func (c *DaemonClient) Health(ctx context.Context) (DaemonHealthResponse, error) {
	var resp DaemonHealthResponse
	err := c.doJSON(ctx, http.MethodGet, "/v1/health", nil, &resp)
	if err == nil && !resp.OK {
		return resp, fmt.Errorf("daemon health not ok")
	}
	return resp, err
}

func (c *DaemonClient) Boards(ctx context.Context, req DaemonBoardsRequest) (DaemonBoardsResponse, error) {
	var resp DaemonBoardsResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/boards", req, &resp)
	return resp, err
}

func (c *DaemonClient) Capture(ctx context.Context, req DaemonCaptureRequest) (DaemonCaptureResponse, error) {
	var resp DaemonCaptureResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/capture", req, &resp)
	return resp, err
}

func (c *DaemonClient) Inspect(ctx context.Context, req DaemonInspectRequest) (DaemonInspectResponse, error) {
	var resp DaemonInspectResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/inspect", req, &resp)
	return resp, err
}

func (c *DaemonClient) Slice(ctx context.Context, req DaemonSliceRequest) (DaemonSliceResponse, error) {
	var resp DaemonSliceResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/slice", req, &resp)
	return resp, err
}

func (c *DaemonClient) Shutdown(ctx context.Context) error {
	return c.doJSON(ctx, http.MethodPost, "/v1/shutdown", map[string]any{}, nil)
}

func (c *DaemonClient) doJSON(ctx context.Context, method, path string, body any, dst any) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	httpClient := c.Client
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 5 * time.Minute}
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("daemon HTTP %d：%s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if dst == nil {
		return nil
	}
	return json.Unmarshal(raw, dst)
}

func writeServiceJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(value)
}

func isLoopbackBind(bind string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(bind))
	if err != nil {
		host = strings.TrimSpace(bind)
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
