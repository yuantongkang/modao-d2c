package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/cli"
	"github.com/yuantongkang/modao-d2c/internal/modao"
)

type boardEnumerator interface {
	SelectPage(context.Context, string) error
	EnsureD2CPlus(context.Context) error
	ExpandTree(context.Context, ...string) error
	Boards(context.Context, string) ([]modao.Board, error)
}

type boardExpandPathFlag = expandPathFlag

type locatedBoard struct {
	*modao.KiwiNodeLocation
	Children *[]modao.SectionChildBoard `json:"children,omitempty"`
}

func boardLookupScope(ids []string, children bool) *modao.KiwiScope {
	roots := slices.Clone(ids)
	slices.Sort(roots)
	return &modao.KiwiScope{Find: true, Roots: slices.Compact(roots), Children: children}
}

func locateBoards(ctx context.Context, doc *modao.KiwiDoc, ids []string, children, withText bool) ([]locatedBoard, error) {
	nodes := make([]locatedBoard, len(ids))
	resolved := make(map[string]locatedBoard)
	for index, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if previous, ok := resolved[id]; ok {
			nodes[index] = previous
			continue
		}
		node, err := modao.LocateNodeInKiwiDoc(doc, id)
		if err != nil {
			return nil, fmt.Errorf("%w；请核对节点 ID，按名称搜索请用 boards --all-pages --filter <关键词>", err)
		}
		board := locatedBoard{KiwiNodeLocation: node}
		if children {
			items := doc.VisibleChildren(id)
			if withText {
				for i := range items {
					if err := ctx.Err(); err != nil {
						return nil, err
					}
					items[i].ChildTextDetails = doc.ChildText(items[i].ID)
				}
			}
			board.Children = &items
		}
		resolved[id] = board
		nodes[index] = board
	}
	return nodes, nil
}

func listBoardsOnPage(
	ctx context.Context,
	automation boardEnumerator,
	page string,
	expandPath []string,
	expandID string,
	filter string,
) ([]modao.Board, error) {
	page = strings.TrimSpace(page)
	expansionIDs := (modao.Target{
		ExpandPath: normalizeExpandPath(expandPath),
		ExpandID:   strings.TrimSpace(expandID),
	}).ExpansionIDs()
	if page != "" {
		if err := automation.SelectPage(ctx, page); err != nil {
			return nil, fmt.Errorf("选择页面 %q 失败：%w", page, err)
		}
	}
	if err := automation.EnsureD2CPlus(ctx); err != nil {
		return nil, err
	}
	if page != "" {
		if err := automation.SelectPage(ctx, page); err != nil {
			return nil, fmt.Errorf("D2C⁺ 模式就绪后无法复核页面 %q：%w", page, err)
		}
	}
	if len(expansionIDs) > 0 {
		if err := automation.ExpandTree(ctx, expansionIDs...); err != nil {
			return nil, fmt.Errorf("展开父图层 %q 失败：%w", strings.Join(expansionIDs, ","), err)
		}
	} else {
		if err := automation.ExpandTree(ctx); err != nil {
			return nil, err
		}
	}
	return automation.Boards(ctx, filter)
}

func boardsPayload(
	page string,
	expandPath []string,
	expandID string,
	filter string,
	boards []modao.Board,
) map[string]any {
	return map[string]any{
		"total": len(boards), "filter": filter,
		"page":       strings.TrimSpace(page),
		"expandPath": normalizeExpandPath(expandPath),
		"expandId":   strings.TrimSpace(expandID),
		"boards":     boards,
	}
}

