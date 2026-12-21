package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/cli"
	"github.com/yuantongkang/modao-d2c/internal/modao"
)

func runInspect(ctx context.Context, app *cli.App, args []string) error {
	return inspectBoard(ctx, app, args, true)
}

func inspectBoard(ctx context.Context, app *cli.App, args []string, persistTarget bool) error {
	set := cli.NewFlagSet("modao-d2c inspect", app.Stderr)
	configPath := set.String("config", "", "可选 YAML 配置路径")
	shareURL := set.String("url", "", "墨刀分享链接")
	page := set.String("page", "", "精确页面名称")
	boardID := set.String("board-id", "", "目标画板/组件 node id（可从 --url item-id 自动提取）")
	var layerIDs []string
	set.Func("layer-id", "终端只返回指定图层的规范；可重复，按传入顺序量距", func(value string) error {
		id := strings.TrimSpace(value)
		if id == "" {
			return errors.New("--layer-id 不能为空")
		}
		layerIDs = append(layerIDs, id)
		return nil
	})
	name := set.String("name", "", "目标名称")
	expandID := set.String("expand-id", "", "单个需展开的父图层 id")
	var expandPath expandPathFlag
	set.Var(&expandPath, "expand-path", "按顺序展开的父图层 id；可重复")
	outDir := set.String("out", "", "可选输出目录（落盘 dsl.json / design-spec.json / design-spec.md，开启 --code 时同时落盘 raw.txt / raw.css）")
	withCode := set.Bool("code", false, "同时零浏览器直调官方 dsl2code 生成 React/Vue/HTML + CSS 代码")
	summary := set.Bool("summary", false, "终端只返回画板摘要与文件路径，完整图层数据仍落盘")
	lang := set.String("lang", "react", "D2C 目标语言：react | vue | html（需配合 --code）")
	offline := set.Bool("offline", false, "仅读取本地 Kiwi 二进制缓存（零网络请求，<60ms）")
	browserMode := set.Bool("browser", false, "强制使用 Chrome 浏览器采集（跳过零浏览器 Kiwi 协议）")
	noCache := set.Bool("no-cache", false, "跳过版本缓存强制重新采集")
	noDaemon := set.Bool("no-daemon", false, "跳过运行中的热守护进程")
	timeout := set.Duration("timeout", 90*time.Second, "超时时长")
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
		return runPixso(ctx, app, set, "inspect", *shareURL, *timeout)
	}
	if modao.IsProtoEditor(*shareURL) {
		if err := validateWebFlags(set, "board-id", "out", "browser", "no-daemon"); err != nil {
			return err
		}
		config, err := loadConfig(*configPath)
		if err != nil {
			return err
		}
		runCtx, cancel := context.WithTimeout(ctx, *timeout)
		defer cancel()
		if *browserMode {
			data, err := modao.InspectPrototype(runCtx, config, *shareURL, *boardID)
			if err != nil {
				return err
			}
			if *outDir != "" {
				if err := modao.WritePrivateOutputFile(filepath.Join(*outDir, "prototype.json"), data); err != nil {
					return err
				}
			}
			return writeEnvelope(app, "inspect", data)
		}
		project, err := modao.LoadProtoEditorProject(runCtx, config, *shareURL)
		if err != nil {
			return err
		}
		inspected, err := project.Inspect(*boardID)
		if err != nil {
			return err
		}
		if *outDir != "" {
			raw, err := json.MarshalIndent(inspected, "", "  ")
			if err != nil {
				return err
			}
			if err := modao.WritePrivateOutputFile(filepath.Join(*outDir, "prototype.json"), raw); err != nil {
				return err
			}
		}
		return writeEnvelope(app, "inspect", inspected)
	}
	writeResult := func(resp modao.DaemonInspectResponse) error {
		return writeInspectResult(app, resp, *summary, layerIDs...)
	}
	config, err := loadConfig(*configPath)
	if err != nil {
		return err
	}
	chosenURL := choose(*shareURL, os.Getenv("MODAO_SHARE_URL"))
	if err := applyShareURLOverride(&config, chosenURL); err != nil {
		return err
	}
	id := strings.TrimSpace(*boardID)
	if id == "" {
		id = extractURLNodeID(config.Browser.ShareURL)
	}
	if id == "" {
		return cli.Exit(2, "缺少 --board-id（或 --url 中的 item-id）")
	}
	targetName := strings.TrimSpace(*name)
	if targetName == "" {
		targetName = id
	}
	runCtx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	// Fast path 1: Warm daemon (RAM-cached KiwiDoc <5ms offline / ~200ms live!).
	if !*noDaemon {
		if daemon := modao.DiscoverDaemon(runCtx, config); daemon != nil && daemon.CurrentKiwiDSL && (*browserMode || daemon.GoRenderer == modao.GoPNGRenderer) {
			resp, dErr := daemon.Inspect(runCtx, modao.DaemonInspectRequest{
				ShareURL:       config.Browser.ShareURL,
				Page:           strings.TrimSpace(*page),
				BoardID:        id,
				Name:           targetName,
				ExpandPath:     normalizeExpandPath(expandPath),
				ExpandID:       strings.TrimSpace(*expandID),
				OutDir:         strings.TrimSpace(*outDir),
				TimeoutSeconds: int(*timeout / time.Second),
				NoCache:        *noCache,
				WithCode:       *withCode,
				Language:       strings.TrimSpace(*lang),
				Offline:        *offline,
				Browser:        *browserMode,
			})
			if dErr == nil {
				if resp.Error != "" {
					_ = writeResult(resp)
					return cli.Exit(1, "inspect 失败：%s", resp.Error)
				}
				return writeResult(resp)
			}
		}
	}

	started := time.Now()
	target := modao.Target{
		Name: targetName, ID: id, Size: modao.AutoSize,
		Page: strings.TrimSpace(*page), ExpandPath: normalizeExpandPath(expandPath), ExpandID: strings.TrimSpace(*expandID),
	}
	cache := modao.OpenDocCache(config)
	var revPtr *modao.DocumentRevision

	// Fast path 2: Direct zero-browser Kiwi -> DSL -> DesignSpec (+ optional direct HTTP dsl2code!).
	if !*browserMode {
		if docRes, zbErr := modao.FetchDocumentZeroBrowser(runCtx, config, nil, config.Browser.ShareURL, modao.ZeroBrowserDocOptions{
			Transient: true,
			Scope:     &modao.KiwiScope{Roots: []string{id}},
			NoCache:   *noCache,
			Offline:   *offline,
		}); zbErr == nil && docRes != nil && docRes.Doc != nil {
			rev := docRes.Revision
			revPtr = &rev
			dslRes, spec, dslErr := modao.KiwiToDesignSpec(docRes.Doc, id)
			if dslErr != nil {
				return cli.Exit(1, "inspect 失败：%w", dslErr)
			}
			if targetName == id && dslRes.BoardName != "" {
				targetName = dslRes.BoardName
				target.Name = targetName
			}
			if dslRes.PageName != "" && target.Page == "" {
				target.Page = dslRes.PageName
			}
			if dslRes.Width > 0 && dslRes.Height > 0 {
				target.Size = fmt.Sprintf("%dx%d", dslRes.Width, dslRes.Height)
			}
			dest := strings.TrimSpace(*outDir)
			if dest == "" {
				dest = filepath.Join(config.Paths.Home, "out", "inspect", modao.SafeName(id))
			}
			var jsxBytes, cssBytes int
			if *withCode {
				capRes, cErr := modao.CallDSL2CodeZeroBrowser(runCtx, config, nil, config.Browser.ShareURL, id, dslRes, modao.ZeroBrowserD2COptions{
					Language: strings.TrimSpace(*lang),
				})
				if cErr != nil {
					return cli.Exit(1, "零浏览器 dsl2code 失败：%w", cErr)
				}
				if err := modao.SaveCaptureDirectory(dest, target, capRes); err != nil {
					return err
				}
				if persistTarget && revPtr != nil && revPtr.Cacheable() {
					_ = cache.RecordInspectTarget(*revPtr, target.Page, target, dest)
				}
				jsxBytes = capRes.Package.JSXBytes
				cssBytes = capRes.Package.CSSBytes
			} else {
				var sErr error
				spec, sErr = modao.SaveDesignSpecDirectoryWithSpec(dest, dslRes.DSLBytes, spec)
				if sErr != nil {
					return sErr
				}
			}
			return writeResult(modao.DaemonInspectResponse{
				BoardID:     id,
				Name:        targetName,
				Page:        dslRes.PageName,
				ExpandPath:  dslRes.ExpandPath,
				OutDir:      dest,
				Spec:        spec,
				JSXBytes:    jsxBytes,
				CSSBytes:    cssBytes,
				CacheHit:    docRes.CacheHit,
				ZeroBrowser: true,
				Revision:    revPtr,
				DurationMS:  time.Since(started).Milliseconds(),
			})
		} else if zbErr != nil {
			return zbErr
		}
		return errors.New("未取得墨刀文档")
	}

	// Fast path 3: Legacy version-pinned cache check (when --browser is used).
	if persistTarget && !*noCache {
		if rev, rErr := modao.CheckDocumentRevision(runCtx, config, nil, config.Browser.ShareURL); rErr == nil && rev.Cacheable() {
			revPtr = &rev
			if entry, ok := cache.LookupTarget(rev, target.Page, target, true); ok {
				if rawDSL, readErr := os.ReadFile(filepath.Join(entry.D2CDir, "dsl.json")); readErr == nil {
					if spec, sErr := modao.BuildDesignSpec(rawDSL); sErr == nil {
						jsxRaw, _ := os.ReadFile(filepath.Join(entry.D2CDir, "raw.txt"))
						cssRaw, _ := os.ReadFile(filepath.Join(entry.D2CDir, "raw.css"))
						return writeResult(modao.DaemonInspectResponse{
							BoardID: id, Name: targetName, OutDir: entry.D2CDir, Spec: spec,
							JSXBytes: len(jsxRaw), CSSBytes: len(cssRaw), CacheHit: true,
							Revision: revPtr, DurationMS: time.Since(started).Milliseconds(),
						})
					}
				}
			}
		}
	}

	// Cold local Chrome fallback
	auto, err := modao.Open(runCtx, config, nil, modao.OpenOptions{Tag: "inspect", Headless: true})
	if err != nil {
		return err
	}
	defer auto.Close()
	capRes, err := auto.CaptureD2C(runCtx, target, *timeout)
	if err != nil {
		return err
	}
	if capRes.InferredWidth > 0 && capRes.InferredHeight > 0 {
		target.Size = fmt.Sprintf("%dx%d", capRes.InferredWidth, capRes.InferredHeight)
	}
	dest := strings.TrimSpace(*outDir)
	if dest == "" {
		dest = filepath.Join(config.Paths.Home, "out", "inspect", modao.SafeName(id))
	}
	if err := modao.SaveCaptureDirectory(dest, target, capRes); err != nil {
		return err
	}
	if revPtr != nil {
		_ = cache.RecordInspectTarget(*revPtr, target.Page, target, dest)
	}
	var spec *modao.DesignSpec
	if len(capRes.RawDSL) > 0 {
		spec, _ = modao.BuildDesignSpec(capRes.RawDSL)
	}
	return writeResult(modao.DaemonInspectResponse{
		BoardID: id, Name: targetName, OutDir: dest, Spec: spec,
		JSXBytes: capRes.Package.JSXBytes, CSSBytes: capRes.Package.CSSBytes,
		Revision: revPtr, DurationMS: time.Since(started).Milliseconds(),
	})
}

