package modao

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/session"
)

// RenderLayer renders any board or sub-layer as PNG/JPEG/SVG via headless Metal-GL FusionCore.
func (p *NativeRenderPool) RenderLayer(
	ctx context.Context,
	auth *session.Document,
	req NativeRenderRequest,
	log io.Writer,
) (NativeRenderResult, error) {
	if p == nil {
		return NativeRenderResult{}, fmt.Errorf("原生渲染池未初始化")
	}
	if strings.TrimSpace(req.DocPath) == "" || !fileExistsNonEmpty(req.DocPath) {
		return NativeRenderResult{}, fmt.Errorf("原生渲染缺少本地文档缓存（.pixkw）")
	}
	if strings.TrimSpace(req.GUID) == "" {
		return NativeRenderResult{}, fmt.Errorf("原生渲染缺少目标 guid")
	}
	if strings.TrimSpace(req.OutPath) == "" {
		return NativeRenderResult{}, fmt.Errorf("原生渲染缺少输出路径")
	}
	scale := req.Scale
	if scale <= 0 {
		scale = 1
	}
	format := strings.ToLower(strings.TrimSpace(req.Format))
	if format == "" {
		format = "png"
	}

	// Overlap image caching, real web-font catalog + font caching, and worker boot concurrently!
	var (
		imgPaths     map[string]string
		webFontsJSON []byte
		fontPaths    map[string]string
		w            *nativeWorker
		warmHit      bool
		bootMS       int64
		workerErr    error
		prepWG       sync.WaitGroup
	)
	prepWG.Add(3)
	go func() {
		defer prepWG.Done()
		imgPaths = EnsureCachedImages(ctx, p.config, auth, req.ImageHashes, req.Offline)
	}()
	go func() {
		defer prepWG.Done()
		var fontSHAs []string
		webFontsJSON, fontSHAs = BuildWebFontCatalogSubset(req.FontFamilies)
		if len(fontSHAs) > 0 {
			fontPaths = EnsureCachedFonts(ctx, p.config, fontSHAs, req.Offline)
		}
	}()
	go func() {
		defer prepWG.Done()
		w, warmHit, bootMS, workerErr = p.acquireWorker(ctx, req.FileKey, req.DocPath, req.Offline, log)
	}()
	prepWG.Wait()
	if workerErr != nil {
		return NativeRenderResult{}, workerErr
	}
	w.mu.Lock()
	defer func() {
		w.touch(time.Now())
		p.evictIfDead(w)
		w.mu.Unlock()
	}()
	if w.isDead() {
		return NativeRenderResult{}, fmt.Errorf("原生渲染进程已退出")
	}

	id := w.nextID.Add(1)
	exportPayload := map[string]any{
		"id":                id,
		"cmd":               "export",
		"guid":              req.GUID,
		"format":            format,
		"scale":             scale,
		"outPath":           req.OutPath,
		"images":            imgPaths,
		"contentOnly":       req.ContentOnly,
		"useAbsoluteBounds": req.UseAbsoluteBounds,
	}
	if len(fontPaths) > 0 {
		exportPayload["fonts"] = fontPaths
	}
	if len(webFontsJSON) > 0 {
		exportPayload["webFontsJson"] = string(webFontsJSON)
	}
	if err := w.writeJSON(exportPayload); err != nil {
		return NativeRenderResult{}, err
	}

	for {
		msg, err := w.readLineJSON(ctx)
		if err != nil {
			return NativeRenderResult{}, fmt.Errorf("原生 GPU 导出通信失败：%w", err)
		}
		if ev, _ := msg["event"].(string); ev == "need_resources" {
			var wantImgs []string
			if rawList, ok := msg["images"].([]any); ok {
				for _, item := range rawList {
					if s, ok := item.(string); ok && s != "" {
						wantImgs = append(wantImgs, s)
					}
				}
			}
			var wantFontIDs []string
			if rawFonts, ok := msg["fonts"].([]any); ok {
				for _, item := range rawFonts {
					if fm, ok := item.(map[string]any); ok {
						if fid, _ := fm["id"].(string); fid != "" {
							wantFontIDs = append(wantFontIDs, fid)
						}
					} else if fid, ok := item.(string); ok && fid != "" {
						wantFontIDs = append(wantFontIDs, fid)
					}
				}
			}
			suppliedImgs := make(map[string]string, len(wantImgs))
			suppliedFonts := make(map[string]string, len(wantFontIDs))
			var missingImgs []string
			for _, hash := range wantImgs {
				if path, supplied := imgPaths[hash]; supplied {
					suppliedImgs[hash] = path
				} else {
					missingImgs = append(missingImgs, hash)
				}
			}
			var missingFonts []string
			for _, fontID := range wantFontIDs {
				if path, supplied := fontPaths[fontID]; supplied {
					suppliedFonts[fontID] = path
				} else {
					missingFonts = append(missingFonts, fontID)
				}
			}
			var resWG sync.WaitGroup
			if len(missingImgs) > 0 {
				resWG.Go(func() {
					for key, path := range EnsureCachedImages(ctx, p.config, auth, missingImgs, req.Offline) {
						suppliedImgs[key] = path
					}
				})
			}
			if len(missingFonts) > 0 {
				for key, path := range EnsureCachedFonts(ctx, p.config, missingFonts, req.Offline) {
					suppliedFonts[key] = path
				}
			}
			resWG.Wait()
			if err := w.writeJSON(map[string]any{
				"id":     id,
				"cmd":    "provide_resources",
				"images": suppliedImgs,
				"fonts":  suppliedFonts,
			}); err != nil {
				return NativeRenderResult{}, err
			}
			continue
		}

		if ok, _ := msg["ok"].(bool); !ok {
			errStr, _ := msg["error"].(string)
			return NativeRenderResult{}, fmt.Errorf("原生 GPU 导出失败：%s", errStr)
		}
		return NativeRenderResult{
			GUID:         req.GUID,
			Format:       format,
			Width:        jsonInt(msg["width"]),
			Height:       jsonInt(msg["height"]),
			Bytes:        int64(jsonInt(msg["bytes"])),
			Tiles:        jsonInt(msg["tiles"]),
			ImagesLoaded: jsonInt(msg["imagesLoaded"]),
			ExportMS:     int64(jsonInt(msg["exportMs"])),
			BootMS:       bootMS,
			WarmHit:      warmHit,
			Renderer:     w.renderer,
		}, nil
	}
}
