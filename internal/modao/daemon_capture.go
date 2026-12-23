package modao

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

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
		if !req.NoCache && !resolvedOpts.GoOnly {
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

	// 使用共享的 Go 采稿流程；浏览器只接收显式请求。
	if !req.Browser {
		docRes, zbErr := FetchDocumentZeroBrowser(r.Context(), resolvedCfg, nil, shareURL, ZeroBrowserDocOptions{
			NoCache:       req.NoCache,
			PrecheckedRev: revPtr,
		})
		if zbErr != nil {
			d.errTotal.Add(1)
			writeServiceJSON(w, http.StatusOK, DaemonCaptureResponse{Error: zbErr.Error(), ZeroBrowser: true, DurationMS: time.Since(started).Milliseconds()})
			return
		}
		resolvedOpts.PreloadedDoc = docRes.Doc
		revPtr = &docRes.Revision
		summary, capErr := CapturePack(r.Context(), resolvedCfg, manifest, resolvedOpts)
		var section *SectionNodesError
		if req.ExpandSection && len(manifest.Targets) == 1 && errors.As(capErr, &section) && len(section.Children) > 0 {
			manifest.Targets = expandSectionTargets(section)
			summary, capErr = CapturePack(r.Context(), resolvedCfg, manifest, resolvedOpts)
		}
		resp := DaemonCaptureResponse{Summary: summary, ZeroBrowser: true, Revision: revPtr, DurationMS: time.Since(started).Milliseconds()}
		if capErr != nil {
			d.errTotal.Add(1)
			resp.Error = capErr.Error()
		} else if revPtr.Cacheable() && summary.Status == "ok" {
			_ = cache.RecordPackTargets(*revPtr, summary)
		}
		writeServiceJSON(w, http.StatusOK, resp)
		return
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
