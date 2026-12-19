package main

import (
	"context"
	"errors"
	"flag"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/cli"
	"github.com/yuantongkang/modao-d2c/internal/modao"
)

func runAuth(ctx context.Context, app *cli.App, args []string) error {
	if len(args) == 0 {
		return cli.Exit(2, "用法：modao-d2c auth status|path|login|import-chrome|verify|ensure")
	}
	action := args[0]
	if action == "-h" || action == "--help" || action == "help" {
		_, _ = app.Stderr.Write([]byte("用法：modao-d2c auth status|path|login|import-chrome|verify|ensure\n  status  检查本地墨刀登录态文件\n  path    输出登录态文件路径\n  login   打开独立浏览器完成人工登录\n  import-chrome  通过独立 Chrome 登录，可用 --url 验活\n  verify  验证登录态对目标分享稿是否有效\n  ensure  校验并在失效时自动引导登录\n"))
		return nil
	}
	set := cli.NewFlagSet("modao-d2c auth "+action, app.Stderr)
	configPath := set.String("config", "", "YAML 配置路径")
	if action == "login" || action == "import-chrome" {
		var target string
		if action == "import-chrome" {
			set.StringVar(&target, "url", "", "独立 Chrome 登录后验证的墨刀分享链接")
		}
		timeout := set.Duration("timeout", 5*time.Minute, "登录等待时长")
		if err := set.Parse(args[1:]); err != nil {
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
		if *timeout <= 0 {
			return cli.Exit(2, "--timeout 必须大于 0")
		}
		if target != "" {
			if err := applyShareURLOverride(&config, target); err != nil {
				return err
			}
		}
		status, err := modao.Login(ctx, modao.LoginOptions{
			Config: config, Timeout: *timeout, Stdin: app.Stdin, Stderr: app.Stderr,
		})
		if err != nil {
			return err
		}
		if !status.OK {
			return cli.Exit(1, "登录态写入后校验失败")
		}
		if action == "import-chrome" {
			if target != "" {
				verifyCtx, cancel := context.WithTimeout(ctx, modao.DefaultAuthVerifyTimeout)
				defer cancel()
				if _, err := modao.CheckDocumentRevision(verifyCtx, config, nil, config.Browser.ShareURL); err != nil {
					return cli.Exit(3, "已保存登录态，分享稿验证失败：%w", err)
				}
			}
			return writeEnvelope(app, "auth", struct {
				modao.AuthStatus
				AuthMethod string `json:"authMethod"`
				Verified   bool   `json:"verified"`
			}{status, "interactive-chrome", target != ""})
		}
		return writeEnvelope(app, "auth", status)
	}
	if action == "ensure" {
		shareURL := set.String("url", "", "目标墨刀分享链接；无需配置文件直接覆盖")
		loginTimeout := set.Duration("timeout", modao.DefaultAuthLoginTimeout, "登录等待时长")
		verifyTimeout := set.Duration("verify-timeout", modao.DefaultAuthVerifyTimeout, "目标分享稿验证超时")
		noLogin := set.Bool("no-login", false, "禁止自动打开登录窗口")
		if err := set.Parse(args[1:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			return err
		}
		if err := cli.RejectArgs(set); err != nil {
			return err
		}
		if *loginTimeout <= 0 {
			return cli.Exit(2, "--timeout 必须大于 0")
		}
		if *verifyTimeout <= 0 {
			return cli.Exit(2, "--verify-timeout 必须大于 0")
		}
		config, err := loadConfig(*configPath)
		if err != nil {
			return err
		}
		if err := applyShareURLOverride(&config, *shareURL); err != nil {
			return err
		}
		result, err := modao.EnsureAuth(ctx, modao.EnsureAuthOptions{
			Config: config, LoginTimeout: *loginTimeout, VerifyTimeout: *verifyTimeout,
			NoLogin: *noLogin, Stdin: app.Stdin, Stderr: app.Stderr,
		})
		if err != nil {
			return cli.Exit(3, "%w", err)
		}
		return writeEnvelope(app, "auth", result)
	}
	shareURL := set.String("url", "", "目标墨刀分享链接（仅 verify 使用）")
	fast := set.Bool("fast", false, "仅 verify：零浏览器直连 HTTP 元数据极速验活（~100-400ms）")
	if err := set.Parse(args[1:]); err != nil {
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
	if action == "verify" {
		if err := applyShareURLOverride(&config, *shareURL); err != nil {
			return err
		}
	}
	switch action {
	case "status":
		status := modao.InspectAuth(config)
		if err := writeEnvelope(app, "auth", status); err != nil {
			return err
		}
		if !status.OK {
			return cli.Exit(3, "墨刀登录态缺失或无效：%s", config.Paths.Session)
		}
		return nil
	case "path":
		return writeEnvelope(app, "auth", map[string]any{"path": config.Paths.Session})
	case "verify":
		if *fast {
			runCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			rev, err := modao.CheckDocumentRevision(runCtx, config, nil, config.Browser.ShareURL)
			if err != nil {
				_ = writeEnvelope(app, "auth", map[string]any{"ok": false, "fast": true, "error": err.Error()})
				return cli.Exit(3, "%w", err)
			}
			return writeEnvelope(app, "auth", map[string]any{"ok": true, "fast": true, "revision": rev})
		}
		runCtx, cancel := context.WithTimeout(ctx, modao.DefaultAuthVerifyTimeout)
		defer cancel()
		probe, err := modao.VerifyLiveSession(runCtx, config)
		if err != nil {
			return err
		}
		if err := writeEnvelope(app, "auth", probe); err != nil {
			return err
		}
		if !probe.Valid() {
			return cli.Exit(3, "%s", probe.Error())
		}
		return nil
	default:
		return cli.Exit(2, "未知 auth 子命令：%s", action)
	}
}
