package modao

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/browser/cdp"
)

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
			ChromePath:        d.config.Browser.ChromePath,
			UserDataDir:       profileDir,
			Headless:          true,
			Viewport:          &cdp.Viewport{Width: vpW, Height: vpH, DeviceScaleFactor: 1},
			Locale:            d.config.Browser.Locale,
			Timezone:          d.config.Browser.Timezone,
			DisableExtensions: true,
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
