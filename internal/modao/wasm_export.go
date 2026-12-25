package modao

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/imageops"
)

// WASMExportFormat maps directly to Pixso's ImageType enum (chunk-main module 712348):
// PNG=1, JPEG=2, SVG=3, PDF=4, WEBP=8.
type WASMExportFormat int

const (
	WASMExportPNG  WASMExportFormat = 1
	WASMExportJPEG WASMExportFormat = 2
	WASMExportSVG  WASMExportFormat = 3
)

// WASMExportOptions controls direct FusionCore Skia/WASM export via Pixso's
// ExportInterface.instance.exportLayerWithSettings inside the editor iframe.
type WASMExportOptions struct {
	Format            WASMExportFormat
	Scale             float64  // CONTENT_SCALE value (default 1.0)
	ImageHashes       []string // Optional SHA-1 hashes to preload via saveTemporaryExportImages
	ContentOnly       bool     // true by default (exports only the target subtree, ignoring background)
	UseAbsoluteBounds bool     // false by default (uses exact logical frame bounds; true includes outer shadows)
}

// WASMExportResult holds the raw exported bytes and timing telemetry.
type WASMExportResult struct {
	Bytes     []byte
	ModID     string
	FindMS    int64
	PreloadMS int64
	ExportMS  int64
	TotalMS   int64
}

// CollectSubtreeImageHashes gathers all unique image SHA-1 hashes referenced by
// fillPaints, strokePaints, or symbolOverrides under nodeID (including referenced
// SYMBOL definitions for INSTANCE nodes).
func CollectSubtreeResources(doc *KiwiDoc, nodeID string) (imageHashes, fontFamilies []string) {
	if doc == nil {
		return nil, nil
	}
	root := doc.ByID[strings.TrimSpace(nodeID)]
	if root == nil {
		return nil, nil
	}
	seenHashes := make(map[string]struct{})
	seenFonts := make(map[string]struct{}, 16)
	addHash := func(h string) {
		h = strings.TrimSpace(strings.ToLower(h))
		if len(h) < 16 || !assetHashPattern.MatchString(h) {
			return
		}
		if _, ok := seenHashes[h]; ok {
			return
		}
		seenHashes[h] = struct{}{}
		imageHashes = append(imageHashes, h)
	}
	addFont := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		key := strings.ToLower(s)
		if _, ok := seenFonts[key]; ok {
			return
		}
		seenFonts[key] = struct{}{}
		fontFamilies = append(fontFamilies, s)
	}
	addFontName := func(name *KiwiFontName) {
		if name == nil {
			return
		}
		addFont(name.Family)
		addFont(name.Postscript)
	}
	collectPaints := func(paints []KiwiPaint) {
		for _, p := range paints {
			if p.Image != nil {
				addHash(p.Image.Hash)
			}
			if p.ImageThumbnail != nil {
				addHash(p.ImageThumbnail.Hash)
			}
		}
	}
	visited := make(map[string]bool)
	var walk func(n *KiwiNode, depth int)
	walk = func(n *KiwiNode, depth int) {
		if n == nil || depth > 48 {
			return
		}
		id := n.ID()
		if visited[id] {
			return
		}
		visited[id] = true
		collectPaints(n.FillPaints)
		collectPaints(n.StrokePaints)
		addFontName(n.FontName)
		if n.TextData != nil {
			for i := range n.TextData.StyleOverrideTable {
				addFontName(n.TextData.StyleOverrideTable[i].FontName)
			}
			for i := range n.TextData.FontMetaData {
				addFontName(&n.TextData.FontMetaData[i].Key)
			}
		}
		if !n.InheritTextStyle.IsUnset() {
			if style := doc.ByID[n.InheritTextStyle.String()]; style != nil {
				addFontName(style.FontName)
			}
		}
		if n.SymbolData != nil {
			for _, ov := range n.SymbolData.SymbolOverrides {
				if ov != nil {
					collectPaints(ov.FillPaints)
					collectPaints(ov.StrokePaints)
					addFontName(ov.FontName)
					if ov.TextData != nil {
						for i := range ov.TextData.StyleOverrideTable {
							addFontName(ov.TextData.StyleOverrideTable[i].FontName)
						}
					}
				}
			}
			if !n.SymbolData.SymbolID.IsZero() {
				if sym := doc.ByID[n.SymbolData.SymbolID.String()]; sym != nil {
					walk(sym, depth+1)
				}
			}
		}
		for _, child := range doc.Children[id] {
			walk(child, depth+1)
		}
	}
	walk(root, 0)
	return imageHashes, fontFamilies
}

