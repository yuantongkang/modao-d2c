package modao

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/imageops"
	"github.com/yuantongkang/modao-d2c/internal/securefs"
	"github.com/yuantongkang/modao-d2c/internal/session"
)

const (
	fusionCoreVersionURL = "https://ps.modao.cc/v2/app/wasm/design/FusionCore.version"
	fusionCoreBaseURL    = "https://ps.modao.cc/v2/app/wasm/design/"
	pixsoFontsBaseURL    = "https://ps.modao.cc/static/fonts2/"

	nativeWASMCheckTTL   = 24 * time.Hour
	maxNativeWorkers     = 2
	nativeWorkerIdleTTL  = 10 * time.Minute
	maxFusionCoreJSBytes = 8 << 20
	maxFusionCoreBinSize = 96 << 20
	maxFontFileBytes     = 32 << 20
)

var (
	safeFontIDPattern  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	otfFontNamePattern = regexp.MustCompile(`NotoSansJP|NotoSansKR|NotoSerifKR|SourceHanSansCN|Inter|Sinter-Regular|Sinter-Medium`)
	wasmHashPattern    = regexp.MustCompile(`^[A-Fa-f0-9]{6,40}$`)
)

// NativeGLAssets describes the local runtime files needed to run FusionCore.wasm
// headlessly on macOS OpenGL or Windows ANGLE.
type NativeGLAssets struct {
	NodeBin      string
	AddonPath    string
	WorkerScript string
}

// FusionCoreBundle points to the cached FusionCore.<hash>.js and .wasm files.
type FusionCoreBundle struct {
	Hash      string    `json:"hash"`
	Version   string    `json:"version,omitempty"`
	JSPath    string    `json:"jsPath"`
	WASMPath  string    `json:"wasmPath"`
	CheckedAt time.Time `json:"checkedAt"`
}

// ResolveNativeGLAssets locates node, modao_gl.node, and render_worker.mjs.
func ResolveNativeGLAssets(config Config) (NativeGLAssets, error) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		return NativeGLAssets{}, fmt.Errorf("原生零浏览器 GPU 渲染不支持 %s", runtime.GOOS)
	}
	nodeBin := findNodeBinary()
	if nodeBin == "" {
		return NativeGLAssets{}, fmt.Errorf("未找到 node 可执行文件，无法启用原生 GPU 渲染")
	}

	candidates := nativeGLSearchDirs(config)
	for _, dir := range candidates {
		addon := filepath.Join(dir, "modao_gl.node")
		worker := filepath.Join(dir, "render_worker.mjs")
		if !fileExistsNonEmpty(addon) || !fileExistsNonEmpty(worker) {
			continue
		}
		if runtime.GOOS == "windows" && (!fileExistsNonEmpty(filepath.Join(dir, "libEGL.dll")) || !fileExistsNonEmpty(filepath.Join(dir, "libGLESv2.dll"))) {
			continue
		}
		if absoluteDir, err := filepath.Abs(dir); err == nil {
			return NativeGLAssets{
				NodeBin:      nodeBin,
				AddonPath:    filepath.Join(absoluteDir, "modao_gl.node"),
				WorkerScript: filepath.Join(absoluteDir, "render_worker.mjs"),
			}, nil
		}
	}
	if runtime.GOOS == "windows" {
		return NativeGLAssets{}, fmt.Errorf("未找到 Windows 原生渲染组件（modao_gl.node、render_worker.mjs、libEGL.dll、libGLESv2.dll 须在同一目录）")
	}
	return NativeGLAssets{}, fmt.Errorf("未找到原生 Metal-GL 渲染组件（modao_gl.node / render_worker.mjs）")
}

// NativeRendererAvailable reports whether the zero-browser Metal-GL renderer can run.
func NativeRendererAvailable(config Config) bool {
	_, err := ResolveNativeGLAssets(config)
	return err == nil
}

type NativeRendererProbe struct {
	Renderer string `json:"renderer"`
	GLError  int    `json:"glError"`
	PNG      bool   `json:"png"`
	JPEG     bool   `json:"jpeg"`
	RGBA     []int  `json:"rgba"`
}

func ProbeNativeRenderer(ctx context.Context, config Config) (NativeRendererProbe, error) {
	var probe NativeRendererProbe
	assets, err := ResolveNativeGLAssets(config)
	if err != nil {
		return probe, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, assets.NodeBin, assets.WorkerScript, "--probe")
	cmd.Env = append(os.Environ(), "MODAO_NATIVE_GL_ADDON="+assets.AddonPath)
	stderr := &cappedBuffer{limit: 8 << 10}
	cmd.Stderr = stderr
	result, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return probe, fmt.Errorf("原生渲染探针超时或取消：%w", ctx.Err())
		}
		return probe, fmt.Errorf("原生渲染探针失败：%w（stderr=%s）", err, strings.TrimSpace(stderr.String()))
	}
	if err := json.Unmarshal(result, &probe); err != nil {
		return probe, fmt.Errorf("原生渲染探针返回无效 JSON：%w", err)
	}
	if probe.Renderer == "" || probe.GLError != 0 || !probe.PNG || !probe.JPEG || len(probe.RGBA) != 4 ||
		probe.RGBA[0] != 255 || probe.RGBA[1] != 0 || probe.RGBA[2] != 0 || probe.RGBA[3] != 255 {
		return probe, fmt.Errorf("原生渲染探针未通过 GPU 像素与 PNG/JPEG 校验")
	}
	return probe, nil
}

func findNodeBinary() string {
	if env := strings.TrimSpace(os.Getenv("MODAO_NODE_BIN")); env != "" && fileExistsNonEmpty(env) {
		return env
	}
	if p, err := exec.LookPath("node"); err == nil && p != "" {
		return p
	}
	for _, p := range []string{"/opt/homebrew/bin/node", "/usr/local/bin/node"} {
		if fileExistsNonEmpty(p) {
			return p
		}
	}
	return ""
}

func nativeGLSearchDirs(config Config) []string {
	var dirs []string
	add := func(d string) {
		d = strings.TrimSpace(d)
		if d == "" {
			return
		}
		for _, prev := range dirs {
			if prev == d {
				return
			}
		}
		dirs = append(dirs, d)
	}
	if envDir := strings.TrimSpace(os.Getenv("MODAO_NATIVE_GL_DIR")); envDir != "" {
		add(envDir)
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		if realExe, rErr := filepath.EvalSymlinks(exe); rErr == nil && realExe != "" {
			exe = realExe
		}
		exeDir := filepath.Dir(exe)
		add(filepath.Join(exeDir, "native-gl"))
		add(filepath.Join(filepath.Dir(exeDir), "native-gl"))
	}
	home := nativeCacheHome(config)
	if home != "" {
		add(filepath.Join(home, "native-gl"))
	}
	return dirs
}

