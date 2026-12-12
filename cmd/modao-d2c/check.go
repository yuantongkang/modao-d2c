package main

import (
	"context"
	"errors"
	"flag"
	"os"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/cli"
	"github.com/yuantongkang/modao-d2c/internal/modao"
)

func runCheck(ctx context.Context, app *cli.App, args []string) error {
	set := cli.NewFlagSet("modao-d2c check", app.Stderr)
	configPath := set.String("config", "", "可选 YAML 配置路径")
	shareURL := set.String("url", "", "墨刀分享链接；省略时使用默认配置或 MODAO_SHARE_URL")
	timeout := set.Duration("timeout", 15*time.Second, "HTTP 检查超时")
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
	chosenURL := choose(*shareURL, os.Getenv("MODAO_SHARE_URL"))
	if err := applyShareURLOverride(&config, chosenURL); err != nil {
		return err
	}
	runCtx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	daemonRunning := make(chan bool, 1)
	go func() {
		daemonRunning <- modao.DiscoverDaemon(runCtx, config) != nil
	}()
	rev, err := modao.CheckDocumentRevision(runCtx, config, nil, config.Browser.ShareURL)
	if err != nil {
		if errors.Is(err, modao.ErrFastAuthRequired) {
			return cli.Exit(3, "%w", err)
		}
		return err
	}
	cache := modao.OpenDocCache(config)
	return writeEnvelope(app, "check", map[string]any{
		"ok":            true,
		"shareUrl":      strings.TrimSpace(config.Browser.ShareURL),
		"revision":      rev,
		"cache":         cache.InspectFileCacheStats(rev),
		"daemonRunning": <-daemonRunning,
	})
}
