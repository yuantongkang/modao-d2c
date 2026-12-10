package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/cli"
	"github.com/yuantongkang/modao-d2c/internal/modao"
	"github.com/yuantongkang/modao-d2c/internal/report"
	"github.com/yuantongkang/modao-d2c/internal/version"
)

type d2cCommandOptions struct {
	configPath  string
	shareURL    string
	boardID     string
	name        string
	size        string
	viewport    string
	outRoot     string
	packDir     string
	page        string
	expandID    string
	expandPath  expandPathFlag
	skipScreens bool
	serial      bool
	resume      bool
	headed      bool
	browserMode bool
	noCache     bool
	offline     bool
	lang        string
	tag         string
	timeout     time.Duration
}

func parseD2COptions(args []string, stderr io.Writer) (d2cCommandOptions, error) {
	set := cli.NewFlagSet("modao-d2c d2c", stderr)
	options := d2cCommandOptions{}
	set.StringVar(&options.configPath, "config", "", "可选 YAML 配置路径；日常直接用 --url")
	set.StringVar(&options.shareURL, "url", "", "墨刀分享链接；直接覆盖，无需配置文件")
	set.StringVar(&options.boardID, "board-id", "", "画板 node id（可从 --url item-id 自动提取）")
	set.StringVar(&options.name, "name", "", "画板名；省略时默认用 --board-id")
	set.StringVar(&options.size, "size", "auto", "画板真实尺寸 WxH 或 auto（默认由 D2C 自动读取真实尺寸）")
	set.StringVar(&options.viewport, "viewport", "", "视口")
	set.StringVar(&options.outRoot, "out", "", "输出根目录")
	set.StringVar(&options.packDir, "pack-dir", "", "显式 pack 目录")
	set.StringVar(&options.page, "page", "", "精确页面名称；显式值优先于 MODAO_PAGE")
	set.BoolVar(&options.skipScreens, "skip-screens", false, "仅采集 D2C JSX/CSS，跳过截图阶段")
	set.BoolVar(&options.serial, "serial", true, "低内存串行模式")
	set.BoolVar(&options.resume, "resume", false, "断点续采")
	set.BoolVar(&options.headed, "headed", false, "显示 Chrome")
	set.BoolVar(&options.browserMode, "browser", false, "强制使用 Chrome 采集 D2C（跳过零浏览器协议）")
	set.BoolVar(&options.noCache, "no-cache", false, "跳过文档缓存强制重新同步")
	set.BoolVar(&options.offline, "offline", false, "仅使用本地 Kiwi 缓存（需配合在线 dsl2code）")
	set.StringVar(&options.lang, "lang", "react", "D2C 目标语言：react | vue | html")
	set.StringVar(&options.tag, "tag", "d2c", "Chrome profile 标签")
	set.StringVar(&options.expandID, "expand-id", "", "需展开的单个父图层 id")
	set.Var(&options.expandPath, "expand-path", "按顺序展开的父图层 node id；可重复")
	set.DurationVar(&options.timeout, "timeout", 0, "单画板采集超时，例如 90s；至少为整秒")
	if err := set.Parse(args); err != nil {
		return d2cCommandOptions{}, err
	}
	if err := cli.RejectArgs(set); err != nil {
		return d2cCommandOptions{}, err
	}
	seen := make(map[string]bool)
	set.Visit(func(value *flag.Flag) { seen[value.Name] = true })
	if seen["timeout"] && (options.timeout < time.Second || options.timeout%time.Second != 0) {
		return d2cCommandOptions{}, cli.Exit(2, "--timeout 必须是至少 1s 的整秒时长")
	}
	return options, nil
}

func d2cTimeoutSeconds(timeout time.Duration) int {
	if timeout <= 0 {
		return 0
	}
	return int(timeout / time.Second)
}

func buildD2CManifest(options d2cCommandOptions, viewport string) modao.Manifest {
	timeoutSeconds := d2cTimeoutSeconds(options.timeout)
	targetName := strings.TrimSpace(options.name)
	if targetName == "" {
		targetName = strings.TrimSpace(options.boardID)
	}
	targetSize := strings.TrimSpace(options.size)
	if targetSize == "" {
		targetSize = "auto"
	}
	expanded := normalizeExpandPath(options.expandPath)
	manifest := modao.Manifest{
		SchemaVersion: version.SchemaVersion,
		Viewport:      viewport,
		ShareURL:      strings.TrimSpace(options.shareURL),
		Page:          options.page,
		ExpandPath:    expanded,
		ExpandID:      options.expandID,
		Targets: []modao.Target{{
			Name: targetName, ID: options.boardID, Size: targetSize,
			ExpandPath: append([]string(nil), expanded...), ExpandID: options.expandID,
		}},
		Options: modao.CaptureOptions{
			Workers: 1, Serial: options.serial, Resume: options.resume,
			SkipScreens: options.skipScreens, TimeoutSeconds: timeoutSeconds,
		},
	}
	return captureEnvironment(manifest)
}

