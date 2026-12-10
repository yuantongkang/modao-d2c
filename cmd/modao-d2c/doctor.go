package main

import (
	"context"
	"errors"
	"flag"

	"github.com/yuantongkang/modao-d2c/internal/cli"
	"github.com/yuantongkang/modao-d2c/internal/modao"
)

func runDoctor(ctx context.Context, app *cli.App, args []string) error {
	set := cli.NewFlagSet("modao-d2c doctor", app.Stderr)
	configPath := set.String("config", "", "可选 YAML 配置路径")
	nativeOnly := set.Bool("native-only", false, "实际验证零浏览器原生 GPU 离屏渲染，不启动 Chrome 或读取登录态")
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
	if *nativeOnly {
		probe, err := modao.ProbeNativeRenderer(ctx, config)
		if err != nil {
			return cli.Exit(1, "%w", err)
		}
		return cli.WriteJSON(app.Stdout, probe)
	}
	authStatus := modao.InspectAuth(config)
	nativeAvail := modao.NativeRendererAvailable(config)
	var nativeProbe *modao.NativeRendererProbe
	var nativeErr string
	if nativeAvail {
		if p, pErr := modao.ProbeNativeRenderer(ctx, config); pErr == nil {
			nativeProbe = &p
		} else {
			nativeErr = pErr.Error()
		}
	}
	daemonRunning := modao.DiscoverDaemon(ctx, config) != nil
	return writeEnvelope(app, "doctor", map[string]any{
		"ok":              authStatus.OK && (nativeProbe != nil || !nativeAvail),
		"auth":            authStatus,
		"nativeAvailable": nativeAvail,
		"nativeProbe":     nativeProbe,
		"nativeError":     nativeErr,
		"daemonRunning":   daemonRunning,
	})
}
