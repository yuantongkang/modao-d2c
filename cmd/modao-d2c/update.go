package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/cli"
	"github.com/yuantongkang/modao-d2c/internal/modao"
	"github.com/yuantongkang/modao-d2c/internal/update"
	"github.com/yuantongkang/modao-d2c/internal/version"
)

func runUpdate(ctx context.Context, app *cli.App, args []string) error {
	set := cli.NewFlagSet("modao-d2c update", app.Stderr)
	configPath := set.String("config", "", "可选 YAML 配置路径")
	methodRaw := set.String("method", "auto", "更新方式：auto | npm | pnpm | bun | go | github")
	checkOnly := set.Bool("check", false, "仅检查是否有新版本，不执行安装")
	targetVersion := set.String("version", "", "可选目标版本号，例如 0.9.0；省略时更新到最新稳定版")
	registry := set.String("registry", "", "可选 npm registry 地址，默认 https://registry.npmjs.org")
	dryRun := set.Bool("dry-run", false, "预览更新方式与命令，不修改本机文件")
	force := set.Bool("force", false, "即使当前已是最新版本也强制重新安装")
	dismiss := set.Bool("dismiss", false, "忽略当前最新版本的自动更新提示")
	refreshCache := set.Bool("refresh-cache", false, "内部后台静默刷新本地版本缓存")
	timeout := set.Duration("timeout", 2*time.Minute, "检查与更新超时")
	if err := set.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if err := cli.RejectArgs(set); err != nil {
		return err
	}
	method, err := update.ParseMethod(*methodRaw)
	if err != nil {
		return cli.Exit(2, "%w", err)
	}
	if *timeout <= 0 {
		return cli.Exit(2, "--timeout 必须大于 0")
	}
	config, err := loadConfig(*configPath)
	if err != nil {
		return err
	}

	runCtx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	baseOpts := update.CheckOptions{
		CurrentVersion: version.Version,
		HomeDir:        config.Paths.Home,
		Method:         method,
		RegistryURL:    strings.TrimSpace(*registry),
	}

	if *refreshCache {
		shortCtx, shortCancel := context.WithTimeout(ctx, 6*time.Second)
		defer shortCancel()
		_, _ = update.CheckLatest(shortCtx, baseOpts)
		return nil
	}

	if *dismiss {
		ver := strings.TrimPrefix(strings.TrimSpace(*targetVersion), "v")
		if ver == "" {
			if cached, readErr := update.ReadCache(config.Paths.Home); readErr == nil && cached.LatestVersion != "" {
				ver = cached.LatestVersion
			} else if checked, checkErr := update.CheckLatest(runCtx, baseOpts); checkErr == nil {
				ver = checked.LatestVersion
			} else {
				return cli.Exit(1, "无法确定需要忽略的最新版本：%w", checkErr)
			}
		}
		if err := update.DismissVersion(config.Paths.Home, ver, time.Now()); err != nil {
			return err
		}
		return writeEnvelope(app, "update", map[string]any{
			"dismissed":      true,
			"version":        ver,
			"currentVersion": version.Version,
		})
	}

	if *checkOnly {
		checked, err := update.CheckLatest(runCtx, baseOpts)
		if err != nil {
			return err
		}
		return writeEnvelope(app, "update", checked)
	}

	applied, err := update.Apply(runCtx, update.ApplyOptions{
		CheckOptions:  baseOpts,
		TargetVersion: strings.TrimSpace(*targetVersion),
		Force:         *force,
		DryRun:        *dryRun,
	})
	if err != nil {
		return err
	}
	return writeEnvelope(app, "update", applied)
}

func cachedUpdateSummary(config modao.Config) map[string]any {
	exePath, _ := os.Executable()
	method := update.DetectMethod(exePath, os.Getenv, exec.LookPath, version.Version)
	summary := map[string]any{
		"currentVersion":  version.Version,
		"method":          method,
		"updateAvailable": false,
	}
	info, err := update.ReadCache(config.Paths.Home)
	if err != nil || info.LatestVersion == "" {
		return summary
	}
	newer, ok := update.IsNewer(info.LatestVersion, version.Version)
	summary["latestVersion"] = info.LatestVersion
	summary["lastCheckedAt"] = info.LastCheckedAt.Format(time.RFC3339)
	summary["source"] = info.Source
	summary["updateAvailable"] = ok && newer
	if info.DismissedVersion != "" {
		summary["dismissedVersion"] = info.DismissedVersion
	}
	if ok && newer {
		if cmdName, cmdArgs := update.CommandFor(method, info.LatestVersion, ""); cmdName != "" {
			summary["command"] = update.FormatCommand(cmdName, cmdArgs)
		}
	}
	return summary
}

func shouldCheckUpdateOnStartup(args []string, currentVersion string, getenv func(string) string) bool {
	if len(args) == 0 || update.IsSourceBuild(currentVersion) {
		return false
	}
	if getenv("MODAO_NO_UPDATE_CHECK") == "1" || strings.EqualFold(getenv("MODAO_NO_UPDATE_CHECK"), "true") ||
		getenv("NO_UPDATE_NOTIFIER") == "1" || getenv("CI") != "" {
		return false
	}
	switch args[0] {
	case "mcp", "version", "update", "daemon", "server", "help", "--help", "-h":
		return false
	}
	if slices.Contains(args, "--offline") || slices.Contains(args, "--help") || slices.Contains(args, "-h") {
		return false
	}
	return true
}

func maybeNotifyUpdate(args []string, stderr io.Writer) {
	if stderr == nil || !shouldCheckUpdateOnStartup(args, version.Version, os.Getenv) {
		return
	}
	config, err := loadConfig("")
	if err != nil {
		return
	}
	now := time.Now().UTC()
	var cached *update.CacheInfo
	if info, readErr := update.ReadCache(config.Paths.Home); readErr == nil {
		cached = &info
	}
	if update.NeedsRefresh(cached, now) {
		spawnBackgroundUpdateRefresh()
	}
	if cached == nil || cached.LatestVersion == "" || cached.DismissedVersion == cached.LatestVersion {
		return
	}
	if newer, ok := update.IsNewer(cached.LatestVersion, version.Version); ok && newer {
		fmt.Fprintf(
			stderr,
			"[modao-d2c] 发现新版本 v%s（当前 v%s），运行 `modao-d2c update` 升级（忽略此版本：`modao-d2c update --dismiss`）\n",
			cached.LatestVersion,
			strings.TrimPrefix(version.Version, "v"),
		)
	}
}

func spawnBackgroundUpdateRefresh() {
	exePath, err := os.Executable()
	if err != nil || strings.TrimSpace(exePath) == "" {
		return
	}
	cmd := exec.Command(exePath, "update", "--refresh-cache")
	cmd.Env = append(os.Environ(), "MODAO_NO_UPDATE_CHECK=1")
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	_ = cmd.Start()
}
