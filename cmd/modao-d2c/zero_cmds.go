package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/cli"
	"github.com/yuantongkang/modao-d2c/internal/modao"
	"github.com/yuantongkang/modao-d2c/internal/report"
	"github.com/yuantongkang/modao-d2c/internal/securefs"
)

func sameVersionReference(left, right string) bool {
	left = strings.TrimSpace(left)
	right = strings.TrimSpace(right)
	currentAliases := func(value string) bool {
		return value == "" || strings.EqualFold(value, "current") || strings.EqualFold(value, "head")
	}
	if currentAliases(left) && currentAliases(right) {
		return true
	}
	return left == right
}

func loadDiffVersionDocs(
	fromRef, toRef string,
	load func(string) (*modao.KiwiDoc, string, error),
) (*modao.KiwiDoc, string, *modao.KiwiDoc, string, error) {
	if sameVersionReference(fromRef, toRef) {
		doc, label, err := load(fromRef)
		if err != nil {
			return nil, "", nil, "", fmt.Errorf("加载基准版本 %q 失败：%w", fromRef, err)
		}
		return doc, label, doc, label, nil
	}

	var from *modao.KiwiDoc
	var fromLabel string
	var fromErr error
	var pending sync.WaitGroup
	pending.Go(func() {
		from, fromLabel, fromErr = load(fromRef)
	})
	to, toLabel, toErr := load(toRef)
	pending.Wait()
	if fromErr != nil {
		return nil, "", nil, "", fmt.Errorf("加载基准版本 %q 失败：%w", fromRef, fromErr)
	}
	if toErr != nil {
		return nil, "", nil, "", fmt.Errorf("加载目标版本 %q 失败：%w", toRef, toErr)
	}
	return from, fromLabel, to, toLabel, nil
}

func runDiff(ctx context.Context, app *cli.App, args []string) error {
	set := cli.NewFlagSet("modao-d2c diff", app.Stderr)
	configPath := set.String("config", "", "可选 YAML 配置路径；日常直接用 --url")
	shareURL := set.String("url", "", "墨刀分享链接")
	boardID := set.String("board-id", "", "目标画板 node id（可从 --url item-id 自动提取）")
	fromRef := set.String("from", "prev", "基准版本：prev | latest | current | #N | 版本ID | 版本名")
	toRef := set.String("to", "current", "目标版本：current | latest | prev | #N | 版本ID | 版本名")
	outDir := set.String("out", "", "可选输出目录（同时落盘 diff.json 与 diff.md）")
	timeout := set.Duration("timeout", 90*time.Second, "操作超时")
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
	if err := applyShareURLOverride(&config, choose(*shareURL, os.Getenv("MODAO_SHARE_URL"))); err != nil {
		return err
	}
	id := strings.TrimSpace(*boardID)
	if id == "" {
		id = extractURLNodeID(config.Browser.ShareURL)
	}
	if id == "" {
		return cli.Exit(2, "缺少 --board-id（或 --url 中的 item-id）")
	}

	started := time.Now()
	runCtx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	ensureVersions := sync.OnceValues(func() (*modao.ZeroBrowserVersionListResult, error) {
		return modao.ListVersionsZeroBrowser(runCtx, config, nil, config.Browser.ShareURL, modao.ZeroBrowserHistoryOptions{})
	})

	loadVersionDoc := func(ref string) (*modao.KiwiDoc, string, error) {
		q := strings.TrimSpace(ref)
		if q == "" || strings.EqualFold(q, "current") || strings.EqualFold(q, "head") {
			docRes, dErr := modao.FetchDocumentZeroBrowser(runCtx, config, nil, config.Browser.ShareURL, modao.ZeroBrowserDocOptions{
				Transient: true, Scope: &modao.KiwiScope{Roots: []string{id}},
			})
			if dErr != nil {
				return nil, "", dErr
			}
			label := "current"
			if docRes.Revision.ObjectPoint != "" {
				label = fmt.Sprintf("current(%s)", docRes.Revision.ObjectPoint)
			}
			return docRes.Doc, label, nil
		}
		list, lErr := ensureVersions()
		if lErr != nil {
			return nil, "", lErr
		}
		matched, mErr := modao.MatchZeroBrowserVersion(list.Versions, q)
		if mErr != nil {
			return nil, "", mErr
		}
		doc, _, _, fErr := modao.FetchVersionDocZeroBrowser(runCtx, config, nil, config.Browser.ShareURL, matched, modao.ZeroBrowserHistoryOptions{BoardID: id})
		if fErr != nil {
			return nil, "", fErr
		}
		label := matched.ID
		if matched.Name != "" {
			label = fmt.Sprintf("%s(%s)", matched.Name, matched.ID)
		} else if matched.CreatedAt != "" {
			label = fmt.Sprintf("%s(%s)", matched.ID, matched.CreatedAt)
		}
		return doc, label, nil
	}

	oldDoc, fromLabel, newDoc, toLabel, err := loadDiffVersionDocs(*fromRef, *toRef, loadVersionDoc)
	if err != nil {
		return cli.Exit(4, "%w", err)
	}

	diffReport, err := modao.DiffBoardKiwi(oldDoc, newDoc, id, fromLabel, toLabel)
	if err != nil {
		return cli.Exit(4, "计算画板差异失败：%w", err)
	}
	if dest := strings.TrimSpace(*outDir); dest != "" {
		if err := os.MkdirAll(dest, 0o755); err != nil {
			return err
		}
		_ = report.WriteJSON(filepath.Join(dest, "diff.json"), diffReport)
		_ = securefs.WriteFileAtomic(filepath.Join(dest, "diff.md"), []byte(modao.FormatBoardDiffMarkdown(diffReport)), 0o644)
	}
	return writeEnvelope(app, "diff", map[string]any{
		"report":      diffReport,
		"outDir":      strings.TrimSpace(*outDir),
		"zeroBrowser": true,
		"durationMs":  time.Since(started).Milliseconds(),
	})
}

