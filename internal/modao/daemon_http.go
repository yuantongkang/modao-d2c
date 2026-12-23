package modao

import (
	"net/http"
	"os"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/daemonrpc"
	"github.com/yuantongkang/modao-d2c/internal/version"
)

func (d *Daemon) handleHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == daemonrpc.Health && r.Method == http.MethodGet {
		d.handleHealth(w)
		return
	}
	if !d.authorized(r) {
		writeServiceJSON(w, http.StatusUnauthorized, map[string]any{"error": "missing or invalid daemon bearer token"})
		return
	}
	if r.URL.Path == daemonrpc.Shutdown && r.Method == http.MethodPost {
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
	case r.URL.Path == daemonrpc.Boards && r.Method == http.MethodPost:
		d.handleBoards(w, r)
	case r.URL.Path == daemonrpc.Capture && r.Method == http.MethodPost:
		d.handleCapture(w, r)
	case r.URL.Path == daemonrpc.Inspect && r.Method == http.MethodPost:
		d.handleInspect(w, r)
	case r.URL.Path == daemonrpc.Slice && r.Method == http.MethodPost:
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
		KiwiDSLVersion:   kiwiDSLVersion,
		GoRenderer:       GoPNGRenderer,
		GoGPU:            func() *GoGPUInfo { g := InspectGoGPU(); return &g }(),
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
	return daemonrpc.Decode(r, dst)
}
