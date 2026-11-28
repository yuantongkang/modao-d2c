package main

import (
	"context"
	"errors"
	"flag"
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
	})
	if err != nil {
		return cli.Exit(2, "%w", err)
	}
	if *dryRun {
		return writeEnvelope(app, "capture", map[string]any{
			"manifest": manifest, "outRoot": options.OutRoot, "packDir": options.PackDir,
			"workers": options.Workers, "resume": options.Resume, "serial": options.Serial,
			"timeoutSeconds": config.Capture.TimeoutSeconds, "skipScreens": options.SkipScreens,
			"route": "local",
		})
	}
	summary, err := modao.CapturePack(ctx, config, manifest, options)
	if err != nil {
		_ = writeEnvelope(app, "capture", summary)
		return cli.Exit(1, "采集失败：%w", err)
	}
	return writeEnvelope(app, "capture", summary)
}
