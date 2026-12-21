package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/cli"
	"github.com/yuantongkang/modao-d2c/internal/modao"
	"github.com/yuantongkang/modao-d2c/internal/securefs"
)

func runSlice(ctx context.Context, app *cli.App, args []string) error {
	set := cli.NewFlagSet("modao-d2c slice", app.Stderr)
	input := registerDesignInput(set)
	configPath := set.String("config", "", "可选 YAML 配置路径；日常直接用 --url")
	shareURL := set.String("url", "", "墨刀分享链接；直接覆盖，无需配置文件或 manifest")
	manifestPath := set.String("manifest", "", "可选采稿 manifest；纯 CLI 可直接传 --url/--page/--expand-path")
	boardID := set.String("board-id", "", "所属画板 ID；墨刀画板链接可省略，图层链接请指定所属画板")
	name := set.String("board", "", "画板名；省略时使用 --board-id")
	size := set.String("size", "1440x900", "画板尺寸；子图层导出可省略，整板导出提供真实尺寸")
	page := set.String("page", "", "页面名称；manifest 命中时可省略")
	expandID := set.String("expand-id", "", "单个需展开的父图层 node id")
	var expandPath expandPathFlag
	set.Var(&expandPath, "expand-path", "按顺序展开的父图层 node id；可重复")
	layerID := set.String("layer-id", "", "目标图层 ID；默认取链接中的节点，显式传入画板 ID 可导出整板")
	layerSize := set.String("layer-size", "", "子图层已量测逻辑尺寸，例如 120x20；整板使用 --size")
	diagnostics := set.String("diagnostics", "", "切图面板和点击前后截图的诊断输出目录")
	format := set.String("format", "svg", "svg|png")
	scale := set.Float64("scale", 1, "导出倍率")
	out := set.String("out", "", "输出文件")
	tag := set.String("tag", "slice", "Chrome profile 标签")
	headed := set.Bool("headed", false, "显示 Chrome")
	browserMode := set.Bool("browser", false, "强制使用 Chrome 浏览器导出（跳过零浏览器原生 GPU 渲染）")
	nativeOnly := set.Bool("native-only", false, "直连原生 GPU，不回退 Chrome 或使用守护进程")
	goOnly := set.Bool("go-only", false, "仅用纯 Go 渲染（默认），省略格式时导出 PNG")
	offline := set.Bool("offline", false, "使用本机已缓存的文档、图片和字体")
	reuseOffline := set.Bool("reuse-offline", false, "配合 --offline 或本地 --input 文件.pixkw 复用已验证的 PNG；资源变化时用 --no-cache 刷新")
	noCache := set.Bool("no-cache", false, "跳过切图本地版本指纹缓存，强制重新渲染")
	noDaemon := set.Bool("no-daemon", false, "跳过运行中的热守护进程")
	timeout := set.Duration("timeout", 2*time.Minute, "单次尝试超时")
	preset := set.String("preset", "", "切图预设：hd = PNG 3x + 可见窗口 + 3m")
	retries := set.Int("retries", 0, "仅对未产生下载文件的瞬时失败追加重试，最多 3 次")
	if err := set.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if err := cli.RejectArgs(set); err != nil {
		return err
	}
	if isPixso(*shareURL) {
		return runPixso(ctx, app, set, "slice", *shareURL, *timeout)
	}
	seen := make(map[string]bool)
	set.Visit(func(value *flag.Flag) { seen[value.Name] = true })
	if modao.IsProtoEditor(*shareURL) {
		if err := validateWebFlags(set, "board-id", "format", "scale", "out", "browser", "go-only", "no-daemon"); err != nil {
			return err
		}
		if *browserMode && *goOnly {
			return cli.Exit(2, "--go-only 与 --browser 互斥")
		}
		if seen["format"] && *format != "png" {
			return cli.Exit(2, "原型编辑器仅支持画布 PNG")
		}
		config, err := loadConfig(*configPath)
		if err != nil {
			return err
		}
		runCtx, cancel := context.WithTimeout(ctx, *timeout)
		defer cancel()
		if *browserMode {
			result, err := modao.EditorPNG(runCtx, config, *shareURL, *boardID, *out, *scale)
			if err != nil {
				return err
			}
			return writeEnvelope(app, "slice", result)
		}
		if *boardID == "" || *out == "" || *scale <= 0 || *scale > 8 || math.IsNaN(*scale) {
			return cli.Exit(2, "请提供 --board-id、--out 和有效倍率（大于 0 且不超过 8）")
		}
		project, err := modao.LoadProtoEditorProject(runCtx, config, *shareURL)
		if err != nil {
			return err
		}
		result, err := project.ExportPNG(runCtx, modao.SliceOptions{
			Board:  modao.Target{ID: *boardID},
			Out:    *out,
			Format: "png",
			Scale:  *scale,
			GoOnly: true,
		})
		if err != nil {
			return err
		}
		return writeEnvelope(app, "slice", struct {
			modao.SliceResult
			Warnings []string `json:"warnings"`
		}{result, []string{"原型纯 Go 静态预览，动态组件、交互状态和部分矢量字体效果可能缺失；如需编辑器原样渲染可加 --browser。"}})
	}
	if input.resolve(*shareURL) {
		if err := input.validate(set, *shareURL, "board-id", "layer-id", "scale", "out", "format", "go-only", "reuse-offline"); err != nil {
			return err
		}
		if *reuseOffline && input.prototype {
			return cli.Exit(2, "原型不支持 --reuse-offline")
		}
		input.noCache, input.reuse = *noCache, *reuseOffline
		if !seen["format"] {
			*format = "png"
		}
		config, err := loadConfig(*configPath)
		if err != nil {
			return err
		}
		runCtx, cancel := context.WithTimeout(ctx, *timeout)
		defer cancel()
		return input.export(runCtx, app, config, modao.SliceOptions{Board: modao.Target{ID: *boardID}, LayerID: *layerID, Out: *out, Format: *format, Scale: *scale, GoOnly: true})
	}
	if *nativeOnly && (*browserMode || seen["headed"]) {
		return cli.Exit(2, "--native-only 与 --browser、--headed 互斥")
	}
	if err := applySlicePreset(*preset, format, scale, headed, timeout, retries, seen); err != nil {
		return err
	}
	if *goOnly {
		if *nativeOnly || *browserMode || *headed && seen["headed"] {
			return cli.Exit(2, "--go-only 与 --native-only、--browser、--headed 互斥")
		}
		if !seen["format"] {
			*format = "png"
		}
	}
	*goOnly = !*nativeOnly && !*browserMode && !(seen["headed"] && *headed)
	applyNativePngDefaults(*format, *scale, headed, timeout, retries, seen)
	if *reuseOffline && (!*offline || *format != "png" || *browserMode || seen["headed"]) {
		return cli.Exit(2, "--reuse-offline 需要 --offline 和 PNG 格式，不能指定 --browser 或 --headed")
	}
	if *retries < 0 || *retries > 3 {
		return cli.Exit(2, "--retries 必须在 0 到 3 之间")
	}
	if math.IsNaN(*scale) || math.IsInf(*scale, 0) || *scale <= 0 {
		return cli.Exit(2, "--scale 必须是有限正数")
	}
	if *format != "svg" && *format != "png" {
		return cli.Exit(2, "--format 只能是 svg 或 png")
	}
	if strings.TrimSpace(*layerSize) != "" {
		if _, _, err := modao.ParseSliceLayerSize(*layerSize); err != nil {
			return cli.Exit(2, "--layer-size 无效：%w", err)
		}
	}
	if *timeout <= 0 {
		return cli.Exit(2, "--timeout 必须大于 0")
	}
	var manifest *modao.Manifest
	if strings.TrimSpace(*manifestPath) != "" {
		loaded, err := modao.LoadManifest(*manifestPath)
		if err != nil {
			return cli.Exit(2, "manifest 无效：%w", err)
		}
		manifest = &loaded
	}
	if manifest == nil && !seen["url"] && strings.TrimSpace(*boardID) == "" {
		*shareURL = os.Getenv("MODAO_SHARE_URL")
	}
	resolved, err := resolveSliceTargetWithCLI(
		manifest, *boardID, *name, *size, *layerID, *page, *shareURL,
		normalizeExpandPath(expandPath), *expandID, seen,
	)
	if err != nil {
		return cli.Exit(2, "%w", err)
	}
	if !seen["layer-id"] && resolved.LayerID != resolved.Board.ID {
		fmt.Fprintf(app.Stderr, "[slice] 未显式传 --layer-id，自动采用 --url 中的目标图层 %s\n", resolved.LayerID)
	}
	if *format == "png" {
		measured := strings.TrimSpace(*layerSize)
		if resolved.LayerID == resolved.Board.ID && (measured == "" || !*goOnly && !*nativeOnly) {
			measured = ""
			if seen["size"] || manifest != nil {
				measured = resolved.Board.KnownSize()
			}
		}
		if err := modao.CheckDeclaredPNGSize(measured, *scale); err != nil {
			return cli.Exit(2, "%w", err)
		}
	}
	config, err := loadConfig(*configPath)
	if err != nil {
		return err
	}
	if err := applyShareURLOverride(&config, choose(resolved.ShareURL, os.Getenv("MODAO_SHARE_URL"))); err != nil {
		return err
	}
	config.Browser.ShareURL = ensureSliceShareURLItemID(config.Browser.ShareURL, resolved.Board.ID)
	// 只有声明了当前 Go 渲染器能力的守护进程才能处理默认请求。
	sliceOpts := modao.SliceOptions{
		GoOnly: *goOnly, GPUOnly: *nativeOnly,
		Board: resolved.Board, Page: resolved.Page,
		LayerID: resolved.LayerID, LayerSize: *layerSize, Format: *format, Scale: *scale, Out: *out,
		DiagnosticsDir: strings.TrimSpace(*diagnostics),
	}
	if *reuseOffline {
		renderCtx, cancel := context.WithTimeout(ctx, *timeout)
		defer cancel()
		result, err := modao.ExportOfflineReplayPNG(renderCtx, config, config.Browser.ShareURL, sliceOpts, *noCache, app.Stderr)
		if err != nil {
			return err
		}
		return writeEnvelope(app, "slice", result)
	}
	if !*nativeOnly && !seen["headed"] && !*noDaemon {
		if daemon := modao.DiscoverDaemon(ctx, config); daemon != nil && (!*goOnly || daemon.GoRenderer == modao.GoPNGRenderer) {
			fmt.Fprintf(app.Stderr, "[daemon] 命中常驻守护进程 %s\n", daemon.BaseURL)
			dCtx, dCancel := context.WithTimeout(ctx, *timeout)
			dResp, dErr := daemon.Slice(dCtx, modao.DaemonSliceRequest{
				ShareURL: config.Browser.ShareURL,
				Options:  sliceOpts,
				Browser:  *browserMode,
				Offline:  *offline,
				NoCache:  *noCache,
			})
			dCancel()
			if dErr == nil {
				if dResp.Error != "" {
					return cli.Exit(1, "切图失败：%s", dResp.Error)
				}
				return writeEnvelope(app, "slice", dResp.Result)
			}
			fmt.Fprintf(app.Stderr, "[daemon] 切图调用失败，回退直连：%v\n", dErr)
		}
	}
	// Fast path 1.5: Version-pinned slice disk cache (<5ms on unchanged revision, SHA-256 verified).
	cache := modao.OpenDocCache(config)
	var revPtr *modao.DocumentRevision
	if !*nativeOnly && !*noCache && !*offline && !seen["headed"] && !*browserMode {
		started := time.Now()
		if rev, revErr := modao.CheckDocumentRevision(ctx, config, nil, config.Browser.ShareURL); revErr == nil && rev.Cacheable() {
			revPtr = &rev
			if result, ok := cache.RestoreSlice(rev, sliceOpts); ok {
				fmt.Fprintf(app.Stderr, "[cache] 命中切图版本缓存（object_point=%s, %dms）\n", rev.ObjectPoint, time.Since(started).Milliseconds())
				return writeEnvelope(app, "slice", result)
			}
		}
	}
	// 支持的 PNG 直接用 Go 渲染，按需加载 GPU 引擎。
	if *nativeOnly || *goOnly {
		nCtx, nCancel := context.WithTimeout(ctx, *timeout)
		nRes, nErr := modao.ExportSliceZeroBrowserWithRev(nCtx, config, nil, config.Browser.ShareURL, sliceOpts, revPtr, *offline, *noCache, app.Stderr)
		nCancel()
		if nErr == nil {
			if revPtr != nil && revPtr.Cacheable() {
				_ = cache.RecordSlice(*revPtr, nRes)
			}
			return writeEnvelope(app, "slice", nRes)
		}
		return nErr
	}
	profileTag := strings.TrimSpace(*tag)
	if profileTag == "" {
		profileTag = "slice"
	}
	diagnosticsBase := strings.TrimSpace(*diagnostics)
	attempts := *retries + 1
	for attempt := 1; attempt <= attempts; attempt++ {
		attemptCtx, cancel := context.WithTimeout(ctx, *timeout)
		diagnosticsDir := diagnosticsForAttempt(diagnosticsBase, attempt, attempts)
		if *preset == "hd" && !seen["diagnostics"] {
			diagnosticsDir, err = createSliceDiagnosticsDir(config.Paths.OutRoot, resolved.Board.Name, resolved.Board.ID, *out, *format, *scale)
			if err != nil {
				cancel()
				return err
			}
		}
		result, exportErr := executeSliceAttempt(attemptCtx, config, modao.SliceOptions{
			Board: resolved.Board, Page: resolved.Page,
			LayerID: resolved.LayerID, LayerSize: *layerSize, Format: *format, Scale: *scale, Out: *out,
			DiagnosticsDir: diagnosticsDir,
		}, *headed, profileTag)
		cancel()
		if exportErr == nil {
			if diagnosticsDir != "" {
				fmt.Fprintf(app.Stderr, "[diagnostics] %s\n", diagnosticsDir)
			}
			return writeEnvelope(app, "slice", result)
		}
		if diagnosticsDir != "" {
			fmt.Fprintf(app.Stderr, "[diagnostics attempt %d] %s\n", attempt, diagnosticsDir)
		}
		if shouldRetrySlice(exportErr, attempt, attempts, ctx.Err()) {
			fmt.Fprintf(app.Stderr, "[retry] 墨刀未产生下载文件，追加第 %d 次尝试\n", attempt+1)
			continue
		}
		if diagnosticsDir != "" {
			return fmt.Errorf("切图失败（诊断：%s）：%w", diagnosticsDir, exportErr)
		}
		return exportErr
	}
	return fmt.Errorf("切图重试结束但没有返回结果")
}

