package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/cli"
	"github.com/yuantongkang/modao-d2c/internal/modao"
)

func runDaemon(ctx context.Context, app *cli.App, args []string) error {
	if len(args) == 0 {
		return cli.Exit(2, "用法：modao-d2c daemon start|status|stop")
	}
	action := args[0]
	if action == "-h" || action == "--help" || action == "help" {
		_, _ = app.Stderr.Write([]byte("用法：modao-d2c daemon start|status|stop\n  start   启动多文档热浏览器守护进程（自动复用 Chrome 与标签页）\n  status  查看运行中守护进程状态、打开文档和缓存命中统计\n  stop    安全停止守护进程并关闭 Chrome\n"))
		return nil
	}
	switch action {
	case "start":
		return runDaemonStart(ctx, app, args[1:])
	case "status":
		return runDaemonStatus(ctx, app, args[1:])
	case "stop":
		return runDaemonStop(ctx, app, args[1:])
	default:
		return cli.Exit(2, "未知 daemon 子命令：%s", action)
	}
}

func runDaemonStart(ctx context.Context, app *cli.App, args []string) error {
	set := cli.NewFlagSet("modao-d2c daemon start", app.Stderr)
	configPath := set.String("config", "", "YAML 配置路径")
	bind := set.String("bind", modao.DefaultDaemonBind, "监听地址（默认 127.0.0.1:8788）")
	idle := set.Duration("idle", modao.DefaultDaemonIdle, "空闲自动退出时长，例如 20m")
	maxTabs := set.Int("max-tabs", modao.DefaultDaemonMaxTabs, "同时保活的最大文档标签页数（1-8）")
	background := set.Bool("background", false, "后台常驻启动并立即返回")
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
	if existing := modao.DiscoverDaemon(ctx, config); existing != nil {
		health, hErr := existing.Health(ctx)
		if hErr == nil && health.OK {
			return writeEnvelope(app, "daemon", map[string]any{"alreadyRunning": true, "url": existing.BaseURL, "health": health})
		}
	}
	if *background {
		return spawnBackgroundDaemon(ctx, app, config, *configPath, *bind, *idle, *maxTabs)
	}
	daemon, err := modao.NewDaemon(config, modao.DaemonOptions{
		Bind: *bind, Idle: *idle, MaxTabs: *maxTabs,
	})
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", *bind)
	if err != nil {
		return fmt.Errorf("监听 %s 失败：%w", *bind, err)
	}
	sigCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	fmt.Fprintf(app.Stderr, "[modao-daemon] 监听 http://%s（idle=%s, maxTabs=%d）\n", listener.Addr().String(), *idle, *maxTabs)
	return daemon.Serve(sigCtx, listener)
}

func spawnBackgroundDaemon(ctx context.Context, app *cli.App, config modao.Config, configPath, bind string, idle time.Duration, maxTabs int) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	childArgs := []string{"daemon", "start", "--bind", bind, "--idle", idle.String(), "--max-tabs", strconv.Itoa(maxTabs)}
	if configPath != "" {
		childArgs = append(childArgs, "--config", configPath)
	}
	logDir := filepath.Join(config.Paths.Home, "logs")
	_ = os.MkdirAll(logDir, 0o700)
	logFile, err := os.OpenFile(filepath.Join(logDir, "daemon.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, childArgs...)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Stdin = nil
	detachDaemonProcess(cmd)
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return fmt.Errorf("后台启动 daemon 失败：%w", err)
	}
	pid := cmd.Process.Pid
	_ = cmd.Process.Release()
	_ = logFile.Close()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if client := modao.DiscoverDaemon(ctx, config); client != nil {
			if health, hErr := client.Health(ctx); hErr == nil && health.OK {
				return writeEnvelope(app, "daemon", map[string]any{
					"started": true, "pid": pid, "url": client.BaseURL, "health": health,
				})
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("daemon 进程（pid=%d）启动后 5s 内未就绪，请查看 %s", pid, filepath.Join(logDir, "daemon.log"))
}

func runDaemonStatus(ctx context.Context, app *cli.App, args []string) error {
	set := cli.NewFlagSet("modao-d2c daemon status", app.Stderr)
	configPath := set.String("config", "", "YAML 配置路径")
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
	client := modao.DiscoverDaemon(ctx, config)
	if client == nil {
		return writeEnvelope(app, "daemon", map[string]any{"running": false})
	}
	health, err := client.Health(ctx)
	if err != nil {
		return writeEnvelope(app, "daemon", map[string]any{"running": false, "error": err.Error()})
	}
	return writeEnvelope(app, "daemon", map[string]any{"running": true, "url": client.BaseURL, "health": health})
}

func runDaemonStop(ctx context.Context, app *cli.App, args []string) error {
	set := cli.NewFlagSet("modao-d2c daemon stop", app.Stderr)
	configPath := set.String("config", "", "YAML 配置路径")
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
	client := modao.DiscoverDaemon(ctx, config)
	if client == nil {
		return writeEnvelope(app, "daemon", map[string]any{"stopped": true, "wasRunning": false})
	}
	if err := client.Shutdown(ctx); err != nil {
		return err
	}
	return writeEnvelope(app, "daemon", map[string]any{"stopped": true, "wasRunning": true, "url": client.BaseURL})
}