func nativeCacheHome(config Config) string {
	home := strings.TrimSpace(config.Paths.Home)
	if home == "" && strings.TrimSpace(config.Paths.Session) != "" {
		home = filepath.Dir(filepath.Dir(config.Paths.Session))
	}
	if home == "" {
		if uh, err := os.UserHomeDir(); err == nil && uh != "" {
			home = filepath.Join(uh, ".modao-d2c-cli")
		}
	}
	return home
}

func fileExistsNonEmpty(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir() && st.Size() > 0
}

// EnsureFusionCoreWASM resolves or downloads the versioned FusionCore JS/WASM bundle
// into ~/.modao-d2c/cache/wasm/ (0700 dir, 0600 files). Works fully offline once cached.
func EnsureFusionCoreWASM(ctx context.Context, config Config, offline bool, log io.Writer) (FusionCoreBundle, error) {
	// Optional override dir for tests or pre-seeded offline environments.
	if envDir := strings.TrimSpace(os.Getenv("MODAO_FUSIONCORE_DIR")); envDir != "" {
		if b, ok := findFusionCoreInDir(envDir); ok {
			return b, nil
		}
	}

	cacheDir := filepath.Join(nativeCacheHome(config), "cache", "wasm")
	if err := securefs.EnsurePrivateDir(cacheDir); err != nil {
		return FusionCoreBundle{}, err
	}
	statePath := filepath.Join(cacheDir, "current.json")

	var cached FusionCoreBundle
	hasCached := false
	if raw, err := securefs.ReadPrivateFile(statePath, 16<<10); err == nil {
		if json.Unmarshal(raw, &cached) == nil &&
			fileExistsNonEmpty(cached.JSPath) &&
			fileExistsNonEmpty(cached.WASMPath) {
			hasCached = true
		}
	}
	if hasCached && (offline || time.Since(cached.CheckedAt) < nativeWASMCheckTTL) {
		return cached, nil
	}
	if offline {
		if b, ok := findFusionCoreInDir(cacheDir); ok {
			return b, nil
		}
		return FusionCoreBundle{}, fmt.Errorf("离线模式下本地缺少 FusionCore WASM 缓存（%s）", cacheDir)
	}

	client := sharedModaoHTTPClient(60 * time.Second)
	verBody, err := fetchPublicAsset(ctx, client, fusionCoreVersionURL, 16<<10)
	if err != nil {
		if hasCached {
			return cached, nil
		}
		return FusionCoreBundle{}, fmt.Errorf("获取 FusionCore.version 失败：%w", err)
	}
	var manifest struct {
		Hash    string `json:"hash"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(verBody, &manifest); err != nil || !wasmHashPattern.MatchString(manifest.Hash) {
		if hasCached {
			return cached, nil
		}
		return FusionCoreBundle{}, fmt.Errorf("FusionCore.version 返回无效 hash")
	}

	jsPath := filepath.Join(cacheDir, fmt.Sprintf("FusionCore.%s.js", manifest.Hash))
	wasmPath := filepath.Join(cacheDir, fmt.Sprintf("FusionCore.%s.wasm", manifest.Hash))

	if !fileExistsNonEmpty(jsPath) {
		logf(log, "⬇ 首次下载零浏览器渲染引擎 FusionCore.%s.js...", manifest.Hash)
		data, err := fetchPublicAsset(ctx, client, fusionCoreBaseURL+"FusionCore."+manifest.Hash+".js", maxFusionCoreJSBytes)
		if err != nil {
			if hasCached {
				return cached, nil
			}
			return FusionCoreBundle{}, fmt.Errorf("下载 FusionCore.js 失败：%w", err)
		}
		if err := securefs.WriteFileAtomic(jsPath, data, 0o600); err != nil {
			return FusionCoreBundle{}, err
		}
	}
	if !fileExistsNonEmpty(wasmPath) {
		logf(log, "⬇ 首次下载零浏览器渲染引擎 FusionCore.%s.wasm（仅首次，后续永久缓存）...", manifest.Hash)
		data, err := fetchPublicAsset(ctx, client, fusionCoreBaseURL+"FusionCore."+manifest.Hash+".wasm", maxFusionCoreBinSize)
		if err != nil {
			if hasCached {
				return cached, nil
			}
			return FusionCoreBundle{}, fmt.Errorf("下载 FusionCore.wasm 失败：%w", err)
		}
		if err := securefs.WriteFileAtomic(wasmPath, data, 0o600); err != nil {
			return FusionCoreBundle{}, err
		}
	}

	bundle := FusionCoreBundle{
		Hash:      manifest.Hash,
		Version:   manifest.Version,
		JSPath:    jsPath,
		WASMPath:  wasmPath,
		CheckedAt: time.Now(),
	}
	if encoded, err := json.MarshalIndent(bundle, "", "  "); err == nil {
		_ = securefs.WriteFileAtomic(statePath, encoded, 0o600)
	}
	return bundle, nil
}

func findFusionCoreInDir(dir string) (FusionCoreBundle, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return FusionCoreBundle{}, false
	}
	var jsFile, wasmFile string
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, "FusionCore.") && strings.HasSuffix(name, ".js") {
			jsFile = filepath.Join(dir, name)
		} else if strings.HasPrefix(name, "FusionCore.") && strings.HasSuffix(name, ".wasm") {
			wasmFile = filepath.Join(dir, name)
		}
	}
	if fileExistsNonEmpty(jsFile) && fileExistsNonEmpty(wasmFile) {
		return FusionCoreBundle{JSPath: jsFile, WASMPath: wasmFile, CheckedAt: time.Now()}, true
	}
	return FusionCoreBundle{}, false
}

func fetchPublicAsset(ctx context.Context, client *http.Client, rawURL string, maxBytes int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "modao-d2c/native-gl")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > maxBytes {
		return nil, fmt.Errorf("响应超出上限（%d bytes）", maxBytes)
	}
	return body, nil
}

// EnsureCachedImages ensures all requested SHA-1 Modao image hashes exist in
// ~/.modao-d2c/cache/images/<sha1>.bin (0600) using zero-browser authenticated HTTP.
func EnsureCachedImages(
	ctx context.Context,
	config Config,
	auth *session.Document,
	hashes []string,
	offline bool,
) map[string]string {
	out := make(map[string]string)
	if len(hashes) == 0 {
		return out
	}
	cacheDir := filepath.Join(nativeCacheHome(config), "cache", "images")
	if err := securefs.EnsurePrivateDir(cacheDir); err != nil {
		return out
	}

	var missing []string
	seen := make(map[string]struct{}, len(hashes))
	for _, raw := range hashes {
		h := strings.TrimSpace(strings.ToLower(raw))
		if !assetHashPattern.MatchString(h) {
			continue
		}
		if _, ok := seen[h]; ok {
			continue
		}
		seen[h] = struct{}{}
		p := filepath.Join(cacheDir, h+".bin")
		if fileExistsNonEmpty(p) {
			out[h] = p
		} else if !offline {
			missing = append(missing, h)
		}
	}
	if len(missing) == 0 {
		return out
	}

	if auth == nil {
		loaded, err := LoadAuth(config)
		if err != nil {
			return out
		}
		auth = loaded
	}

	client := sharedModaoHTTPClient(30 * time.Second)
	var mu sync.Mutex
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	for _, h := range missing {
		sem <- struct{}{}
		wg.Add(1)
		go func(hash string) {
			defer wg.Done()
			defer func() { <-sem }()
			endpoint := "https://ps.modao.cc/api/pix/image-url/" + hash
			body, status, err := doModaoAuthedGET(ctx, client, auth, config.Browser.Origins, endpoint, 32<<20)
			if err != nil || status != http.StatusOK || len(body) == 0 {
				return
			}
			// Verify payload is a real image (PNG/JPEG/WebP/GIF) before caching.
			if ext, _, _, _ := sniffImagePayload(body); ext == "" && !bytes.HasPrefix(body, []byte("RIFF")) {
				return
			}
			p := filepath.Join(cacheDir, hash+".bin")
			if err := securefs.WriteFileAtomic(p, body, 0o600); err != nil {
				return
			}
			mu.Lock()
			out[hash] = p
			mu.Unlock()
		}(h)
	}
	wg.Wait()
	return out
}

// EnsureCachedFont downloads a Pixso cloud web font on demand into ~/.modao-d2c/cache/fonts/ (0600).
// Supports both FusionCore v3.0.10+ 40-char SHA-1 font IDs and legacy filenames/base names.
func EnsureCachedFont(ctx context.Context, config Config, fontID string, offline bool) (string, bool) {
	id := strings.TrimSpace(fontID)
	if id == "" {
		return "", false
	}
	res := EnsureCachedFonts(ctx, config, []string{id}, offline)
	p, ok := res[id]
	return p, ok && p != ""
}

// NativeRenderRequest specifies a single zero-browser FusionCore GPU export.
type NativeRenderRequest struct {
	FileKey           string
	DocPath           string
	GUID              string
	Format            string // png | jpg | svg
	Scale             float64
	OutPath           string
	ImageHashes       []string
	FontFamilies      []string
	ContentOnly       bool
	UseAbsoluteBounds bool
	Offline           bool
}

// NativeRenderResult returns pixel/byte metrics from render_worker.mjs.
type NativeRenderResult struct {
	GUID         string `json:"guid"`
	Format       string `json:"format"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	Bytes        int64  `json:"bytes"`
	Tiles        int    `json:"tiles"`
	ImagesLoaded int    `json:"imagesLoaded"`
	ExportMS     int64  `json:"exportMs"`
	BootMS       int64  `json:"bootMs,omitempty"`
	WarmHit      bool   `json:"warmHit"`
	Renderer     string `json:"renderer,omitempty"`
}

// NativeRendererStatus summarizes warm zero-browser GPU workers for daemon status.
type NativeRendererStatus struct {
	Available   bool     `json:"available"`
	Renderer    string   `json:"renderer,omitempty"`
	WarmWorkers []string `json:"warmWorkers,omitempty"`
	WASMHash    string   `json:"wasmHash,omitempty"`
}

type nativeWorker struct {
	mu           sync.Mutex
	docKey       string
	fileKey      string
	docPath      string
	renderer     string
	cmd          *exec.Cmd
	stdin        io.WriteCloser
	stdout       *bufio.Reader
	stderr       *cappedBuffer
	nextID       atomic.Int64
	lastUsedUnix atomic.Int64
	dead         atomic.Bool
}

func (w *nativeWorker) isDead() bool {
	return w == nil || w.dead.Load()
}

func (w *nativeWorker) markDead() {
	if w != nil {
		w.dead.Store(true)
	}
}

func (w *nativeWorker) touch(now time.Time) {
	if w != nil {
		w.lastUsedUnix.Store(now.UnixNano())
	}
}

func (w *nativeWorker) lastUsedTime() time.Time {
	if w == nil {
		return time.Time{}
	}
	ns := w.lastUsedUnix.Load()
	if ns == 0 {
		return time.Time{}
	}
	return time.Unix(0, ns)
}

type nativeWorkerBoot struct {
	done   chan struct{}
	worker *nativeWorker
	bootMS int64
	err    error
}

// NativeRenderPool manages warm zero-browser FusionCore Metal-GL worker processes.
type NativeRenderPool struct {
	mu       sync.Mutex
	config   Config
	assets   NativeGLAssets
	workers  map[string]*nativeWorker
	inflight map[string]*nativeWorkerBoot
	renderer string
	wasmHash string
	closed   bool
}

// NewNativeRenderPool initializes a zero-browser GPU render pool if supported on this host.
func NewNativeRenderPool(config Config) (*NativeRenderPool, error) {
	assets, err := ResolveNativeGLAssets(config)
	if err != nil {
		return nil, err
	}
	return &NativeRenderPool{
		config:   config,
		assets:   assets,
		workers:  make(map[string]*nativeWorker),
		inflight: make(map[string]*nativeWorkerBoot),
	}, nil
}

// Status reports live warm workers without touching Chrome.
func (p *NativeRenderPool) Status() NativeRendererStatus {
	if p == nil {
		return NativeRendererStatus{Available: false}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	keys := make([]string, 0, len(p.workers))
	for k, w := range p.workers {
		if !w.isDead() {
			keys = append(keys, k)
		}
	}
	return NativeRendererStatus{
		Available:   true,
		Renderer:    p.renderer,
		WarmWorkers: keys,
		WASMHash:    p.wasmHash,
	}
}

// Close gracefully terminates all warm native render workers.
func (p *NativeRenderPool) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.closed = true
	ws := make([]*nativeWorker, 0, len(p.workers))
	for k, w := range p.workers {
		ws = append(ws, w)
		delete(p.workers, k)
	}
	p.mu.Unlock()
	for _, w := range ws {
		w.shutdown()
	}
}

// WarmUp pre-boots a FusionCore.wasm worker for (fileKey, docPath) so subsequent
// RenderLayer calls hit an already-loaded warm worker with 0ms boot latency.
func (p *NativeRenderPool) WarmUp(ctx context.Context, fileKey, docPath string, offline bool, log io.Writer) error {
	if p == nil {
		return nil
	}
	_, _, _, err := p.acquireWorker(ctx, fileKey, docPath, offline, log)
	return err
}

func (p *NativeRenderPool) acquireWorker(ctx context.Context, fileKey, docPath string, offline bool, log io.Writer) (*nativeWorker, bool, int64, error) {
	docKey := fileKey + "|" + docPath
	for {
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return nil, false, 0, fmt.Errorf("原生渲染池已关闭")
		}
		// Evict dead or idle workers first.
		now := time.Now()
		for k, w := range p.workers {
			if w.isDead() || now.Sub(w.lastUsedTime()) > nativeWorkerIdleTTL {
				delete(p.workers, k)
				go w.shutdown()
			}
		}
		if w, ok := p.workers[docKey]; ok && !w.isDead() {
			w.touch(now)
			p.mu.Unlock()
			return w, true, 0, nil
		}
		// Singleflight: if another goroutine is already booting this docKey, wait for it
		// instead of spawning and leaking a duplicate Node+WASM process.
		if inflight, ok := p.inflight[docKey]; ok {
			p.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, false, 0, ctx.Err()
			case <-inflight.done:
				if inflight.err != nil {
					return nil, false, 0, inflight.err
				}
				if inflight.worker != nil && !inflight.worker.isDead() {
					inflight.worker.touch(time.Now())
					return inflight.worker, true, 0, nil
				}
				// Retry if the shared boot worker already died.
				continue
			}
		}
		// Evict oldest worker if pool is at capacity.
		if len(p.workers) >= maxNativeWorkers {
			var oldestKey string
			var oldestTime time.Time
			for k, w := range p.workers {
				lu := w.lastUsedTime()
				if oldestKey == "" || lu.Before(oldestTime) {
					oldestKey, oldestTime = k, lu
				}
			}
			if oldestKey != "" {
				evicted := p.workers[oldestKey]
				delete(p.workers, oldestKey)
				go evicted.shutdown()
			}
		}
		boot := &nativeWorkerBoot{done: make(chan struct{})}
		if p.inflight == nil {
			p.inflight = make(map[string]*nativeWorkerBoot)
		}
		p.inflight[docKey] = boot
		p.mu.Unlock()

		var (
			bundle       FusionCoreBundle
			bundleErr    error
			defaultFonts DefaultFontBundle
			prepWG       sync.WaitGroup
		)
		prepWG.Add(2)
		go func() {
			defer prepWG.Done()
			bundle, bundleErr = EnsureFusionCoreWASM(ctx, p.config, offline, log)
		}()
		go func() {
			defer prepWG.Done()
			defaultFonts = EnsureDefaultFonts(ctx, p.config, offline)
		}()
		prepWG.Wait()

		var (
			w      *nativeWorker
			bootMS int64
			err    error
		)
		if bundleErr != nil {
			err = bundleErr
		} else {
			w, bootMS, err = spawnNativeWorker(ctx, p.assets, bundle, defaultFonts, fileKey, docPath)
		}

		p.mu.Lock()
		delete(p.inflight, docKey)
		if err != nil {
			boot.err = err
			close(boot.done)
			p.mu.Unlock()
			return nil, false, 0, err
		}
		if p.closed {
			boot.err = fmt.Errorf("原生渲染池已关闭")
			close(boot.done)
			p.mu.Unlock()
			w.shutdown()
			return nil, false, 0, boot.err
		}
		if w.renderer != "" {
			p.renderer = w.renderer
		}
		if bundle.Hash != "" {
			p.wasmHash = bundle.Hash
		}
		p.workers[docKey] = w
		boot.worker = w
		boot.bootMS = bootMS
		close(boot.done)
		p.mu.Unlock()
		return w, false, bootMS, nil
	}
}