func runBoards(ctx context.Context, app *cli.App, args []string) error {
	set := cli.NewFlagSet("modao-d2c boards", app.Stderr)
	input := registerDesignInput(set)
	configPath := set.String("config", "", "可选 YAML 配置路径；日常直接用 --url")
	shareURL := set.String("url", "", "墨刀分享链接；省略时使用默认配置或 MODAO_SHARE_URL")
	filter := set.String("filter", "", "名称/id 子串过滤")
	page := set.String("page", "", "精确页面名称；指定后先选页并在 D2C 模式就绪后复核")
	expandID := set.String("expand-id", "", "单个精确父图层 node id；仅展开该节点")
	var expandPath boardExpandPathFlag
	set.Var(&expandPath, "expand-path", "按顺序展开的父图层 node id；可重复，多级父节点逐项传入")
	allPages := set.Bool("all-pages", false, "零浏览器一次性列出文档全部页面的画板")
	findNode := set.String("find", "", "跨页定位精确节点 ID；多个 ID 用英文逗号分隔，按输入顺序返回 nodes；按名称搜索用 --filter")
	children := set.Bool("children", false, "配合 --find 列出每个节点的可见直属子项（含类型与取整尺寸）")
	withText := set.Bool("text", false, "配合 --children 附上各子项的全局坐标和可见文字图层清单")
	offline := set.Bool("offline", false, "仅读取本地 Kiwi 二进制缓存（零网络请求，<60ms）")
	browserMode := set.Bool("browser", false, "强制使用 Chrome DOM 模式（跳过零浏览器 Kiwi 协议）")
	tag := set.String("tag", "boards", "Chrome profile 标签")
	headed := set.Bool("headed", false, "显示 Chrome 窗口")
	noCache := set.Bool("no-cache", false, "跳过版本指纹缓存，强制实时读取图层树")
	noDaemon := set.Bool("no-daemon", false, "跳过运行中的热浏览器守护进程")
	timeout := set.Duration("timeout", 3*time.Minute, "启动与就绪超时")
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
		return runPixso(ctx, app, set, "boards", *shareURL, *timeout)
	}
	var ids []string
	set.Visit(func(value *flag.Flag) {
		if value.Name == "find" {
			ids = strings.Split(*findNode, ",")
		}
	})
	for index := range ids {
		ids[index] = strings.TrimSpace(ids[index])
		if ids[index] == "" {
			return cli.Exit(2, "--find 的节点 ID 不能为空")
		}
	}
	if *withText && !*children {
		return cli.Exit(2, "--text 需要配合 --find <节点ID> --children 使用")
	}
	if *children && len(ids) == 0 {
		return cli.Exit(2, "--children 需要配合 --find <节点ID> 使用")
	}
	if *children && (*filter != "" || *allPages || *page != "" || *expandID != "" || len(expandPath) > 0 || *browserMode || *headed) {
		return cli.Exit(2, "--children 只支持跨页精确定位，请去掉页面、过滤、展开和浏览器选项")
	}
	config, err := loadConfig(*configPath)
	if err != nil {
		return err
	}
	if modao.IsProtoEditor(*shareURL) {
		if *browserMode {
			if err := validateWebFlags(set, "filter", "find", "browser", "no-daemon"); err != nil {
				return err
			}
			runCtx, cancel := context.WithTimeout(ctx, *timeout)
			defer cancel()
			boards, err := modao.EditorBoards(runCtx, config, *shareURL)
			if err != nil {
				return err
			}
			matched := boards[:0]
			for _, b := range boards {
				if (len(ids) == 0 || slices.Contains(ids, b.ID)) && strings.Contains(b.PageName+" "+b.Name+" "+b.ID, *filter) {
					matched = append(matched, b)
				}
			}
			if len(ids) > 0 && len(matched) != len(ids) {
				return cli.Exit(2, "指定画布不在当前已加载的原型画布中")
			}
			return writeEnvelope(app, "boards", map[string]any{"boards": matched, "sourcePath": "proto-editor", "zeroBrowser": false, "scope": "mounted", "warnings": []string{"只枚举编辑器当前加载的画布，不保证覆盖全部页面。"}})
		}
		if err := validateWebFlags(set, "filter", "all-pages", "page", "find", "no-daemon"); err != nil {
			return err
		}
		runCtx, cancel := context.WithTimeout(ctx, *timeout)
		defer cancel()
		inv, err := modao.FetchProtoEditorBoardsZeroBrowser(runCtx, config, *shareURL)
		if err != nil {
			return err
		}
		matched := make([]modao.PrototypePage, 0, len(inv.Boards))
		for _, b := range inv.Boards {
			if *page != "" && b.PageName != *page && b.PageID != *page && b.PagePath != *page {
				continue
			}
			if len(ids) > 0 && !slices.Contains(ids, b.ID) {
				continue
			}
			if *filter != "" && !strings.Contains(b.PagePath+" "+b.PageName+" "+b.Name+" "+b.ID, *filter) {
				continue
			}
			matched = append(matched, b)
		}
		if len(ids) > 0 && len(matched) != len(ids) {
			return cli.Exit(2, "指定画布不在原型目录中")
		}
		return writeEnvelope(app, "boards", map[string]any{
			"projectId":   inv.ProjectID,
			"projectName": inv.ProjectName,
			"metaCid":     inv.MetaCID,
			"pages":       inv.Pages,
			"boards":      matched,
			"sourcePath":  "proto2:ww-p2meta",
			"zeroBrowser": true,
			"scope":       "all",
		})
	}
	if input.resolve(*shareURL) {
		if err := input.validate(set, *shareURL, "filter", "all-pages", "page", "find", "children", "text", "expand-id", "expand-path"); err != nil {
			return err
		}
		runCtx, cancel := context.WithTimeout(ctx, *timeout)
		defer cancel()
		if input.prototype {
			if len(ids) != 0 || len(expandPath) != 0 || *expandID != "" {
				return cli.Exit(2, "原型请使用 --filter 查找画布")
			}
			project, err := modao.LoadPrototype(runCtx, input.source)
			if err != nil {
				return err
			}
			boards := []modao.PrototypePage{}
			for _, board := range project.Pages {
				if *page != "" && board.PageName != *page && board.PageID != *page {
					continue
				}
				if strings.Contains(board.Name, *filter) || strings.Contains(board.ID, *filter) || strings.Contains(board.PageName, *filter) {
					boards = append(boards, board)
				}
			}
			return writeEnvelope(app, "boards", map[string]any{"boards": boards, "sourcePath": "proto2", "zeroBrowser": true})
		}
		expand := modao.Target{ExpandID: *expandID, ExpandPath: normalizeExpandPath(expandPath)}
		var scope *modao.KiwiScope
		if !*noCache {
			scope = &modao.KiwiScope{List: true, Roots: expand.ExpansionIDs()}
			if len(ids) > 0 {
				scope = boardLookupScope(ids, *children)
				scope.ChildText = *withText
			}
		}
		doc, err := modao.LoadPixsoScope(runCtx, config, input.source, input.schema, scope)
		if err != nil {
			return err
		}
		if len(ids) > 0 {
			nodes, err := locateBoards(runCtx, doc, ids, *children, *withText)
			if err != nil {
				return err
			}
			return writeEnvelope(app, "boards", map[string]any{"node": nodes[0], "nodes": nodes, "zeroBrowser": true})
		}
		boards, resolved, err := modao.BoardsFromKiwiDoc(doc, *page, expand.ExpansionIDs(), *filter, *allPages || *page == "")
		if err != nil {
			return err
		}
		payload := boardsPayload(resolved, expand.ExpandPath, *expandID, *filter, boards)
		payload["pages"], payload["zeroBrowser"] = modao.ListPagesFromKiwiDoc(doc), true
		return writeEnvelope(app, "boards", payload)
	}
	chosenURL := choose(*shareURL, os.Getenv("MODAO_SHARE_URL"))
	if err := applyShareURLOverride(&config, chosenURL); err != nil {
		return err
	}
	runCtx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	requestedPage := strings.TrimSpace(*page)
	requestedExpandPath := normalizeExpandPath(expandPath)
	requestedExpandID := strings.TrimSpace(*expandID)
	expansionIDs := (modao.Target{ExpandPath: requestedExpandPath, ExpandID: requestedExpandID}).ExpansionIDs()

	// Fast path 0: O(1) node locator across all pages via zero-browser Kiwi doc.
	if len(ids) > 0 {
		started := time.Now()
		scope := boardLookupScope(ids, *children)
		scope.ChildText = *withText
		docRes, zbErr := modao.FetchDocumentZeroBrowser(runCtx, config, nil, config.Browser.ShareURL, modao.ZeroBrowserDocOptions{
			Transient: true,
			Scope:     scope,
			NoCache:   *noCache,
			Offline:   *offline,
		})
		if zbErr != nil {
			return zbErr
		}
		nodes, err := locateBoards(runCtx, docRes.Doc, ids, *children, *withText)
		if err != nil {
			return err
		}
		rev := docRes.Revision
		payload := map[string]any{
			"pages":       modao.ListPagesFromKiwiDoc(docRes.Doc),
			"cacheHit":    docRes.CacheHit,
			"zeroBrowser": true,
			"revision":    &rev,
			"durationMs":  time.Since(started).Milliseconds(),
		}
		if len(nodes) == 1 {
			payload["find"], payload["node"] = ids[0], nodes[0]
		} else {
			payload["find"], payload["nodes"] = ids, nodes
		}
		return writeEnvelope(app, "boards", payload)
	}

	// Fast path 1: Warm daemon (RAM-cached KiwiDoc <1ms offline / ~200ms live, or warm tab).
	if !*headed && !*noDaemon {
		if daemon := modao.DiscoverDaemon(runCtx, config); daemon != nil && (*browserMode || daemon.GoRenderer == modao.GoPNGRenderer) {
			resp, dErr := daemon.Boards(runCtx, modao.DaemonBoardsRequest{
				ShareURL:   config.Browser.ShareURL,
				Page:       requestedPage,
				ExpandPath: requestedExpandPath,
				ExpandID:   requestedExpandID,
				Filter:     *filter,
				NoCache:    *noCache,
				AllPages:   *allPages,
				Offline:    *offline,
				Browser:    *browserMode,
			})
			if dErr == nil {
				payload := boardsPayload(resp.Page, requestedExpandPath, requestedExpandID, *filter, resp.Boards)
				if len(resp.Pages) > 0 {
					payload["pages"] = resp.Pages
				}
				payload["cacheHit"] = resp.CacheHit
				payload["warmTabHit"] = resp.WarmTabHit
				payload["zeroBrowser"] = resp.ZeroBrowser
				payload["durationMs"] = resp.DurationMS
				if resp.Revision != nil {
					payload["revision"] = resp.Revision
				}
				return writeEnvelope(app, "boards", payload)
			}
		}
	}

	// Fast path 2: Direct zero-browser Kiwi binary sync + local disk cache (~40-260ms warm, ~2.2s cold!).
	if !*headed && !*browserMode {
		started := time.Now()
		if docRes, zbErr := modao.FetchDocumentZeroBrowser(runCtx, config, nil, config.Browser.ShareURL, modao.ZeroBrowserDocOptions{
			Transient: true,
			Scope:     &modao.KiwiScope{List: true, Roots: expansionIDs},
			NoCache:   *noCache,
			Offline:   *offline,
		}); zbErr == nil && docRes != nil && docRes.Doc != nil {
			boards, resolvedPage, bErr := modao.BoardsFromKiwiDoc(docRes.Doc, requestedPage, expansionIDs, *filter, *allPages)
			if bErr == nil {
				payload := boardsPayload(resolvedPage, requestedExpandPath, requestedExpandID, *filter, boards)
				payload["pages"] = modao.ListPagesFromKiwiDoc(docRes.Doc)
				payload["cacheHit"] = docRes.CacheHit
				payload["zeroBrowser"] = true
				payload["durationMs"] = time.Since(started).Milliseconds()
				rev := docRes.Revision
				payload["revision"] = &rev
				return writeEnvelope(app, "boards", payload)
			}
			return bErr
		} else if zbErr != nil {
			return zbErr
		}
		return errors.New("未取得墨刀文档")
	}

	// Fast path 3: Legacy version-pinned boards cache.
	cache := modao.OpenDocCache(config)
	var revPtr *modao.DocumentRevision
	if !*headed && !*noCache {
		started := time.Now()
		if rev, revErr := modao.CheckDocumentRevision(runCtx, config, nil, config.Browser.ShareURL); revErr == nil && rev.Cacheable() {
			revPtr = &rev
			if cachedBoards, ok := cache.LookupBoards(rev, requestedPage, expansionIDs); ok {
				filtered := filterBoardsByQuery(cachedBoards, *filter)
				payload := boardsPayload(requestedPage, requestedExpandPath, requestedExpandID, *filter, filtered)
				payload["cacheHit"] = true
				payload["durationMs"] = time.Since(started).Milliseconds()
				payload["revision"] = revPtr
				return writeEnvelope(app, "boards", payload)
			}
		}
	}

	profileTag := strings.TrimSpace(*tag)
	if profileTag == "" {
		profileTag = "boards"
	}
	automation, err := modao.Open(runCtx, config, nil, modao.OpenOptions{Tag: profileTag, Headless: !*headed})
	if err != nil {
		return err
	}
	defer automation.Close()
	allBoards, err := listBoardsOnPage(
		runCtx,
		automation,
		requestedPage,
		requestedExpandPath,
		requestedExpandID,
		"",
	)
	if err != nil {
		return err
	}
	if revPtr != nil {
		_ = cache.RecordBoards(*revPtr, requestedPage, expansionIDs, allBoards)
	}
	boards := filterBoardsByQuery(allBoards, *filter)
	return writeEnvelope(
		app,
		"boards",
		boardsPayload(requestedPage, requestedExpandPath, requestedExpandID, *filter, boards),
	)
}

func filterBoardsByQuery(boards []modao.Board, filter string) []modao.Board {
	filter = strings.TrimSpace(filter)
	if filter == "" {
		return boards
	}
	out := make([]modao.Board, 0, len(boards))
	for _, b := range boards {
		if strings.Contains(b.Name, filter) || strings.Contains(b.ID, filter) {
			out = append(out, b)
		}
	}
	return out
}
