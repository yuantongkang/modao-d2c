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
	gpuProbe := set.Bool("gpu", false, "实际验证纯 Go GPU 硬件加速计算管线与 CPU 像素一致性")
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
	if *gpuProbe {
		probe := modao.ProbeGoGPU(ctx)
		if err := cli.WriteJSON(app.Stdout, probe); err != nil {
			return err
		}
		if !probe.OK {
			return cli.Exit(1, "%s", probe.Error)
		}
		return nil
	}
	authStatus := modao.InspectAuth(config)
	nativeAvail := modao.NativeRendererAvailable(config)
	daemonRunning := modao.DiscoverDaemon(ctx, config) != nil
	return writeEnvelope(app, "doctor", map[string]any{
		"ok":              authStatus.OK,
		"goRenderer":      modao.GoPNGRenderer,
		"goGPU":           modao.InspectGoGPU(),
		"auth":            authStatus,
		"nativeAvailable": nativeAvail,
		"nativeProbe":     nil,
		"nativeError":     "",
		"daemonRunning":   daemonRunning,
		"update":          cachedUpdateSummary(config),
	})
}