type sliceTargetResolution struct {
	Board    modao.Target
	LayerID  string
	Page     string
	ShareURL string
}

// 画板链接可直接导出；指定所属画板后，链接中的节点表示目标图层。
func sliceIDs(shareURL, board, layer string, layerExplicit bool) (string, string) {
	node := extractURLNodeID(shareURL)
	board = choose(strings.TrimSpace(board), node)
	if layerExplicit {
		return board, choose(strings.TrimSpace(layer), board)
	}
	return board, choose(strings.TrimSpace(layer), node, board)
}

func resolveSliceTargetWithCLI(
	manifest *modao.Manifest,
	boardID, boardName, size, layerID, page, cliShareURL string,
	cliExpandPath []string,
	cliExpandID string,
	seen map[string]bool,
) (sliceTargetResolution, error) {
	boardID, resolvedLayer := sliceIDs(cliShareURL, boardID, layerID, seen["layer-id"])
	if boardID == "" {
		return sliceTargetResolution{}, errors.New("请提供 --board-id 或带 item-id / node-id 的墨刀画板链接")
	}
	var target *modao.Target
	if manifest != nil {
		for index := range manifest.Targets {
			if manifest.Targets[index].ID == boardID {
				target = &manifest.Targets[index]
				break
			}
		}
		if target == nil {
			return sliceTargetResolution{}, fmt.Errorf("manifest 中没有画板 %s", boardID)
		}
	}
	name := strings.TrimSpace(boardName)
	if !seen["board"] && target != nil {
		name = target.Name
	}
	if name == "" {
		name = boardID
	}
	resolvedSize := strings.TrimSpace(size)
	if !seen["size"] && target != nil {
		resolvedSize = target.KnownSize()
	}
	if resolvedSize == "" && resolvedLayer == boardID {
		return sliceTargetResolution{}, errors.New("整板切图必须提供 --size，或通过 --manifest 命中画板尺寸")
	}
	if resolvedSize != "" {
		if _, _, err := modao.ParseSize(resolvedSize); err != nil {
			return sliceTargetResolution{}, fmt.Errorf("size 无效：%w", err)
		}
	}
	resolvedPage := strings.TrimSpace(page)
	if !seen["page"] {
		if target != nil && target.Page != "" {
			resolvedPage = target.Page
		} else if manifest != nil {
			resolvedPage = manifest.Page
		}
	}
	expandPath := []string(nil)
	expandID := ""
	shareURL := ""
	if target != nil {
		expandPath = append(expandPath, target.ExpandPath...)
		expandID = target.ExpandID
	}
	if manifest != nil {
		if len(expandPath) == 0 {
			expandPath = append(expandPath, manifest.ExpandPath...)
		}
		if expandID == "" {
			expandID = manifest.ExpandID
		}
		shareURL = manifest.ShareURL
	}
	if seen["expand-path"] || len(cliExpandPath) > 0 {
		expandPath = append([]string(nil), cliExpandPath...)
	}
	if seen["expand-id"] || strings.TrimSpace(cliExpandID) != "" {
		expandID = strings.TrimSpace(cliExpandID)
	}
	if seen["url"] || strings.TrimSpace(cliShareURL) != "" {
		shareURL = strings.TrimSpace(cliShareURL)
	}
	probeManifest := modao.Manifest{
		ExpandPath: expandPath,
		ExpandID:   expandID,
		Targets:    []modao.Target{{Name: name, ID: boardID, Size: choose(resolvedSize, "1440x900")}},
	}
	if err := probeManifest.Validate(); err != nil {
		return sliceTargetResolution{}, err
	}
	return sliceTargetResolution{
		Board: modao.Target{
			Name: name, ID: boardID, Size: resolvedSize, Page: resolvedPage,
			ExpandPath: probeManifest.ExpandPath, ExpandID: probeManifest.ExpandID,
		},
		LayerID:  resolvedLayer,
		Page:     resolvedPage,
		ShareURL: shareURL,
	}, nil
}

