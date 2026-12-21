package modao

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/browser/cdp"
	"github.com/yuantongkang/modao-d2c/internal/imageops"
	"github.com/yuantongkang/modao-d2c/internal/session"
)

var ErrEvidenceInsufficient = errors.New("证据不足")

// Real multipart DSL requests exceed 1 MiB (the frozen diagnostic is 1,400,652
// bytes). A smaller CDP budget omits the file part and cannot prove its guid.
const maxD2CPostDataBytes = 16 << 20

func enableD2CNetwork(ctx context.Context, page cdp.Page) error {
	return page.Call(ctx, "Network.enable", map[string]any{"maxPostDataSize": maxD2CPostDataBytes}, nil)
}

type OpenOptions struct {
	Tag      string
	Headless bool
	Viewport *cdp.Viewport
}

type Automation struct {
	Config              Config
	Auth                *session.Document
	Browser             cdp.Browser
	Page                cdp.Page
	Editor              cdp.Page
	ephemeralProfileDir string
	lastViewportW       int
	lastViewportH       int
	activePage          string
	legacyExpandedPages map[string]bool
	boardImageHashes    map[string][]string
}

// SetBoardImageHashes caches image SHA-1 hashes for a board/layer so ExportLayerWASM
// can preload textures via saveTemporaryExportImages without extra JS round-trips.
func (a *Automation) SetBoardImageHashes(nodeID string, hashes []string) {
	if a == nil || strings.TrimSpace(nodeID) == "" || len(hashes) == 0 {
		return
	}
	if a.boardImageHashes == nil {
		a.boardImageHashes = make(map[string][]string)
	}
	a.boardImageHashes[strings.TrimSpace(nodeID)] = append([]string(nil), hashes...)
}

func (a *Automation) resolveNodeImageHashes(nodeID, outPath string, target Target) []string {
	if a != nil && a.boardImageHashes != nil {
		if h := a.boardImageHashes[strings.TrimSpace(nodeID)]; len(h) > 0 {
			return h
		}
		if target.ID != "" && target.ID != nodeID {
			if h := a.boardImageHashes[strings.TrimSpace(target.ID)]; len(h) > 0 {
				return h
			}
		}
	}
	// Fallback: inspect sibling d2c/<target>/dsl.json if present in the same pack directory.
	if outPath != "" && target.ID != "" {
		dslPath := filepath.Join(filepath.Dir(filepath.Dir(outPath)), "d2c", target.DirName(), "dsl.json")
		if raw, err := os.ReadFile(dslPath); err == nil && len(raw) > 0 {
			if spec, sErr := BuildDesignSpec(raw); sErr == nil && len(spec.ImageAssets) > 0 {
				hashes := make([]string, 0, len(spec.ImageAssets))
				for _, asset := range spec.ImageAssets {
					if asset.ImageHash != "" {
						hashes = append(hashes, asset.ImageHash)
					}
				}
				return hashes
			}
		}
	}
	return nil
}

type Board struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Layer string `json:"layer,omitempty"`
}

type Point struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

type Rect struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

func Open(ctx context.Context, config Config, auth *session.Document, options OpenOptions) (*Automation, error) {
	automation, err := openSessionPage(ctx, config, auth, options)
	if err != nil {
		return nil, err
	}
	editor, err := automation.attachEditor(ctx, 90*time.Second)
	if err != nil {
		automation.Close()
		return nil, err
	}
	automation.Editor = editor
	if err := automation.waitEditorReady(ctx, 180*time.Second); err != nil {
		automation.Close()
		return nil, err
	}
	return automation, nil
}

func openSessionPage(ctx context.Context, config Config, auth *session.Document, options OpenOptions) (*Automation, error) {
	if auth == nil {
		loaded, err := LoadAuth(config)
		if err != nil {
			return nil, fmt.Errorf("读取墨刀登录态失败：%w", err)
		}
		auth = loaded
	}
	if err := auth.Validate(SessionPolicy(config)); err != nil {
		return nil, err
	}
	tag := options.Tag
	if tag == "" {
		tag = "capture"
	}
	profileDir, ephemeralProfileDir, err := resolveAutomationProfileDir(config.Paths.Profiles, tag)
	if err != nil {
		return nil, err
	}
	viewport := options.Viewport
	if viewport == nil {
		width, height, err := ParseSize(config.Browser.Viewport)
		if err != nil {
			if ephemeralProfileDir != "" {
				cleanupEphemeralProfile(ephemeralProfileDir)
			}
			return nil, err
		}
		viewport = &cdp.Viewport{Width: width, Height: height, DeviceScaleFactor: 1}
	}
	launchOpts := cdp.LaunchOptions{
		ChromePath:        config.Browser.ChromePath,
		UserDataDir:       profileDir,
		Headless:          options.Headless,
		Viewport:          viewport,
		Locale:            config.Browser.Locale,
		Timezone:          config.Browser.Timezone,
		DisableExtensions: true,
		Session:           auth,
		AllowedOrigins:    config.Browser.Origins,
		AutoInject:        true,
		DownloadDir:       config.Paths.Downloads,
	}
	browser, err := cdp.Launch(ctx, launchOpts)
	if err != nil && ephemeralProfileDir == "" &&
		(strings.Contains(err.Error(), "正在被另一个实例使用") || strings.Contains(err.Error(), "无法独占")) {
		fallbackDir, allocErr := allocateEphemeralProfileDir(config.Paths.Profiles, SafeName(tag))
		if allocErr == nil {
			ephemeralProfileDir = fallbackDir
			launchOpts.UserDataDir = fallbackDir
			browser, err = cdp.Launch(ctx, launchOpts)
		}
	}
	if err != nil {
		if ephemeralProfileDir != "" {
			cleanupEphemeralProfile(ephemeralProfileDir)
		}
		return nil, err
	}
	automation := &Automation{
		Config:              config,
		Auth:                auth,
		Browser:             browser,
		ephemeralProfileDir: ephemeralProfileDir,
	}
	page, err := browser.NewPage(ctx)
	if err != nil {
		automation.Close()
		return nil, err
	}
	automation.Page = page
	if err := page.SetViewport(ctx, *viewport); err != nil {
		automation.Close()
		return nil, err
	}
	automation.lastViewportW = viewport.Width
	automation.lastViewportH = viewport.Height
	// Inject before navigation. The shared browser also installs the origin-
	// scoped script for every newly attached target.
	if err := page.InjectSession(ctx, auth); err != nil {
		automation.Close()
		return nil, err
	}
	if err := page.Navigate(ctx, config.Browser.ShareURL); err != nil {
		automation.Close()
		return nil, err
	}
	return automation, nil
}

func (a *Automation) Close() {
	if a == nil {
		return
	}
	if a.Browser != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = a.Browser.Close()
		_ = ctx
	}
	if a.ephemeralProfileDir != "" {
		cleanupEphemeralProfile(a.ephemeralProfileDir)
		a.ephemeralProfileDir = ""
	}
}

func resolveAutomationProfileDir(profilesRoot, tag string) (profileDir string, ephemeralDir string, err error) {
	if err := os.MkdirAll(profilesRoot, 0o700); err != nil {
		return "", "", err
	}
	pruneEphemeralProfiles(profilesRoot)
	safeTag := SafeName(tag)
	primary := filepath.Join(profilesRoot, safeTag)
	if cdp.ProfileInUse(primary) {
		isolated, allocErr := allocateEphemeralProfileDir(profilesRoot, safeTag)
		if allocErr != nil {
			return "", "", allocErr
		}
		return isolated, isolated, nil
	}
	if err := os.MkdirAll(primary, 0o700); err != nil {
		return "", "", err
	}
	return primary, "", nil
}

func allocateEphemeralProfileDir(profilesRoot, safeTag string) (string, error) {
	base := filepath.Join(profilesRoot, fmt.Sprintf("%s-ephemeral-%d", safeTag, os.Getpid()))
	if !cdp.ProfileInUse(base) {
		_ = os.RemoveAll(base)
		if err := os.MkdirAll(base, 0o700); err != nil {
			return "", err
		}
		return base, nil
	}
	for seq := 2; seq <= 32; seq++ {
		candidate := filepath.Join(profilesRoot, fmt.Sprintf("%s-%d-ephemeral-%d", safeTag, seq, os.Getpid()))
		if cdp.ProfileInUse(candidate) {
			continue
		}
		_ = os.RemoveAll(candidate)
		if err := os.MkdirAll(candidate, 0o700); err != nil {
			return "", err
		}
		return candidate, nil
	}
	return "", fmt.Errorf("无法分配可用的临时 Chrome profile 目录")
}

func pruneEphemeralProfiles(profilesRoot string) {
	entries, err := os.ReadDir(profilesRoot)
	if err != nil {
		return
	}
	const marker = "-ephemeral-"
	for _, entry := range entries {
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		name := entry.Name()
		idx := strings.LastIndex(name, marker)
		if idx <= 0 {
			continue
		}
		pid, err := strconv.Atoi(name[idx+len(marker):])
		if err != nil || pid <= 0 || pid == os.Getpid() || modaoProcessAlive(pid) {
			continue
		}
		candidate := filepath.Join(profilesRoot, name)
		if cdp.ProfileInUse(candidate) {
			continue
		}
		_ = os.RemoveAll(candidate)
	}
}

