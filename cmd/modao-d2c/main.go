package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/yuantongkang/modao-d2c/internal/cli"
	"github.com/yuantongkang/modao-d2c/internal/version"
)

const toolName = "modao-d2c"

func main() {
	if len(os.Args) >= 2 && os.Args[1] == "version" {
		if len(os.Args) != 2 {
			fmt.Fprintln(os.Stderr, "modao-d2c: version 不接受额外参数")
			os.Exit(2)
		}
		if err := cli.WriteJSON(os.Stdout, version.ForTool(toolName)); err != nil {
			fmt.Fprintln(os.Stderr, "modao-d2c:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	app := newApp()
	os.Exit(app.Run(os.Args[1:]))
}

func newApp() *cli.App {
	app := &cli.App{
		Name: "modao-d2c", Summary: "在本机采集墨刀画板、历史预览和原生切图", Version: version.Version,
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
	}
	app.Commands = map[string]cli.Command{
		"auth":    {Summary: "墨刀登录态管理", Usage: "auth status|path|login|verify|ensure", Run: func(ctx context.Context, args []string) error { return runAuth(ctx, app, args) }},
		"boards":  {Summary: "枚举当前文档图层/画板", Run: func(ctx context.Context, args []string) error { return runBoards(ctx, app, args) }},
		"capture": {Summary: "采集 manifest 的 D2C 与截图包", Run: func(ctx context.Context, args []string) error { return runCapture(ctx, app, args) }},
		"history": {Summary: "历史版本列表、预览与证据化代码导出", Run: func(ctx context.Context, args []string) error { return runHistory(ctx, app, args) }},
		"slice":   {Summary: "导出指定图层切图；--preset hd 一键高清", Run: func(ctx context.Context, args []string) error { return runSlice(ctx, app, args) }},
		"d2c":     {Summary: "采集单个画板", Run: func(ctx context.Context, args []string) error { return runD2C(ctx, app, args) }},
	}
	for name, command := range app.Commands {
		run := command.Run
		command.Run = func(ctx context.Context, args []string) error {
			err := run(ctx, args)
			if err != nil && strings.HasPrefix(err.Error(), "flag provided but not defined:") {
				return cli.Exit(2, "未知参数：%s", strings.TrimSpace(strings.TrimPrefix(err.Error(), "flag provided but not defined:")))
			}
			return err
		}
		app.Commands[name] = command
	}
	return app
}