func executeSliceAttempt(ctx context.Context, config modao.Config, options modao.SliceOptions, headed bool, tag string) (modao.SliceResult, error) {
	var hashes []string
	if docRes, zbErr := modao.FetchDocumentZeroBrowser(ctx, config, nil, config.Browser.ShareURL, modao.ZeroBrowserDocOptions{Offline: true}); zbErr == nil && docRes != nil && docRes.Doc != nil {
		hashes = modao.CollectSubtreeImageHashes(docRes.Doc, options.LayerID)
		if len(hashes) == 0 && options.Board.ID != "" {
			hashes = modao.CollectSubtreeImageHashes(docRes.Doc, options.Board.ID)
		}
	}
	automation, err := modao.Open(ctx, config, nil, modao.OpenOptions{Tag: tag, Headless: !headed})
	if err != nil {
		return modao.SliceResult{}, err
	}
	defer automation.Close()
	if len(hashes) > 0 {
		automation.SetBoardImageHashes(options.LayerID, hashes)
	}
	return automation.ExportSlice(ctx, options)
}

// ensureSliceShareURLItemID attaches item-id=<boardID> to the slice navigation
// URL when no item-id is present, so Modao pre-focuses the target board in the
// WebGL viewport and renders its export thumbnail immediately.
func ensureSliceShareURLItemID(rawURL, boardID string) string {
	rawURL = strings.TrimSpace(rawURL)
	boardID = strings.TrimSpace(boardID)
	if rawURL == "" || boardID == "" {
		return rawURL
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	query := parsed.Query()
	if strings.TrimSpace(query.Get("item-id")) != "" {
		return rawURL
	}
	query.Set("item-id", boardID)
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

func diagnosticsForAttempt(base string, attempt, attempts int) string {
	if base == "" {
		return ""
	}
	if attempts <= 1 {
		return base
	}
	return filepath.Join(base, fmt.Sprintf("attempt-%02d", attempt))
}

func shouldRetrySlice(exportErr error, attempt, attempts int, parentErr error) bool {
	return parentErr == nil && attempt < attempts && errors.Is(exportErr, modao.ErrSliceDownloadMissing)
}

func applySlicePreset(preset string, format *string, scale *float64, headed *bool, timeout *time.Duration, retries *int, seen map[string]bool) error {
	if preset == "" {
		return nil
	}
	if preset != "hd" {
		return cli.Exit(2, "--preset 只支持 hd")
	}
	if !seen["format"] {
		*format = "png"
	}
	if !seen["scale"] {
		*scale = 3
	}
	if !seen["headed"] {
		*headed = true
	}
	if !seen["timeout"] {
		*timeout = 3 * time.Minute
	}
	if !seen["retries"] {
		*retries = 1
	}
	return nil
}

func applyNativePngDefaults(format string, scale float64, headed *bool, timeout *time.Duration, retries *int, seen map[string]bool) {
	if format != "png" || scale <= 1 {
		return
	}
	if !seen["headed"] {
		*headed = true
	}
	if !seen["retries"] {
		*retries = 1
	}
	if !seen["timeout"] {
		*timeout = 3 * time.Minute
	}
}

func createSliceDiagnosticsDir(outRoot, boardName, boardID, out, format string, scale float64) (string, error) {
	if err := os.MkdirAll(outRoot, 0o700); err != nil {
		return "", fmt.Errorf("创建切图输出根目录失败：%w", err)
	}
	parent, err := securefs.ResolveWithin(outRoot, "slices")
	if err != nil {
		return "", fmt.Errorf("切图诊断目录逃逸或被符号链接替换：%w", err)
	}
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", fmt.Errorf("创建切图诊断根目录失败：%w", err)
	}
	base := fmt.Sprintf("%s--%s-%s-%gx", boardName, strings.ReplaceAll(boardID, ":", "_"), format, scale)
	if strings.TrimSpace(out) != "" {
		base = strings.TrimSuffix(filepath.Base(out), filepath.Ext(out))
	}
	dir, err := os.MkdirTemp(parent, modao.SafeName(base)+"-diagnostics-")
	if err != nil {
		return "", fmt.Errorf("创建本次切图诊断目录失败：%w", err)
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("切图诊断目录不是安全的普通目录：%s", dir)
	}
	return dir, nil
}
