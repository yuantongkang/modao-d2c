package modao

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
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
		home = config.runtimeHome()
	}
	return home
}

func fileExistsNonEmpty(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir() && st.Size() > 0
}