func (p *NativeRenderPool) evictIfDead(w *nativeWorker) {
	if p == nil || w == nil || !w.isDead() {
		return
	}
	p.mu.Lock()
	if cur, ok := p.workers[w.docKey]; ok && cur == w {
		delete(p.workers, w.docKey)
	}
	p.mu.Unlock()
}

func spawnNativeWorker(ctx context.Context, assets NativeGLAssets, bundle FusionCoreBundle, defaultFonts DefaultFontBundle, fileKey, docPath string) (*nativeWorker, int64, error) {
	cmd := exec.Command(assets.NodeBin, "--no-wasm-tier-up", "--max-semi-space-size=4", "--expose-gc", assets.WorkerScript)
	cmd.Env = append(os.Environ(), "MODAO_NATIVE_GL_ADDON="+assets.AddonPath)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, 0, err
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, 0, err
	}
	stderrBuf := &cappedBuffer{limit: 32 << 10}
	w := &nativeWorker{
		docKey:  fileKey + "|" + docPath,
		fileKey: fileKey,
		docPath: docPath,
		cmd:     cmd,
		stdin:   stdin,
		stdout:  bufio.NewReaderSize(stdoutPipe, 256<<10),
		stderr:  stderrBuf,
	}
	w.touch(time.Now())
	cmd.Stderr = stderrBuf
	if err := cmd.Start(); err != nil {
		return nil, 0, fmt.Errorf("启动原生渲染进程失败：%w", err)
	}

	// 1. Wait for {"event":"ready", ...}
	readyMsg, err := w.readLineJSON(ctx)
	if err != nil {
		w.kill()
		return nil, 0, fmt.Errorf("原生渲染进程未就绪：%w（stderr=%s）", err, strings.TrimSpace(w.stderr.String()))
	}
	if ev, _ := readyMsg["event"].(string); ev != "ready" {
		w.kill()
		return nil, 0, fmt.Errorf("原生渲染进程握手异常：%v", readyMsg)
	}
	w.renderer, _ = readyMsg["renderer"].(string)

	// 2. Load document into FusionCore.wasm (with default CJK + UI fonts for v3.0.10 NovaText handshake)
	id := w.nextID.Add(1)
	loadPayload := map[string]any{
		"id":      id,
		"cmd":     "load_doc",
		"fileKey": fileKey,
		"docPath": docPath,
		"wasmJs":  bundle.JSPath,
		"wasmBin": bundle.WASMPath,
	}
	if defaultFonts.DefaultPath != "" {
		loadPayload["defaultFont"] = defaultFonts.DefaultPath
	}
	if defaultFonts.UIPath != "" {
		loadPayload["uiFont"] = defaultFonts.UIPath
	}
	if err := w.writeJSON(loadPayload); err != nil {
		w.kill()
		return nil, 0, err
	}
	resp, err := w.readLineJSON(ctx)
	if err != nil {
		w.kill()
		return nil, 0, fmt.Errorf("FusionCore 加载文档失败：%w（stderr=%s）", err, strings.TrimSpace(w.stderr.String()))
	}
	if ok, _ := resp["ok"].(bool); !ok {
		errMsg, _ := resp["error"].(string)
		w.kill()
		return nil, 0, fmt.Errorf("FusionCore 加载文档失败：%s", errMsg)
	}
	bootMS := int64(0)
	if f, ok := resp["bootMs"].(float64); ok {
		bootMS = int64(f)
	}
	w.touch(time.Now())
	return w, bootMS, nil
}