func CollectSubtreeImageHashes(doc *KiwiDoc, nodeID string) []string {
	imageHashes, _ := CollectSubtreeResources(doc, nodeID)
	return imageHashes
}

// ExportLayerWASM invokes Pixso's internal FusionCore WASM export pipeline
// (ExportInterface.instance.exportLayerWithSettings) directly inside the loaded
// ps.modao.cc editor iframe.
//
// Advantages over canvas viewport screenshots:
//   - Pixel-exact dimensions (zero blue selection borders, zero cropping drift)
//   - Zero Shift+2 zoom / zero viewport resize / zero progressive mipmap blur
//   - Works on any node across any page without expanding the layer tree or switching pages
//   - Supports arbitrary scale (1x/2x/3x) and PNG/SVG even when the layer has no export presets
//   - Preloads image hashes via saveTemporaryExportImages so embedded bitmaps never render blank
func (a *Automation) ExportLayerWASM(ctx context.Context, guid string, opts WASMExportOptions) (WASMExportResult, error) {
	if a == nil || a.Editor == nil {
		return WASMExportResult{}, fmt.Errorf("编辑器未就绪，无法调用 WASM 导出")
	}
	guid = strings.TrimSpace(guid)
	if !targetIDPattern.MatchString(guid) {
		return WASMExportResult{}, fmt.Errorf("非法节点 ID：%q", guid)
	}
	format := opts.Format
	if format == 0 {
		format = WASMExportPNG
	}
	scale := opts.Scale
	if scale <= 0 {
		scale = 1
	}

	// Ensure editor & fonts are ready before rendering.
	state, err := readEditorReadiness(ctx, a.Editor)
	if err != nil {
		return WASMExportResult{}, err
	}
	if state.EngineError || len(state.LoginMarkers) > 0 {
		return WASMExportResult{}, fmt.Errorf("%w：墨刀编辑器报错或登录态失效", ErrEvidenceInsufficient)
	}
	if !state.Ready() {
		if err := a.waitEditorReady(ctx, 60*time.Second); err != nil {
			return WASMExportResult{}, err
		}
	}

	// Sanitize image hashes before embedding into JS expression.
	validHashes := make([]string, 0, len(opts.ImageHashes))
	for _, h := range opts.ImageHashes {
		h = strings.TrimSpace(strings.ToLower(h))
		if len(h) >= 16 && assetHashPattern.MatchString(h) {
			validHashes = append(validHashes, h)
		}
	}
	hashesJSON, _ := json.Marshal(validHashes)

	started := time.Now()
	expr := fmt.Sprintf(`(async () => {
	  const t0 = performance.now();
	  try {
	    if (document.fonts && document.fonts.ready) {
	      await Promise.race([document.fonts.ready, new Promise(r => setTimeout(r, 4000))]);
	    }
	    const chunk = globalThis.webpackChunkpixso_client_app;
	    if (!Array.isArray(chunk)) {
	      return JSON.stringify({ ok: false, error: 'webpackChunkpixso_client_app unavailable' });
	    }
	    let req = globalThis.__modao_wreq || null;
	    if (typeof req !== 'function') {
	      const cid = '__modao_exp_' + Date.now() + '_' + Math.random().toString(36).slice(2, 7);
	      chunk.push([[cid], {}, (r) => { req = r; }]);
	      if (typeof req === 'function') globalThis.__modao_wreq = req;
	    }
	    if (typeof req !== 'function') {
	      return JSON.stringify({ ok: false, error: 'failed to obtain webpack require' });
	    }
	    let ExportInterface = globalThis.__modao_export_iface || null;
	    let modId = globalThis.__modao_export_mod_id || '';
	    if (!ExportInterface) {
	      for (const [k, m] of Object.entries(req.c || {})) {
	        const exp = m && m.exports;
	        if (exp && typeof exp === 'object' && exp.ExportInterface && exp.ExportInterface.instance && typeof exp.ExportInterface.instance.exportLayerWithSettings === 'function') {
	          ExportInterface = exp.ExportInterface;
	          modId = k;
	          break;
	        }
	      }
	    }
	    if (!ExportInterface) {
	      for (const [k, fn] of Object.entries(req.m || {})) {
	        if (typeof fn === 'function' && String(fn).includes('exportLayerWithSettings')) {
	          const mod = await req(k);
	          if (mod && mod.ExportInterface && mod.ExportInterface.instance) {
	            ExportInterface = mod.ExportInterface;
	            modId = k;
	            break;
	          }
	        }
	      }
	    }
	    if (!ExportInterface || !ExportInterface.instance) {
	      return JSON.stringify({ ok: false, error: 'ExportInterface not found in webpack modules' });
	    }
	    globalThis.__modao_export_iface = ExportInterface;
	    globalThis.__modao_export_mod_id = modId;
	    const inst = ExportInterface.instance;
	    const t1 = performance.now();

	    const hashes = %s;
	    if (Array.isArray(hashes) && hashes.length > 0 && typeof inst.saveTemporaryExportImages === 'function') {
	      await inst.saveTemporaryExportImages(hashes);
	    }
	    const t2 = performance.now();

	    const imageType = %d;
	    const setting = imageType === 3
	      ? {
	          svgDataName: false,
	          svgForceStrokeMask: false,
	          svgOutLine: false,
	          svgIDMode: 0,
	          imageType: 3,
	          suffix: '',
	          contentOnly: %t,
	          useAbsoluteBounds: %t,
	          ignoreConnectLine: true,
	          constraint: { type: 1, value: 1 },
	        }
	      : {
	          imageType: imageType,
	          suffix: '',
	          contentOnly: %t,
	          useAbsoluteBounds: %t,
	          ignoreConnectLine: true,
	          constraint: { type: 1, value: %g },
	        };

	    let buf = null;
	    let lastErr = null;
	    const fmtErr = (e) => (e && (e.error || e.message)) ? String(e.error || e.message) : String(e);
	    for (let attempt = 0; attempt < 6; attempt++) {
	      try {
	        buf = await inst.exportLayerWithSettings(%q, [setting]);
	        break;
	      } catch (e) {
	        lastErr = e;
	        const msg = fmtErr(e);
	        if (msg.includes('locked')) {
	          await new Promise(r => setTimeout(r, 120 * (attempt + 1)));
	          continue;
	        }
	        throw e;
	      }
	    }
	    if (!buf) {
	      return JSON.stringify({ ok: false, error: 'export returned empty: ' + (lastErr ? fmtErr(lastErr) : 'no result') });
	    }
	    const t3 = performance.now();
	    const u8 = buf instanceof Uint8Array ? buf : new Uint8Array(buf);
	    if (u8.length === 0) {
	      return JSON.stringify({ ok: false, error: 'export returned 0 bytes' });
	    }
	    let bin = '';
	    const step = 0x8000;
	    for (let i = 0; i < u8.length; i += step) {
	      bin += String.fromCharCode.apply(null, u8.subarray(i, i + step));
	    }
	    return JSON.stringify({
	      ok: true,
	      modId: String(modId),
	      bytes: u8.length,
	      msFind: Math.round(t1 - t0),
	      msPreload: Math.round(t2 - t1),
	      msExport: Math.round(t3 - t2),
	      b64: btoa(bin),
	    });
	  } catch (e) {
	    return JSON.stringify({ ok: false, error: (e && (e.error || e.message)) ? String(e.error || e.message) : String(e) });
	  }
	})()`,
		string(hashesJSON),
		int(format),
		opts.ContentOnly,
		opts.UseAbsoluteBounds,
		opts.ContentOnly,
		opts.UseAbsoluteBounds,
		scale,
		guid,
	)

	raw, err := a.evalEditorMainWorld(ctx, expr)
	if err != nil {
		return WASMExportResult{}, fmt.Errorf("WASM 导出脚本执行失败：%w", err)
	}
	var payload string
	if err := json.Unmarshal(raw, &payload); err != nil {
		return WASMExportResult{}, fmt.Errorf("解析 WASM 导出返回外层失败：%w", err)
	}
	var resp struct {
		OK        bool   `json:"ok"`
		Error     string `json:"error"`
		ModID     string `json:"modId"`
		Bytes     int    `json:"bytes"`
		FindMS    int64  `json:"msFind"`
		PreloadMS int64  `json:"msPreload"`
		ExportMS  int64  `json:"msExport"`
		B64       string `json:"b64"`
	}
	if err := json.Unmarshal([]byte(payload), &resp); err != nil {
		return WASMExportResult{}, fmt.Errorf("解析 WASM 导出 JSON 失败：%w", err)
	}
	if !resp.OK {
		return WASMExportResult{}, fmt.Errorf("WASM 导出失败：%s", resp.Error)
	}
	data, err := base64.StdEncoding.DecodeString(resp.B64)
	if err != nil {
		return WASMExportResult{}, fmt.Errorf("WASM 导出 Base64 解码失败：%w", err)
	}
	if len(data) == 0 {
		return WASMExportResult{}, fmt.Errorf("WASM 导出返回空数据")
	}
	return WASMExportResult{
		Bytes:     data,
		ModID:     resp.ModID,
		FindMS:    resp.FindMS,
		PreloadMS: resp.PreloadMS,
		ExportMS:  resp.ExportMS,
		TotalMS:   time.Since(started).Milliseconds(),
	}, nil
}