func runSVG(ctx context.Context, app *cli.App, args []string) error {
	set := cli.NewFlagSet("modao-d2c svg", app.Stderr)
	configPath := set.String("config", "", "可选 YAML 配置路径；日常直接用 --url")
	shareURL := set.String("url", "", "墨刀分享链接")
	nodeID := set.String("node-id", "", "单个矢量/图标 node id（导出单个无损 .svg）")
	boardID := set.String("board-id", "", "画板 node id（批量导出画板内全部矢量图标为 .svg；可从 --url item-id 自动提取）")
	outPath := set.String("out", "", "输出路径（单节点时为 .svg 文件路径或目录；批量模式为输出目录）")
	offline := set.Bool("offline", false, "仅读取本地 Kiwi 缓存（<50ms）")
	noCache := set.Bool("no-cache", false, "跳过本地 Kiwi 缓存")
	timeout := set.Duration("timeout", 45*time.Second, "超时时长")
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
	if err := applyShareURLOverride(&config, choose(*shareURL, os.Getenv("MODAO_SHARE_URL"))); err != nil {
		return err
	}
	nID := strings.TrimSpace(*nodeID)
	bID := strings.TrimSpace(*boardID)
	if nID == "" && bID == "" {
		bID = extractURLNodeID(config.Browser.ShareURL)
	}
	if nID == "" && bID == "" {
		return cli.Exit(2, "缺少 --node-id 或 --board-id（或 --url 中的 item-id）")
	}
	started := time.Now()
	runCtx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	docRes, err := modao.FetchDocumentZeroBrowser(runCtx, config, nil, config.Browser.ShareURL, modao.ZeroBrowserDocOptions{
		Transient: true,
		Scope:     &modao.KiwiScope{Roots: []string{choose(nID, bID)}},
		NoCache:   *noCache,
		Offline:   *offline,
	})
	if err != nil {
		return err
	}

	if nID != "" {
		svgBytes, w, h, err := modao.ExportNodeSVG(docRes.Doc, nID)
		if err != nil {
			return err
		}
		dest := strings.TrimSpace(*outPath)
		if dest == "" {
			dest = filepath.Join(config.Paths.Home, "out", "svg", modao.SafeName(nID)+".svg")
		} else if !strings.HasSuffix(strings.ToLower(dest), ".svg") {
			dest = filepath.Join(dest, modao.SafeName(nID)+".svg")
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		if err := modao.SaveSVG(dest, svgBytes); err != nil {
			return err
		}
		return writeEnvelope(app, "svg", map[string]any{
			"nodeId":      nID,
			"width":       w,
			"height":      h,
			"path":        dest,
			"bytes":       len(svgBytes),
			"sha256":      modao.SHA256Bytes(svgBytes),
			"cacheHit":    docRes.CacheHit,
			"zeroBrowser": true,
			"durationMs":  time.Since(started).Milliseconds(),
		})
	}

	destDir := strings.TrimSpace(*outPath)
	if destDir == "" {
		destDir = filepath.Join(config.Paths.Home, "out", "svg", modao.SafeName(bID))
	}
	exported, err := modao.ExportBoardVectorSVGs(docRes.Doc, bID, destDir)
	if err != nil {
		return err
	}
	return writeEnvelope(app, "svg", map[string]any{
		"boardId":     bID,
		"outDir":      destDir,
		"count":       len(exported),
		"svgs":        exported,
		"cacheHit":    docRes.CacheHit,
		"zeroBrowser": true,
		"durationMs":  time.Since(started).Milliseconds(),
	})
}
