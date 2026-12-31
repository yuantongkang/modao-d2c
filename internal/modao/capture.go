package modao

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/browser/cdp"
	"github.com/yuantongkang/modao-d2c/internal/imageops"
	"github.com/yuantongkang/modao-d2c/internal/report"
	"github.com/yuantongkang/modao-d2c/internal/securefs"
	"github.com/yuantongkang/modao-d2c/internal/session"
	"github.com/yuantongkang/modao-d2c/internal/version"
)

type PackOptions struct {
	OutRoot        string
	PackDir        string
	Resume         bool
	Serial         bool
	Workers        int
	TimeoutSeconds int
	SkipScreens    bool
	Headless       bool
	Tag            string
	Viewport       string
	Log            io.Writer
	Auth           *session.Document
	Automation     *Automation // Borrowed; the caller owns its lifetime.
	ZeroBrowserD2C bool        // Run D2C via zero-browser Kiwi -> dsl2code (falls back to browser on error when browser is open).
	Language       string      // Target D2C language ("react", "vue", "html").

	RequireNative    bool
	GoOnly           bool
	NoCache          bool              // Bypass zero-browser .pixkw disk cache.
	Offline          bool              // Use most recent local .pixkw cache without network.
	PreloadedDoc     *KiwiDoc          // Optional already-fetched KiwiDoc to avoid redundant WS/revision fetches.
	PreloadedDocPath string            // Local .pixkw path matching PreloadedDoc for zero-browser GPU rendering.
	PreloadedFileKey string            // Modao fileKey matching PreloadedDoc.
	PrecheckedRev    *DocumentRevision // Optional already-checked revision to avoid duplicate /access HTTP calls.
	NativePool       *NativeRenderPool // Borrowed persistent zero-browser Metal-GL render pool (optional).
	backend          captureBackend
}

// A capture backend verifies the active mode and requested page at each stage.
type captureBackend interface {
	CaptureD2C(context.Context, Target, time.Duration) (D2CCapture, error)
	CaptureScreenshot(context.Context, Target, string) (string, error)
}

// ResolvePackRequest applies manifest inheritance and option precedence once so
// dry-run and runtime cannot report different effective settings.
func ResolvePackRequest(config Config, manifest Manifest, options PackOptions) (Manifest, Config, PackOptions, error) {
	manifest = cloneCaptureManifest(manifest)
	manifest.Viewport = cmp.Or(options.Viewport, manifest.Viewport)
	if err := manifest.Validate(); err != nil {
		return Manifest{}, Config{}, PackOptions{}, err
	}
	if options.Workers < 0 || options.Workers > 4 || options.TimeoutSeconds < 0 {
		return Manifest{}, Config{}, PackOptions{}, fmt.Errorf("workers 或 timeoutSeconds 超出范围")
	}
	shareURL := cmp.Or(manifest.ShareURL, strings.TrimSpace(config.Browser.ShareURL))
	if shareURL == "" {
		return Manifest{}, Config{}, PackOptions{}, fmt.Errorf("shareUrl 不能为空，拒绝未指定文档的采集")
	}
	parsed, err := url.Parse(shareURL)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil {
		return Manifest{}, Config{}, PackOptions{}, fmt.Errorf("shareUrl 必须是有效的 https 墨刀分享链接")
	}
	origin := parsed.Scheme + "://" + parsed.Host
	if !slices.Contains(config.Browser.Origins, origin) {
		return Manifest{}, Config{}, PackOptions{}, fmt.Errorf("shareUrl origin 不在 browser.origins：%s", origin)
	}
	config.Browser.ShareURL = shareURL
	config.Capture.TimeoutSeconds = cmp.Or(options.TimeoutSeconds, manifest.Options.TimeoutSeconds, config.Capture.TimeoutSeconds)
	options.TimeoutSeconds = config.Capture.TimeoutSeconds
	options.Resume = options.Resume || manifest.Options.Resume
	options.Serial = options.Serial || manifest.Options.Serial
	options.SkipScreens = options.SkipScreens || manifest.Options.SkipScreens
	if options.ZeroBrowserD2C && !options.RequireNative && options.backend == nil && options.Automation == nil {
		options.GoOnly = true
	}
	if options.GoOnly {
		if options.Automation != nil || options.backend != nil {
			return Manifest{}, Config{}, PackOptions{}, fmt.Errorf("纯 Go 截图与浏览器模式互斥")
		}
		options.ZeroBrowserD2C, options.RequireNative = true, true
	}
	options.OutRoot = cmp.Or(options.OutRoot, config.Paths.OutRoot)
	options.Viewport = cmp.Or(options.Viewport, manifest.Viewport)
	options.Workers = cmp.Or(options.Workers, manifest.Options.Workers, config.Capture.Workers)
	if options.Serial {
		options.Workers = 1
	}
	if options.Workers < 1 || options.Workers > 4 {
		return Manifest{}, Config{}, PackOptions{}, fmt.Errorf("workers 必须在 1 到 4")
	}
	if err := config.Validate(); err != nil {
		return Manifest{}, Config{}, PackOptions{}, err
	}
	for i := range manifest.Targets {
		target := &manifest.Targets[i]
		target.Page = cmp.Or(target.Page, manifest.Page)
		target.ExpandID = cmp.Or(target.ExpandID, manifest.ExpandID)
		if len(target.ExpandPath) == 0 {
			target.ExpandPath = slices.Clone(manifest.ExpandPath)
		}
	}
	return manifest, config, options, nil
}