type mainWorldEvaluator interface {
	EvaluateMainWorld(context.Context, string) (json.RawMessage, error)
}

// evalEditorMainWorld runs expression inside the ps.modao.cc editor iframe's
// MAIN JavaScript world (not the isolated world used by framePage.Evaluate),
// allowing direct access to Pixso's webpack runtime and ExportInterface.
func (a *Automation) evalEditorMainWorld(ctx context.Context, expression string) (json.RawMessage, error) {
	if a == nil || a.Editor == nil {
		return nil, fmt.Errorf("编辑器未就绪")
	}
	if mw, ok := a.Editor.(mainWorldEvaluator); ok {
		return mw.EvaluateMainWorld(ctx, expression)
	}
	return a.Editor.Evaluate(ctx, expression)
}

func intAbs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// tryCaptureScreenshotWASM renders a pixel-exact, border-free PNG directly from
// Pixso's FusionCore Skia/WASM engine via ExportInterface.exportLayerWithSettings.
func (a *Automation) tryCaptureScreenshotWASM(ctx context.Context, target Target, outPath string, width, height int) (string, error) {
	if strings.TrimSpace(outPath) == "" {
		return "", fmt.Errorf("截图输出路径为空")
	}
	hashes := a.resolveNodeImageHashes(target.ID, outPath, target)
	res, err := a.ExportLayerWASM(ctx, target.ID, WASMExportOptions{
		Format:            WASMExportPNG,
		Scale:             1,
		ImageHashes:       hashes,
		ContentOnly:       true,
		UseAbsoluteBounds: false,
	})
	if err != nil {
		return "", err
	}
	img, err := imageops.DecodePNGBytes(res.Bytes)
	if err != nil {
		return "", fmt.Errorf("WASM PNG 解码失败：%w", err)
	}
	gotW, gotH := img.Bounds().Dx(), img.Bounds().Dy()
	// Allow tiny +-2px fractional-layout rounding; reject larger mismatches so
	// fallback canvas capture handles unusual clipped/transformed frames.
	if intAbs(gotW-width) > 2 || intAbs(gotH-height) > 2 {
		return "", fmt.Errorf("WASM PNG 尺寸 %dx%d 与目标 %dx%d 偏差超出 2px 容差", gotW, gotH, width, height)
	}
	rawPath := strings.TrimSuffix(outPath, filepath.Ext(outPath)) + "-raw.png"
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(rawPath, res.Bytes, 0o600); err != nil {
		return "", err
	}
	cleanup := func() {
		_ = os.Remove(rawPath)
		_ = os.Remove(outPath)
	}
	if gotW == width && gotH == height {
		if err := os.WriteFile(outPath, res.Bytes, 0o600); err != nil {
			cleanup()
			return "", err
		}
	} else {
		resized := imageops.Resize(img, width, height)
		if err := imageops.WritePNG(outPath, resized); err != nil {
			cleanup()
			return "", err
		}
	}
	if _, err := imageops.ValidatePNG(outPath, width, height); err != nil {
		cleanup()
		return "", err
	}
	return rawPath, nil
}