func (w *nativeWorker) writeJSON(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	_, err = w.stdin.Write(raw)
	if err != nil {
		w.markDead()
	}
	return err
}

func (w *nativeWorker) readLineJSON(ctx context.Context) (map[string]any, error) {
	type lineRes struct {
		line []byte
		err  error
	}
	ch := make(chan lineRes, 1)
	go func() {
		b, err := w.stdout.ReadBytes('\n')
		ch <- lineRes{line: b, err: err}
	}()
	select {
	case <-ctx.Done():
		w.kill()
		return nil, ctx.Err()
	case res := <-ch:
		if res.err != nil {
			w.markDead()
			return nil, res.err
		}
		var obj map[string]any
		if err := json.Unmarshal(bytes.TrimSpace(res.line), &obj); err != nil {
			w.markDead()
			return nil, fmt.Errorf("解析渲染进程 JSON 失败：%w", err)
		}
		return obj, nil
	}
}

func (w *nativeWorker) shutdown() {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.isDead() && w.stdin != nil {
		_ = w.writeJSON(map[string]any{"id": w.nextID.Add(1), "cmd": "shutdown"})
		_ = w.stdin.Close()
	}
	w.markDead()
	if w.cmd != nil && w.cmd.Process != nil {
		done := make(chan struct{})
		go func() {
			_ = w.cmd.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(1500 * time.Millisecond):
			_ = w.cmd.Process.Kill()
			<-done
		}
	}
}

