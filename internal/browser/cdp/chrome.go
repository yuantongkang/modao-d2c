package cdp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/chromedp"
)

type chromeProcess struct {
	ctx             context.Context
	owner           *chromedp.Browser
	userDataDir     string
	cleanupDir      bool
	cancelBrowser   context.CancelFunc
	cancelAllocator context.CancelFunc
	profileLock     *os.File
	closeOnce       sync.Once
	closeErr        error
}

func findChrome(explicit string) (string, error) {
	if explicit != "" {
		path, err := exec.LookPath(explicit)
		if err != nil {
			return "", fmt.Errorf("指定的 Chrome 不可执行")
		}
		return path, nil
	}
	candidates := []string{}
	for _, env := range []string{"MODAO_CHROME_PATH", "CHROME_PATH", "GOOGLE_CHROME_BIN"} {
		if value := strings.TrimSpace(os.Getenv(env)); value != "" {
			candidates = append(candidates, value)
		}
	}
	switch runtime.GOOS {
	case "darwin":
		candidates = append(candidates,
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			filepath.Join(homeDir(), "Applications/Google Chrome.app/Contents/MacOS/Google Chrome"))
	case "windows":
		for _, env := range []string{"PROGRAMFILES", "PROGRAMFILES(X86)", "LOCALAPPDATA"} {
			if base := os.Getenv(env); base != "" {
				candidates = append(candidates, filepath.Join(base, "Google", "Chrome", "Application", "chrome.exe"))
			}
		}
	case "linux":
		candidates = append(candidates, "/usr/bin/google-chrome", "/usr/bin/google-chrome-stable", "/usr/bin/chromium", "/usr/bin/chromium-browser")
	}
	candidates = append(candidates, "google-chrome", "google-chrome-stable", "chromium", "chrome")
	for _, candidate := range candidates {
		if path, err := exec.LookPath(candidate); err == nil {
			return path, nil
		}
	}
	return "", fmt.Errorf("找不到 Google Chrome；可设置 MODAO_CHROME_PATH")
}

func FindChrome(explicit string) (string, error) { return findChrome(explicit) }

// Only output produced by this launch can authorize a connection. In
// particular, neither a stale DevToolsActivePort nor /json/version is trusted.
type launchOutput struct {
	mu            sync.Mutex
	requestedPort int
	websocketURL  string
	diagnostics   []string
}

func (o *launchOutput) Write(data []byte) (int, error) {
	line := strings.TrimSpace(string(data))
	o.recordDiagnostics(line)
	const prefix = "DevTools listening on "
	if strings.HasPrefix(line, prefix) {
		address := strings.TrimSpace(strings.TrimPrefix(line, prefix))
		parsed, err := url.Parse(address)
		if err != nil || parsed.Scheme != "ws" || parsed.Hostname() != "127.0.0.1" ||
			parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" ||
			!strings.HasPrefix(parsed.Path, "/devtools/browser/") ||
			strings.TrimPrefix(parsed.Path, "/devtools/browser/") == "" {
			return 0, fmt.Errorf("Chrome 启动日志中的 DevTools 地址不安全")
		}
		port, err := strconv.Atoi(parsed.Port())
		if err != nil || port <= 0 || port > 65535 || (o.requestedPort != 0 && port != o.requestedPort) {
			return 0, fmt.Errorf("Chrome 启动日志中的 DevTools 端口不匹配")
		}
		o.mu.Lock()
		if o.websocketURL == "" {
			o.websocketURL = address
		}
		o.mu.Unlock()
	}
	// Do not retain Chrome's output: it can contain credentials and query strings.
	return len(data), nil
}

func (o *launchOutput) recordDiagnostics(line string) {
	lower := strings.ToLower(line)
	for _, marker := range []struct {
		text string
		name string
	}{
		{"access is denied", "访问被拒绝"},
		{"permission denied", "访问被拒绝"},
		{"cannot find", "所需文件不存在"},
		{"already in use", "profile或资源已占用"},
		{"crashpad", "Crashpad"},
		{"sandbox", "沙箱"},
		{"fatal", "Chrome致命错误"},
		{"error:", "Chrome错误日志"},
		{"failed to create", "创建资源失败"},
		{"failed to load", "加载资源失败"},
		{"0xc0000142", "Windows进程初始化失败"},
		{"0xc0000005", "Windows访问异常"},
	} {
		if !strings.Contains(lower, marker.text) {
			continue
		}
		o.mu.Lock()
		found := false
		for _, existing := range o.diagnostics {
			found = found || existing == marker.name
		}
		if !found {
			o.diagnostics = append(o.diagnostics, marker.name)
		}
		o.mu.Unlock()
	}
}

