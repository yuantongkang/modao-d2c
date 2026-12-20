package modao

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/browser/cdp"
	"github.com/yuantongkang/modao-d2c/internal/report"
	"github.com/yuantongkang/modao-d2c/internal/securefs"
	"github.com/yuantongkang/modao-d2c/internal/session"
)

type AuthStatus struct {
	OK        bool     `json:"ok"`
	Path      string   `json:"path"`
	SavedAt   string   `json:"savedAt,omitempty"`
	Origins   []string `json:"origins"`
	Cookies   int      `json:"cookies"`
	Required  []string `json:"requiredOrigins"`
	Allowlist []string `json:"allowedOrigins"`
	Error     string   `json:"error,omitempty"`
}

func SessionPolicy(config Config) session.Policy {
	return session.Policy{
		AllowedOrigins:  append([]string(nil), config.Browser.Origins...),
		RequiredOrigins: append([]string(nil), DefaultOrigins...),
	}
}

func LoadAuth(config Config) (*session.Document, error) {
	raw, err := securefs.ReadPrivateFile(config.Paths.Session, 4<<20)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("当前配置缺少登录文件，请用 auth path 核对路径；在有桌面的设备运行 auth import-chrome --url <分享链接>，无 GUI 时请通过私密挂载提供已授权的 session.json，用 --config 或 MODAO_D2C_CONFIG 指定 paths.session：%w", err)
	}
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var document session.Document
	if err := decoder.Decode(&document); err != nil {
		return nil, fmt.Errorf("登录态 JSON 无效：%w", err)
	}
	policy := SessionPolicy(config)
	originOnly := document
	originOnly.Cookies = nil
	if err := originOnly.Validate(policy); err != nil {
		return nil, err
	}
	allowedHosts := make([]string, 0, len(config.Browser.Origins))
	for _, origin := range config.Browser.Origins {
		parsed, err := url.Parse(origin)
		if err != nil || parsed.Hostname() == "" {
			return nil, fmt.Errorf("origin 非法：%s", origin)
		}
		allowedHosts = append(allowedHosts, strings.ToLower(parsed.Hostname()))
	}
	filtered := make([]session.Cookie, 0, len(document.Cookies))
	for _, cookie := range document.Cookies {
		domain := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(cookie.Domain)), ".")
		matched := false
		for _, host := range allowedHosts {
			if host == domain || strings.HasSuffix(host, "."+domain) {
				matched = true
				break
			}
		}
		if matched {
			filtered = append(filtered, cookie)
		}
	}
	document.Cookies = filtered
	return &document, nil
}

func InspectAuth(config Config) AuthStatus {
	status := AuthStatus{
		Path: config.Paths.Session, Origins: []string{},
		Required:  append([]string(nil), DefaultOrigins...),
		Allowlist: append([]string(nil), config.Browser.Origins...),
	}
	document, err := LoadAuth(config)
	if err != nil {
		status.Error = err.Error()
		return status
	}
	status.OK = true
	status.SavedAt = document.SavedAt
	status.Origins = document.OriginSet()
	status.Cookies = len(document.Cookies)
	return status
}

const (
	AuthActionReused   = "reused"
	AuthActionLoggedIn = "logged-in"

	DefaultAuthLoginTimeout  = 5 * time.Minute
	DefaultAuthVerifyTimeout = 45 * time.Second
)

type EnsureAuthResult struct {
	Action string     `json:"action"`
	Status AuthStatus `json:"status"`
	Probe  LiveProbe  `json:"probe"`
}

type EnsureAuthOptions struct {
	Config        Config
	LoginTimeout  time.Duration
	VerifyTimeout time.Duration
	NoLogin       bool
	Stdin         io.Reader
	Stderr        io.Writer
	Runtime       AuthRuntime
}

type AuthRuntime interface {
	InspectAuth(Config) AuthStatus
	VerifyLiveSession(context.Context, Config) (LiveProbe, error)
	Login(context.Context, LoginOptions) (AuthStatus, error)
}

type liveAuthRuntime struct{}

func (liveAuthRuntime) InspectAuth(config Config) AuthStatus {
	return InspectAuth(config)
}

func (liveAuthRuntime) VerifyLiveSession(ctx context.Context, config Config) (LiveProbe, error) {
	return VerifyLiveSession(ctx, config)
}

func (liveAuthRuntime) Login(ctx context.Context, options LoginOptions) (AuthStatus, error) {
	return Login(ctx, options)
}