func (w *nativeWorker) kill() {
	if w == nil {
		return
	}
	w.markDead()
	if w.stdin != nil {
		_ = w.stdin.Close()
	}
	if w.cmd != nil && w.cmd.Process != nil {
		_ = w.cmd.Process.Kill()
		_ = w.cmd.Wait()
	}
}

// RenderLayer renders any board or sub-layer as PNG/JPEG/SVG via headless Metal-GL FusionCore.
func (p *NativeRenderPool) RenderLayer(
	ctx context.Context,
	auth *session.Document,
	req NativeRenderRequest,
	log io.Writer,
) (NativeRenderResult, error) {
	if p == nil {
		return NativeRenderResult{}, fmt.Errorf("原生渲染池未初始化")
	}
	if strings.TrimSpace(req.DocPath) == "" || !fileExistsNonEmpty(req.DocPath) {
		return NativeRenderResult{}, fmt.Errorf("原生渲染缺少本地文档缓存（.pixkw）")
	}
	if strings.TrimSpace(req.GUID) == "" {
		return NativeRenderResult{}, fmt.Errorf("原生渲染缺少目标 guid")
	}
	if strings.TrimSpace(req.OutPath) == "" {
		return NativeRenderResult{}, fmt.Errorf("原生渲染缺少输出路径")
	}
	scale := req.Scale
	if scale <= 0 {
		scale = 1
	}
	format := strings.ToLower(strings.TrimSpace(req.Format))
	if format == "" {
		format = "png"
	}

	// Overlap image caching, real web-font catalog + font caching, and worker boot concurrently!
	var (
		imgPaths     map[string]string
		webFontsJSON []byte
		fontPaths    map[string]string
		w            *nativeWorker
		warmHit      bool
		bootMS       int64
		workerErr    error
		prepWG       sync.WaitGroup
	)
	prepWG.Add(3)
	go func() {
		defer prepWG.Done()
		imgPaths = EnsureCachedImages(ctx, p.config, auth, req.ImageHashes, req.Offline)
	}()
	go func() {
		defer prepWG.Done()
		var fontSHAs []string
		webFontsJSON, fontSHAs = BuildWebFontCatalogSubset(req.FontFamilies)
		if len(fontSHAs) > 0 {
			fontPaths = EnsureCachedFonts(ctx, p.config, fontSHAs, req.Offline)
		}
	}()
	go func() {
		defer prepWG.Done()
		w, warmHit, bootMS, workerErr = p.acquireWorker(ctx, req.FileKey, req.DocPath, req.Offline, log)
	}()
	prepWG.Wait()
	if workerErr != nil {
		return NativeRenderResult{}, workerErr
	}
	w.mu.Lock()
	defer func() {
		w.touch(time.Now())
		p.evictIfDead(w)
		w.mu.Unlock()
	}()
	if w.isDead() {
		return NativeRenderResult{}, fmt.Errorf("原生渲染进程已退出")
	}

	id := w.nextID.Add(1)
	exportPayload := map[string]any{
		"id":                id,
		"cmd":               "export",
		"guid":              req.GUID,
		"format":            format,
		"scale":             scale,
		"outPath":           req.OutPath,
		"images":            imgPaths,
		"contentOnly":       req.ContentOnly,
		"useAbsoluteBounds": req.UseAbsoluteBounds,
	}
	if len(fontPaths) > 0 {
		exportPayload["fonts"] = fontPaths
	}
	if len(webFontsJSON) > 0 {
		exportPayload["webFontsJson"] = string(webFontsJSON)
	}
	if err := w.writeJSON(exportPayload); err != nil {
		return NativeRenderResult{}, err
	}

	for {
		msg, err := w.readLineJSON(ctx)
		if err != nil {
			return NativeRenderResult{}, fmt.Errorf("原生 GPU 导出通信失败：%w", err)
		}
		if ev, _ := msg["event"].(string); ev == "need_resources" {
			var wantImgs []string
			if rawList, ok := msg["images"].([]any); ok {
				for _, item := range rawList {
					if s, ok := item.(string); ok && s != "" {
						wantImgs = append(wantImgs, s)
					}
				}
			}
			var wantFontIDs []string
			if rawFonts, ok := msg["fonts"].([]any); ok {
				for _, item := range rawFonts {
					if fm, ok := item.(map[string]any); ok {
						if fid, _ := fm["id"].(string); fid != "" {
							wantFontIDs = append(wantFontIDs, fid)
						}
					} else if fid, ok := item.(string); ok && fid != "" {
						wantFontIDs = append(wantFontIDs, fid)
					}
				}
			}
			suppliedImgs := make(map[string]string, len(wantImgs))
			suppliedFonts := make(map[string]string, len(wantFontIDs))
			var missingImgs []string
			for _, hash := range wantImgs {
				if path, supplied := imgPaths[hash]; supplied {
					suppliedImgs[hash] = path
				} else {
					missingImgs = append(missingImgs, hash)
				}
			}
			var missingFonts []string
			for _, fontID := range wantFontIDs {
				if path, supplied := fontPaths[fontID]; supplied {
					suppliedFonts[fontID] = path
				} else {
					missingFonts = append(missingFonts, fontID)
				}
			}
			var resWG sync.WaitGroup
			if len(missingImgs) > 0 {
				resWG.Go(func() {
					for key, path := range EnsureCachedImages(ctx, p.config, auth, missingImgs, req.Offline) {
						suppliedImgs[key] = path
					}
				})
			}
			if len(missingFonts) > 0 {
				for key, path := range EnsureCachedFonts(ctx, p.config, missingFonts, req.Offline) {
					suppliedFonts[key] = path
				}
			}
			resWG.Wait()
			if err := w.writeJSON(map[string]any{
				"id":     id,
				"cmd":    "provide_resources",
				"images": suppliedImgs,
				"fonts":  suppliedFonts,
			}); err != nil {
				return NativeRenderResult{}, err
			}
			continue
		}

		if ok, _ := msg["ok"].(bool); !ok {
			errStr, _ := msg["error"].(string)
			return NativeRenderResult{}, fmt.Errorf("原生 GPU 导出失败：%s", errStr)
		}
		return NativeRenderResult{
			GUID:         req.GUID,
			Format:       format,
			Width:        jsonInt(msg["width"]),
			Height:       jsonInt(msg["height"]),
			Bytes:        int64(jsonInt(msg["bytes"])),
			Tiles:        jsonInt(msg["tiles"]),
			ImagesLoaded: jsonInt(msg["imagesLoaded"]),
			ExportMS:     int64(jsonInt(msg["exportMs"])),
			BootMS:       bootMS,
			WarmHit:      warmHit,
			Renderer:     w.renderer,
		}, nil
	}
}

