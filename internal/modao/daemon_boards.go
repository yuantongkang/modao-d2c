package modao

import (
	"net/http"
	"strings"
	"time"
)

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
			d.errTotal.Add(1)
			writeServiceJSON(w, http.StatusBadRequest, map[string]any{"error": bErr.Error()})
			return
		}
		d.errTotal.Add(1)
		writeServiceJSON(w, http.StatusBadGateway, map[string]any{"error": "未取得墨刀文档"})
		return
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
