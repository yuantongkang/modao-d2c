package modao

import (
	"net/http"
	"strings"
	"time"
)

func (d *Daemon) handleSlice(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	var req DaemonSliceRequest
	if err := decodeDaemonBody(r, &req); err != nil {
		d.errTotal.Add(1)
		writeServiceJSON(w, http.StatusBadRequest, DaemonSliceResponse{Error: err.Error(), DurationMS: time.Since(started).Milliseconds()})
		return
	}
	if !req.Browser && !req.Options.GPUOnly {
		req.Options.GoOnly = true
	}
	if req.Options.GoOnly && (req.Browser || req.Options.GPUOnly) {
		d.errTotal.Add(1)
		writeServiceJSON(w, http.StatusBadRequest, DaemonSliceResponse{Error: "纯 Go 切图与浏览器和 GPU 模式互斥"})
		return
	}
	shareURL := strings.TrimSpace(req.ShareURL)
	if shareURL == "" {
		shareURL = d.config.Browser.ShareURL
	}
	// 0. Version-pinned slice cache (<5ms hit with full SHA-256 verification!).
	cache := OpenDocCache(d.config)
	var revPtr *DocumentRevision
	cacheOptions := req.Options
	if strings.TrimSpace(cacheOptions.Format) == "" {
		cacheOptions.Format = "svg"
	}
	if cacheOptions.Scale <= 0 {
		cacheOptions.Scale = 1
	}
	if !req.Offline && !req.Browser {
		if rev, revErr := d.checkRevisionCached(r.Context(), d.config, shareURL, req.NoCache); revErr == nil && rev.Cacheable() {
			revPtr = &rev
			if !req.NoCache {
				if result, ok := cache.RestoreSlice(rev, cacheOptions); ok {
					d.cacheHits.Add(1)
					writeServiceJSON(w, http.StatusOK, DaemonSliceResponse{
						Result: result, CacheHit: true, ZeroBrowser: true,
						DurationMS: time.Since(started).Milliseconds(),
					})
					return
				}
			}
		}
	}

	// Fetch RAM-cached KiwiDoc (<5ms): enables 100% zero-browser native Metal-GL slice export
	// AND preloads subtree image hashes if Chrome fallback is ever needed.
	docOptions := ZeroBrowserDocOptions{
		Offline:       req.Offline,
		NoCache:       req.NoCache,
		PrecheckedRev: revPtr,
	}
	if req.Options.GoOnly && req.NoCache {
		docOptions.Scope = sliceScope(req.Options)
		docOptions.index = &d.sliceIndex
	}
	docRes, docErr := FetchDocumentZeroBrowser(r.Context(), d.config, nil, shareURL, docOptions)
	if docErr != nil && (req.Options.GoOnly || req.Offline) {
		d.errTotal.Add(1)
		writeServiceJSON(w, http.StatusOK, DaemonSliceResponse{Error: docErr.Error(), DurationMS: time.Since(started).Milliseconds()})
		return
	}
	if docRes != nil && revPtr == nil && docRes.Revision.Cacheable() {
		revPtr = &docRes.Revision
	}

	if req.Options.GoOnly || (!req.Browser && docRes != nil && (d.nativePool != nil || req.Options.Format == "png")) {
		renderer := SliceRenderer{Config: d.config, GPU: d.nativePool, NoCache: req.NoCache}
		res, nErr := renderer.ExportSlice(r.Context(), nil, docRes, req.Options, req.Offline, nil)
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
		if req.Options.GoOnly || req.Offline || !isNativeRenderFallbackErr(nErr) {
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
	if docRes != nil {
		hashes := CollectSubtreeImageHashes(docRes.Doc, req.Options.LayerID)
		if len(hashes) == 0 && req.Options.Board.ID != "" {
			hashes = CollectSubtreeImageHashes(docRes.Doc, req.Options.Board.ID)
		}
		if len(hashes) > 0 {
			tab.automation.SetBoardImageHashes(req.Options.LayerID, hashes)
		}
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