// CaptureBoardPNG renders a pixel-exact, border-free 1x board screenshot with ZERO browser.
func (p *NativeRenderPool) CaptureBoardPNG(
	ctx context.Context,
	auth *session.Document,
	fileKey, docPath string,
	target Target,
	hashes []string,
	outPath string,
	width, height int,
	offline bool,
	log io.Writer,
) (string, NativeRenderResult, error) {
	return p.CaptureBoardPNGWithFonts(ctx, auth, fileKey, docPath, target, hashes, nil, outPath, width, height, offline, log)
}

// CaptureBoardPNGWithFonts renders a pixel-exact, border-free 1x board screenshot with ZERO browser
// while preloading exact Modao cloud web fonts referenced by the board subtree.
func (p *NativeRenderPool) CaptureBoardPNGWithFonts(
	ctx context.Context,
	auth *session.Document,
	fileKey, docPath string,
	target Target,
	hashes, fontFamilies []string,
	outPath string,
	width, height int,
	offline bool,
	log io.Writer,
) (string, NativeRenderResult, error) {
	if strings.TrimSpace(outPath) == "" {
		return "", NativeRenderResult{}, fmt.Errorf("截图输出路径为空")
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return "", NativeRenderResult{}, err
	}
	rawPath := strings.TrimSuffix(outPath, filepath.Ext(outPath)) + "-raw.png"

	res, err := p.RenderLayer(ctx, auth, NativeRenderRequest{
		FileKey:           fileKey,
		DocPath:           docPath,
		GUID:              target.ID,
		Format:            "png",
		Scale:             1,
		OutPath:           rawPath,
		ImageHashes:       hashes,
		FontFamilies:      fontFamilies,
		ContentOnly:       true,
		UseAbsoluteBounds: false,
		Offline:           offline,
	}, log)
	if err != nil {
		return "", NativeRenderResult{}, err
	}

	rawBytes, err := os.ReadFile(rawPath)
	if err != nil {
		return "", NativeRenderResult{}, err
	}
	// Fast path: exact dimensions -> verify PNG magic + IHDR + IEND without paying full zlib/RGBA decode.
	if fastW, fastH, fastErr := readPNGDimensionsFast(rawBytes); fastErr == nil && fastW == width && fastH == height {
		if err := securefs.WriteFileAtomic(outPath, rawBytes, 0o644); err != nil {
			return "", NativeRenderResult{}, err
		}
		return rawPath, res, nil
	}
	img, err := imageops.DecodePNGBytes(rawBytes)
	if err != nil {
		return "", NativeRenderResult{}, fmt.Errorf("原生 PNG 解码失败：%w", err)
	}
	gotW, gotH := img.Bounds().Dx(), img.Bounds().Dy()
	if intAbs(gotW-width) > 2 || intAbs(gotH-height) > 2 {
		return "", NativeRenderResult{}, fmt.Errorf("原生 PNG 尺寸 %dx%d 与目标 %dx%d 偏差超出 2px 容差", gotW, gotH, width, height)
	}
	if gotW == width && gotH == height {
		if err := securefs.WriteFileAtomic(outPath, rawBytes, 0o644); err != nil {
			return "", NativeRenderResult{}, err
		}
		return rawPath, res, nil
	}
	resized := imageops.Resize(img, width, height)
	if err := imageops.WritePNG(outPath, resized); err != nil {
		return "", NativeRenderResult{}, err
	}
	if _, err := imageops.ValidatePNG(outPath, width, height); err != nil {
		return "", NativeRenderResult{}, err
	}
	return rawPath, res, nil
}

// readPNGDimensionsFast validates the PNG signature, IHDR header, and trailing IEND chunk
// in O(1) without decompressing pixel data.
func readPNGDimensionsFast(data []byte) (int, int, error) {
	if len(data) < 45 {
		return 0, 0, fmt.Errorf("PNG 数据过短")
	}
	if !bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
		return 0, 0, fmt.Errorf("无效 PNG 签名")
	}
	ihdrLen := binary.BigEndian.Uint32(data[8:12])
	if ihdrLen != 13 || string(data[12:16]) != "IHDR" {
		return 0, 0, fmt.Errorf("无效 PNG IHDR")
	}
	// Verify trailing 12-byte IEND chunk.
	iend := []byte{0x00, 0x00, 0x00, 0x00, 'I', 'E', 'N', 'D', 0xae, 0x42, 0x60, 0x82}
	if !bytes.Equal(data[len(data)-12:], iend) {
		return 0, 0, fmt.Errorf("PNG 缺少有效 IEND 结尾")
	}
	w := int(binary.BigEndian.Uint32(data[16:20]))
	h := int(binary.BigEndian.Uint32(data[20:24]))
	if w <= 0 || h <= 0 {
		return 0, 0, fmt.Errorf("无效 PNG 尺寸 %dx%d", w, h)
	}
	return w, h, nil
}