func writeInspectResult(app *cli.App, resp modao.DaemonInspectResponse, summary bool, layerIDs ...string) error {
	if len(layerIDs) == 0 && (!summary || resp.Spec == nil) {
		return writeEnvelope(app, "inspect", resp)
	}
	spec := resp.Spec
	var layers []inspectLayer
	if len(layerIDs) > 0 {
		if resp.Error != "" {
			resp.Spec = nil
			return writeEnvelope(app, "inspect", resp)
		}
		if spec == nil || spec.Tree == nil {
			return cli.Exit(1, "画板 %s 不含可核验的图层树", resp.BoardID)
		}
		var err error
		layers, err = selectInspectLayers(spec.Tree, layerIDs)
		if err != nil {
			return err
		}
	}
	resp.Spec = nil
	var files map[string]string
	if resp.OutDir != "" {
		files = map[string]string{
			"markdown": filepath.Join(resp.OutDir, "design-spec.md"),
			"json":     filepath.Join(resp.OutDir, "design-spec.json"),
			"dsl":      filepath.Join(resp.OutDir, "dsl.json"),
		}
		if resp.JSXBytes > 0 {
			files["code"] = filepath.Join(resp.OutDir, "raw.txt")
		}
		if resp.CSSBytes > 0 {
			files["css"] = filepath.Join(resp.OutDir, "raw.css")
		}
	}
	return writeEnvelope(app, "inspect", struct {
		modao.DaemonInspectResponse
		Board     modao.SpecBoard   `json:"board"`
		Summary   modao.SpecSummary `json:"summary"`
		SpecFiles map[string]string `json:"specFiles,omitempty"`
		Layers    []inspectLayer    `json:"layers,omitempty"`
	}{resp, spec.Board, spec.Summary, files, layers})
}

