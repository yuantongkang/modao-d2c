package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/cli"
	"github.com/yuantongkang/modao-d2c/internal/modao"
)

func runAssets(ctx context.Context, app *cli.App, args []string) error {
	set := cli.NewFlagSet("modao-d2c assets", app.Stderr)
	configPath := set.String("config", "", "可选 YAML 配置路径")
	shareURL := set.String("url", "", "零浏览器直采模式：墨刀分享链接（免先跑 capture）")
	boardID := set.String("board-id", "", "零浏览器直采模式：画板 node id（可从 --url item-id 自动提取）")
	packDir := set.String("pack", "", "采稿 pack 目录（自动扫描其下 dsl.json 中的全部原图引用）")
	dslPath := set.String("dsl", "", "单个 dsl.json 文件路径")
	var hashes expandPathFlag
	set.Var(&hashes, "hash", "直接指定 imageHash（可重复传入）")
	exportSVG := set.Bool("svg", false, "零浏览器同时导出画板内全部矢量图标为无损 .svg（配合 --url 使用）")
	offline := set.Bool("offline", false, "仅读取本地 Kiwi 缓存")
	noCache := set.Bool("no-cache", false, "跳过本地 Kiwi 缓存")
	outDir := set.String("out", "", "原图输出目录（必填）")
	timeout := set.Duration("timeout", 60*time.Second, "下载总超时")
	if err := set.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if err := cli.RejectArgs(set); err != nil {
		return err
	}
	if err := requiredFlag(set, *outDir, "out"); err != nil {
		return err
	}
	config, err := loadConfig(*configPath)
	if err != nil {
		return err
	}
	started := time.Now()
	runCtx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	var assets []modao.DSLImageAsset
	var svgAssets []modao.ExportedSVGAsset
	zeroBrowserUsed := false

	if strings.TrimSpace(*shareURL) != "" {
		if err := applyShareURLOverride(&config, strings.TrimSpace(*shareURL)); err != nil {
			return err
		}
		id := strings.TrimSpace(*boardID)
		if id == "" {
			id = extractURLNodeID(config.Browser.ShareURL)
		}
		if id == "" {
			return cli.Exit(2, "使用 --url 时缺少 --board-id（或 --url 中的 item-id）")
		}
		docRes, zbErr := modao.FetchDocumentZeroBrowser(runCtx, config, nil, config.Browser.ShareURL, modao.ZeroBrowserDocOptions{
			NoCache: *noCache,
			Offline: *offline,
		})
		if zbErr != nil {
			return zbErr
		}
		dslRes, dslErr := modao.KiwiToDSL(docRes.Doc, id)
		if dslErr != nil {
			return dslErr
		}
		spec, specErr := modao.BuildDesignSpec(dslRes.DSLBytes)
		if specErr != nil {
			return specErr
		}
		assets = append(assets, spec.ImageAssets...)
		if *exportSVG {
			svgs, svgErr := modao.ExportBoardVectorSVGs(docRes.Doc, id, filepath.Join(*outDir, "svg"))
			if svgErr != nil {
				return svgErr
			}
			svgAssets = svgs
		}
		zeroBrowserUsed = true
	}

	if strings.TrimSpace(*dslPath) != "" {
		raw, readErr := os.ReadFile(*dslPath)
		if readErr != nil {
			return readErr
		}
		spec, specErr := modao.BuildDesignSpec(raw)
		if specErr != nil {
			return specErr
		}
		assets = append(assets, spec.ImageAssets...)
	}
	if strings.TrimSpace(*packDir) != "" {
		_ = filepath.WalkDir(*packDir, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil || entry.IsDir() || entry.Name() != "dsl.json" {
				return nil
			}
			if raw, readErr := os.ReadFile(path); readErr == nil {
				if spec, specErr := modao.BuildDesignSpec(raw); specErr == nil {
					assets = append(assets, spec.ImageAssets...)
				}
			}
			return nil
		})
	}
	for _, h := range hashes {
		h = strings.TrimSpace(h)
		if h != "" {
			assets = append(assets, modao.DSLImageAsset{NodeName: "hash", ImageHash: h})
		}
	}
	if len(assets) == 0 && len(svgAssets) == 0 {
		if zeroBrowserUsed {
			return writeEnvelope(app, "assets", map[string]any{
				"outDir":      *outDir,
				"total":       0,
				"svgs":        svgAssets,
				"zeroBrowser": true,
				"durationMs":  time.Since(started).Milliseconds(),
			})
		}
		return cli.Exit(2, "未找到任何原图 imageHash（请传 --url、--pack、--dsl 或 --hash）")
	}

	if len(assets) == 0 {
		return writeEnvelope(app, "assets", map[string]any{
			"outDir":      *outDir,
			"total":       0,
			"svgCount":    len(svgAssets),
			"svgs":        svgAssets,
			"zeroBrowser": zeroBrowserUsed,
			"durationMs":  time.Since(started).Milliseconds(),
		})
	}
	summary, err := modao.FetchDSLAssets(runCtx, config, nil, assets, *outDir, "", nil)
	if err != nil {
		_ = writeEnvelope(app, "assets", summary)
		return fmt.Errorf("原图下载失败：%w", err)
	}
	if zeroBrowserUsed || len(svgAssets) > 0 {
		return writeEnvelope(app, "assets", map[string]any{
			"bitmaps":     summary,
			"svgCount":    len(svgAssets),
			"svgs":        svgAssets,
			"zeroBrowser": zeroBrowserUsed,
			"durationMs":  time.Since(started).Milliseconds(),
		})
	}
	return writeEnvelope(app, "assets", summary)
}