// EnsureAuth reuses a live session when possible and only opens the login
// window after an explicit login-required classification.
func EnsureAuth(ctx context.Context, options EnsureAuthOptions) (EnsureAuthResult, error) {
	if options.LoginTimeout <= 0 {
		options.LoginTimeout = DefaultAuthLoginTimeout
	}
	if options.VerifyTimeout <= 0 {
		options.VerifyTimeout = DefaultAuthVerifyTimeout
	}
	runtime := options.Runtime
	if runtime == nil {
		runtime = liveAuthRuntime{}
	}
	if err := ctx.Err(); err != nil {
		return EnsureAuthResult{}, fmt.Errorf("墨刀登录态检查已取消：%w", err)
	}

	status := runtime.InspectAuth(options.Config)
	if !status.OK {
		if options.NoLogin {
			return EnsureAuthResult{}, fmt.Errorf(
				"墨刀登录态不可用，且已指定 --no-login：%s",
				authStatusReason(status),
			)
		}
		return loginAndVerifyAuth(ctx, options, runtime, "未检测到有效登录态")
	}

	probe, verifyErr := verifyAuthProbe(ctx, runtime, options.Config, options.VerifyTimeout)
	if verifyErr == nil && probe.Valid() {
		return newEnsureAuthResult(AuthActionReused, status, probe), nil
	}
	if !verifyNeedsLogin(probe, verifyErr) {
		return EnsureAuthResult{}, unknownAuthVerifyError(probe, verifyErr)
	}
	if options.NoLogin {
		reason := verifyErr
		if reason == nil {
			reason = errors.New(authVerifyFailure(probe, nil))
		}
		return EnsureAuthResult{}, fmt.Errorf(
			"墨刀登录态需要更新，但已指定 --no-login：%w",
			reason,
		)
	}
	return loginAndVerifyAuth(ctx, options, runtime, "墨刀登录态需要更新")
}

func loginAndVerifyAuth(
	ctx context.Context,
	options EnsureAuthOptions,
	runtime AuthRuntime,
	reason string,
) (EnsureAuthResult, error) {
	status, err := runtime.Login(ctx, LoginOptions{
		Config:  options.Config,
		Timeout: options.LoginTimeout,
		Stdin:   options.Stdin,
		Stderr:  options.Stderr,
	})
	if err != nil {
		return EnsureAuthResult{}, fmt.Errorf("%s；自动登录失败：%w", reason, err)
	}
	if !status.OK {
		return EnsureAuthResult{}, fmt.Errorf(
			"%s；登录后登录态仍无效：%s",
			reason,
			authStatusReason(status),
		)
	}

	probe, err := verifyAuthProbe(ctx, runtime, options.Config, options.VerifyTimeout)
	if err != nil {
		return EnsureAuthResult{}, fmt.Errorf("%s；登录后目标分享稿验证失败：%w", reason, err)
	}
	if !probe.Valid() {
		return EnsureAuthResult{}, fmt.Errorf(
			"%s；登录后目标分享稿仍不可用：%s",
			reason,
			authVerifyFailure(probe, nil),
		)
	}
	return newEnsureAuthResult(AuthActionLoggedIn, status, probe), nil
}

func verifyAuthProbe(
	ctx context.Context,
	runtime AuthRuntime,
	config Config,
	timeout time.Duration,
) (LiveProbe, error) {
	verifyCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	probe, err := runtime.VerifyLiveSession(verifyCtx, config)
	if err != nil {
		if ctxErr := verifyCtx.Err(); ctxErr != nil {
			return probe, ctxErr
		}
	}
	return probe, err
}

func verifyNeedsLogin(probe LiveProbe, err error) bool {
	if len(probe.LoginMarkers) > 0 ||
		(probe.Editor != nil && len(probe.Editor.LoginMarkers) > 0) {
		return true
	}
	failure := ""
	if err != nil {
		failure = err.Error()
	} else if !probe.Valid() {
		failure = probe.Error()
	}
	return strings.Contains(failure, "分享页要求登录") ||
		strings.Contains(failure, "墨刀登录态失效") ||
		strings.Contains(failure, "登录态失效")
}

func unknownAuthVerifyError(probe LiveProbe, err error) error {
	if err != nil {
		return fmt.Errorf("目标分享稿验证失败，未自动登录：%w", err)
	}
	return fmt.Errorf(
		"目标分享稿验证失败，无法明确归类为登录态失效，未自动登录：%s",
		authVerifyFailure(probe, nil),
	)
}

func authVerifyFailure(probe LiveProbe, err error) string {
	if len(probe.LoginMarkers) > 0 ||
		(probe.Editor != nil && len(probe.Editor.LoginMarkers) > 0) {
		return "墨刀登录态失效"
	}
	if probe.Editor != nil {
		switch {
		case probe.Editor.EngineError:
			return "墨刀编辑器引擎报错"
		case len(probe.Editor.Loading) > 0:
			return "墨刀文档仍在加载"
		case probe.Editor.ReadinessError != "":
			return "墨刀编辑器未就绪"
		case probe.Editor.ObjectRows == 0:
			return "墨刀编辑器图层树为空"
		}
	}
	if err != nil {
		return "目标分享稿验证未就绪"
	}
	return "未发现 ps.modao.cc 编辑器 iframe"
}