func (o *launchOutput) failure(err error, started bool) error {
	stage := "DevTools连接失败"
	switch {
	case !started:
		stage = "进程未启动"
	case strings.Contains(err.Error(), "chrome failed to start"):
		stage = "进程提前退出"
	case strings.Contains(err.Error(), "websocket url timeout"):
		stage = "等待DevTools地址超时"
	case o.address() != "":
		stage = "已取得地址但CDP握手失败"
	}
	if errors.Is(err, os.ErrPermission) {
		o.recordDiagnostics("permission denied")
	}
	o.mu.Lock()
	details := strings.Join(o.diagnostics, "、")
	o.mu.Unlock()
	if details == "" {
		details = "无已识别的启动日志"
	}
	return fmt.Errorf("Chrome 启动失败，未获得本次进程的 DevTools 连接（阶段：%s；诊断：%s）", stage, details)
}

func (o *launchOutput) address() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.websocketURL
}

func guardPort(port int) error {
	if port < 0 || port > 65535 {
		return fmt.Errorf("Chrome 端口非法：%d", port)
	}
	if port == 0 {
		return nil
	}
	listener, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return fmt.Errorf("CDP 端口不可用，拒绝连接既有浏览器：%w", err)
	}
	return listener.Close()
}

func startChrome(ctx context.Context, options LaunchOptions, chromePath string) (*chromeProcess, string, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", "", err
	}
	if err := guardPort(options.Port); err != nil {
		return nil, "", "", err
	}
	extra, err := extraAllocatorOptions(options.ExtraArgs)
	if err != nil {
		return nil, "", "", err
	}
	dir, temporary, lock, err := prepareProfile(options.UserDataDir)
	if err != nil {
		return nil, "", "", err
	}
	output := &launchOutput{requestedPort: options.Port}
	var launchedCommand *exec.Cmd
	allocatorOptions := []chromedp.ExecAllocatorOption{
		chromedp.ExecPath(chromePath), chromedp.UserDataDir(dir),
		chromedp.NoFirstRun, chromedp.NoDefaultBrowserCheck,
		chromedp.Flag("remote-debugging-port", strconv.Itoa(options.Port)),
		chromedp.Flag("remote-debugging-address", "127.0.0.1"),
		chromedp.Flag("disable-background-networking", true),
		chromedp.Flag("disable-component-update", true),
		chromedp.Flag("disable-default-apps", true), chromedp.Flag("disable-sync", true),
		chromedp.Flag("disable-dev-shm-usage", true), chromedp.Flag("mute-audio", true),
		chromedp.Flag("password-store", "basic"), chromedp.Flag("use-mock-keychain", true),
		chromedp.Flag("disable-popup-blocking", true),
		chromedp.Flag("disable-features", "Translate,BackForwardCache,MediaRouter,OptimizationHints,CalculateNativeWinOcclusion"),
		chromedp.CombinedOutput(output), chromedp.WSURLReadTimeout(20 * time.Second),
		chromedp.ModifyCmdFunc(func(command *exec.Cmd) {
			launchedCommand = command
			configureProcess(command)
			command.Cancel = func() error { terminateProcess(command.Process); return nil }
			command.WaitDelay = 2 * time.Second
		}),
	}
	if options.Headless {
		allocatorOptions = append(allocatorOptions, chromedp.Flag("headless", "new"), chromedp.Flag("hide-scrollbars", true))
	}
	windowSize := options.WindowSize
	if windowSize == nil && options.Viewport != nil {
		windowSize = &WindowSize{Width: options.Viewport.Width, Height: options.Viewport.Height}
	}
	if windowSize != nil {
		allocatorOptions = append(allocatorOptions, chromedp.WindowSize(windowSize.Width, windowSize.Height))
	}
	if options.Locale != "" {
		allocatorOptions = append(allocatorOptions, chromedp.Flag("lang", options.Locale))
	}
	if options.DisableExtensions || len(options.Extensions) == 0 {
		allocatorOptions = append(allocatorOptions, chromedp.Flag("disable-extensions", true))
	} else {
		allocatorOptions = append(allocatorOptions, chromedp.Flag("enable-unsafe-extension-debugging", true))
	}
	allocatorOptions = append(allocatorOptions, extra...)
	allocCtx, cancelAllocator := chromedp.NewExecAllocator(ctx, allocatorOptions...)
	ownerCtx, cancelBrowser := chromedp.NewContext(allocCtx,
		chromedp.WithLogf(func(string, ...any) {}), chromedp.WithErrorf(func(string, ...any) {}))
	p := &chromeProcess{ctx: ownerCtx, userDataDir: dir, cleanupDir: temporary,
		cancelAllocator: cancelAllocator, cancelBrowser: cancelBrowser, profileLock: lock}
	// Allocate the real chromedp Browser without starting a second target
	// manager; raw CDP below owns auto-attachment and pre-script initialization.
	state := chromedp.FromContext(ownerCtx)
	p.owner, err = state.Allocator.Allocate(ownerCtx,
		chromedp.WithBrowserLogf(func(string, ...any) {}), chromedp.WithBrowserErrorf(func(string, ...any) {}))
	if err != nil {
		failure := output.failure(err, launchedCommand != nil && launchedCommand.Process != nil)
		p.Close()
		if ctx.Err() != nil {
			return nil, "", "", ctx.Err()
		}
		return nil, "", "", failure
	}
	state.Browser = p.owner
	address := output.address()
	if address == "" || p.owner.Process() == nil {
		p.Close()
		return nil, "", "", fmt.Errorf("Chrome DevTools 连接缺少进程归属证据")
	}
	parsed, _ := url.Parse(address)
	return p, "http://" + parsed.Host, address, nil
}