func cloneCaptureManifest(manifest Manifest) Manifest {
	manifest.ExpandPath = slices.Clone(manifest.ExpandPath)
	manifest.Targets = slices.Clone(manifest.Targets)
	for i := range manifest.Targets {
		manifest.Targets[i].ExpandPath = slices.Clone(manifest.Targets[i].ExpandPath)
	}
	return manifest
}

func CapturePack(ctx context.Context, config Config, manifest Manifest, options PackOptions) (PackSummary, error) {
	manifest, config, options, err := ResolvePackRequest(config, manifest, options)
	if err != nil {
		return PackSummary{}, err
	}
	shareURL := config.Browser.ShareURL
	if options.Automation != nil && documentSHA256(options.Automation.Config.Browser.ShareURL) != documentSHA256(shareURL) {
		return PackSummary{}, fmt.Errorf("已有浏览器与请求的 shareUrl 不属于同一文档，拒绝复用错误文档")
	}
	packDir, err := resolvePackDir(options.OutRoot, options.PackDir, options.Resume)
	if err != nil {
		return PackSummary{}, err
	}
	scanDir := filepath.Join(packDir, "d2c")
	designDir := filepath.Join(packDir, "design")
	for _, dir := range []string{scanDir, designDir, filepath.Join(packDir, "shards")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return PackSummary{}, err
		}
	}
	command := packCommandLabel(manifest)
	summary := PackSummary{
		SchemaVersion: version.SchemaVersion,
		ToolVersion:   version.Version,
		MetricVersion: version.MetricVersion,
		Manifest:      manifest.Path,
		PackDir:       packDir,
		StartedAt:     time.Now().UTC().Format(time.RFC3339Nano),
		Status:        "running",
		Mode:          "serial",
		Targets:       manifest.Targets,
		Scan: ScanSummary{Workers: []ScanWorker{{
			Targets: manifest.Targets,
			Command: command,
			Output:  filepath.Join(scanDir, "scan-result.json"),
		}}},
		Screenshots: ScreenshotSummary{Command: command, Output: filepath.Join(designDir, "capture-result.json")},
	}
	summaryPath := filepath.Join(packDir, "pack.json")
	if options.Resume {
		if previous, err := ReadPackSummary(packDir); err == nil {
			summary.PreviousRun = previous
		}
	}
	if err := report.WriteJSON(summaryPath, summary); err != nil {
		return summary, err
	}
	started := time.Now()
	finish := func(err error) (PackSummary, error) { return finishPack(summary, summaryPath, started, err) }
	logf(options.Log, "[pack] %d 个画板；D2C 与高分辨率截图串行执行", len(manifest.Targets))

	cached := make([]bool, len(manifest.Targets))
	if options.Resume {
		fresh := len(manifest.Targets)
		for i, target := range manifest.Targets {
			if resolved, ok := verifiedCaptureTarget(packDir, filepath.Join(scanDir, target.DirName()), target, shareURL, options.GoOnly); ok {
				manifest.Targets[i], cached[i] = resolved, true
				fresh--
			}
		}
		if fresh == 0 {
			return finish(fmt.Errorf("全部结果均来自 resume，没有执行新的采集或截图"))
		}
	}
	width, height, err := ParseSize(options.Viewport)
	if err != nil {
		return finish(fmt.Errorf("viewport: %w", err))
	}
	backend := options.backend
	if backend == nil && options.Automation != nil {
		backend = options.Automation
	}

	// Zero-Browser D2C stage: fetch FIC_DOCUMENT once via WebSocket/cache and run pure-Go
	// KiwiToDSL + direct HTTP dsl2code. Avoids launching Chrome for --skip-screens and
	// enables 100% zero-browser native Metal-GL screenshots via FusionCore.wasm!
	var zbDoc *KiwiDoc
	var zbDocPath string
	var zbFileKey string
	zbReady := false
	transientDoc := options.PreloadedDoc == nil && options.NativePool == nil
	if options.ZeroBrowserD2C && options.backend == nil {
		var roots []string
		for _, target := range manifest.Targets {
			roots = append(roots, target.ID)
		}
		if options.PreloadedDoc != nil {
			zbDoc = options.PreloadedDoc
			zbDocPath = options.PreloadedDocPath
			zbFileKey = options.PreloadedFileKey
			zbReady = true
		} else if docRes, zbErr := FetchDocumentZeroBrowser(ctx, config, options.Auth, shareURL, ZeroBrowserDocOptions{
			Scope:         &KiwiScope{Roots: roots},
			NoCache:       options.NoCache,
			Offline:       options.Offline,
			Transient:     transientDoc,
			PrecheckedRev: options.PrecheckedRev,
		}); zbErr == nil && docRes != nil && docRes.Doc != nil {
			zbDoc = docRes.Doc
			zbDocPath = docRes.CachePath
			zbFileKey = docRes.Revision.FileKey
			zbReady = true
			logf(options.Log, "[zero-browser] 已就绪 Kiwi 文档（%d 节点, cache=%v, %dms）", len(zbDoc.Nodes), docRes.CacheHit, docRes.TotalMS)
		} else if zbErr != nil {
			if options.RequireNative {
				return finish(fmt.Errorf("零浏览器文档获取失败：%w", zbErr))
			}
			logf(options.Log, "[zero-browser] Kiwi 拉取回退浏览器：%v", zbErr)
		}
	}

	if backend == nil && !zbReady {
		if options.RequireNative {
			return finish(fmt.Errorf("没有可用的零浏览器文档"))
		}
		for _, target := range manifest.Targets {
			if tw, th, err := ParseSize(target.Size); err == nil {
				width, height = RequiredCaptureViewport(width, height, tw, th)
			}
		}
		browser, err := Open(ctx, config, options.Auth, OpenOptions{
			Tag: cmp.Or(options.Tag, "pack"), Headless: options.Headless,
			Viewport: &cdp.Viewport{Width: width, Height: height, DeviceScaleFactor: 1},
		})
		if err != nil {
			return finish(err)
		}
		defer browser.Close()
		backend = browser
	}

	// Pre-collect subtree image hashes & web font families before D2C so we can overlap
	// native Metal-GL FusionCore.wasm boot + image/font CDN caching with D2C HTTP calls!
	var (
		nativePool         *NativeRenderPool
		ownNativePool      *NativeRenderPool
		targetImageHashes  map[string][]string
		targetFontFamilies map[string][]string
		warmWG             sync.WaitGroup
	)
	goScreens := make(map[string]string)
	if zbDoc != nil {
		scene := kiwiScene{doc: zbDoc, scale: 1, config: config, auth: options.Auth, offline: options.Offline, noCache: options.NoCache}
		var goDir string
		needGPU := false
		targetImageHashes = make(map[string][]string, len(manifest.Targets))
		targetFontFamilies = make(map[string][]string, len(manifest.Targets))
		var allHashes []string
		var allFamilies []string
		for i, target := range manifest.Targets {
			if cached[i] {
				continue
			}
			if options.GoOnly && !options.SkipScreens && !isSection(zbDoc, target.ID) {
				if goDir == "" {
					goDir, err = os.MkdirTemp("", "modao-go-capture-*")
					if err != nil {
						return finish(err)
					}
					defer os.RemoveAll(goDir)
				}
				path := filepath.Join(goDir, fmt.Sprintf("%d.png", i))
				goErr := scene.renderPNG(ctx, target.ID, path, target.Size)
				if goErr == nil {
					goScreens[target.ID] = path
					continue
				}
				return finish(fmt.Errorf("%w：%s：%w", ErrGoSlice, target.ID, goErr))
			}
			if options.GoOnly {
				continue
			}
			hashes, fams := CollectSubtreeResources(zbDoc, target.ID)
			needGPU = true
			if len(hashes) > 0 {
				targetImageHashes[target.ID] = hashes
				allHashes = append(allHashes, hashes...)
			}
			if len(fams) > 0 {
				targetFontFamilies[target.ID] = fams
				allFamilies = append(allFamilies, fams...)
			}
		}
		if needGPU && !options.GoOnly && !options.SkipScreens && backend == nil && options.ZeroBrowserD2C && fileExistsNonEmpty(zbDocPath) {
			if options.NativePool != nil {
				nativePool = options.NativePool
			} else if p, pErr := NewNativeRenderPool(config); pErr == nil {
				ownNativePool = p
				nativePool = p
			} else {
				if options.RequireNative {
					return finish(pErr)
				}
				logf(options.Log, "[native-gl] 不可用，回退浏览器截图：%v", pErr)
			}
		}
		if nativePool != nil {
			warmWG.Add(1)
			go func() {
				defer warmWG.Done()
				_ = nativePool.WarmUp(ctx, zbFileKey, zbDocPath, options.Offline, nil)
			}()
			if len(allHashes) > 0 {
				warmWG.Add(1)
				go func() {
					defer warmWG.Done()
					_ = EnsureCachedImages(ctx, config, options.Auth, allHashes, options.Offline)
				}()
			}
			if len(allFamilies) > 0 {
				warmWG.Add(1)
				go func() {
					defer warmWG.Done()
					_, shas := BuildWebFontCatalogSubset(allFamilies)
					if len(shas) > 0 {
						_ = EnsureCachedFonts(ctx, config, shas, options.Offline)
					}
				}()
			}
		}
	}
	defer func() {
		warmWG.Wait()
		if ownNativePool != nil {
			ownNativePool.Close()
		}
	}()

	var chromeFallbackMu sync.Mutex
	var fallbackBrowsers []*Automation
	defer func() {
		for _, br := range fallbackBrowsers {
			br.Close()
		}
	}()

	d2cWorkers := 1
	if zbReady && zbDoc != nil && !options.Serial && options.Workers > 1 && len(manifest.Targets) > 1 {
		d2cWorkers = options.Workers
	}
	scans, scanStatus, scanErr := runCaptureStageParallel(manifest.Targets, cached, d2cWorkers, options.Log, "D2C", "scan-failed", func(target *Target, result *PackResult) error {
		dir := filepath.Join(scanDir, target.DirName())
		if !result.Skipped {
			// Invalidate the old pair before attempting any new D2C for this target.
			if err := os.Remove(capturePairPath(dir)); err != nil && !os.IsNotExist(err) {
				return err
			}
			var capture D2CCapture
			var err error
			if zbReady && zbDoc != nil {
				dslRes, _, dslErr := KiwiToDesignSpec(zbDoc, target.ID)
				if dslErr != nil {
					var secErr *SectionNodesError
					if errors.As(dslErr, &secErr) {
						return dslErr
					}
					err = dslErr
				} else {
					if target.Page == "" && dslRes.PageName != "" {
						target.Page = dslRes.PageName
					}
					if len(target.ExpandPath) == 0 && target.ExpandID == "" && len(dslRes.ExpandPath) > 0 {
						target.ExpandPath = dslRes.ExpandPath
					}
					capture, err = CallDSL2CodeZeroBrowser(ctx, config, options.Auth, shareURL, target.ID, dslRes, ZeroBrowserD2COptions{
						Language: options.Language,
					})
				}
				if err != nil {
					if options.RequireNative {
						return err
					}
					chromeFallbackMu.Lock()
					if backend == nil {
						for _, t2 := range manifest.Targets {
							if tw, th, sErr := ParseSize(t2.Size); sErr == nil {
								width, height = RequiredCaptureViewport(width, height, tw, th)
							}
						}
						if br, oErr := Open(ctx, config, options.Auth, OpenOptions{
							Tag: cmp.Or(options.Tag, "pack"), Headless: options.Headless,
							Viewport: &cdp.Viewport{Width: width, Height: height, DeviceScaleFactor: 1},
						}); oErr == nil {
							fallbackBrowsers = append(fallbackBrowsers, br)
							backend = br
						}
					}
					if backend != nil {
						logf(options.Log, "⚠ %s 零浏览器 D2C 回退浏览器：%v", target.Name, err)
						capture, err = backend.CaptureD2C(ctx, *target, time.Duration(options.TimeoutSeconds)*time.Second)
					}
					chromeFallbackMu.Unlock()
				}
			} else {
				capture, err = backend.CaptureD2C(ctx, *target, time.Duration(options.TimeoutSeconds)*time.Second)
			}
			if err != nil {
				return err
			}
			if target.IsAutoSize() {
				resolved, err := target.ResolveInferredSize(capture.InferredWidth, capture.InferredHeight)
				if err == nil {
					*target = resolved
					logf(options.Log, "ℹ %s 自动推导逻辑尺寸为 %s", target.Name, target.Size)
				} else {
					logf(options.Log, "⚠ %s %v", target.Name, err)
				}
			}
			if err := SaveCaptureDirectory(dir, *target, capture); err != nil {
				return err
			}
			result.SHA256 = capture.Package.CombinedHash
		} else {
			logf(options.Log, "↷ %s 已有 epoch/hash 绑定的完整证据对，跳过", target.Name)
		}
		result.Raw = filepath.Join(dir, "raw.txt")
		return nil
	})
	worker := &summary.Scan.Workers[0]
	worker.Result = scanStatus
	firstErr := cmp.Or(scanErr, report.WriteJSON(worker.Output, scans))
	if options.SkipScreens || scanStatus.Status != 0 {
		reason, cause := "scan-failed", fmt.Errorf("D2C 扫描失败")
		if options.SkipScreens {
			reason, cause = "skip-screens", fmt.Errorf("截图失败")
		}
		summary.Screenshots.Result = &ProcessResult{Status: 1, Skipped: true, Reason: reason}
		return finish(cmp.Or(firstErr, cause))
	}

	if zbDoc != nil && transientDoc {
		zbDoc = nil
		debug.FreeOSMemory()
	}
	// If nativePool was warmed concurrently during D2C, wait for pre-warmed images/fonts/worker.
	warmWG.Wait()

	var lazyBrowser *Automation
	ensureChromeBackend := func() (captureBackend, error) {
		if backend != nil {
			return backend, nil
		}
		for _, target := range manifest.Targets {
			if tw, th, err := ParseSize(target.Size); err == nil {
				width, height = RequiredCaptureViewport(width, height, tw, th)
			}
		}
		browser, err := Open(ctx, config, options.Auth, OpenOptions{
			Tag: cmp.Or(options.Tag, "pack"), Headless: options.Headless,
			Viewport: &cdp.Viewport{Width: width, Height: height, DeviceScaleFactor: 1},
		})
		if err != nil {
			return nil, err
		}
		lazyBrowser = browser
		backend = browser
		for id, hashes := range targetImageHashes {
			browser.SetBoardImageHashes(id, hashes)
		}
		return backend, nil
	}
	defer func() {
		if lazyBrowser != nil {
			lazyBrowser.Close()
		}
	}()

	if backend != nil {
		if hashSetter, ok := backend.(interface{ SetBoardImageHashes(string, []string) }); ok {
			for id, hashes := range targetImageHashes {
				hashSetter.SetBoardImageHashes(id, hashes)
			}
		}
	}

	// A successful scan stage already guarantees D2C for every uncached target.
	screens, screenStatus, screenErr := runCaptureStage(manifest.Targets, cached, options.Log, "截图", "screenshot-failed", func(target *Target, result *PackResult) error {
		result.Out = filepath.Join(designDir, target.PNGName())
		if result.Skipped {
			return nil
		}
		if target.IsAutoSize() {
			_, err := target.ResolveInferredSize(0, 0)
			return fmt.Errorf("D2C 已保存 JSX/CSS，但截图未执行：%w", err)
		}
		if path, ok := goScreens[target.ID]; ok {
			rawPath, err := publishGoCapture(path, result.Out, *target)
			if err != nil {
				return fmt.Errorf("%w：%w", ErrGoSlice, err)
			}
			result.Raw = rawPath
			logf(options.Log, "[capture] %s 已通过 %s 生成截图", target.ID, GoPNGRenderer)
			result.SHA256, err = writeCapturePairWithRenderer(*target, shareURL, filepath.Join(scanDir, target.DirName()), result.Out, rawPath, GoPNGRenderer)
			return err
		}
		if nativePool != nil {
			tw, th, sizeErr := ParseSize(target.Size)
			if sizeErr == nil {
				rawPath, nRes, nErr := nativePool.CaptureBoardPNGWithFonts(
					ctx, options.Auth, zbFileKey, zbDocPath,
					*target, targetImageHashes[target.ID], targetFontFamilies[target.ID],
					result.Out, tw, th, options.Offline, options.Log,
				)
				if nErr == nil {
					logf(options.Log, "⚡ %s 零浏览器原生 GPU 渲染完成（%dx%d, %dB, boot=%dms, export=%dms, warm=%v, %s）",
						target.Name, nRes.Width, nRes.Height, nRes.Bytes, nRes.BootMS, nRes.ExportMS, nRes.WarmHit, nRes.Renderer)
					result.Raw = rawPath
					var pairErr error
					result.SHA256, pairErr = writeCapturePair(*target, shareURL, filepath.Join(scanDir, target.DirName()), result.Out, rawPath)
					return pairErr
				}
				if options.RequireNative || !isNativeRenderFallbackErr(nErr) {
					return nErr
				}
				logf(options.Log, "⚠ %s 原生 GPU 渲染回退浏览器：%v", target.Name, nErr)
			}
		}
		if options.RequireNative {
			return fmt.Errorf("缺少原生渲染池、Kiwi 文档文件或有效画板尺寸")
		}
		b, err := ensureChromeBackend()
		if err != nil {
			return err
		}
		rawPath, err := b.CaptureScreenshot(ctx, *target, result.Out)
		if err != nil {
			return err
		}
		result.Raw = rawPath
		result.SHA256, err = writeCapturePair(*target, shareURL, filepath.Join(scanDir, target.DirName()), result.Out, rawPath)
		return err
	})
	summary.Screenshots.Result = screenStatus
	writeErr := report.WriteJSON(summary.Screenshots.Output, map[string]any{
		"schemaVersion": version.SchemaVersion,
		"toolVersion":   version.Version,
		"metricVersion": version.MetricVersion,
		"results":       screens,
	})
	return finish(cmp.Or(firstErr, screenErr, writeErr))
}