func buildD2CPackOptions(options d2cCommandOptions, viewport string, log io.Writer) modao.PackOptions {
	tag := strings.TrimSpace(options.tag)
	if tag == "" {
		tag = "d2c"
	}
	return modao.PackOptions{
		OutRoot: options.outRoot, PackDir: options.packDir, Resume: options.resume,
		Serial: options.serial, SkipScreens: options.skipScreens, Workers: 1, Headless: !options.headed,
		Tag: tag, Viewport: viewport, TimeoutSeconds: d2cTimeoutSeconds(options.timeout), Log: log,
		ZeroBrowserD2C: !options.headed && !options.browserMode,
		Language:       strings.TrimSpace(options.lang),
		NoCache:        options.noCache,
		Offline:        options.offline,
	}
}

func runD2C(ctx context.Context, app *cli.App, args []string) error {
	options, err := parseD2COptions(args, app.Stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	chosenURL := choose(options.shareURL, os.Getenv("MODAO_SHARE_URL"))
	if strings.TrimSpace(options.boardID) == "" {
		options.boardID = extractURLNodeID(chosenURL)
	}
	if strings.TrimSpace(options.boardID) == "" {
		return cli.Exit(2, "必须提供 --board-id（或 --url 中的 item-id）")
	}
	config, err := loadConfig(options.configPath)
	if err != nil {
		return err
	}
	if err := applyShareURLOverride(&config, chosenURL); err != nil {
		return err
	}
	if options.viewport == "" {
		options.viewport = config.Browser.Viewport
	}
	manifest := buildD2CManifest(options, options.viewport)
	if err := manifest.Validate(); err != nil {
		return err
	}
	summary, err := modao.CapturePack(
		ctx,
		config,
		manifest,
		buildD2CPackOptions(options, options.viewport, app.Stderr),
	)
	if err != nil {
		_ = writeEnvelope(app, "d2c", summary)
		return cli.Exit(1, "采集失败：%w", err)
	}
	return writeEnvelope(app, "d2c", summary)
}

func runHistory(ctx context.Context, app *cli.App, args []string) error {
	set := cli.NewFlagSet("modao-d2c history", app.Stderr)
	configPath := set.String("config", "", "可选 YAML 配置路径；日常直接用 --url")
	shareURL := set.String("url", "", "墨刀分享链接；直接覆盖，无需配置文件")
	page := set.String("page", "", "精确页面名称")
	boardID := set.String("board-id", "", "画板 node id（零浏览器列表模式可省略，或从 --url item-id 自动提取）")
	name := set.String("board", "", "画板名；省略时使用 --board-id")
	size := set.String("size", "auto", "画板尺寸")
	expandID := set.String("expand-id", "", "需展开的单个父图层 id")
	var expandPath expandPathFlag
	set.Var(&expandPath, "expand-path", "按顺序展开的父图层 node id；可重复")
	versionFlag := set.String("version", "", "历史版本匹配文本（支持 latest、prev、#N、版本 ID、版本名或时间子串）")
	out := set.String("out", "", "输出目录")
	code := set.Bool("code", false, "导出指定历史版本的 D2C 代码（零浏览器默认直调官方 dsl2code）")
	lang := set.String("lang", "react", "零浏览器历史代码目标语言：react | vue | html")
	limit := set.Int("limit", 30, "零浏览器版本列表最多返回条数（0 表示全部）")
	browserMode := set.Bool("browser", false, "强制使用 Chrome 浏览器面板（需要版本预览截图时使用）")
	tag := set.String("tag", "history", "Chrome profile 标签")
	headed := set.Bool("headed", false, "显示 Chrome")
	timeout := set.Duration("timeout", 5*time.Minute, "操作超时")
	if err := set.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if err := cli.RejectArgs(set); err != nil {
		return err
	}
	config, err := loadConfig(*configPath)
	if err != nil {
		return err
	}
	chosenURL := choose(*shareURL, os.Getenv("MODAO_SHARE_URL"))
	if err := applyShareURLOverride(&config, chosenURL); err != nil {
		return err
	}
	resolvedBoardID := strings.TrimSpace(*boardID)
	if resolvedBoardID == "" {
		resolvedBoardID = extractURLNodeID(config.Browser.ShareURL)
	}
	runCtx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	// Zero-browser default path (~300ms list, ~800ms cold / <50ms cached version snapshot!).
	if !*headed && !*browserMode {
		started := time.Now()
		listRes, listErr := modao.ListVersionsZeroBrowser(runCtx, config, nil, config.Browser.ShareURL, modao.ZeroBrowserHistoryOptions{})
		if listErr != nil {
			return cli.Exit(3, "零浏览器历史版本查询失败：%w", listErr)
		}
		if strings.TrimSpace(*versionFlag) == "" {
			versions := listRes.Versions
			if *limit > 0 && len(versions) > *limit {
				versions = versions[:*limit]
			}
			payload := map[string]any{
				"shareUrl":    listRes.ShareURL,
				"fileKey":     listRes.FileKey,
				"total":       listRes.Total,
				"shown":       len(versions),
				"versions":    versions,
				"zeroBrowser": true,
				"durationMs":  time.Since(started).Milliseconds(),
			}
			if strings.TrimSpace(*out) != "" {
				_ = os.MkdirAll(*out, 0o755)
				_ = report.WriteJSON(filepath.Join(*out, "history-versions.json"), payload)
			}
			return writeEnvelope(app, "history", payload)
		}

		matched, mErr := modao.MatchZeroBrowserVersion(listRes.Versions, *versionFlag)
		if mErr != nil {
			return cli.Exit(4, "匹配历史版本失败：%w", mErr)
		}
		verDoc, cacheHit, fetchMS, fErr := modao.FetchVersionDocZeroBrowser(runCtx, config, nil, config.Browser.ShareURL, matched, modao.ZeroBrowserHistoryOptions{})
		if fErr != nil {
			return cli.Exit(4, "拉取历史版本 %s 内容失败：%w", matched.ID, fErr)
		}
		if resolvedBoardID == "" {
			return writeEnvelope(app, "history", map[string]any{
				"version":     matched,
				"pages":       modao.ListPagesFromKiwiDoc(verDoc),
				"nodeCount":   len(verDoc.Nodes),
				"cacheHit":    cacheHit,
				"fetchMs":     fetchMS,
				"zeroBrowser": true,
				"durationMs":  time.Since(started).Milliseconds(),
			})
		}
		dslRes, dslErr := modao.KiwiToDSL(verDoc, resolvedBoardID)
		if dslErr != nil {
			return cli.Exit(4, "历史版本 %s 解析画板 %s 失败：%w", matched.ID, resolvedBoardID, dslErr)
		}
		boardName := strings.TrimSpace(*name)
		if boardName == "" {
			boardName = dslRes.BoardName
		}
		if boardName == "" {
			boardName = resolvedBoardID
		}
		targetSize := modao.AutoSize
		if dslRes.Width > 0 && dslRes.Height > 0 {
			targetSize = fmt.Sprintf("%dx%d", dslRes.Width, dslRes.Height)
		}
		target := modao.Target{
			Name: boardName, ID: resolvedBoardID, Size: targetSize,
			Page: dslRes.PageName, ExpandPath: dslRes.ExpandPath,
		}
		outDir := strings.TrimSpace(*out)
		if outDir == "" {
			outDir = filepath.Join(config.Paths.OutRoot, "history", target.DirName(), "ver-"+modao.SafeName(matched.ID))
		}
		var spec *modao.DesignSpec
		var jsxBytes, cssBytes int
		if *code {
			capRes, cErr := modao.CallDSL2CodeZeroBrowser(runCtx, config, nil, config.Browser.ShareURL, resolvedBoardID, dslRes, modao.ZeroBrowserD2COptions{
				Language: strings.TrimSpace(*lang),
			})
			if cErr != nil {
				return cli.Exit(4, "历史版本 %s dsl2code 失败：%w", matched.ID, cErr)
			}
			if err := modao.SaveCaptureDirectory(outDir, target, capRes); err != nil {
				return err
			}
			jsxBytes = capRes.Package.JSXBytes
			cssBytes = capRes.Package.CSSBytes
			spec, _ = modao.BuildDesignSpec(dslRes.DSLBytes)
		} else {
			var sErr error
			spec, sErr = modao.SaveDesignSpecDirectory(outDir, dslRes.DSLBytes)
			if sErr != nil {
				return sErr
			}
		}
		_ = report.WriteJSON(filepath.Join(outDir, "history-version.json"), map[string]any{
			"version": matched, "boardId": resolvedBoardID, "boardName": boardName,
			"page": dslRes.PageName, "expandPath": dslRes.ExpandPath,
			"width": dslRes.Width, "height": dslRes.Height, "jsxBytes": jsxBytes, "cssBytes": cssBytes,
		})
		return writeEnvelope(app, "history", map[string]any{
			"version":     matched,
			"boardId":     resolvedBoardID,
			"boardName":   boardName,
			"page":        dslRes.PageName,
			"expandPath":  dslRes.ExpandPath,
			"outDir":      outDir,
			"spec":        spec,
			"jsxBytes":    jsxBytes,
			"cssBytes":    cssBytes,
			"cacheHit":    cacheHit,
			"zeroBrowser": true,
			"durationMs":  time.Since(started).Milliseconds(),
		})
	}

	// Browser fallback path (--browser or --headed).
	if resolvedBoardID == "" {
		return cli.Exit(2, "浏览器历史模式必须提供 --board-id")
	}
	boardName := strings.TrimSpace(*name)
	if boardName == "" {
		boardName = resolvedBoardID
	}
	target := modao.Target{
		Name: boardName, ID: resolvedBoardID, Size: *size, Page: strings.TrimSpace(*page),
		ExpandPath: normalizeExpandPath(expandPath), ExpandID: strings.TrimSpace(*expandID),
	}
	manifest := modao.Manifest{Viewport: config.Browser.Viewport, Targets: []modao.Target{target}}
	if err := manifest.Validate(); err != nil {
		return err
	}
	target = manifest.Targets[0]
	outDir := *out
	if outDir == "" {
		outDir = filepath.Join(config.Paths.OutRoot, "history", target.DirName())
	}
	profileTag := strings.TrimSpace(*tag)
	if profileTag == "" {
		profileTag = "history"
	}
	automation, err := modao.Open(runCtx, config, nil, modao.OpenOptions{Tag: profileTag, Headless: !*headed})
	if err != nil {
		return err
	}
	defer automation.Close()
	if target.Page != "" {
		if err := automation.SelectPage(runCtx, target.Page); err != nil {
			return cli.Exit(3, "选择页面 %q 失败：%w", target.Page, err)
		}
	}
	history, err := automation.HistoryList(runCtx, target, outDir)
	if err != nil {
		return cli.Exit(3, "历史面板不可用：%w", err)
	}
	if *versionFlag == "" {
		return writeEnvelope(app, "history", history)
	}
	previewPath := filepath.Join(outDir, "version-"+modao.SafeName(*versionFlag)+".png")
	preview, err := automation.HistoryVersionPreview(runCtx, *versionFlag, previewPath)
	if err != nil {
		return cli.Exit(4, "历史版本预览失败：%w", err)
	}
	preview.Board = history.Board
	preview.Versions = history.Versions
	preview.Panel = history.Panel
	if err := report.WriteJSON(filepath.Join(outDir, "history-version.json"), preview); err != nil {
		return err
	}
	if !*code {
		return writeEnvelope(app, "history", preview)
	}
	pkg, err := automation.HistoryCode(runCtx, target, *versionFlag, time.Duration(config.Capture.TimeoutSeconds)*time.Second)
	if err != nil {
		if errors.Is(err, modao.ErrEvidenceInsufficient) {
			return cli.Exit(4, "%s；仅保留列表与预览截图", err)
		}
		return err
	}
	versionDir := filepath.Join(outDir, "code-"+modao.SafeName(*versionFlag))
	if err := os.MkdirAll(versionDir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(versionDir, "raw.txt"), []byte(pkg.JSX), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(versionDir, "raw.css"), []byte(pkg.CSS), 0o644); err != nil {
		return err
	}
	meta := modao.NewCaptureMeta(target, pkg, time.Now().UTC().Format(time.RFC3339Nano))
	if err := report.WriteJSON(filepath.Join(versionDir, "meta.json"), meta); err != nil {
		return err
	}
	return writeEnvelope(app, "history", map[string]any{
		"preview": preview, "code": versionDir, "meta": meta,
	})
}