func authStatusReason(status AuthStatus) string {
	if reason := strings.TrimSpace(status.Error); reason != "" {
		return sanitizeProbeText(reason)
	}
	return "登录态文件不存在或不可用"
}

func newEnsureAuthResult(action string, status AuthStatus, probe LiveProbe) EnsureAuthResult {
	if status.OK {
		status.Error = ""
	}
	return EnsureAuthResult{
		Action: action,
		Status: status,
		Probe:  authProbeForOutput(probe),
	}
}

func authProbeForOutput(probe LiveProbe) LiveProbe {
	probe.URL = redactURL(probe.URL)
	probe.Title = ""
	probe.BodyPreview = ""
	for index := range probe.IframeSrcs {
		probe.IframeSrcs[index] = redactURL(probe.IframeSrcs[index])
	}
	for index := range probe.Targets {
		probe.Targets[index].URL = redactURL(probe.Targets[index].URL)
		probe.Targets[index].ObservedURL = redactURL(probe.Targets[index].ObservedURL)
	}
	for index := range probe.AttachEvents {
		probe.AttachEvents[index].URL = redactURL(probe.AttachEvents[index].URL)
	}
	if probe.Editor != nil {
		editor := *probe.Editor
		editor.URL = redactURL(editor.URL)
		editor.Title = ""
		editor.BodyPreview = ""
		editor.ReadinessError = sanitizeProbeText(editor.ReadinessError)
		editor.DevControls = nil
		probe.Editor = &editor
	}
	return probe
}

type LoginOptions struct {
	Config  Config
	Timeout time.Duration
	Stdin   io.Reader
	Stderr  io.Writer
}

const (
	loginEditorSelector = "#main-iframe"
	loginWaitPrompt     = "请在独立 Chrome 中完成墨刀登录。检测到目标分享稿编辑器后会自动继续；也可回到终端按 Enter 提前确认。超时会自动停止。"
)

// Login launches a dedicated Chrome profile and waits for the target editor or
// a manual Enter confirmation. Attaching to a daily browser or an existing
// profile is intentionally unsupported.
func Login(ctx context.Context, options LoginOptions) (AuthStatus, error) {
	if err := options.Config.validateShareURL(); err != nil {
		return AuthStatus{}, err
	}
	if options.Timeout <= 0 {
		options.Timeout = 5 * time.Minute
	}
	loginProfile := filepath.Join(options.Config.Paths.Home, "login-profile")
	if err := securefs.EnsurePrivateDir(loginProfile); err != nil {
		return AuthStatus{}, err
	}
	launchCtx, cancel := context.WithTimeout(ctx, options.Timeout)
	defer cancel()
	browser, err := cdp.Launch(launchCtx, cdp.LaunchOptions{
		ChromePath:        options.Config.Browser.ChromePath,
		UserDataDir:       loginProfile,
		Headless:          false,
		Locale:            options.Config.Browser.Locale,
		Timezone:          options.Config.Browser.Timezone,
		DisableExtensions: true,
		AllowedOrigins:    options.Config.Browser.Origins,
		AutoInject:        false,
	})
	if err != nil {
		return AuthStatus{}, fmt.Errorf("无法启动独立 Chrome：%w", err)
	}
	defer browser.Close()

	page, err := browser.NewPage(launchCtx)
	if err != nil {
		return AuthStatus{}, err
	}
	if err := page.Navigate(launchCtx, options.Config.Browser.ShareURL); err != nil {
		return AuthStatus{}, err
	}
	if err := waitForLoginShareReady(launchCtx, page, options.Stdin, options.Timeout, options.Stderr); err != nil {
		return AuthStatus{}, err
	}
	if err := confirmLoginShare(launchCtx, page, options.Config.Browser.ShareURL); err != nil {
		return AuthStatus{}, err
	}
	document, err := CaptureBrowserSession(launchCtx, browser, options.Config.Browser.Origins)
	if err != nil {
		return AuthStatus{}, err
	}
	if err := document.Validate(SessionPolicy(options.Config)); err != nil {
		return AuthStatus{}, fmt.Errorf("登录态不完整：%w", err)
	}
	if err := report.WritePrivateJSON(options.Config.Paths.Session, document); err != nil {
		return AuthStatus{}, err
	}
	return InspectAuth(options.Config), nil
}