type inspectLayer struct {
	modao.SpecNode
	Fills    []string             `json:"fills"`
	Strokes  []string             `json:"strokes"`
	Relative *inspectLayerSpacing `json:"relativeToPrevious,omitempty"`
}

type inspectLayerSpacing struct {
	LayerID       string  `json:"layerId"`
	LeftDelta     float64 `json:"leftDelta"`
	TopDelta      float64 `json:"topDelta"`
	HorizontalGap float64 `json:"horizontalGap"`
	VerticalGap   float64 `json:"verticalGap"`
}

func selectInspectLayers(root *modao.SpecNode, ids []string) ([]inspectLayer, error) {
	matches := make(map[string][]*modao.SpecNode, len(ids))
	for _, id := range ids {
		matches[id] = nil
	}
	var visit func(*modao.SpecNode)
	visit = func(node *modao.SpecNode) {
		if found, ok := matches[node.ID]; ok {
			matches[node.ID] = append(found, node)
		}
		for _, child := range node.Children {
			visit(child)
		}
	}
	visit(root)
	layers := make([]inspectLayer, 0, len(ids))
	for _, id := range ids {
		found := matches[id]
		if len(found) == 0 {
			return nil, cli.Exit(1, "画板 %s 的规范中找不到图层 %s", root.ID, id)
		}
		if len(found) > 1 {
			return nil, cli.Exit(1, "画板 %s 的规范中有 %d 个图层匹配 %s，请核对实例中的节点 ID", root.ID, len(found), id)
		}
		node := *found[0]
		node.Children = nil
		layer := inspectLayer{
			SpecNode: node,
			Fills:    append([]string{}, node.Fills...),
			Strokes:  append([]string{}, node.Strokes...),
		}
		if len(layers) > 0 {
			previous := layers[len(layers)-1]
			leftDelta, topDelta := node.X-previous.X, node.Y-previous.Y
			layer.Relative = &inspectLayerSpacing{
				LayerID:       previous.ID,
				LeftDelta:     roundLayerDistance(leftDelta),
				TopDelta:      roundLayerDistance(topDelta),
				HorizontalGap: roundLayerDistance(leftDelta - previous.W),
				VerticalGap:   roundLayerDistance(topDelta - previous.H),
			}
		}
		layers = append(layers, layer)
	}
	return layers, nil
}

func roundLayerDistance(value float64) float64 {
	return math.Round(value*100) / 100
}
