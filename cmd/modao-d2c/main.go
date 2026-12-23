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
	code := app.Run(os.Args[1:])
	maybeNotifyUpdate(os.Args[1:], app.Stderr)
	os.Exit(code)
}

func newApp() *cli.App {
	app := &cli.App{
		Name: "modao-d2c", Summary: "精确还原墨刀设计稿：查询画板、读取设计参数、导出参考代码和切图", Version: version.Version,
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
	}
	app.Commands = map[string]cli.Command{
		"server": {Summary: "启动配对访问的 HTTPS 采稿服务", Run: func(ctx context.Context, args []string) error { return runServer(ctx, app, args) }},
		"remote": {Summary: "在已配对的服务端执行查询或导出并下载结果", Run: func(ctx context.Context, args []string) error { return runRemote(ctx, app, args) }},
		"auth":   {Summary: "墨刀登录态管理（支持 --fast 零浏览器验活）", Usage: "auth status|path|login|import-chrome|verify|ensure", Run: func(ctx context.Context, args []string) error { return runAuth(ctx, app, args) }},
		"check":  {Summary: "零浏览器检查线上版本指纹与本地缓存状态", Run: func(ctx context.Context, args []string) error { return runCheck(ctx, app, args) }},
		"boards": {Summary: "零浏览器枚举页面/画板并支持跨页搜索", Run: func(ctx context.Context, args []string) error { return runBoards(ctx, app, args) }},

		"comments": {Summary: "零浏览器读取分享稿全部评论与回复，导出 Markdown 或 JSON", Run: func(ctx context.Context, args []string) error { return runComments(ctx, app, args) }},

		"inspect": {Summary: "零浏览器提取量化设计规范（含可选 React/Vue/HTML 代码）", Run: func(ctx context.Context, args []string) error { return runInspect(ctx, app, args) }},
		"codegen": {Summary: "从本地 design-spec.json 离线生成 HTML、CSS 和样式变量", Run: func(ctx context.Context, args []string) error { return runCodegen(ctx, app, args) }},
		"capture": {Summary: "采集画板 JSX/CSS、纯 Go 渲染的 PNG 与证据包", Run: func(ctx context.Context, args []string) error { return runCapture(ctx, app, args) }},
		"slice":   {Summary: "零浏览器任意倍率 1×/2×/3× PNG 或矢量 SVG 切图（免预设）", Run: func(ctx context.Context, args []string) error { return runSlice(ctx, app, args) }},
		"image":   {Summary: "检查本地 PNG 的透明边界、哈希或按像素裁剪", Run: func(_ context.Context, args []string) error { return runImage(app, args) }},
		"assets":  {Summary: "零浏览器批量提取画板原图与矢量图标", Run: func(ctx context.Context, args []string) error { return runAssets(ctx, app, args) }},
		"svg":     {Summary: "零浏览器无损导出节点或整板矢量 SVG", Run: func(ctx context.Context, args []string) error { return runSVG(ctx, app, args) }},
		"history": {Summary: "历史版本列表、预览与证据化代码导出", Run: func(ctx context.Context, args []string) error { return runHistory(ctx, app, args) }},
		"diff":    {Summary: "零浏览器双版本画板结构/样式/文案量化差异", Run: func(ctx context.Context, args []string) error { return runDiff(ctx, app, args) }},
		"d2c":     {Summary: "采集单个画板", Run: func(ctx context.Context, args []string) error { return runD2C(ctx, app, args) }},
		"daemon":  {Summary: "管理常驻进程，复用设计文档和渲染资源", Usage: "daemon start|status|stop", Run: func(ctx context.Context, args []string) error { return runDaemon(ctx, app, args) }},
		"doctor":  {Summary: "检查登录态与零浏览器原生 GPU 渲染环境（支持 --native-only）", Run: func(ctx context.Context, args []string) error { return runDoctor(ctx, app, args) }},
		"mcp":     {Summary: "启动 MCP 服务（支持 stdio 与 Streamable HTTP）", Usage: "mcp [--transport stdio|http] [--bind 127.0.0.1:8788] [--url <分享链接>]", Run: func(ctx context.Context, args []string) error { return runMCP(ctx, app, args) }},
		"update":  {Summary: "检查或自动升级到最新版本（优先 npm/pnpm/bun，支持 Go 与 GitHub 校验替换）", Usage: "update [--check] [--method auto|npm|pnpm|bun|go|github] [--dismiss]", Run: func(ctx context.Context, args []string) error { return runUpdate(ctx, app, args) }},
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