// ExportSlice renders any board or sub-layer slice (PNG/SVG, 1x/2x/3x/any scale) with ZERO browser.
func (p *NativeRenderPool) ExportSlice(
	ctx context.Context,
	auth *session.Document,
	docRes *ZeroBrowserDocResult,
	options SliceOptions,
	offline bool,
	log io.Writer,
) (SliceResult, error) {
	return (SliceRenderer{Config: p.config, GPU: p}).ExportSlice(ctx, auth, docRes, options, offline, log)
}

// SliceRenderer uses the decoded document directly. GPU is an optional borrowed pool.
type SliceRenderer struct {
	Config    Config
	GPU       *NativeRenderPool
	transient bool
	snapshot  []byte
}

var ErrGoSlice = errors.New("纯 Go 切图失败")

func (r SliceRenderer) ExportSlice(
	ctx context.Context,
	auth *session.Document,
	docRes *ZeroBrowserDocResult,
	options SliceOptions,
	offline bool,
	log io.Writer,
) (SliceResult, error) {
	if docRes == nil || docRes.Doc == nil {
		return SliceResult{}, fmt.Errorf("缺少零浏览器文档缓存")
	}
	layerID := strings.TrimSpace(options.LayerID)
	if layerID == "" {
		layerID = strings.TrimSpace(options.Board.ID)
	}
	if layerID == "" {
		return SliceResult{}, fmt.Errorf("切图缺少目标 layerID / boardID")
	}
	options.LayerID = layerID
	if options.Scale <= 0 {
		options.Scale = 1
	}
	format := strings.ToLower(strings.TrimSpace(options.Format))
	if format == "" {
		format = "svg"
	}
	options.Format = format
	if options.GoOnly && options.GPUOnly || format != "png" && format != "svg" {
		return SliceResult{}, fmt.Errorf("切图格式或渲染模式无效")
	}

	// Resolve logical dimensions from KiwiDoc directly (no browser needed!).
	dimensions, err := resolveSliceDimensionsFromDoc(docRes.Doc, options)
	if err != nil {
		return SliceResult{}, err
	}
	ext := ".png"
	panelFormat := "PNG"
	if format == "svg" {
		ext = ".svg"
		panelFormat = "SVG"
	}

	tmpDir, err := os.MkdirTemp("", "modao-native-slice-*")
	if err != nil {
		return SliceResult{}, err
	}
	defer os.RemoveAll(tmpDir)
	tmpFile := filepath.Join(tmpDir, SafeName(layerID)+ext)

	pageName := strings.TrimSpace(options.Page)
	if pageName == "" {
		if page, _ := docRes.Doc.AncestorChain(layerID); page != nil {
			pageName = page.Name
		}
	}
	var bounds SliceRenderBounds
	source, err := r.renderSlice(ctx, auth, docRes, options, offline, tmpFile, &bounds, log)
	if err != nil {
		if options.GoOnly && errors.Is(err, ErrGoRenderUnsupported) && NativeRendererAvailable(r.Config) {
			return SliceResult{}, fmt.Errorf("%w；可用 --native-only 按原图层和倍率切图", err)
		}
		return SliceResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return SliceResult{}, err
	}

	out := strings.TrimSpace(options.Out)
	if out == "" {
		out = filepath.Join(r.Config.Paths.OutRoot, "slices", SafeName(layerID)+ext)
	}
	published, err := publishSliceDownload(tmpFile, out, format, dimensions)
	if err != nil {
		if source == GoPNGRenderer {
			return SliceResult{}, fmt.Errorf("%w：%w", ErrGoSlice, err)
		}
		return SliceResult{}, err
	}
	if format == "png" && !published.DimensionsValidated && matchesSlicePixels(dimensions.Width, dimensions.Height, options.Scale, published.Width, published.Height) {
		published.DimensionsValidated = true
		published.Status = SliceValidationPNGVerified
	}

	result := SliceResult{
		LayerID:             layerID,
		BoardID:             options.Board.ID,
		Page:                pageName,
		Scale:               options.Scale,
		AppliedScale:        options.Scale,
		ScaleValidated:      true,
		Format:              format,
		Out:                 out,
		Bytes:               published.Bytes,
		SHA256:              published.SHA256,
		Width:               published.Width,
		Height:              published.Height,
		LogicalWidth:        dimensions.Width,
		LogicalHeight:       dimensions.Height,
		LogicalSizeSource:   dimensions.Source,
		PNGValidated:        published.PNGValidated,
		DimensionsValidated: published.DimensionsValidated,
		FormatValidated:     true,
		ValidationStatus:    published.Status,
		PanelFormat:         panelFormat,
		SourcePath:          source,
		DiagnosticsDir:      options.DiagnosticsDir,
	}
	if source == GoPNGRenderer {
		result.RenderBounds = &bounds
	}
	return result, nil
}