func waitForLoginShareReady(ctx context.Context, page cdp.Page, stdin io.Reader, timeout time.Duration, stderr io.Writer) error {
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	if stderr != nil {
		fmt.Fprintln(stderr, loginWaitPrompt)
	}

	editorCtx, cancelEditorWait := context.WithCancel(ctx)
	defer cancelEditorWait()
	editorReady := make(chan error, 1)
	go func() {
		editorReady <- page.WaitFor(editorCtx, loginEditorSelector, timeout)
	}()

	manualReady := make(chan struct{}, 1)
	if stdin != nil {
		go func() {
			var input [1]byte
			if _, err := io.ReadFull(stdin, input[:]); err == nil {
				manualReady <- struct{}{}
			}
		}()
	}

	select {
	case <-ctx.Done():
		return fmt.Errorf("登录等待超时或被取消：%w", ctx.Err())
	case err := <-editorReady:
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return fmt.Errorf("登录等待超时或被取消：%w", ctxErr)
			}
			return fmt.Errorf("等待目标分享稿编辑器失败：%w", err)
		}
		return nil
	case <-manualReady:
		cancelEditorWait()
		select {
		case <-editorReady:
		case <-ctx.Done():
			return fmt.Errorf("登录等待超时或被取消：%w", ctx.Err())
		}
		return nil
	}
}

func confirmLoginShare(ctx context.Context, page cdp.Page, shareURL string) error {
	if err := page.Navigate(ctx, shareURL); err != nil {
		return fmt.Errorf("登录确认失败，未保存登录态：%w", err)
	}
	if err := page.WaitFor(ctx, loginEditorSelector, 30*time.Second); err != nil {
		return fmt.Errorf("登录后仍无法进入目标分享稿，未保存登录态；请确认已完成登录且账号具有访问权限：%w", err)
	}
	return nil
}

func CaptureBrowserSession(ctx context.Context, browser cdp.Browser, origins []string) (*session.Document, error) {
	if browser == nil {
		return nil, fmt.Errorf("browser 不能为空")
	}
	if len(origins) == 0 {
		return nil, fmt.Errorf("capture origins 不能为空")
	}
	var cookieResult struct {
		Cookies []cdp.Cookie `json:"cookies"`
	}
	if err := browser.Call(ctx, "Storage.getCookies", map[string]any{}, &cookieResult); err != nil {
		return nil, fmt.Errorf("读取浏览器 cookies 失败：%w", err)
	}
	document := &session.Document{SavedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	for _, origin := range origins {
		page, err := browser.NewPage(ctx)
		if err != nil {
			return nil, err
		}
		if err := page.Navigate(ctx, origin); err != nil {
			_ = page.Close(ctx)
			return nil, err
		}
		if err := page.WaitFor(ctx, "body", 30*time.Second); err != nil {
			_ = page.Close(ctx)
			return nil, fmt.Errorf("%s 未就绪：%w", origin, err)
		}
		time.Sleep(500 * time.Millisecond)
		raw, err := page.Evaluate(ctx, `JSON.stringify({
		  origin: location.origin,
		  localStorage: Object.fromEntries(Object.entries(localStorage)),
		  sessionStorage: Object.fromEntries(Object.entries(sessionStorage))
		})`)
		_ = page.Close(ctx)
		if err != nil {
			return nil, fmt.Errorf("读取 %s storage 失败：%w", origin, err)
		}
		var state session.OriginState
		if err := decodeJSONValue(raw, &state); err != nil {
			return nil, fmt.Errorf("读取 %s storage 返回无效：%w", origin, err)
		}
		if state.Origin != origin {
			return nil, fmt.Errorf("登录态 origin 跳转：期望 %s，实际 %s", origin, state.Origin)
		}
		document.Origins = append(document.Origins, state)
	}
	allowedHosts := make([]string, 0, len(origins))
	for _, origin := range origins {
		parsed, err := url.Parse(origin)
		if err != nil || parsed.Hostname() == "" {
			return nil, fmt.Errorf("capture origin 非法：%s", origin)
		}
		allowedHosts = append(allowedHosts, strings.ToLower(parsed.Hostname()))
	}
	for _, cookie := range cookieResult.Cookies {
		domain := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(cookie.Domain)), ".")
		matched := false
		for _, host := range allowedHosts {
			if host == domain || strings.HasSuffix(host, "."+domain) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		document.Cookies = append(document.Cookies, session.Cookie{
			Name: cookie.Name, Value: cookie.Value, Domain: cookie.Domain, Path: cookie.Path,
			Expires: cookie.Expires, HTTPOnly: cookie.HTTPOnly, Secure: cookie.Secure,
			SameSite: cookie.SameSite,
		})
	}
	return document, nil
}

func decodeJSONValue(raw json.RawMessage, target any) error {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return fmt.Errorf("空结果")
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return json.Unmarshal([]byte(text), target)
	}
	return json.Unmarshal(raw, target)
}