func extraAllocatorOptions(args []string) ([]chromedp.ExecAllocatorOption, error) {
	result := make([]chromedp.ExecAllocatorOption, 0, len(args))
	for _, arg := range args {
		if !strings.HasPrefix(arg, "--") || len(arg) <= 2 {
			return nil, fmt.Errorf("Chrome 额外参数必须是独立的 --flag 或 --flag=value")
		}
		name, value, hasValue := strings.Cut(arg[2:], "=")
		key := strings.ToLower(strings.ReplaceAll(name, "_", "-"))
		if strings.HasPrefix(key, "remote-debugging") || strings.HasPrefix(key, "remote-allow") ||
			key == "user-data-dir" || key == "profile-directory" || key == "app" || key == "app-id" ||
			key == "load-extension" || key == "disable-extensions-except" || key == "restore-last-session" {
			return nil, fmt.Errorf("Chrome 额外参数不能覆盖 profile、CDP 或启动页面")
		}
		if hasValue {
			result = append(result, chromedp.Flag(name, value))
		} else {
			result = append(result, chromedp.Flag(name, true))
		}
	}
	return result, nil
}

func (p *chromeProcess) Close() error {
	if p == nil {
		return nil
	}
	p.closeOnce.Do(func() {
		if p.owner != nil {
			ctx, cancel := context.WithTimeout(p.ctx, 3*time.Second)
			_ = chromedp.Cancel(ctx)
			cancel()
		}
		p.cancelBrowser()
		p.cancelAllocator()
		if p.profileLock != nil {
			p.profileLock.Close()
		}
		if p.cleanupDir {
			p.closeErr = os.RemoveAll(p.userDataDir)
		}
	})
	return p.closeErr
}

func homeDir() string {
	home, _ := os.UserHomeDir()
	return home
}

func ProfileInUse(dir string) bool {
	target, err := os.Readlink(filepath.Join(dir, "SingletonLock"))
	if err != nil {
		return false
	}
	index := strings.LastIndex(target, "-")
	if index < 0 {
		return false
	}
	pid, err := strconv.Atoi(target[index+1:])
	if err != nil || pid <= 0 {
		return false
	}
	process, err := os.FindProcess(pid)
	return err == nil && signalProcess(process) == nil
}