// runCaptureStage keeps the two passes' report order, status and first error in sync.
// Failed targets do not prevent the same stage from recording remaining targets.
func runCaptureStage(targets []Target, cached []bool, log io.Writer, name, failure string, run func(*Target, *PackResult) error) ([]PackResult, *ProcessResult, error) {
	return runCaptureStageParallel(targets, cached, 1, log, name, failure, run)
}

func runCaptureStageParallel(targets []Target, cached []bool, workers int, log io.Writer, name, failure string, run func(*Target, *PackResult) error) ([]PackResult, *ProcessResult, error) {
	results := make([]PackResult, len(targets))
	status := &ProcessResult{}
	if workers <= 1 || len(targets) <= 1 {
		var firstErr error
		for i := range targets {
			target, result := &targets[i], &results[i]
			*result = PackResult{
				SchemaVersion: version.SchemaVersion,
				ToolVersion:   version.Version,
				MetricVersion: version.MetricVersion,
				Name:          target.Name,
				ID:            target.ID,
				Skipped:       cached[i],
			}
			started := time.Now()
			err := run(target, result)
			result.Size, result.OK = target.Size, err == nil
			if !result.Skipped {
				result.Duration = time.Since(started).Milliseconds()
				status.DurationMS += result.Duration
			}
			if err != nil {
				result.Error = err.Error()
				status.Status, status.Reason = 1, failure
				if firstErr == nil {
					firstErr = fmt.Errorf("%s %s：%w", target.Name, name, err)
				}
				logf(log, "✗ %s %s：%v", target.Name, name, err)
			} else if !result.Skipped {
				logf(log, "✓ %s %s（%dms）", target.Name, name, result.Duration)
			}
		}
		return results, status, firstErr
	}

	errs := make([]error, len(targets))
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	var logMu sync.Mutex
	stageStart := time.Now()
	for i := range targets {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			target, result := &targets[idx], &results[idx]
			*result = PackResult{
				SchemaVersion: version.SchemaVersion,
				ToolVersion:   version.Version,
				MetricVersion: version.MetricVersion,
				Name:          target.Name,
				ID:            target.ID,
				Skipped:       cached[idx],
			}
			started := time.Now()
			err := run(target, result)
			result.Size, result.OK = target.Size, err == nil
			if !result.Skipped {
				result.Duration = time.Since(started).Milliseconds()
			}
			if err != nil {
				result.Error = err.Error()
				errs[idx] = fmt.Errorf("%s %s：%w", target.Name, name, err)
				logMu.Lock()
				logf(log, "✗ %s %s：%v", target.Name, name, err)
				logMu.Unlock()
			} else if !result.Skipped {
				logMu.Lock()
				logf(log, "✓ %s %s（%dms）", target.Name, name, result.Duration)
				logMu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	status.DurationMS = time.Since(stageStart).Milliseconds()
	var firstErr error
	for i := range errs {
		if errs[i] != nil {
			status.Status, status.Reason = 1, failure
			if firstErr == nil {
				firstErr = errs[i]
			}
		}
	}
	return results, status, firstErr
}

func resolvePackDir(outRoot, explicit string, resume bool) (string, error) {
	if strings.TrimSpace(explicit) != "" {
		path, err := filepath.Abs(explicit)
		if err != nil {
			return "", err
		}
		return path, os.MkdirAll(path, 0o755)
	}
	if resume {
		entries, err := os.ReadDir(outRoot) // ReadDir returns entries sorted by name.
		if err == nil {
			for _, entry := range slices.Backward(entries) {
				if entry.IsDir() && strings.HasPrefix(entry.Name(), "pack-") {
					return filepath.Join(outRoot, entry.Name()), nil
				}
			}
		}
	}
	return NewRunDir(outRoot)
}

func validateCaptureCode(jsx, css []byte, target Target, binding Binding, source, digest string) error {
	if len(bytes.TrimSpace(jsx)) == 0 || len(bytes.TrimSpace(css)) == 0 {
		return fmt.Errorf("拒绝写入空 JSX/CSS")
	}
	if err := binding.Validate(); err != nil {
		return err
	}
	if binding.BoardID != target.ID || source != "dsl2code-response" || digest != SHA256Bytes(jsx, css) {
		return fmt.Errorf("D2C 画板、来源或内容 hash 不匹配")
	}
	return nil
}

func SaveCaptureDirectory(dir string, target Target, capture D2CCapture) error {
	pkg := capture.Package
	jsx, css := []byte(pkg.JSX), []byte(pkg.CSS)
	if err := validateCaptureCode(jsx, css, target, pkg.Binding, pkg.Source, pkg.CombinedHash); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := securefs.WriteFileAtomic(filepath.Join(dir, "raw.txt"), jsx, 0o644); err != nil {
		return err
	}
	if err := securefs.WriteFileAtomic(filepath.Join(dir, "raw.css"), css, 0o644); err != nil {
		return err
	}
	if len(capture.RawDSL) > 0 {
		if err := securefs.WriteFileAtomic(filepath.Join(dir, "dsl.json"), capture.RawDSL, 0o644); err != nil {
			return err
		}
		spec := capture.spec
		if spec == nil {
			spec, _ = BuildDesignSpec(capture.RawDSL)
		}
		if spec != nil {
			_ = report.WriteJSON(filepath.Join(dir, "design-spec.json"), spec)
			_ = securefs.WriteFileAtomic(filepath.Join(dir, "design-spec.md"), []byte(FormatDesignSpecMarkdown(spec)), 0o644)
		}
	}
	meta := NewCaptureMeta(target, pkg, time.Now().UTC().Format(time.RFC3339Nano))
	return report.WriteJSON(filepath.Join(dir, "meta.json"), meta)
}

const capturePairSchemaVersion = 1

type capturePair struct {
	SchemaVersion int                   `json:"schemaVersion"`
	Target        Target                `json:"target"`
	DocumentHash  string                `json:"documentSha256"`
	D2C           capturePairD2C        `json:"d2c"`
	Screenshot    capturePairScreenshot `json:"screenshot"`
}

type capturePairD2C struct {
	CaptureEpoch string `json:"captureEpoch"`
	SHA256       string `json:"sha256"`
	MetaSHA256   string `json:"metaSha256"`
	CapturedAt   string `json:"capturedAt"`
}

type capturePairScreenshot struct {
	Renderer   string `json:"renderer,omitempty"`
	SHA256     string `json:"sha256"`
	RawSHA256  string `json:"rawSha256"`
	CapturedAt string `json:"capturedAt"`
}

func capturePairPath(dir string) string {
	return filepath.Join(dir, "pair.json")
}

func documentSHA256(shareURL string) string {
	return SHA256Bytes([]byte(strings.TrimSpace(shareURL)))
}

func readCaptureCodeProof(dir string, target Target) (capturePairD2C, error) {
	jsx, err := os.ReadFile(filepath.Join(dir, "raw.txt"))
	if err != nil {
		return capturePairD2C{}, err
	}
	css, err := os.ReadFile(filepath.Join(dir, "raw.css"))
	if err != nil {
		return capturePairD2C{}, err
	}
	metaRaw, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	if err != nil {
		return capturePairD2C{}, err
	}
	var meta CaptureMeta
	if err := json.Unmarshal(metaRaw, &meta); err != nil {
		return capturePairD2C{}, err
	}
	if meta.TargetID == kiwiDSLTargetID && meta.KiwiDSLVersion != kiwiDSLVersion {
		return capturePairD2C{}, fmt.Errorf("Kiwi DSL 生成版本不匹配，请重新采集")
	}
	binding := Binding{TargetID: meta.TargetID, RequestID: meta.RequestID, BoardID: meta.BoardID, CaptureEpoch: meta.CaptureEpoch}
	if meta.Name != target.Name || meta.ID != target.ID {
		return capturePairD2C{}, fmt.Errorf("D2C meta 与目标不匹配")
	}
	if err := validateCaptureCode(jsx, css, target, binding, meta.ExportSource, meta.SHA256); err != nil {
		return capturePairD2C{}, err
	}
	return capturePairD2C{
		CaptureEpoch: meta.CaptureEpoch,
		SHA256:       meta.SHA256,
		MetaSHA256:   SHA256Bytes(metaRaw),
		CapturedAt:   meta.CapturedAt,
	}, nil
}

func publishGoCapture(path, out string, target Target) (string, error) {
	width, height, err := ParseSize(target.Size)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if _, err := imageops.ValidatePNGBytes(data, width, height); err != nil {
		return "", err
	}
	raw := strings.TrimSuffix(out, filepath.Ext(out)) + "-raw.png"
	if err := securefs.WriteFileAtomic(raw, data, 0o644); err != nil {
		return "", err
	}
	return raw, securefs.WriteFileAtomic(out, data, 0o644)
}

func readCaptureImageProof(target Target, screenshotPath, rawPath string) (capturePairScreenshot, error) {
	width, height, err := ParseSize(target.Size)
	if err != nil {
		return capturePairScreenshot{}, err
	}
	if _, err := imageops.ValidatePNG(screenshotPath, width, height); err != nil {
		return capturePairScreenshot{}, fmt.Errorf("最终截图不完整，拒绝写入证据对：%w", err)
	}
	digest, err := FileSHA256(screenshotPath)
	if err != nil {
		return capturePairScreenshot{}, err
	}
	rawDigest, err := FileSHA256(rawPath)
	return capturePairScreenshot{SHA256: digest, RawSHA256: rawDigest}, err
}

func writeCapturePair(target Target, shareURL, d2cDir, screenshotPath, rawPath string) (string, error) {
	return writeCapturePairWithRenderer(target, shareURL, d2cDir, screenshotPath, rawPath, "")
}

func writeCapturePairWithRenderer(target Target, shareURL, d2cDir, screenshotPath, rawPath, renderer string) (string, error) {
	code, err := readCaptureCodeProof(d2cDir, target)
	if err != nil {
		return "", fmt.Errorf("D2C 证据不完整，拒绝写入证据对：%w", err)
	}
	image, err := readCaptureImageProof(target, screenshotPath, rawPath)
	if err != nil {
		return "", err
	}
	image.CapturedAt = time.Now().UTC().Format(time.RFC3339Nano)
	image.Renderer = renderer
	pair := capturePair{SchemaVersion: capturePairSchemaVersion, Target: target, DocumentHash: documentSHA256(shareURL), D2C: code, Screenshot: image}
	return image.SHA256, report.WriteJSON(capturePairPath(d2cDir), pair)
}

func verifyCapturePair(packDir, d2cDir string, target Target, shareURL string) bool {
	_, ok := verifiedCaptureTarget(packDir, d2cDir, target, shareURL, false)
	return ok
}

func verifiedCaptureTarget(packDir, d2cDir string, target Target, shareURL string, goOnly bool) (Target, bool) {
	raw, err := os.ReadFile(capturePairPath(d2cDir))
	if err != nil {
		return Target{}, false
	}
	var pair capturePair
	if json.Unmarshal(raw, &pair) != nil || pair.SchemaVersion != capturePairSchemaVersion || (goOnly && pair.Screenshot.Renderer != GoPNGRenderer) ||
		!target.AcceptsResolved(pair.Target) || pair.DocumentHash != documentSHA256(shareURL) {
		return Target{}, false
	}
	code, err := readCaptureCodeProof(d2cDir, pair.Target)
	if err != nil || code.MetaSHA256 != pair.D2C.MetaSHA256 || code.SHA256 != pair.D2C.SHA256 || code.CaptureEpoch != pair.D2C.CaptureEpoch {
		return Target{}, false
	}
	screenshotPath := filepath.Join(packDir, "design", target.PNGName())
	rawPath := strings.TrimSuffix(screenshotPath, filepath.Ext(screenshotPath)) + "-raw.png"
	image, err := readCaptureImageProof(pair.Target, screenshotPath, rawPath)
	if err != nil || image.SHA256 != pair.Screenshot.SHA256 || image.RawSHA256 != pair.Screenshot.RawSHA256 {
		return Target{}, false
	}
	return pair.Target, true
}

func finishPack(summary PackSummary, summaryPath string, started time.Time, err error) (PackSummary, error) {
	summary.CompletedAt = time.Now().UTC().Format(time.RFC3339Nano)
	summary.DurationMS = time.Since(started).Milliseconds()
	if err != nil {
		summary.Status, summary.Error = "failed", err.Error()
	} else {
		summary.Status = "ok"
	}
	writeErr := report.WriteJSON(summaryPath, summary)
	if err != nil && writeErr != nil {
		return summary, fmt.Errorf("%w；写 pack.json 失败：%v", err, writeErr)
	}
	return summary, cmp.Or(err, writeErr)
}

func ReadPackSummary(packDir string) (PackSummary, error) {
	raw, err := os.ReadFile(filepath.Join(packDir, "pack.json"))
	if err != nil {
		return PackSummary{}, err
	}
	var summary PackSummary
	if err := json.Unmarshal(raw, &summary); err != nil {
		return PackSummary{}, fmt.Errorf("pack.json 损坏：%w", err)
	}
	if summary.Status == "" {
		return PackSummary{}, fmt.Errorf("pack.json 缺少 status")
	}
	return summary, nil
}

func logf(writer io.Writer, format string, args ...any) {
	if writer != nil {
		fmt.Fprintf(writer, format+"\n", args...)
	}
}

func quotePath(path string) string {
	if strings.ContainsAny(path, " \t") {
		return fmt.Sprintf("%q", path)
	}
	return path
}

func packCommandLabel(manifest Manifest) string {
	if strings.TrimSpace(manifest.Path) != "" {
		return "modao-d2c capture --manifest " + quotePath(manifest.Path)
	}
	if len(manifest.Targets) == 1 {
		return "modao-d2c capture --board-id " + manifest.Targets[0].ID
	}
	return "modao-d2c capture"
}