// tryExportSliceWASM exports any board or sub-layer as PNG (arbitrary scale) or
// SVG directly through FusionCore WASM without requiring export presets on the node.
func (a *Automation) tryExportSliceWASM(ctx context.Context, options SliceOptions, dimensions sliceDimensions) (SliceResult, error) {
	fmtEnum := WASMExportPNG
	ext := ".png"
	panelFormat := "PNG"
	if options.Format == "svg" {
		fmtEnum = WASMExportSVG
		ext = ".svg"
		panelFormat = "SVG"
	}
	hashes := a.resolveNodeImageHashes(options.LayerID, "", options.Board)
	res, err := a.ExportLayerWASM(ctx, options.LayerID, WASMExportOptions{
		Format:            fmtEnum,
		Scale:             options.Scale,
		ImageHashes:       hashes,
		ContentOnly:       true,
		UseAbsoluteBounds: false,
	})
	if err != nil {
		return SliceResult{}, err
	}
	tmpDir, err := os.MkdirTemp("", "modao-wasm-slice-*")
	if err != nil {
		return SliceResult{}, err
	}
	defer os.RemoveAll(tmpDir)
	tmpFile := filepath.Join(tmpDir, SafeName(options.LayerID)+ext)
	if err := os.WriteFile(tmpFile, res.Bytes, 0o600); err != nil {
		return SliceResult{}, err
	}
	out := options.Out
	if out == "" {
		out = filepath.Join(a.Config.Paths.OutRoot, "slices", SafeName(options.LayerID)+ext)
	}
	published, err := publishSliceDownload(tmpFile, out, options.Format, dimensions)
	if err != nil {
		return SliceResult{}, err
	}
	digest, err := FileSHA256(out)
	if err != nil {
		return SliceResult{}, err
	}
	info, err := os.Stat(out)
	if err != nil {
		return SliceResult{}, err
	}
	return SliceResult{
		LayerID:             options.LayerID,
		BoardID:             options.Board.ID,
		Page:                options.Page,
		Scale:               options.Scale,
		AppliedScale:        options.Scale,
		ScaleValidated:      true,
		Format:              options.Format,
		Out:                 out,
		Bytes:               info.Size(),
		SHA256:              digest,
		Width:               published.Width,
		Height:              published.Height,
		LogicalWidth:        dimensions.Width,
		LogicalHeight:       dimensions.Height,
		LogicalSizeSource:   dimensions.Source,
		PNGValidated:        published.PNGValidated,
		DimensionsValidated: published.DimensionsValidated,
		FormatValidated:     true,
		ValidationStatus:    published.Status,
		PanelFormat:         panelFormat,
		SourcePath:          "wasm:ExportInterface",
		DiagnosticsDir:      options.DiagnosticsDir,
	}, nil
}
