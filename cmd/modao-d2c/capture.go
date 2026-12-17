package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/cli"
	"github.com/yuantongkang/modao-d2c/internal/modao"
)

func runCapture(ctx context.Context, app *cli.App, args []string) error {
	set := cli.NewFlagSet("modao-d2c capture", app.Stderr)
	configPath := set.String("config", "", "可选 YAML 配置路径；日常直接用 --url")
	shareURL := set.String("url", "", "墨刀分享链接；直接覆盖，无需配置文件")
	manifestPath := set.String("manifest", "", "可选 YAML/JSON manifest；单板采集直接传 --board-id 即可")
	page := set.String("page", "", "精确页面名称；纯 CLI 或覆盖 manifest 顶层 page")
	boardID := set.String("board-id", "", "目标画板 node id；提供时纯 CLI 运行，无需 --manifest")
	name := set.String("name", "", "画板名称；纯 CLI 下省略时默认用 --board-id")
	size := set.String("size", "auto", "画板逻辑尺寸 WxH 或 auto（默认由 D2C 自动读取真实尺寸）")
	expandID := set.String("expand-id", "", "单个需展开的父图层 node id")
	var expandPath expandPathFlag
	set.Var(&expandPath, "expand-path", "按顺序展开的父图层 node id；可重复")
	skipScreens := set.Bool("skip-screens", false, "仅采集 D2C JSX/CSS，跳过截图阶段")
	outRoot := set.String("out", "", "输出根目录")
	packDir := set.String("pack-dir", "", "显式 pack 目录")
	resume := set.Bool("resume", false, "复用已完整且绑定一致的结果")
	workers := set.Int("workers", 0, "worker 数（1-4）")
	serial := set.Bool("serial", false, "低内存串行模式")
	headed := set.Bool("headed", false, "显示 Chrome 窗口")
	tag := set.String("tag", "capture", "profile 标签")
	viewport := set.String("viewport", "", "覆盖 viewport")
	dryRun := set.Bool("dry-run", false, "只校验参数/manifest")
	noCache := set.Bool("no-cache", false, "跳过文档版本指针本地缓存，强制重新采稿")
	noDaemon := set.Bool("no-daemon", false, "跳过运行中的热守护进程")
	expandSection := set.Bool("expand-section", false, "命中多画板 Section 时自动展开为子画板队列逐个采集")
	lang := set.String("lang", "react", "零浏览器 D2C 目标语言：react | vue | html")
	offline := set.Bool("offline", false, "跳过远程文档拉取，仅用本地 Kiwi 缓存")
	browserMode := set.Bool("browser", false, "强制使用 Chrome 采集（禁用零浏览器原生加速）")
	nativeOnly := set.Bool("native-only", false, "直连零浏览器原生引擎，不复用旧截图或回退 Chrome")
	goOnly := set.Bool("go-only", false, "仅用纯 Go 生成画板截图，代码仍由墨刀接口生成")
	timeout := set.Duration("timeout", 0, "覆盖单画板采集超时，例如 7m")
	if err := set.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return cli.Exit(2, "参数无效：%w", err)
	}
	if err := cli.RejectArgs(set); err != nil {
		return err
	}
	seen := make(map[string]bool)
	set.Visit(func(value *flag.Flag) { seen[value.Name] = true })
	if *goOnly && (*nativeOnly || *browserMode || *headed || *resume || *skipScreens) {
		return cli.Exit(2, "--go-only 与 --native-only、--browser、--headed、--resume、--skip-screens 互斥")
	}
	if *nativeOnly && (*browserMode || *headed || *resume) {
		return cli.Exit(2, "--native-only 与 --browser、--headed、--resume 互斥")
	}
	*goOnly = !*nativeOnly && !*browserMode && !*headed
	if seen["timeout"] && (*timeout < time.Second || *timeout%time.Second != 0) {
		return cli.Exit(2, "--timeout 必须是至少 1s 的整秒时长")
	}
	if *workers < 0 || *workers > 4 || (seen["workers"] && *workers == 0) {
		return cli.Exit(2, "--workers 必须在 1 到 4")
	}
	hasManifest := strings.TrimSpace(*manifestPath) != ""
	hasBoardID := strings.TrimSpace(*boardID) != ""
	if hasManifest && hasBoardID {
		return cli.Exit(2, "--manifest 与 --board-id 互斥；单板直接用 --board-id，多板用 --manifest")
	}
	if !hasManifest && !hasBoardID {
		if inferredID := extractURLNodeID(*shareURL); inferredID != "" {
			*boardID = inferredID
			hasBoardID = true
		}
	}
	if !hasManifest && !hasBoardID {
		return cli.Exit(2, "缺少 --board-id（纯 CLI 模式）或 --manifest")
	}
	var manifest modao.Manifest
	var err error
	if hasManifest {
		manifest, err = modao.LoadManifest(*manifestPath)
		if err != nil {
			return err
		}
	} else {
		targetName := strings.TrimSpace(*name)
		if targetName == "" {
			targetName = strings.TrimSpace(*boardID)
		}
		targetSize := strings.TrimSpace(*size)
		if !seen["size"] || targetSize == "" {
			targetSize = modao.AutoSize
		}
		manifest = modao.Manifest{
			SchemaVersion: 1,
			Viewport:      strings.TrimSpace(*viewport),
			ShareURL:      strings.TrimSpace(*shareURL),
			Page:          strings.TrimSpace(*page),
			ExpandPath:    normalizeExpandPath(expandPath),
			ExpandID:      strings.TrimSpace(*expandID),
			Targets: []modao.Target{{
				Name:       targetName,
				ID:         strings.TrimSpace(*boardID),
				Size:       targetSize,
				Page:       strings.TrimSpace(*page),
				ExpandPath: normalizeExpandPath(expandPath),
				ExpandID:   strings.TrimSpace(*expandID),
			}},
		}
	}
	manifest = captureEnvironment(manifest)
	set.Visit(func(value *flag.Flag) {
		switch value.Name {
		case "url":
			manifest.ShareURL = strings.TrimSpace(*shareURL)
		case "page":
			manifest.Page = strings.TrimSpace(*page)
			for index := range manifest.Targets {
				manifest.Targets[index].Page = strings.TrimSpace(*page)
			}
		case "expand-id":
			manifest.ExpandID = strings.TrimSpace(*expandID)
			for index := range manifest.Targets {
				manifest.Targets[index].ExpandID = strings.TrimSpace(*expandID)
			}
		case "expand-path":
			normalized := normalizeExpandPath(expandPath)
			manifest.ExpandPath = normalized
			for index := range manifest.Targets {
				manifest.Targets[index].ExpandPath = append([]string(nil), normalized...)
			}
		case "skip-screens":
			manifest.Options.SkipScreens = *skipScreens
		case "resume":
			manifest.Options.Resume = *resume
		case "serial":
			manifest.Options.Serial = *serial
		}
	})
	config, err := loadConfig(*configPath)
	if err != nil {
		return err
	}
	if err := applyShareURLOverride(&config, manifest.ShareURL); err != nil {
		return err
	}
	if (*serial || manifest.Options.Serial) && *workers > 1 {
		return cli.Exit(2, "--serial 与 --workers > 1 冲突")
	}
	manifest, config, options, err := modao.ResolvePackRequest(config, manifest, modao.PackOptions{
		OutRoot: *outRoot, PackDir: *packDir, Resume: *resume,
		Serial: *serial, Workers: *workers, SkipScreens: *skipScreens, Headless: !*headed,
		Tag: *tag, Viewport: *viewport, Log: app.Stderr,
		TimeoutSeconds: int(*timeout / time.Second),
		ZeroBrowserD2C: !*headed && !*browserMode,
		RequireNative:  *nativeOnly,
		GoOnly:         *goOnly,
		Language:       strings.TrimSpace(*lang),
		NoCache:        *noCache,
		Offline:        *offline,
	})
	if err != nil {
		return cli.Exit(2, "%w", err)
	}
	if *dryRun {
		return writeEnvelope(app, "capture", map[string]any{
			"manifest": manifest, "outRoot": options.OutRoot, "packDir": options.PackDir,
			"workers": options.Workers, "resume": options.Resume, "serial": options.Serial,
			"timeoutSeconds": config.Capture.TimeoutSeconds, "skipScreens": options.SkipScreens,
			"noCache": *noCache, "noDaemon": *noDaemon || *nativeOnly || *offline || *headed, "goOnly": *goOnly,
			"expandSection": *expandSection, "lang": options.Language,
			"offline": *offline, "browser": *browserMode,
			"zeroBrowserD2c": options.ZeroBrowserD2C, "nativeOnly": *nativeOnly,
		})
	}

	// Fast path 1: Local warm daemon (3s rev cache + disk cache + RAM KiwiDoc + warm GPU pool).
	if !*nativeOnly && !*offline && !*noDaemon && !*headed {
		if daemon := modao.DiscoverDaemon(ctx, config); daemon != nil && daemon.CurrentKiwiDSL && (!*goOnly || daemon.GoRenderer == modao.GoPNGRenderer) {
			fmt.Fprintf(app.Stderr, "[daemon] 命中常驻守护进程 %s\n", daemon.BaseURL)
			resp, dErr := daemon.Capture(ctx, modao.DaemonCaptureRequest{
				Manifest:       manifest,
				OutRoot:        options.OutRoot,
				PackDir:        options.PackDir,
				Resume:         options.Resume,
				SkipScreens:    options.SkipScreens,
				Viewport:       options.Viewport,
				TimeoutSeconds: options.TimeoutSeconds,
				NoCache:        *noCache,
				ExpandSection:  *expandSection,
				Language:       options.Language,
				Browser:        *browserMode,
			})
			if dErr == nil {
				if resp.Error != "" {
					_ = writeEnvelope(app, "capture", resp.Summary)
					return cli.Exit(1, "采集失败：%s", resp.Error)
				}
				return writeEnvelope(app, "capture", resp.Summary)
			}
			fmt.Fprintf(app.Stderr, "[daemon] 守护进程调用失败，回退直连采集：%v\n", dErr)
		}
	}

	// Fast path 2: Zero-browser version-pinned local cache, reusing PrecheckedRev downstream on miss.
	cache := modao.OpenDocCache(config)
	var revPtr *modao.DocumentRevision
	if !*nativeOnly && !*goOnly && !*noCache && !*resume && !*headed && !*offline {
		started := time.Now()
		if rev, revErr := modao.CheckDocumentRevision(ctx, config, nil, config.Browser.ShareURL); revErr == nil && rev.Cacheable() {
			revPtr = &rev
			options.PrecheckedRev = revPtr
			hits := make([]modao.CachedTargetEntry, len(manifest.Targets))
			allHit := len(manifest.Targets) > 0
			for i, target := range manifest.Targets {
				if entry, ok := cache.LookupTarget(rev, target.Page, target, options.SkipScreens); ok {
					hits[i] = entry
				} else {
					allHit = false
					break
				}
			}
			if allHit {
				if summary, matErr := modao.MaterializeCachedPack(manifest, options, config.Browser.ShareURL, rev, hits, started); matErr == nil {
					fmt.Fprintf(app.Stderr, "[cache] 命中版本指纹缓存（object_point=%s, %dms）\n", rev.ObjectPoint, time.Since(started).Milliseconds())
					return writeEnvelope(app, "capture", summary)
				}
			}
		}
	}

	summary, capErr := modao.CapturePack(ctx, config, manifest, options)
	if capErr != nil && *expandSection && len(manifest.Targets) == 1 {
		var secErr *modao.SectionNodesError
		if errors.As(capErr, &secErr) && len(secErr.Children) > 0 {
			sectionID := manifest.Targets[0].ID
			fmt.Fprintf(app.Stderr, "[section] 检测到多画板容器 %s（含 %d 个子画板），自动展开逐板采集\n", sectionID, len(secErr.Children))
			expandedTargets := make([]modao.Target, 0, len(secErr.Children))
			for _, child := range secErr.Children {
				sz := modao.AutoSize
				if child.Width > 0 && child.Height > 0 {
					sz = fmt.Sprintf("%dx%d", child.Width, child.Height)
				}
				childName := strings.TrimSpace(child.Name)
				if childName == "" {
					childName = child.ID
				}
				ep := append([]string(nil), manifest.Targets[0].ExpansionIDs()...)
				ep = append(ep, sectionID)
				expandedTargets = append(expandedTargets, modao.Target{
					Name: childName, ID: child.ID, Size: sz,
					Page: manifest.Targets[0].Page, ExpandPath: ep,
				})
			}
			expandedManifest := manifest
			expandedManifest.Targets = expandedTargets
			summary, capErr = modao.CapturePack(ctx, config, expandedManifest, options)
		}
	}
	if capErr != nil {
		_ = writeEnvelope(app, "capture", summary)
		return cli.Exit(1, "采集失败：%w", capErr)
	}
	if summary.Status == "ok" && !*offline {
		if revPtr == nil {
			if rev, revErr := modao.CheckDocumentRevision(ctx, config, nil, config.Browser.ShareURL); revErr == nil && rev.Cacheable() {
				revPtr = &rev
			}
		}
		if revPtr != nil {
			_ = cache.RecordPackTargets(*revPtr, summary)
		}
	}
	return writeEnvelope(app, "capture", summary)
}