func (r SliceRenderer) renderSlice(ctx context.Context, auth *session.Document, docRes *ZeroBrowserDocResult, options SliceOptions, offline bool, tmpFile string, bounds *SliceRenderBounds, log io.Writer) (string, error) {
	if !options.GPUOnly {
		scene := kiwiScene{doc: docRes.Doc, config: r.Config, auth: auth, offline: offline, scale: options.Scale}
		if options.Format == "svg" {
			if !canExportVector(docRes.Doc, options.LayerID, 0) {
				// 对矢量导出器不能完整表达的合成保留最终视觉内容，并在回执中标明内嵌位图。
				path := tmpFile + ".png"
				if err := scene.renderPNG(ctx, options.LayerID, path, ""); err != nil {
					return "", fmt.Errorf("%w：%w", ErrGoSlice, err)
				}
				data, err := os.ReadFile(path)
				if err != nil {
					return "", err
				}
				width, height, err := readPNGDimensionsFast(data)
				if err != nil {
					return "", err
				}
				svg := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" viewBox="0 0 %d %d"><image width="%d" height="%d" href="data:image/png;base64,%s"/></svg>`, width, height, width, height, width, height, base64.StdEncoding.EncodeToString(data))
				return GoEmbeddedSVGRenderer, os.WriteFile(tmpFile, []byte(svg), 0o600)
			}
			data, _, _, err := ExportNodeSVG(docRes.Doc, options.LayerID)
			if err != nil {
				return "", fmt.Errorf("%w：%w", ErrGoSlice, err)
			}
			return GoSVGRenderer, os.WriteFile(tmpFile, data, 0o600)
		}
		if err := scene.renderPNGWithBounds(ctx, options.LayerID, tmpFile, "", bounds); err != nil {
			return "", fmt.Errorf("%w：%w", ErrGoSlice, err)
		}
		return GoPNGRenderer, nil
	}
	if r.snapshot != nil {
		docRes.CachePath = filepath.Join(filepath.Dir(tmpFile), "doc.pixkw")
		if err := os.WriteFile(docRes.CachePath, r.snapshot, 0o600); err != nil {
			return "", err
		}
	}
	if !fileExistsNonEmpty(docRes.CachePath) {
		return "", fmt.Errorf("缺少零浏览器文档缓存")
	}
	pool := r.GPU
	if pool == nil {
		var err error
		pool, err = NewNativeRenderPool(r.Config)
		if err != nil {
			return "", err
		}
		defer pool.Close()
	}
	hashes, fontFamilies := CollectSubtreeResources(docRes.Doc, options.LayerID)
	if (len(hashes) == 0 || len(fontFamilies) == 0) && options.Board.ID != "" && options.Board.ID != options.LayerID {
		boardImages, boardFonts := CollectSubtreeResources(docRes.Doc, options.Board.ID)
		if len(hashes) == 0 {
			hashes = boardImages
		}
		if len(fontFamilies) == 0 {
			fontFamilies = boardFonts
		}
	}
	if r.transient {
		docRes.Doc = nil
		debug.FreeOSMemory()
	}
	result, err := pool.RenderLayer(ctx, auth, NativeRenderRequest{
		FileKey: docRes.Revision.FileKey, DocPath: docRes.CachePath,
		GUID: options.LayerID, Format: options.Format, Scale: options.Scale, OutPath: tmpFile,
		ImageHashes: hashes, FontFamilies: fontFamilies, ContentOnly: true, Offline: offline,
	}, log)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("native-gl:FusionCore(%s)", result.Renderer), nil
}

// ExportSliceZeroBrowser runs a standalone zero-browser slice export (no daemon, no Chrome).
func ExportSliceZeroBrowser(
	ctx context.Context,
	config Config,
	auth *session.Document,
	shareURL string,
	options SliceOptions,
	offline bool,
	log io.Writer,
) (SliceResult, error) {
	return ExportSliceZeroBrowserWithRev(ctx, config, auth, shareURL, options, nil, offline, false, log)
}

// ExportSliceZeroBrowserWithRev runs a standalone zero-browser slice export, reusing a
// pre-checked DocumentRevision when available to avoid duplicate /access HTTP round-trips.
func ExportSliceZeroBrowserWithRev(
	ctx context.Context,
	config Config,
	auth *session.Document,
	shareURL string,
	options SliceOptions,
	precheckedRev *DocumentRevision,
	offline, noCache bool,
	log io.Writer,
) (SliceResult, error) {
	docRes, err := FetchDocumentZeroBrowser(ctx, config, auth, shareURL, ZeroBrowserDocOptions{
		Scope:         sliceScope(options),
		NoCache:       noCache,
		Offline:       offline,
		Transient:     true,
		PrecheckedRev: precheckedRev,
	})
	if err != nil {
		return SliceResult{}, err
	}
	return (SliceRenderer{Config: config, transient: true}).ExportSlice(ctx, auth, docRes, options, offline, log)
}

func sliceScope(options SliceOptions) *KiwiScope {
	if options.GoOnly && options.LayerID != "" {
		return &KiwiScope{Roots: []string{options.LayerID}}
	}
	scope := &KiwiScope{Roots: []string{options.Board.ID}}
	if options.LayerID != "" && options.LayerID != options.Board.ID {
		scope.Roots = append(scope.Roots, options.LayerID)
	}
	return scope
}

func resolveSliceDimensionsFromDoc(doc *KiwiDoc, options SliceOptions) (sliceDimensions, error) {
	if strings.TrimSpace(options.LayerSize) != "" {
		width, height, err := ParseSliceLayerSize(options.LayerSize)
		if err != nil {
			return sliceDimensions{}, err
		}
		if options.Format == "png" {
			return makeSliceDimensions(width, height, "layer-size", options.Scale)
		}
		return sliceDimensions{Width: width, Height: height, Source: "layer-size"}, nil
	}
	if doc != nil {
		if node := doc.ByID[strings.TrimSpace(options.LayerID)]; node != nil {
			size := node.Size
			if (size == nil || size.X <= 0 || size.Y <= 0) && node.Type == "INSTANCE" && node.SymbolData != nil {
				if master := doc.ByID[node.SymbolData.SymbolID.String()]; master != nil {
					size = master.Size
				}
			}
			if size != nil && size.X > 0 && size.Y > 0 {
				return sliceDimensions{Width: size.X, Height: size.Y, Source: "kiwi-node"}, nil
			}
		}
	}
	if strings.TrimSpace(options.LayerID) == strings.TrimSpace(options.Board.ID) && !options.Board.IsAutoSize() {
		if w, h, err := ParseSize(options.Board.Size); err == nil && w > 0 && h > 0 {
			if options.Format == "png" {
				if err := checkSlicePixelBudget(float64(w), float64(h), options.Scale); err != nil {
					return sliceDimensions{}, err
				}
			}
			return sliceDimensions{Width: float64(w), Height: float64(h), Source: "board-size"}, nil
		}
	}
	return sliceDimensions{Source: SliceSizeSourceUnverified}, nil
}

func matchesSlicePixels(width, height, scale float64, pixelsWide, pixelsHigh int) bool {
	expected, err := makeSliceDimensions(width, height, "", scale)
	return err == nil && expected.ExpectedWidth == pixelsWide && expected.ExpectedHeight == pixelsHigh
}

func jsonInt(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case int64:
		return int(x)
	default:
		return 0
	}
}

type cappedBuffer struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	limit int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.buf.Len() < c.limit {
		rem := c.limit - c.buf.Len()
		if len(p) > rem {
			_, _ = c.buf.Write(p[:rem])
		} else {
			_, _ = c.buf.Write(p)
		}
	}
	return len(p), nil
}

func (c *cappedBuffer) String() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

// isNativeRenderFallbackErr reports whether a native GPU render error is a host/capability
// issue where falling back to Chrome makes sense.
func isNativeRenderFallbackErr(err error) bool {
	return err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, ErrGoSlice)
}
