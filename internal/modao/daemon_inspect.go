package modao

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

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
			dslRes, spec, dslErr := KiwiToDesignSpec(docRes.Doc, req.BoardID)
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
				outDir = filepath.Join(d.config.runtimeHome(), "out", "inspect", SafeName(req.BoardID))
			}
			var jsxBytes, cssBytes int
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
			} else {
				spec, _ = SaveDesignSpecDirectoryWithSpec(outDir, dslRes.DSLBytes, spec)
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
		d.errTotal.Add(1)
		writeServiceJSON(w, http.StatusBadGateway, DaemonInspectResponse{Error: "未取得墨刀文档", ZeroBrowser: true})
		return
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
		outDir = filepath.Join(d.config.runtimeHome(), "out", "inspect", SafeName(req.BoardID))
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
