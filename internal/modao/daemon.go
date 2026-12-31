package modao

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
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
	sliceIndex    sliceDecodeIndex
	revMu         sync.Mutex
	revCache      map[string]cachedRevEntry
	lastActivity  time.Time
	activeOps     atomic.Int64
	reqTotal      atomic.Int64
	tabHits       atomic.Int64
	cacheHits     atomic.Int64
	errTotal      atomic.Int64

	stopOnce sync.Once
	stopCh   chan struct{}
	server   *http.Server
}

func DaemonStatePath(config Config) string {
	return filepath.Join(config.runtimeHome(), "daemon.json")
}

func DaemonTokenPath(config Config) string {
	return filepath.Join(config.runtimeHome(), "daemon-token")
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
	boards.clearHome(nativeCacheHome(d.config))
	clearGlyphPage(nativeCacheHome(d.config))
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