func cleanupEphemeralProfile(dir string) {
	if strings.TrimSpace(dir) == "" {
		return
	}
	for range 5 {
		if err := os.RemoveAll(dir); err == nil {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (a *Automation) attachEditor(ctx context.Context, timeout time.Duration) (cdp.Page, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	freshAttacher, hasFresh := a.Browser.(cdp.FreshAttacher)
	attacher, hasAttacher := a.Browser.(cdp.Attacher)
	frameAttacher, hasFrame := a.Page.(cdp.FrameAttacher)
	if !hasFresh && !hasAttacher && !hasFrame {
		return nil, fmt.Errorf("共享 CDP 实现没有提供 Attacher，无法附着跨站编辑器 iframe")
	}
	deadline := time.Now().Add(timeout)
	for {
		if hasFrame {
			if editor, err := frameAttacher.AttachFrame(ctx, "ps.modao.cc"); err == nil {
				if isEditorURL(editor.URL()) {
					return editor, nil
				}
			}
		}
		var targets []cdp.TargetInfo
		if lister, ok := a.Browser.(cdp.TargetLister); ok {
			targets = lister.Targets()
		} else {
			var response struct {
				TargetInfos []cdp.TargetInfo `json:"targetInfos"`
			}
			if err := a.Browser.Call(ctx, "Target.getTargets", nil, &response); err == nil {
				targets = response.TargetInfos
			}
		}
		{
			for _, target := range targets {
				if !isEditorURL(target.URL) {
					continue
				}
				if target.Type != "iframe" && target.Type != "page" {
					continue
				}
				var page cdp.Page
				var attachErr error
				if hasFresh {
					page, attachErr = freshAttacher.AttachFresh(ctx, target.ID)
				} else {
					page, attachErr = attacher.Attach(ctx, target.ID)
				}
				if attachErr == nil {
					return page, nil
				}
			}
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%s 内没有附着到 ps.modao.cc 编辑器 iframe", timeout)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func isEditorURL(rawURL string) bool {
	parsed, err := url.Parse(rawURL)
	return err == nil && parsed.Scheme == "https" && parsed.Hostname() == "ps.modao.cc" &&
		strings.HasPrefix(parsed.Path, "/app/design/")
}

func (a *Automation) waitEditorReady(ctx context.Context, timeout time.Duration) error {
	_, err := waitEditorDocumentReady(ctx, a.Editor, timeout)
	return err
}

type editorReadiness struct {
	URL           string   `json:"url"`
	Title         string   `json:"title"`
	ReadyState    string   `json:"readyState"`
	ObjectRows    int      `json:"objectRows"`
	Canvases      int      `json:"canvases"`
	Loading       []string `json:"loading"`
	LoginMarkers  []string `json:"loginMarkers"`
	EngineError   bool     `json:"engineError"`
	BodyLength    int      `json:"bodyLength"`
	BodyPreview   string   `json:"bodyPreview"`
	FontsStatus   string   `json:"fontsStatus"`
	LayerSelected *struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"layerSelected"`
}

func (state editorReadiness) Ready() bool {
	return state.ObjectRows > 0 && len(state.Loading) == 0 &&
		len(state.LoginMarkers) == 0 && !state.EngineError
}

func readEditorReadiness(ctx context.Context, editor cdp.Page) (editorReadiness, error) {
	raw, err := editor.Evaluate(ctx, `JSON.stringify((() => {
	  const all = [];
	  const visit = (root) => {
	    for (const node of root.querySelectorAll('*')) {
	      all.push(node);
	      if (node.shadowRoot) visit(node.shadowRoot);
	    }
	  };
	  visit(document);
	  const visible = (node) => {
	    const rect = node.getBoundingClientRect();
	    return rect.width > 0 && rect.height > 0;
	  };
	  const leafText = all
	    .filter((node) => node.children.length === 0)
	    .map((node) => ({text:(node.textContent || '').trim(), visible:visible(node)}))
	    .filter((item) => item.text);
	  const body = document.body?.innerText || '';
	  const selected =
	    all.find((node) => String(node.className || '').split(/\s+/).includes('object-row__selected')) ||
	    all.find((node) => String(node.className || '').includes('tree-node-selected'));
	  return {
	    url: location.origin + location.pathname,
	    title: document.title,
	    readyState: document.readyState,
	    objectRows: all.filter((node) => String(node.className || '').split(/\s+/).includes('object-row')).length,
	    canvases: all.filter((node) => node.tagName === 'CANVAS').length,
	    loading: leafText.filter((item) =>
	      item.visible && /^(文档初始化|加载用户配置|文档数据解析|字体数据加载|首次绘制)$/.test(item.text))
	      .map((item) => item.text),
	    loginMarkers: ['注册或登录','登录墨刀','扫码登录','手机号登录','立即登录','您还没有登录']
	      .filter((text) => body.includes(text)),
	    engineError: /遇到未知异常|F_Get cmdNum timed out/.test(body),
	    bodyLength: body.length,
	    bodyPreview: body.replace(/\s+/g, ' ').slice(0, 600),
	    fontsStatus: document.fonts?.status || '',
		    layerSelected: selected
		      ? {id:selected.id || '', name:(selected.querySelector?.('.object-row--layername')?.innerText || '').trim()}
		      : null
	  };
	})())`)
	if err != nil {
		return editorReadiness{}, err
	}
	var payload string
	if err := json.Unmarshal(raw, &payload); err != nil {
		return editorReadiness{}, err
	}
	var state editorReadiness
	if err := json.Unmarshal([]byte(payload), &state); err != nil {
		return editorReadiness{}, err
	}
	state.URL = redactURL(state.URL)
	state.BodyPreview = sanitizeProbeText(state.BodyPreview)
	return state, nil
}

func waitEditorDocumentReady(ctx context.Context, editor cdp.Page, timeout time.Duration) (editorReadiness, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	deadline := time.Now().Add(timeout)
	var last editorReadiness
	var lastErr error
	readyStreak := 0
	for {
		state, err := readEditorReadiness(ctx, editor)
		if err == nil {
			last, lastErr = state, nil
			if len(state.LoginMarkers) > 0 {
				return state, fmt.Errorf("墨刀登录态失效：%s", strings.Join(state.LoginMarkers, " / "))
			}
			if state.EngineError {
				return state, fmt.Errorf("墨刀文档引擎报错或命令超时：%s", state.BodyPreview)
			}
			if state.Ready() {
				readyStreak++
				if readyStreak >= 2 {
					return state, nil
				}
			} else {
				readyStreak = 0
			}
		} else {
			lastErr = err
			readyStreak = 0
		}
		if time.Now().After(deadline) {
			if lastErr != nil && last.Title == "" {
				return last, fmt.Errorf("编辑器 frame 未就绪：%w", lastErr)
			}
			return last, fmt.Errorf(
				"文档未就绪：title=%q rows=%d loading=%v body=%q",
				last.Title, last.ObjectRows, last.Loading, snippet(last.BodyPreview, 240),
			)
		}
		select {
		case <-ctx.Done():
			return last, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func snippet(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	return value[:limit] + "..."
}

func (a *Automation) Boards(ctx context.Context, filter string) ([]Board, error) {
	expression := `(async () => {` + treeScrollerLookup + `
	  if (scroller) scroller.scrollTop = 0;
	  await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
	  const found = new Map();
	  for (let i = 0; i < 500; i++) {
	    for (const row of document.querySelectorAll('.object-row')) {
	      const name = (row.querySelector('.object-row--layername')?.innerText || '').trim();
	      if (!row.id || !name) continue;
	      found.set(row.id, { id: row.id, name, layer: String(row.className || '') });
	    }
	    if (!scroller) break;
	    const before = scroller.scrollTop;
	    scroller.scrollTop = before + 350;
	    await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
	    if (scroller.scrollTop === before) break;
	  }
	  return [...found.values()];
	})()`
	var boards []Board
	if err := a.evaluateInto(ctx, a.Editor, expression, &boards); err != nil {
		return nil, err
	}
	if len(boards) == 0 {
		return nil, fmt.Errorf("没有枚举到任何图层行")
	}
	filter = strings.TrimSpace(filter)
	if filter != "" {
		total := len(boards)
		filtered := boards[:0]
		for _, board := range boards {
			if strings.Contains(board.Name, filter) || strings.Contains(board.ID, filter) {
				filtered = append(filtered, board)
			}
		}
		boards = filtered
		if len(boards) == 0 {
			return nil, fmt.Errorf("已枚举 %d 个图层，但没有匹配 %q 的名称或节点 id", total, filter)
		}
	}
	return boards, nil
}

// SelectPage selects an exact page-tree label and verifies the editor has a
// non-empty, stable layer tree before returning. It never falls back to a
// similarly named page.
func (a *Automation) SelectPage(ctx context.Context, pageName string) error {
	pageName = strings.TrimSpace(pageName)
	if pageName == "" {
		return fmt.Errorf("页面名称不能为空")
	}
	var pageState struct {
		Found          bool     `json:"found"`
		Text           string   `json:"text"`
		Selected       bool     `json:"selected"`
		CandidateCount int      `json:"candidateCount"`
		VisiblePages   []string `json:"visiblePages"`
		X              float64  `json:"x"`
		Y              float64  `json:"y"`
	}
	if err := a.evaluateInto(ctx, a.Editor, fmt.Sprintf(`(() => {
	  const wanted = %q;
	  const clean = (value) => (value || '').replace(/\s+/g, ' ').trim();
	  const all = [];
	  const visit = (root) => {
	    for (const node of root.querySelectorAll('*')) {
	      all.push(node);
	      if (node.shadowRoot) visit(node.shadowRoot);
	    }
	  };
	  visit(document);
	  const visible = (node) => {
	    const rect = node.getBoundingClientRect();
	    return rect.width > 0 && rect.height > 0;
	  };
	  const labels = all.filter((node) =>
	    String(node.className || '').includes('label-editable--value') &&
	    clean(node.textContent) === wanted && visible(node));
	  const treeNodes = all.filter((node) =>
	    /(^|\s)tree-node($|\s)|tree-node-selected/.test(String(node.className || '')) &&
	    clean(node.textContent) === wanted && visible(node));
	  const nodes = labels.length > 0 ? labels : treeNodes;
	  const visiblePages = all
	    .filter((node) => String(node.className || '').includes('label-editable--value') && visible(node))
	    .map((node) => clean(node.textContent))
	    .filter(Boolean);
	  if (nodes.length === 0) {
	    return {found:false, text:'', selected:false, candidateCount:0, visiblePages:[...new Set(visiblePages)].slice(0,30)};
	  }
	  nodes.sort((a,b) => {
	    const ar = a.getBoundingClientRect(), br = b.getBoundingClientRect();
	    return ar.width * ar.height - br.width * br.height;
	  });
	  const node = nodes[0];
	  const selectedNode = node.closest('.tree-node-selected, [aria-selected="true"]');
	  node.scrollIntoView({block:'center'});
	  const rect = node.getBoundingClientRect();
	  return {
	    found:true,
	    text:clean(node.textContent),
	    selected:Boolean(selectedNode),
	    candidateCount:nodes.length,
	    visiblePages:[...new Set(visiblePages)].slice(0,30),
	    x:rect.x + rect.width / 2,
	    y:rect.y + rect.height / 2
	  };
	})()`, pageName), &pageState); err != nil {
		return err
	}
	if !pageState.Found {
		return fmt.Errorf("页面树里找不到精确名称 %q；可见页面：%v", pageName, pageState.VisiblePages)
	}
	if pageState.CandidateCount != 1 {
		return fmt.Errorf("页面名称 %q 不唯一（命中 %d 个可见节点），拒绝猜测", pageName, pageState.CandidateCount)
	}
	if !pageState.Selected {
		if err := a.Click(ctx, a.Editor, Point{X: pageState.X, Y: pageState.Y}); err != nil {
			return err
		}
	}
	requiredStreak := 2
	if pageState.Selected {
		// Page is already selected; one live readiness verification confirms no
		// loading overlay or engine error without burning an extra 500ms sleep.
		requiredStreak = 1
	}
	var last editorPageState
	var lastErr error
	readyStreak := 0
	deadline := time.Now().Add(45 * time.Second)
	for {
		state, err := readEditorPageState(ctx, a.Editor)
		last, lastErr = state, err
		if err == nil {
			if pageSelectionMatches(state.SelectedPages, pageName) && state.ObjectRows > 0 && len(state.Loading) == 0 && !state.EngineError {
				readyStreak++
				if readyStreak >= requiredStreak {
					a.activePage = pageName
					return nil
				}
			} else {
				readyStreak = 0
			}
		} else {
			readyStreak = 0
		}
		if time.Now().After(deadline) {
			if lastErr != nil {
				return fmt.Errorf("页面 %q 选择后未就绪：%w", pageName, lastErr)
			}
			return fmt.Errorf(
				"页面 %q 选择后未就绪：selected=%v rows=%d loading=%v",
				pageName, last.SelectedPages, last.ObjectRows, last.Loading,
			)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
}

type editorPageState struct {
	SelectedPages []string `json:"selectedPages"`
	ObjectRows    int      `json:"objectRows"`
	Loading       []string `json:"loading"`
	EngineError   bool     `json:"engineError"`
}

func readEditorPageState(ctx context.Context, editor cdp.Page) (editorPageState, error) {
	raw, err := editor.Evaluate(ctx, `JSON.stringify((() => {
	  const clean = (value) => (value || '').replace(/\s+/g, ' ').trim();
	  const all = [];
	  const visit = (root) => {
	    for (const node of root.querySelectorAll('*')) {
	      all.push(node);
	      if (node.shadowRoot) visit(node.shadowRoot);
	    }
	  };
	  visit(document);
	  const visible = (node) => {
	    const rect = node.getBoundingClientRect();
	    return rect.width > 0 && rect.height > 0;
	  };
	  const body = document.body?.innerText || '';
	  return {
	    selectedPages: all.filter((node) => {
	      const className = String(node.className || '');
	      return (className.split(/\s+/).includes('tree-node-selected') ||
	        node.getAttribute?.('aria-selected') === 'true') && visible(node);
	    }).map((node) => clean(node.textContent)).filter(Boolean),
	    objectRows: all.filter((node) => String(node.className || '').split(/\s+/).includes('object-row')).length,
	    loading: all.filter((node) => node.children.length === 0 && visible(node) &&
	      /^(文档初始化|加载用户配置|文档数据解析|字体数据加载|首次绘制)$/.test(clean(node.textContent)))
	      .map((node) => clean(node.textContent)),
	    engineError: /遇到未知异常|F_Get cmdNum timed out/.test(body)
	  };
	})())`)
	if err != nil {
		return editorPageState{}, err
	}
	var payload string
	if err := json.Unmarshal(raw, &payload); err != nil {
		return editorPageState{}, err
	}
	var state editorPageState
	if err := json.Unmarshal([]byte(payload), &state); err != nil {
		return editorPageState{}, err
	}
	return state, nil
}

func pageSelectionMatches(selected []string, wanted string) bool {
	wanted = strings.TrimSpace(wanted)
	for _, value := range selected {
		if strings.TrimSpace(value) == wanted {
			return true
		}
	}
	return false
}

func (a *Automation) Probe(ctx context.Context) (map[string]any, error) {
	expression := `JSON.stringify({
	  url: location.href,
	  title: document.title,
	  objectRows: document.querySelectorAll('.object-row').length,
	  canvases: document.querySelectorAll('canvas').length,
	  devMode: !!document.querySelector('.right-panel--tab-d2c-arrow'),
	  text: (document.body?.innerText || '').replace(/\s+/g, ' ').slice(0, 800)
	})`
	var payload string
	raw, err := a.Editor.Evaluate(ctx, expression)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(payload), &result); err != nil {
		return nil, err
	}
	if rawURL, ok := result["url"].(string); ok {
		result["url"] = redactURL(rawURL)
	}
	if text, ok := result["text"].(string); ok {
		result["text"] = sanitizeProbeText(text)
	}
	result["pageUrl"] = redactURL(a.Page.URL())
	result["editorTarget"] = a.Editor.ID()
	return result, nil
}

func (a *Automation) ensureDevMode(ctx context.Context) error {
	state, err := readEditorReadiness(ctx, a.Editor)
	if err != nil {
		return err
	}
	if !state.Ready() {
		if err := a.waitEditorReady(ctx, 90*time.Second); err != nil {
			return err
		}
	}
	hasArrow, err := a.hasSelector(ctx, a.Editor, ".right-panel--tab-d2c-arrow")
	if err != nil {
		return err
	}
	if !hasArrow {
		var clicked bool
		if err := a.evaluateInto(ctx, a.Editor, `(() => {
		  const button = document.querySelector('[aria-label="Dev Mode"]');
		  if (!button) return false;
		  const rect = button.getBoundingClientRect();
		  const init = {bubbles:true, cancelable:true, clientX:rect.x+rect.width/2, clientY:rect.y+rect.height/2, button:0};
		  button.dispatchEvent(new PointerEvent('pointerdown', {...init, pointerId:1, isPrimary:true}));
		  button.dispatchEvent(new MouseEvent('mousedown', init));
		  button.dispatchEvent(new PointerEvent('pointerup', {...init, pointerId:1, isPrimary:true}));
		  button.dispatchEvent(new MouseEvent('mouseup', init));
		  button.dispatchEvent(new MouseEvent('click', init));
		  return true;
		})()`, &clicked); err != nil {
			return fmt.Errorf("点击研发模式失败：%w", err)
		}
		if !clicked {
			return fmt.Errorf("找不到研发模式按钮")
		}
		if err := a.waitCondition(ctx, 30*time.Second, func() (bool, error) {
			return a.hasSelector(ctx, a.Editor, ".right-panel--tab-d2c-arrow")
		}); err != nil {
			return fmt.Errorf("研发模式未就绪：%w", err)
		}
	}
	return nil
}

func (a *Automation) EnsureD2CPlus(ctx context.Context) error {
	if err := a.ensureDevMode(ctx); err != nil {
		return err
	}
	modeReady, err := a.d2cPlusModeReady(ctx)
	if err != nil {
		return err
	}
	if modeReady {
		return nil
	}
	if err := a.clickSelector(ctx, a.Editor, ".right-panel--tab-d2c-arrow"); err != nil {
		return fmt.Errorf("打开 D2C 下拉失败：%w", err)
	}
	if err := a.waitCondition(ctx, 10*time.Second, func() (bool, error) {
		return a.evaluateBool(ctx, a.Editor, `[...document.querySelectorAll('.px-select-dropdown--item')].some(e => (e.textContent || '').includes('⁺') && e.getBoundingClientRect().height > 0)`)
	}); err != nil {
		return fmt.Errorf("D2C⁺ 下拉项未出现：%w", err)
	}
	point, err := a.findPoint(ctx, a.Editor, `(() => {
	  const item = [...document.querySelectorAll('.px-select-dropdown--item')].find(e => (e.textContent || '').includes('⁺') && e.getBoundingClientRect().height > 0);
	  if (!item) return null;
	  const r = item.getBoundingClientRect();
	  return {x:r.x+r.width/2,y:r.y+r.height/2};
	})()`)
	if err != nil || point == nil {
		return fmt.Errorf("D2C⁺ 下拉项不可见")
	}
	if err := a.Click(ctx, a.Editor, *point); err != nil {
		return err
	}
	if err := a.waitCondition(ctx, 10*time.Second, func() (bool, error) {
		return a.d2cPlusModeReady(ctx)
	}); err != nil {
		return fmt.Errorf("D2C⁺ 模式未就绪：%w", err)
	}
	return nil
}

func (a *Automation) d2cPlusModeReady(ctx context.Context) (bool, error) {
	return a.evaluateBool(ctx, a.Editor, `(() => {
	  /* modao:d2c-plus-mode-ready */
	  const group = document.querySelector('.right-panel--tab-d2c-group');
	  if (!group) return false;
	  const rect = group.getBoundingClientRect();
	  if (rect.width <= 0 || rect.height <= 0) return false;
	  const text = (group.textContent || '').replace(/\s+/g, ' ').trim();
	  return /D2C\s*⁺/.test(text);
	})()`)
}

const treeListReadyTimeout = 15 * time.Second

func (a *Automation) ExpandTree(ctx context.Context, expandIDs ...string) error {
	if err := a.waitTreeListReady(ctx, treeListReadyTimeout); err != nil {
		return err
	}
	expandedAny := false
	pageKey := a.activePage
	if a.legacyExpandedPages == nil {
		a.legacyExpandedPages = map[string]bool{}
	}
	if !a.legacyExpandedPages[pageKey] {
		// Single virtual-tree walk to find any folded legacy container rows instead of
		// 6 full top-to-bottom scroll passes on every target.
		legacyNames := map[string]bool{"AI TOOL": true, "1440": true, "1280": true}
		var foldedLegacyIDs []string
		_, scanErr := a.findTreeRowID(ctx, func(row treeRowSnapshot) bool {
			if row.Folded && legacyNames[row.Name] {
				foldedLegacyIDs = append(foldedLegacyIDs, row.ID)
			}
			return false
		})
		if scanErr != nil {
			return scanErr
		}
		for _, legacyID := range foldedLegacyIDs {
			found, err := a.expandRow(ctx, legacyID, "", 0)
			if err != nil {
				return err
			}
			if found {
				expandedAny = true
			}
		}
		a.legacyExpandedPages[pageKey] = true
	}
	for _, id := range expandIDs {
		if strings.TrimSpace(id) == "" {
			continue
		}
		found, err := a.expandRow(ctx, id, "", 0)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("图层树里找不到待展开父图层 %s", id)
		}
		expandedAny = true
	}
	if expandedAny {
		if err := a.waitTreeListReady(ctx, treeListReadyTimeout); err != nil {
			return err
		}
	}
	return nil
}

func (a *Automation) waitTreeListReady(ctx context.Context, timeout time.Duration) error {
	if timeout <= 0 {
		return fmt.Errorf("等待 D2C 图层树超时参数无效")
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stable := 0
	var last editorReadiness
	var lastErr error
	for {
		state, err := readEditorReadiness(waitCtx, a.Editor)
		if err == nil {
			last, lastErr = state, nil
			if len(state.LoginMarkers) > 0 {
				return fmt.Errorf("墨刀登录态失效：%s", strings.Join(state.LoginMarkers, " / "))
			}
			if state.EngineError {
				return fmt.Errorf("墨刀文档引擎报错或命令超时：%s", snippet(state.BodyPreview, 240))
			}
			if state.ObjectRows > 0 && len(state.Loading) == 0 {
				if _, resetErr := a.resetTreeList(waitCtx); resetErr != nil {
					lastErr = resetErr
					stable = 0
				} else if snapshot, snapshotErr := a.readTreeListSnapshot(waitCtx); snapshotErr != nil {
					lastErr = snapshotErr
					stable = 0
				} else {
					rows := 0
					for _, row := range snapshot.Rows {
						if row.Connected && row.ID != "" {
							rows++
						}
					}
					if rows > 0 {
						stable++
						if stable >= 2 {
							return nil
						}
					} else {
						stable = 0
					}
				}
			} else {
				stable = 0
			}
		} else {
			lastErr = err
			stable = 0
		}
		if waitCtx.Err() != nil {
			if lastErr != nil {
				return fmt.Errorf("等待 D2C 图层树非空失败：%w", lastErr)
			}
			return fmt.Errorf(
				"等待 D2C 图层树非空超时（%s）：rows=%d loading=%v",
				timeout, last.ObjectRows, last.Loading,
			)
		}
		select {
		case <-waitCtx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (a *Automation) expandRow(ctx context.Context, id, name string, occurrence int) (bool, error) {
	row, found, err := a.locateTreeRow(ctx, id, name, occurrence)
	if err != nil {
		return false, err
	}
	if !found {
		return false, nil
	}
	if !row.Connected {
		return false, fmt.Errorf("父图层 %s 的 DOM 节点已断开，拒绝使用旧坐标", row.ID)
	}
	// exbtn_fold is the folded-state control. A row without it is already
	// expanded (or is a leaf), so it must not be clicked again on a warm run.
	if !row.Folded {
		return true, nil
	}
	if row.FoldPoint == nil {
		return false, fmt.Errorf("父图层 %s 的展开按钮不可见，拒绝使用过期坐标", row.ID)
	}
	if err := a.Click(ctx, a.Editor, *row.FoldPoint); err != nil {
		return false, fmt.Errorf("点击父图层 %s 的展开按钮失败：%w", row.ID, err)
	}
	if err := a.waitCondition(ctx, 3*time.Second, func() (bool, error) {
		current, found, err := a.locateTreeRow(ctx, row.ID, "", 0)
		if err != nil {
			return false, err
		}
		return found && !current.Folded, nil
	}); err != nil {
		return false, fmt.Errorf("父图层 %s 未能展开：%w", row.ID, err)
	}
	return true, nil
}

func (a *Automation) rowCount(ctx context.Context) (int, error) {
	raw, err := a.Editor.Evaluate(ctx, `document.querySelectorAll('.object-row').length`)
	if err != nil {
		return 0, err
	}
	var count int
	if err := json.Unmarshal(raw, &count); err != nil {
		return 0, err
	}
	return count, nil
}

func (a *Automation) FindRow(ctx context.Context, boardID, boardName string) (Point, error) {
	row, found, err := a.locateTreeRow(ctx, boardID, boardName, 0)
	if err != nil {
		return Point{}, err
	}
	if !found {
		return Point{}, fmt.Errorf("图层树里找不到 %s (%s)", boardName, boardID)
	}
	if row.SelectPoint == nil {
		return Point{}, fmt.Errorf("图层树已找到 %s (%s)，但虚拟列表没有给出可视点击坐标", boardName, boardID)
	}
	return *row.SelectPoint, nil
}

// findExpandedRow returns a fresh location for an exact ID after expanding its
// ancestors. Slice keeps its exact-ID recovery on readiness errors; screenshots
// allow recovery only from a stale explicit parent chain.
func (a *Automation) findExpandedRow(ctx context.Context, id, name string, parents []string, recoverWithoutParents bool) (Point, error) {
	expandErr := a.ExpandTree(ctx, parents...)
	if err := ctx.Err(); err != nil {
		return Point{}, err
	}
	if expandErr != nil && (id == "" || (len(parents) == 0 && !recoverWithoutParents)) {
		return Point{}, expandErr
	}
	point, err := a.FindRow(ctx, id, name)
	if err != nil && expandErr != nil {
		return Point{}, expandErr
	}
	if err != nil && id != "" && len(parents) == 0 && ctx.Err() == nil {
		_ = a.expandFoldedRowsUntilTarget(ctx, id, name, 10)
		return a.FindRow(ctx, id, name)
	}
	return point, err
}

type treeRowSnapshot struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Connected   bool   `json:"connected"`
	Selected    bool   `json:"selected"`
	Folded      bool   `json:"folded"`
	SelectPoint *Point `json:"selectPoint"`
	FoldPoint   *Point `json:"foldPoint"`
}

type treeListSnapshot struct {
	Scroller     bool              `json:"scroller"`
	ScrollTop    float64           `json:"scrollTop"`
	ScrollHeight float64           `json:"scrollHeight"`
	ClientHeight float64           `json:"clientHeight"`
	Rows         []treeRowSnapshot `json:"rows"`
}

const treeScrollerLookup = `
  const firstTreeRow = document.querySelector('.object-row');
  const scroller = firstTreeRow?.closest('.virtual-scroller--wrapper') || firstTreeRow?.closest('.virtual-scroller');
`

const treeListSnapshotExpression = `(() => {` + treeScrollerLookup + `
  /* modao:tree-list */
  const rows = [...document.querySelectorAll('.object-row')].map((row) => {
    const rect = row.getBoundingClientRect();
    const fold = row.querySelector('[data-testid="exbtn_fold"]');
    const foldRect = fold?.getBoundingClientRect();
    const inViewport = rect.width > 0 && rect.height > 0 && rect.bottom > 32 && rect.top < innerHeight - 32;
    return {
      id: row.id || '',
      name: (row.querySelector('.object-row--layername')?.innerText || '').replace(/\s+/g, ' ').trim(),
      connected: row.isConnected,
      selected: String(row.className || '').split(/\s+/).some((name) => /selected$/.test(name)),
      folded: !!fold,
      selectPoint: inViewport ? {
        x: rect.x + Math.min(60, rect.width / 2),
        y: (Math.max(rect.top, 32) + Math.min(rect.bottom, innerHeight - 32)) / 2
      } : null,
	      foldPoint: fold && inViewport && foldRect.top >= 0 && foldRect.bottom <= innerHeight &&
	        foldRect.width > 0 && foldRect.height > 0 ? {
        x: foldRect.x + foldRect.width / 2,
        y: foldRect.y + foldRect.height / 2
      } : null
    };
	  }).filter((row) => row.id);
  return {
    scroller: !!scroller,
    scrollTop: scroller?.scrollTop || 0,
    scrollHeight: scroller?.scrollHeight || 0,
    clientHeight: scroller?.clientHeight || 0,
    rows
  };
})()`

func (a *Automation) readTreeListSnapshot(ctx context.Context) (treeListSnapshot, error) {
	var snapshot treeListSnapshot
	if err := a.evaluateInto(ctx, a.Editor, treeListSnapshotExpression, &snapshot); err != nil {
		return treeListSnapshot{}, err
	}
	return snapshot, nil
}

func (a *Automation) resetTreeList(ctx context.Context) (bool, error) {
	return a.evaluateBool(ctx, a.Editor, `(async () => {`+treeScrollerLookup+`
	  /* modao:tree-reset */
	  if (!scroller) return false;
	  scroller.scrollTop = 0;
	  await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
	  return true;
	})()`)
}

func (a *Automation) scrollTreeList(ctx context.Context, top float64) (bool, error) {
	return a.evaluateBool(ctx, a.Editor, fmt.Sprintf(`(async () => {`+treeScrollerLookup+`
	  /* modao:tree-scroll */
	  if (!scroller) return false;
	  scroller.scrollTop = %g;
	  await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
	  return true;
	})()`, top))
}

func (a *Automation) focusTreeRow(ctx context.Context, id string) error {
	focused, err := a.evaluateBool(ctx, a.Editor, fmt.Sprintf(`(async () => {
	  /* modao:tree-focus */
	  const row = [...document.querySelectorAll('.object-row')].find((node) => node.id === %q);
	  if (!row) return false;
	  row.scrollIntoView({block:'center'});
	  await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
	  return true;
	})()`, id))
	if err != nil {
		return err
	}
	if !focused {
		return fmt.Errorf("虚拟列表中找不到待定位图层 %s", id)
	}
	time.Sleep(120 * time.Millisecond)
	return nil
}

// findTreeRowID walks the virtual list without retaining coordinates across scrolls.
func (a *Automation) findTreeRowID(ctx context.Context, match func(treeRowSnapshot) bool) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	hasScroller, err := a.resetTreeList(ctx)
	if err != nil {
		return "", fmt.Errorf("重置图层虚拟列表失败：%w", err)
	}
	seen := map[string]struct{}{}
	var scrollFrom float64
	const maxSnapshots = 500
	for iteration := 0; iteration < maxSnapshots && ctx.Err() == nil; iteration++ {
		snapshot, err := a.readTreeListSnapshot(ctx)
		if err != nil {
			return "", fmt.Errorf("读取图层虚拟列表失败：%w", err)
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		for _, row := range snapshot.Rows {
			if !row.Connected || row.ID == "" {
				continue
			}
			if _, exists := seen[row.ID]; exists {
				continue
			}
			seen[row.ID] = struct{}{}
			if match(row) {
				return row.ID, nil
			}
		}
		maxTop := snapshot.ScrollHeight - snapshot.ClientHeight
		if !hasScroller || !snapshot.Scroller || maxTop-snapshot.ScrollTop <= 1 || iteration+1 == maxSnapshots {
			break
		}
		// scrollTreeList waits for two animation frames, but only the next
		// snapshot can confirm that assigning scrollTop actually moved the list.
		if iteration > 0 && snapshot.ScrollTop <= scrollFrom+1 {
			break
		}
		scrollFrom = snapshot.ScrollTop
		step := max(240, min(600, snapshot.ClientHeight*0.75))
		moved, err := a.scrollTreeList(ctx, min(maxTop, scrollFrom+step))
		if err != nil {
			return "", fmt.Errorf("滚动图层虚拟列表失败：%w", err)
		}
		if !moved {
			break
		}
	}
	return "", ctx.Err()
}

func (a *Automation) locateTreeRow(ctx context.Context, id, name string, occurrence int) (treeRowSnapshot, bool, error) {
	nameOccurrence := 0
	matchedID, err := a.findTreeRowID(ctx, func(row treeRowSnapshot) bool {
		if id != "" {
			return row.ID == id
		}
		if row.Name != name {
			return false
		}
		matches := nameOccurrence == occurrence
		nameOccurrence++
		return matches
	})
	if err != nil || matchedID == "" {
		return treeRowSnapshot{}, false, err
	}
	if err := a.focusTreeRow(ctx, matchedID); err != nil {
		return treeRowSnapshot{}, false, err
	}
	focused, err := a.readTreeListSnapshot(ctx)
	if err != nil {
		return treeRowSnapshot{}, false, err
	}
	for _, candidate := range focused.Rows {
		if candidate.Connected && candidate.ID == matchedID {
			return candidate, true, nil
		}
	}
	return treeRowSnapshot{}, false, fmt.Errorf("图层 %s 已命中但滚动后从虚拟列表消失，拒绝使用过期坐标", matchedID)
}

func (a *Automation) selectTreeRow(ctx context.Context, id, name string) error {
	row, found, err := a.locateTreeRow(ctx, id, name, 0)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("图层树里找不到 %s (%s)", name, id)
	}
	if !row.Connected {
		return fmt.Errorf("图层 %s 的 DOM 节点已断开，拒绝使用旧坐标", id)
	}
	if row.Selected {
		if err := a.clearTreeSelection(ctx, id); err != nil {
			return err
		}
		row, found, err = a.locateTreeRow(ctx, id, name, 0)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("取消选中后重新定位图层 %s 失败", id)
		}
	}
	if row.SelectPoint == nil {
		return fmt.Errorf("目标图层 %s 已定位但点击坐标不可见", id)
	}
	if err := a.Click(ctx, a.Editor, *row.SelectPoint); err != nil {
		return fmt.Errorf("点击目标图层 %s 失败：%w", id, err)
	}
	if err := a.waitCondition(ctx, 10*time.Second, func() (bool, error) {
		selectedID, err := a.readSelectedTreeRowID(ctx)
		if err != nil {
			return false, err
		}
		return selectedID == id, nil
	}); err != nil {
		return fmt.Errorf(
			"目标画板 %s 未被选中：%w（%s）",
			id, err, a.treeSelectionDiagnostic(ctx),
		)
	}
	return nil
}

func (a *Automation) clearTreeSelection(ctx context.Context, id string) error {
	modeReady, err := a.d2cPlusModeReady(ctx)
	if err != nil {
		return fmt.Errorf("清空图层选择前无法确认 D2C⁺ 模式：%w", err)
	}
	if !modeReady {
		return fmt.Errorf("清空图层选择前 D2C⁺ 模式未就绪")
	}
	if err := a.pressEscape(ctx); err != nil {
		return fmt.Errorf("发送 Escape 清空图层选择失败：%w", err)
	}
	if err := a.waitCondition(ctx, 2*time.Second, func() (bool, error) {
		selectedID, err := a.readSelectedTreeRowID(ctx)
		if err != nil {
			return false, err
		}
		return selectedID == "", nil
	}); err != nil {
		// When shareUrl carried ?item-id=<target>, initial keyboard focus may not
		// be on the canvas, so Escape is ignored. Click a safe corner of the canvas
		// (to hand focus to WebGL canvas and deselect) then press Escape again,
		// only when the parent context is still live (preserving fast unit-test bounds).
		if ctx.Err() == nil {
			if corner, cornerErr := a.findPoint(ctx, a.Editor, `(() => {
			  const canvas = document.querySelector('canvas');
			  if (!canvas) return null;
			  const r = canvas.getBoundingClientRect();
			  if (r.width < 40 || r.height < 40) return null;
			  return {x: r.x + 12, y: r.y + 12};
			})()`); cornerErr == nil && corner != nil {
				_ = a.Click(ctx, a.Editor, *corner)
				time.Sleep(150 * time.Millisecond)
			}
			_, _ = a.Editor.Evaluate(ctx, `(() => {
			  if (document.activeElement && typeof document.activeElement.blur === 'function') {
			    document.activeElement.blur();
			  }
			  const canvas = document.querySelector('canvas');
			  if (canvas) {
			    if (!canvas.hasAttribute('tabindex')) canvas.setAttribute('tabindex', '-1');
			    canvas.focus?.();
			  }
			})()`)
			if escErr := a.pressEscape(ctx); escErr == nil {
				err = a.waitCondition(ctx, 2*time.Second, func() (bool, error) {
					selectedID, readErr := a.readSelectedTreeRowID(ctx)
					if readErr != nil {
						return false, readErr
					}
					return selectedID == "", nil
				})
			}
			if err != nil && ctx.Err() == nil && id != "" {
				if stillSelected, readErr := a.readSelectedTreeRowID(ctx); readErr == nil && stillSelected == id {
					if otherPoint := a.findOtherVisibleTreeRowPoint(ctx, id); otherPoint != nil {
						if clickErr := a.Click(ctx, a.Editor, *otherPoint); clickErr == nil {
							err = a.waitCondition(ctx, 2*time.Second, func() (bool, error) {
								selectedID, selErr := a.readSelectedTreeRowID(ctx)
								if selErr != nil {
									return false, selErr
								}
								return selectedID != id, nil
							})
						}
					}
				}
			}
		}
		if err != nil {
			return fmt.Errorf("Escape 未清空图层选择，拒绝重复点击已选图层：%w（%s）", err, a.treeSelectionDiagnostic(ctx))
		}
	}
	modeReady, err = a.d2cPlusModeReady(ctx)
	if err != nil {
		return fmt.Errorf("清空图层选择后无法确认 D2C⁺ 模式：%w", err)
	}
	if !modeReady {
		return fmt.Errorf("Escape 清空图层选择后 D2C⁺ 模式不再就绪，拒绝继续采稿（%s）", a.treeSelectionDiagnostic(ctx))
	}
	return nil
}

func (a *Automation) findOtherVisibleTreeRowPoint(ctx context.Context, excludeID string) *Point {
	pick := func(snapshot treeListSnapshot) *Point {
		for _, row := range snapshot.Rows {
			if row.Connected && row.ID != "" && row.ID != excludeID && row.SelectPoint != nil {
				p := *row.SelectPoint
				return &p
			}
		}
		return nil
	}
	if snapshot, err := a.readTreeListSnapshot(ctx); err == nil {
		if point := pick(snapshot); point != nil {
			return point
		}
	}
	if _, err := a.resetTreeList(ctx); err == nil {
		if snapshot, snapErr := a.readTreeListSnapshot(ctx); snapErr == nil {
			if point := pick(snapshot); point != nil {
				return point
			}
		}
	}
	return nil
}

func (a *Automation) readSelectedTreeRowID(ctx context.Context) (string, error) {
	var selected struct {
		ID string `json:"id"`
	}
	if err := a.evaluateInto(ctx, a.Editor, `(() => {
	  const row = document.querySelector('.object-row__selected') ||
	    document.querySelector('.object-row[class*="selected"]');
	  return {id: row?.id || ''};
	})()`, &selected); err != nil {
		return "", err
	}
	return selected.ID, nil
}

func (a *Automation) treeSelectionDiagnostic(ctx context.Context) string {
	var state struct {
		SelectedID   string  `json:"selectedId"`
		SelectedName string  `json:"selectedName"`
		SelectedPage string  `json:"selectedPage"`
		D2CGroup     string  `json:"d2cGroup"`
		Rows         int     `json:"rows"`
		ScrollTop    float64 `json:"scrollTop"`
	}
	diagnosticCtx, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancel()
	if err := a.evaluateInto(diagnosticCtx, a.Editor, `(() => {
	  const clean = (value) => (value || '').replace(/\s+/g, ' ').trim();
	  const selected = document.querySelector('.object-row__selected') ||
	    document.querySelector('.object-row[class*="selected"]');
	  const scroller = document.querySelector('.virtual-scroller--wrapper') || document.querySelector('.virtual-scroller');
	  return {
	    selectedId: selected?.id || '',
	    selectedName: clean(selected?.querySelector('.object-row--layername')?.innerText).slice(0, 80),
	    selectedPage: clean(document.querySelector('.tree-node-selected')?.textContent).slice(0, 80),
	    d2cGroup: clean(document.querySelector('.right-panel--tab-d2c-group')?.textContent).slice(0, 80),
	    rows: document.querySelectorAll('.object-row').length,
	    scrollTop: scroller?.scrollTop || 0
	  };
	})()`, &state); err != nil {
		return "选择诊断不可用"
	}
	if state.SelectedID == "" {
		state.SelectedID = "none"
	}
	return fmt.Sprintf(
		"selected=%s selectedName=%q page=%q d2c=%q rows=%d scrollTop=%.0f",
		state.SelectedID, state.SelectedName, state.SelectedPage, state.D2CGroup, state.Rows, state.ScrollTop,
	)
}

// prepareCapturePage verifies the requested page after entering D2C⁺, which
// can replace the editor tree or its selected page. It never selects a layer.
func (a *Automation) prepareCapturePage(ctx context.Context, page string) error {
	if err := a.EnsureD2CPlus(ctx); err != nil {
		return err
	}
	if page != "" {
		return a.SelectPage(ctx, page)
	}
	return nil
}

func (a *Automation) prepareTarget(ctx context.Context, target Target) error {
	if err := a.prepareCapturePage(ctx, target.Page); err != nil {
		return err
	}
	expandIDs := target.ExpansionIDs()
	expandErr := a.ExpandTree(ctx, expandIDs...)
	if expandErr != nil && len(expandIDs) > 0 && target.ID != "" && ctx.Err() == nil {
		// If a stale or already-scrolled parent ID wasn't found during ExpandTree,
		// check whether the exact target row is already mounted in the tree.
		if _, found, locErr := a.locateTreeRow(ctx, target.ID, target.Name, 0); locErr == nil && found {
			return nil
		}
	}
	if expandErr != nil {
		return expandErr
	}
	if len(expandIDs) == 0 && target.ID != "" && ctx.Err() == nil {
		if _, found, locErr := a.locateTreeRow(ctx, target.ID, target.Name, 0); locErr == nil && !found && ctx.Err() == nil {
			_ = a.expandFoldedRowsUntilTarget(ctx, target.ID, target.Name, 10)
		}
	}
	return nil
}

func (a *Automation) expandFoldedRowsUntilTarget(ctx context.Context, targetID, targetName string, limit int) error {
	if targetID == "" || limit <= 0 || ctx.Err() != nil {
		return nil
	}
	tried := make(map[string]struct{}, limit)
	for attempt := 0; attempt < limit && ctx.Err() == nil; attempt++ {
		foldedID, found, err := a.nextFoldedTreeRowID(ctx, tried)
		if err != nil || !found || foldedID == "" {
			return err
		}
		tried[foldedID] = struct{}{}
		expanded, expandErr := a.expandRow(ctx, foldedID, "", 0)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if expandErr == nil && expanded {
			if _, hit, locErr := a.locateTreeRow(ctx, targetID, targetName, 0); locErr == nil && hit {
				return nil
			}
		}
	}
	return nil
}

func (a *Automation) nextFoldedTreeRowID(ctx context.Context, skip map[string]struct{}) (string, bool, error) {
	id, err := a.findTreeRowID(ctx, func(row treeRowSnapshot) bool {
		_, skipped := skip[row.ID]
		return row.Folded && !skipped
	})
	return id, id != "", err
}

func (a *Automation) SelectTarget(ctx context.Context, target Target) error {
	if err := a.prepareTarget(ctx, target); err != nil {
		return err
	}
	return a.selectTreeRow(ctx, target.ID, target.Name)
}

type D2CCapture struct {
	spec           *DesignSpec
	Package        D2CPackage
	Binding        Binding
	RequestID      string
	HTTPStatus     int
	URL            string
	ResponseBody   []byte
	RawDSL         []byte
	InferredWidth  int
	InferredHeight int
}

func (a *Automation) CaptureD2C(ctx context.Context, target Target, timeout time.Duration) (D2CCapture, error) {
	if timeout <= 0 {
		timeout = time.Duration(a.Config.Capture.TimeoutSeconds) * time.Second
	}
	if err := a.prepareTarget(ctx, target); err != nil {
		return D2CCapture{}, err
	}
	if err := enableD2CNetwork(ctx, a.Editor); err != nil {
		return D2CCapture{}, err
	}
	epoch := randomID()
	expected := Binding{
		TargetID: a.Editor.ID(), BoardID: target.ID, CaptureEpoch: epoch,
	}
	evidenceCh := make(chan D2CResponseEvidence, 1)
	errCh := make(chan error, 1)
	captureCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	diagnostics := &d2cWatchDiagnostics{}
	diagnostics.started = make(chan struct{})
	go a.watchD2C(captureCtx, a.Editor, target.ID, epoch, evidenceCh, errCh, diagnostics)
	select {
	case <-diagnostics.started:
	case <-ctx.Done():
		return D2CCapture{}, ctx.Err()
	}

	if err := a.selectTreeRow(ctx, target.ID, target.Name); err != nil {
		return D2CCapture{}, err
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return D2CCapture{}, ctx.Err()
		case <-timer.C:
			return D2CCapture{}, fmt.Errorf(
				"%w：%s 内没有收到绑定画板 %s 的成功 dsl2code 响应（%s；%s）",
				ErrEvidenceInsufficient, timeout, target.ID, diagnostics.Summary(),
				a.treeSelectionDiagnostic(ctx),
			)
		case watchErr := <-errCh:
			return D2CCapture{}, watchErr
		case evidence := <-evidenceCh:
			expected.RequestID = evidence.Binding.RequestID
			if expected.RequestID == "" {
				return D2CCapture{}, fmt.Errorf("%w：dsl2code 响应没有 requestId", ErrEvidenceInsufficient)
			}
			capture := D2CCapture{
				Binding: expected, RequestID: expected.RequestID,
				HTTPStatus: evidence.HTTPStatus, URL: evidence.URL, ResponseBody: evidence.Body,
				RawDSL: evidence.RawDSL,
				InferredWidth: evidence.InferredWidth, InferredHeight: evidence.InferredHeight,
			}
			pkg, bindErr := BindD2CResponse(evidence, expected)
			if bindErr != nil {
				return capture, fmt.Errorf(
					"%w（requestId=%s boardId=%s %s）", bindErr, expected.RequestID, target.ID,
					responseSourceSummary(evidence.Body),
				)
			}
			capture.Package = pkg
			if capture.InferredWidth <= 0 || capture.InferredHeight <= 0 {
				cssW, cssH := extractCSSRootSize(pkg.CSS, target.ID)
				if capture.InferredWidth <= 0 && cssW > 0 {
					capture.InferredWidth = cssW
				}
				if capture.InferredHeight <= 0 && cssH > 0 {
					capture.InferredHeight = cssH
				}
			}
			return capture, nil
		}
	}
}

type d2cRequestState struct {
	requestID      string
	sessionID      string
	epoch          string
	boardID        string
	status         int
	url            string
	bound          bool
	inferredWidth  int
	inferredHeight int
	rawDSL         []byte
}

func (a *Automation) watchD2C(
	ctx context.Context,
	page cdp.Page,
	boardID, epoch string,
	evidenceCh chan<- D2CResponseEvidence,
	errCh chan<- error,
	diagnostics *d2cWatchDiagnostics,
) {
	requests := map[string]*d2cRequestState{}
	startedAt := float64(time.Now().UnixNano()) / 1e9
	events := page.Events()
	if diagnostics != nil && diagnostics.started != nil {
		close(diagnostics.started)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case event, ok := <-events:
			if !ok {
				select {
				case errCh <- fmt.Errorf("%w：CDP 网络事件流已关闭", ErrEvidenceInsufficient):
				case <-ctx.Done():
				}
				return
			}
			switch event.Method {
			case "Network.requestWillBeSent":
				diagnostics.Observe(event.Method)
				var payload struct {
					RequestID string  `json:"requestId"`
					WallTime  float64 `json:"wallTime"`
					Request   struct {
						URL      string `json:"url"`
						PostData string `json:"postData"`
					} `json:"request"`
				}
				if json.Unmarshal(event.Params, &payload) != nil || payload.RequestID == "" {
					continue
				}
				parsed, err := url.Parse(payload.Request.URL)
				if err != nil || parsed.Scheme != "https" ||
					(parsed.Hostname() != "ps.modao.cc" && parsed.Hostname() != "modao.cc") ||
					parsed.Path != "/api/pix/d2c/dsl2code" {
					continue
				}
				fresh := payload.WallTime >= startedAt
				if !fresh {
					diagnostics.ObserveDSLRequest(
						event.SessionID, payload.RequestID, false, false, "stale", 0,
						"encoding=unknown keys=[] nodeIds=[] ids=[]",
					)
					continue
				}
				postData := payload.Request.PostData
				source := "event"
				if strings.TrimSpace(postData) == "" {
					var fetched struct {
						PostData string `json:"postData"`
					}
					fetchCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
					fetchErr := page.Call(fetchCtx, "Network.getRequestPostData", map[string]any{
						"requestId": payload.RequestID,
					}, &fetched)
					cancel()
					if fetchErr == nil {
						postData = fetched.PostData
						source = "command"
					} else {
						source = "command-error"
					}
				}
				insp := InspectDSLPayload([]byte(postData), boardID)
				if insp.IsSection {
					diagnostics.ObserveDSLRequest(
						event.SessionID, payload.RequestID, fresh, false, source, len(postData),
						summarizeD2CRequestShape([]byte(postData)),
					)
					select {
					case errCh <- &SectionNodesError{BoardID: boardID, Children: insp.SectionChildren}:
					case <-ctx.Done():
					}
					return
				}
				bound := insp.Bound
				inferredW, inferredH := insp.InferredWidth, insp.InferredHeight
				diagnostics.ObserveDSLRequest(
					event.SessionID, payload.RequestID, fresh, bound, source, len(postData),
					summarizeD2CRequestShape([]byte(postData)),
				)
				requests[payload.RequestID] = &d2cRequestState{
					requestID: payload.RequestID, sessionID: event.SessionID,
					epoch: epoch, boardID: boardID, url: payload.Request.URL, bound: bound,
					inferredWidth: inferredW, inferredHeight: inferredH,
					rawDSL: insp.FileJSON,
				}
			case "Network.responseReceived":
				diagnostics.Observe(event.Method)
				var payload struct {
					RequestID string `json:"requestId"`
					Response  struct {
						Status int    `json:"status"`
						URL    string `json:"url"`
					} `json:"response"`
				}
				if json.Unmarshal(event.Params, &payload) != nil {
					continue
				}
				if state := requests[payload.RequestID]; state != nil && state.sessionID == event.SessionID {
					state.status = payload.Response.Status
					state.url = payload.Response.URL
					diagnostics.ObserveDSLResponse(event.SessionID, payload.RequestID, payload.Response.Status)
				}
			case "Network.loadingFinished":
				diagnostics.Observe(event.Method)
				var payload struct {
					RequestID string `json:"requestId"`
				}
				if json.Unmarshal(event.Params, &payload) != nil {
					continue
				}
				state := requests[payload.RequestID]
				if state == nil || state.sessionID != event.SessionID {
					continue
				}
				if !state.bound {
					postData, source, bound := fetchD2CRequestPostData(ctx, page, state.requestID, state.boardID)
					insp := InspectDSLPayload([]byte(postData), state.boardID)
					diagnostics.ObserveLateBinding(
						event.SessionID, state.requestID, bound, source, len(postData),
						summarizeD2CRequestShape([]byte(postData)),
					)
					if insp.IsSection {
						select {
						case errCh <- &SectionNodesError{BoardID: state.boardID, Children: insp.SectionChildren}:
						case <-ctx.Done():
						}
						return
					}
					if !bound {
						continue
					}
					state.bound = true
					state.inferredWidth, state.inferredHeight = insp.InferredWidth, insp.InferredHeight
					state.rawDSL = insp.FileJSON
				}
				var bodyResult struct {
					Body          string `json:"body"`
					Base64Encoded bool   `json:"base64Encoded"`
				}
				if err := page.Call(ctx, "Network.getResponseBody", map[string]any{"requestId": state.requestID}, &bodyResult); err != nil {
					continue
				}
				body := []byte(bodyResult.Body)
				if bodyResult.Base64Encoded {
					decoded, err := base64.StdEncoding.DecodeString(bodyResult.Body)
					if err != nil {
						continue
					}
					body = decoded
				}
				select {
				case evidenceCh <- D2CResponseEvidence{
					Binding: Binding{
						TargetID: page.ID(), RequestID: state.requestID,
						BoardID: state.boardID, CaptureEpoch: state.epoch,
					},
					HTTPStatus: state.status, Body: body, URL: state.url,
					InferredWidth: state.inferredWidth, InferredHeight: state.inferredHeight,
					RawDSL: state.rawDSL,
				}:
				case <-ctx.Done():
				}
				return
			case "Network.loadingFailed":
				diagnostics.Observe(event.Method)
				var payload struct {
					RequestID string `json:"requestId"`
					ErrorText string `json:"errorText"`
				}
				if json.Unmarshal(event.Params, &payload) != nil {
					continue
				}
				state := requests[payload.RequestID]
				if state == nil || state.sessionID != event.SessionID {
					continue
				}
				if !state.bound {
					postData, source, bound := fetchD2CRequestPostData(ctx, page, state.requestID, state.boardID)
					diagnostics.ObserveLateBinding(
						event.SessionID, state.requestID, bound, source, len(postData),
						summarizeD2CRequestShape([]byte(postData)),
					)
					if !bound {
						continue
					}
					state.bound = true
				}
				diagnostics.ObserveDSLFailure(event.SessionID, payload.RequestID, payload.ErrorText)
				select {
				case errCh <- fmt.Errorf("dsl2code 请求失败：%s", sanitizeProbeText(payload.ErrorText)):
				case <-ctx.Done():
				}
				return
			}
		}
	}
}

func fetchD2CRequestPostData(ctx context.Context, page cdp.Page, requestID, boardID string) (string, string, bool) {
	source := "command"
	var postData string
	for attempt := 0; attempt < 5; attempt++ {
		fetchCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		var fetched struct {
			PostData string `json:"postData"`
		}
		err := page.Call(fetchCtx, "Network.getRequestPostData", map[string]any{
			"requestId": requestID,
		}, &fetched)
		cancel()
		if err == nil {
			postData = fetched.PostData
			if strings.TrimSpace(postData) != "" && requestNamesBoard([]byte(postData), boardID) {
				return postData, source, true
			}
		} else {
			source = "command-error"
		}
		if attempt < 4 {
			select {
			case <-ctx.Done():
				return postData, source, false
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	return postData, source, false
}

func responseSourceSummary(body []byte) string {
	var root map[string]any
	if json.Unmarshal(body, &root) != nil {
		return "响应不是 JSON"
	}
	data, _ := objectValue(root["data"])
	code, _ := objectValue(data["code"])
	pages := append(objectSlice(code["pages"]), objectSlice(code["extraPages"])...)
	identities := make([]string, 0, len(pages))
	for _, page := range pages {
		if len(identities) >= 8 {
			break
		}
		fields := []string{}
		for _, key := range []string{"id", "frameId", "nodeId", "name", "fileName", "path"} {
			if value, ok := stringValue(page[key]); ok && value != "" {
				if strings.Contains(value, "://") {
					value = redactURL(value)
				}
				fields = append(fields, key+"="+snippet(value, 100))
			}
		}
		if source, ok := stringValue(page["code"]); ok {
			fields = append(fields, fmt.Sprintf("codeBytes=%d", len(source)))
		}
		identities = append(identities, strings.Join(fields, ","))
	}
	return fmt.Sprintf("sourceFiles=%v", identities)
}

type d2cWatchDiagnostics struct {
	mu                 sync.Mutex
	started            chan struct{}
	events             map[string]int
	dslRequests        int
	freshRequests      int
	boundRequests      int
	boundRequestIDs    []string
	responses          []string
	failures           []string
	requestSessionIDs  []string
	responseSessionIDs []string
	lateBindings       []string
	requestShapes      []string
}

func (d *d2cWatchDiagnostics) Observe(method string) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.events == nil {
		d.events = map[string]int{}
	}
	d.events[method]++
}

func (d *d2cWatchDiagnostics) ObserveDSLRequest(
	sessionID, requestID string,
	fresh, bound bool,
	source string,
	postDataBytes int,
	shape string,
) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.dslRequests++
	if fresh {
		d.freshRequests++
	}
	if bound {
		d.boundRequests++
		d.boundRequestIDs = appendLimited(d.boundRequestIDs, requestID, 4)
	}
	d.requestSessionIDs = appendLimited(
		d.requestSessionIDs,
		fmt.Sprintf("%s:%s:%s:%d", sessionID, requestID, source, postDataBytes),
		4,
	)
	d.requestShapes = appendLimited(d.requestShapes, shape, 4)
}

func (d *d2cWatchDiagnostics) ObserveDSLResponse(sessionID, requestID string, status int) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.responses = appendLimited(d.responses, fmt.Sprintf("%s:%s:%d", sessionID, requestID, status), 4)
	d.responseSessionIDs = appendLimited(d.responseSessionIDs, sessionID, 4)
}

func (d *d2cWatchDiagnostics) ObserveDSLFailure(sessionID, requestID, errorText string) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.failures = appendLimited(d.failures, fmt.Sprintf("%s:%s:%s", sessionID, requestID, snippet(errorText, 120)), 4)
}

func (d *d2cWatchDiagnostics) ObserveLateBinding(
	sessionID, requestID string,
	bound bool,
	source string,
	postDataBytes int,
	shape string,
) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.lateBindings = appendLimited(
		d.lateBindings,
		fmt.Sprintf("%s:%s:%t:%s:%d:%s", sessionID, requestID, bound, source, postDataBytes, shape),
		4,
	)
}

func (d *d2cWatchDiagnostics) Summary() string {
	if d == nil {
		return "无诊断"
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return fmt.Sprintf(
		"events=%v dslRequests=%d fresh=%d boardBound=%d boundIDs=%v requests=%v requestShapes=%v responses=%v responseSessions=%v late=%v failures=%v",
		d.events, d.dslRequests, d.freshRequests, d.boundRequests, d.boundRequestIDs,
		d.requestSessionIDs, d.requestShapes, d.responses, d.responseSessionIDs, d.lateBindings, d.failures,
	)
}

func summarizeD2CRequestShape(data []byte) string {
	encoding, root, ok := decodeD2CRequestRoot(data)
	if !ok {
		return "encoding=unknown keys=[] commandKeys=[] nodeIds=[] ids=[]"
	}
	keys := sortedMapKeys(root, 12)
	commandKeys := []string{}
	commandType := ""
	if command, exists := root["command"]; exists {
		commandType = requestValueType(command)
		if object, ok := objectValue(command); ok {
			commandKeys = sortedMapKeys(object, 12)
		}
	}
	nodeCount := 0
	nodeIDs := []string{}
	if nodes, ok := root["pixTreeDslNodes"].([]any); ok {
		nodeCount = len(nodes)
		nodeIDs = collectD2CRequestIDs(nodes, 6)
	}
	if len(nodeIDs) == 0 {
		nodeIDs = []string{"none"}
	}
	ids := collectD2CRequestIDs(root, 6)
	if len(ids) == 0 {
		ids = []string{"none"}
	}
	if commandType == "" {
		commandType = "none"
	}
	return fmt.Sprintf(
		"encoding=%s keys=%v command=%s commandKeys=%v nodes=%d nodeIds=%v ids=%v",
		encoding, keys, commandType, commandKeys, nodeCount, nodeIDs, ids,
	)
}

func decodeD2CRequestRoot(data []byte) (string, map[string]any, bool) {
	var value any
	if json.Unmarshal(data, &value) == nil {
		root, ok := objectValue(value)
		return "json", root, ok
	}
	boundary := multipartBoundary(data)
	if boundary == "" {
		return "", nil, false
	}
	reader := multipart.NewReader(bytes.NewReader(data), boundary)
	for partIndex := 0; partIndex < 16; partIndex++ {
		part, err := reader.NextPart()
		if err != nil {
			return "", nil, false
		}
		if part.FormName() != "file" {
			_ = part.Close()
			continue
		}
		body, err := io.ReadAll(io.LimitReader(part, (8<<20)+1))
		_ = part.Close()
		if err != nil || len(body) > 8<<20 || json.Unmarshal(body, &value) != nil {
			return "", nil, false
		}
		root, ok := objectValue(value)
		return "multipart", root, ok
	}
	return "", nil, false
}

func sortedMapKeys(value map[string]any, limit int) []string {
	keys := make([]string, 0, len(value))
	for key := range value {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if len(keys) > limit {
		keys = keys[:limit]
	}
	return keys
}

func requestValueType(value any) string {
	switch value.(type) {
	case map[string]any:
		return "object"
	case []any:
		return "array"
	case string:
		return "string"
	case float64:
		return "number"
	case bool:
		return "boolean"
	case nil:
		return "null"
	default:
		return "other"
	}
}

func collectD2CRequestIDs(value any, limit int) []string {
	ids := []string{}
	seen := map[string]struct{}{}
	var visit func(any)
	visit = func(current any) {
		if len(ids) >= limit {
			return
		}
		switch current := current.(type) {
		case map[string]any:
			for key, child := range current {
				if text, ok := child.(string); ok && isD2CIdentityKey(key) &&
					targetIDPattern.MatchString(text) {
					if _, exists := seen[text]; !exists {
						seen[text] = struct{}{}
						ids = append(ids, text)
					}
					continue
				}
				visit(child)
			}
		case []any:
			for _, child := range current {
				visit(child)
			}
		}
	}
	visit(value)
	sort.Strings(ids)
	return ids
}

func isD2CIdentityKey(key string) bool {
	switch key {
	case "guid", "id", "nodeId", "node_id", "frameId", "frame_id", "boardId", "board_id":
		return true
	default:
		return false
	}
}

func multipartBoundary(data []byte) string {
	end := bytes.Index(data, []byte("\r\n"))
	if end <= 2 {
		return ""
	}
	line := string(data[:end])
	if !strings.HasPrefix(line, "--") {
		return ""
	}
	boundary := strings.TrimPrefix(line, "--")
	if boundary == "" || !strings.HasPrefix(boundary, "-") {
		return ""
	}
	return boundary
}

func appendLimited(values []string, value string, limit int) []string {
	if len(values) >= limit {
		return values
	}
	return append(values, value)
}

func requestNamesBoard(data []byte, boardID string) bool {
	var value any
	if json.Unmarshal(data, &value) == nil {
		return requestJSONNamesBoard(value, boardID)
	}
	boundary := multipartBoundary(data)
	if boundary == "" {
		return false
	}
	reader := multipart.NewReader(bytes.NewReader(data), boundary)
	for partIndex := 0; partIndex < 16; partIndex++ {
		part, err := reader.NextPart()
		if err != nil {
			return false
		}
		if part.FormName() != "file" {
			_ = part.Close()
			continue
		}
		// The real editor posts its DSL as the JSON "file" multipart part.
		// Decode that request body; selection state or arbitrary text must
		// never stand in for an exact node identity in the sent DSL.
		body, err := io.ReadAll(io.LimitReader(part, (8<<20)+1))
		_ = part.Close()
		if err != nil || len(body) > 8<<20 || json.Unmarshal(body, &value) != nil {
			return false
		}
		return requestJSONNamesBoard(value, boardID)
	}
	return false
}

func requestJSONNamesBoard(value any, boardID string) bool {
	root, ok := value.(map[string]any)
	if !ok {
		return false
	}
	if nodeValue, exists := root["pixTreeDslNodes"]; exists {
		nodes, ok := nodeValue.([]any)
		if !ok || len(nodes) != 1 {
			return false
		}
		node, ok := nodes[0].(map[string]any)
		if !ok {
			return false
		}
		guid, ok := node["guid"].(string)
		return ok && guid == boardID
	}
	for key, child := range root {
		if key == "id" || key == "nodeId" || key == "node_id" || key == "frameId" || key == "boardId" {
			if text, ok := child.(string); ok && text == boardID {
				return true
			}
		}
		switch child := child.(type) {
		case map[string]any:
			if requestJSONNamesBoard(child, boardID) {
				return true
			}
		case []any:
			for _, item := range child {
				if requestJSONNamesBoard(item, boardID) {
					return true
				}
			}
		}
	}
	return false
}

func (a *Automation) CaptureScreenshot(ctx context.Context, target Target, outPath string) (string, error) {
	// Fast path: direct FusionCore Skia/WASM export via ExportInterface.exportLayerWithSettings.
	// Produces pixel-exact, border-free, crisp PNGs in ~200-500ms without page switching,
	// viewport resizing, Shift+2 zooming, or progressive tile blur. Falls back automatically
	// to canvas blue-border capture if unavailable (or on non-mainWorld unit-test stubs).
	if _, hasMainWorld := a.Editor.(mainWorldEvaluator); hasMainWorld && targetIDPattern.MatchString(target.ID) {
		if width, height, sErr := ParseSize(target.Size); sErr == nil {
			if rawPath, wasmErr := a.tryCaptureScreenshotWASM(ctx, target, outPath, width, height); wasmErr == nil {
				return rawPath, nil
			}
		}
	}
	if err := a.prepareCapturePage(ctx, target.Page); err != nil {
		return "", err
	}
	width, height, err := ParseSize(target.Size)
	if err != nil {
		return "", err
	}
	if a.Browser != nil && a.Page != nil {
		baseW, baseH := 2880, 1800
		if cfgW, cfgH, cfgErr := ParseSize(a.Config.Browser.Viewport); cfgErr == nil {
			baseW, baseH = cfgW, cfgH
		}
		reqW, reqH := RequiredCaptureViewport(baseW, baseH, width, height)
		if a.lastViewportW != reqW || a.lastViewportH != reqH {
			if err := a.Page.SetViewport(ctx, cdp.Viewport{Width: reqW, Height: reqH, DeviceScaleFactor: 1}); err == nil {
				a.lastViewportW = reqW
				a.lastViewportH = reqH
				// Wait for the editor iframe & canvas ResizeObserver to reflect the new viewport
				// before Shift+2 zoom and canvas clip detection (usually 50-150ms).
				resizeDeadline := time.Now().Add(900 * time.Millisecond)
				checkExpr := fmt.Sprintf(`(() => {
				  const c = document.querySelector('#fic-canvas') || document.querySelector('canvas');
				  if (window.innerWidth < %d - 24 || window.innerHeight < %d - 24) return false;
				  if (!c) return true;
				  const r = c.getBoundingClientRect();
				  return r.width >= %d + 16 && r.height >= %d + 16 && c.width >= Math.floor(r.width);
				})()`, reqW, reqH, width, height)
				for time.Now().Before(resizeDeadline) {
					if ok, evalErr := a.evaluateBool(ctx, a.Editor, checkExpr); evalErr == nil && ok {
						break
					}
					time.Sleep(35 * time.Millisecond)
				}
				_, _ = a.Editor.Evaluate(ctx, `new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)))`)
			}
		}
	}
	alreadySelected := false
	if selectedID, selErr := a.readSelectedTreeRowID(ctx); selErr == nil && selectedID == target.ID {
		alreadySelected = true
	}
	if !alreadySelected {
		point, err := a.findExpandedRow(ctx, target.ID, target.Name, target.ExpansionIDs(), false)
		if err != nil {
			return "", err
		}
		if err := a.Click(ctx, a.Editor, point); err != nil {
			return "", err
		}
		if err := a.waitCondition(ctx, 10*time.Second, func() (bool, error) {
			expression := fmt.Sprintf(`(() => {
			  const row = document.querySelector('.object-row__selected') || document.querySelector('.object-row[class*="selected"]');
			  return !!row && row.id === %q;
			})()`, target.ID)
			return a.evaluateBool(ctx, a.Editor, expression)
		}); err != nil {
			return "", fmt.Errorf("目标画板未被选中：%w", err)
		}
		time.Sleep(80 * time.Millisecond)
	}
	if err := a.PressShift2(ctx); err != nil {
		return "", err
	}
	frame, err := a.stableBoardScreenshot(ctx, target, width, height, boardScreenshotTimeout)
	if err != nil {
		if len(frame.raw) > 0 && strings.TrimSpace(outPath) != "" {
			failedRaw := strings.TrimSuffix(outPath, filepath.Ext(outPath)) + "-failed-raw.png"
			if mkErr := os.MkdirAll(filepath.Dir(outPath), 0o755); mkErr == nil {
				_ = os.WriteFile(failedRaw, frame.raw, 0o644)
			}
		}
		return "", err
	}
	rawPath := strings.TrimSuffix(outPath, filepath.Ext(outPath)) + "-raw.png"
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(rawPath, frame.raw, 0o644); err != nil {
		return "", err
	}
	resized := imageops.Resize(frame.board, width, height)
	if err := imageops.WritePNG(outPath, resized); err != nil {
		return "", err
	}
	if _, err := imageops.ValidatePNG(outPath, width, height); err != nil {
		return "", err
	}
	return rawPath, nil
}

func (a *Automation) stableScreenshot(ctx context.Context, timeout time.Duration) ([]byte, error) {
	deadline := time.Now().Add(timeout)
	var previous []byte
	var previousHash [32]byte
	for {
		raw, err := a.Page.Screenshot(ctx, false)
		if err != nil {
			return nil, err
		}
		hash := sha256.Sum256(raw)
		if len(previous) > 0 && hash == previousHash {
			return raw, nil
		}
		previous, previousHash = raw, hash
		if time.Now().After(deadline) {
			// Modao continuously redraws its editor chrome. The blue-border crop
			// remains the final evidence gate, matching the legacy behavior.
			return previous, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (a *Automation) PressShift2(ctx context.Context) error {
	params := map[string]any{
		"type": "keyDown", "key": "2", "code": "Digit2", "windowsVirtualKeyCode": 50,
		"nativeVirtualKeyCode": 50, "modifiers": 8,
	}
	if err := a.Editor.Call(ctx, "Input.dispatchKeyEvent", params, nil); err != nil {
		return err
	}
	params["type"] = "keyUp"
	return a.Editor.Call(ctx, "Input.dispatchKeyEvent", params, nil)
}

func (a *Automation) pressEscape(ctx context.Context) error {
	params := map[string]any{
		"type": "keyDown", "key": "Escape", "code": "Escape",
		"windowsVirtualKeyCode": 27, "nativeVirtualKeyCode": 27,
	}
	if err := a.Editor.Call(ctx, "Input.dispatchKeyEvent", params, nil); err != nil {
		return err
	}
	params["type"] = "keyUp"
	return a.Editor.Call(ctx, "Input.dispatchKeyEvent", params, nil)
}

func (a *Automation) Click(ctx context.Context, page cdp.Page, point Point) error {
	if point.X < 0 || point.Y < 0 {
		return fmt.Errorf("点击坐标非法：%.1f,%.1f", point.X, point.Y)
	}
	move := map[string]any{"type": "mouseMoved", "x": point.X, "y": point.Y}
	if err := page.Call(ctx, "Input.dispatchMouseEvent", move, nil); err != nil {
		return err
	}
	down := map[string]any{
		"type": "mousePressed", "x": point.X, "y": point.Y,
		"button": "left", "buttons": 1, "clickCount": 1,
	}
	if err := page.Call(ctx, "Input.dispatchMouseEvent", down, nil); err != nil {
		return err
	}
	up := map[string]any{
		"type": "mouseReleased", "x": point.X, "y": point.Y,
		"button": "left", "buttons": 0, "clickCount": 1,
	}
	return page.Call(ctx, "Input.dispatchMouseEvent", up, nil)
}

func (a *Automation) Hover(ctx context.Context, page cdp.Page, point Point) error {
	return page.Call(ctx, "Input.dispatchMouseEvent", map[string]any{
		"type": "mouseMoved", "x": point.X, "y": point.Y,
	}, nil)
}

func (a *Automation) clickSelector(ctx context.Context, page cdp.Page, selector string) error {
	point, err := a.findPoint(ctx, page, fmt.Sprintf(`(() => {
	  const el = document.querySelector(%q);
	  if (!el) return null;
	  const r = el.getBoundingClientRect();
	  if (r.width <= 0 || r.height <= 0) return null;
	  return {x:r.x+r.width/2,y:r.y+r.height/2};
	})()`, selector))
	if err != nil {
		return err
	}
	if point == nil {
		return fmt.Errorf("元素不可点击：%s", selector)
	}
	return a.Click(ctx, page, *point)
}

func (a *Automation) findPoint(ctx context.Context, page cdp.Page, expression string) (*Point, error) {
	raw, err := page.Evaluate(ctx, expression)
	if err != nil {
		return nil, err
	}
	if string(raw) == "null" {
		return nil, nil
	}
	var point Point
	if err := json.Unmarshal(raw, &point); err != nil {
		return nil, err
	}
	return &point, nil
}

func (a *Automation) hasSelector(ctx context.Context, page cdp.Page, selector string) (bool, error) {
	return a.evaluateBool(ctx, page, fmt.Sprintf(`(() => {
	  const el = document.querySelector(%q);
	  if (!el) return false;
	  const r = el.getBoundingClientRect();
	  return r.width > 0 && r.height > 0;
	})()`, selector))
}

func (a *Automation) evaluateBool(ctx context.Context, page cdp.Page, expression string) (bool, error) {
	raw, err := page.Evaluate(ctx, expression)
	if err != nil {
		return false, err
	}
	var value bool
	if err := json.Unmarshal(raw, &value); err != nil {
		return false, err
	}
	return value, nil
}

func (a *Automation) evaluateInto(ctx context.Context, page cdp.Page, expression string, target any) error {
	raw, err := page.Evaluate(ctx, expression)
	if err != nil {
		return err
	}
	if target == nil {
		return nil
	}
	return json.Unmarshal(raw, target)
}

func (a *Automation) waitCondition(ctx context.Context, timeout time.Duration, condition func() (bool, error)) error {
	deadline := time.Now().Add(timeout)
	for {
		ok, err := condition()
		if err == nil && ok {
			return nil
		}
		if time.Now().After(deadline) {
			if err != nil {
				return err
			}
			return fmt.Errorf("等待条件超时（%s）", timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// FrameRelativeToPage converts an editor-frame coordinate into a main-page
// coordinate. Input events normally go to the attached iframe session, but
// this helper is required when a fallback must drive the embedding page.
func FrameRelativeToPage(frame Rect, point Point) Point {
	return Point{X: frame.X + point.X, Y: frame.Y + point.Y}
}

func randomID() string {
	buffer := make([]byte, 16)
	_, _ = rand.Read(buffer)
	return hex.EncodeToString(buffer)
}

func saveScreenshot(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

func extractDSLNodeSize(data []byte, boardID string) (int, int) {
	_, root, ok := decodeD2CRequestRoot(data)
	if !ok || root == nil {
		return 0, 0
	}
	nodes, ok := root["pixTreeDslNodes"].([]any)
	if !ok || len(nodes) != 1 {
		return 0, 0
	}
	node, ok := nodes[0].(map[string]any)
	if !ok {
		return 0, 0
	}
	if guid, _ := node["guid"].(string); guid != boardID {
		return 0, 0
	}
	positiveDim := func(v any) int {
		f, ok := numberValue(v)
		if !ok || math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 {
			return 0
		}
		rounded := int(math.Round(f))
		if rounded <= 0 || rounded > 32768 {
			return 0
		}
		return rounded
	}
	for _, nestedKey := range []string{"size", "boundingBox", "frame"} {
		if sub, ok := objectValue(node[nestedKey]); ok {
			w := positiveDim(sub["x"])
			if w <= 0 {
				w = positiveDim(sub["width"])
			}
			if w <= 0 {
				w = positiveDim(sub["w"])
			}
			h := positiveDim(sub["y"])
			if h <= 0 {
				h = positiveDim(sub["height"])
			}
			if h <= 0 {
				h = positiveDim(sub["h"])
			}
			if w > 0 && h > 0 {
				return w, h
			}
		}
	}
	w := positiveDim(node["width"])
	if w <= 0 {
		w = positiveDim(node["w"])
	}
	h := positiveDim(node["height"])
	if h <= 0 {
		h = positiveDim(node["h"])
	}
	return w, h
}

var (
	cssWidthPxPattern      = regexp.MustCompile(`(?:^|[;\s\{])width:\s*([0-9]+(?:\.[0-9]+)?)px\b`)
	cssHeightPxPattern     = regexp.MustCompile(`(?:^|[;\s\{])height:\s*([0-9]+(?:\.[0-9]+)?)px\b`)
	cssViewBoxPattern      = regexp.MustCompile(`viewBox(?:=|%3D)['"]?0(?:\s+|%20)+0(?:\s+|%20)+([0-9]+(?:\.[0-9]+)?)(?:\s+|%20)+([0-9]+(?:\.[0-9]+)?)`)
	cssNegativeLeftPattern = regexp.MustCompile(`(?:^|[;\s\{])left:\s*-[0-9]`)
	cssZeroLeftPattern     = regexp.MustCompile(`(?:^|[;\s\{])left:\s*0(?:px)?\s*(?:;|\}|$)`)
	cssZeroRightPattern    = regexp.MustCompile(`(?:^|[;\s\{])right:\s*0(?:px)?\s*(?:;|\}|$)`)
)

func extractCSSRootSize(css, boardID string) (int, int) {
	if strings.TrimSpace(css) == "" || strings.TrimSpace(boardID) == "" {
		return 0, 0
	}
	suffix := strings.ReplaceAll(strings.TrimSpace(boardID), ":", "_")
	rulePattern := regexp.MustCompile(`(?s)([^{}]+)\{([^{}]*)\}`)
	matches := rulePattern.FindAllStringSubmatch(css, -1)
	parsePositive := func(raw string) int {
		f, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 {
			return 0
		}
		rounded := int(math.Round(f))
		if rounded <= 0 || rounded > 32768 {
			return 0
		}
		return rounded
	}
	var width, height int
	rootMatched := false
	firstRootIdx := -1
	for idx, match := range matches {
		selectorGroup := match[1]
		body := match[2]
		matchedRoot := false
		for _, sel := range strings.Split(selectorGroup, ",") {
			sel = strings.TrimSpace(sel)
			if strings.HasPrefix(sel, ".Pixso-") && strings.HasSuffix(sel, "-"+suffix) {
				matchedRoot = true
				break
			}
		}
		if !matchedRoot {
			continue
		}
		rootMatched = true
		if firstRootIdx < 0 {
			firstRootIdx = idx
		}
		if width <= 0 {
			if m := cssWidthPxPattern.FindStringSubmatch(body); len(m) == 2 {
				width = parsePositive(m[1])
			}
		}
		if height <= 0 {
			if m := cssHeightPxPattern.FindStringSubmatch(body); len(m) == 2 {
				height = parsePositive(m[1])
			}
		}
		if (width <= 0 || height <= 0) && strings.Contains(body, "viewBox") {
			if m := cssViewBoxPattern.FindStringSubmatch(body); len(m) == 3 {
				if width <= 0 {
					width = parsePositive(m[1])
				}
				if height <= 0 {
					height = parsePositive(m[2])
				}
			}
		}
	}
	if rootMatched && height > 0 && width <= 0 {
		width = inferTopPixsoBoardWidth(matches, suffix, firstRootIdx, parsePositive)
	}
	return width, height
}

func inferTopPixsoBoardWidth(matches [][]string, rootSuffix string, firstRootIdx int, parsePositive func(string) int) int {
	startIdx := 0
	if firstRootIdx >= 0 {
		startIdx = firstRootIdx + 1
	}
	counts := map[int]int{}
	fullBleedCounts := map[int]int{}
	scannedPixsoRules := 0
	scanRange := func(from, to int) {
		for idx := from; idx < to && scannedPixsoRules < 32; idx++ {
			selectorGroup := matches[idx][1]
			body := matches[idx][2]
			hasPixso := false
			isRoot := false
			for _, sel := range strings.Split(selectorGroup, ",") {
				sel = strings.TrimSpace(sel)
				if strings.HasPrefix(sel, ".Pixso-") {
					hasPixso = true
					if strings.HasSuffix(sel, "-"+rootSuffix) {
						isRoot = true
					}
				}
			}
			if !hasPixso || isRoot {
				continue
			}
			scannedPixsoRules++
			if cssNegativeLeftPattern.MatchString(body) {
				continue
			}
			m := cssWidthPxPattern.FindStringSubmatch(body)
			if len(m) != 2 {
				continue
			}
			w := parsePositive(m[1])
			if w < 320 || w > 7680 {
				continue
			}
			counts[w]++
			if cssZeroLeftPattern.MatchString(body) && cssZeroRightPattern.MatchString(body) {
				fullBleedCounts[w]++
			}
		}
	}
	scanRange(startIdx, len(matches))
	if len(counts) == 0 && startIdx > 0 {
		scanRange(0, startIdx)
	}
	pickBest := func(freq map[int]int) int {
		bestW, bestCount := 0, 0
		for w, count := range freq {
			if count > bestCount || (count == bestCount && w > bestW) {
				bestW, bestCount = w, count
			}
		}
		return bestW
	}
	if len(fullBleedCounts) > 0 {
		return pickBest(fullBleedCounts)
	}
	return pickBest(counts)
}
