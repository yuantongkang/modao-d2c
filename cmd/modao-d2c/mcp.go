package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/yuantongkang/modao-d2c/internal/cli"
	"github.com/yuantongkang/modao-d2c/internal/mcp"
	"github.com/yuantongkang/modao-d2c/internal/modao"
	"github.com/yuantongkang/modao-d2c/internal/version"
	"gopkg.in/yaml.v3"
)

const (
	maxInlineMCPImageBytes = 4 << 20
	maxInlineInspectBytes  = 128 << 10
)

type mcpRuntime struct {
	configPath     string
	baseConfig     modao.Config
	defaultURL     string
	defaultOutDir  string
	defaultOffline bool
}

func runMCP(ctx context.Context, app *cli.App, args []string) error {
	set := cli.NewFlagSet("modao-d2c mcp", app.Stderr)
	transport := set.String("transport", "stdio", "MCP 传输方式：stdio | http")
	bind := set.String("bind", "127.0.0.1:8788", "HTTP 监听地址（仅 --transport http 生效）")
	endpointPath := set.String("path", "/mcp", "HTTP MCP 端点路径（仅 --transport http 生效）")
	token := set.String("token", "", "HTTP Bearer 鉴权令牌；绑定非本机地址时必填，支持通过 --token 直接传入")
	var allowedOrigins expandPathFlag
	set.Var(&allowedOrigins, "allow-origin", "额外允许的 HTTP Origin，可重复；本机回环地址默认允许")
	configPath := set.String("config", "", "可选 YAML 配置路径")
	shareURL := set.String("url", "", "可选默认墨刀分享链接；通常留空，由每次工具调用通过 url 参数传入")
	outDir := set.String("out", "", "默认产物输出根目录；省略时使用工具主目录下的 out/mcp")
	offline := set.Bool("offline", false, "默认启用离线模式（仅读取本地已缓存文档与资源）")
	if err := set.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if err := cli.RejectArgs(set); err != nil {
		return err
	}
	seen := make(map[string]bool)
	set.Visit(func(value *flag.Flag) { seen[value.Name] = true })

	mode := strings.ToLower(strings.TrimSpace(*transport))
	if mode != "stdio" && mode != "http" {
		return cli.Exit(2, "--transport 仅支持 stdio 或 http")
	}
	if mode == "stdio" && (seen["bind"] || seen["path"] || seen["token"] || seen["allow-origin"]) {
		return cli.Exit(2, "--bind、--path、--token 和 --allow-origin 仅支持 --transport http")
	}
	config, err := loadConfig(*configPath)
	if err != nil {
		return err
	}
	chosenURL := choose(*shareURL, os.Getenv("MODAO_SHARE_URL"), config.Browser.ShareURL)
	if strings.TrimSpace(chosenURL) != "" {
		if err := applyShareURLOverride(&config, chosenURL); err != nil {
			return err
		}
	}
	runtime := &mcpRuntime{
		configPath:     strings.TrimSpace(*configPath),
		baseConfig:     config,
		defaultURL:     strings.TrimSpace(config.Browser.ShareURL),
		defaultOutDir:  strings.TrimSpace(*outDir),
		defaultOffline: *offline,
	}
	server := runtime.buildServer(app)

	if mode == "stdio" {
		return server.ServeStdio(ctx)
	}

	host, _, err := net.SplitHostPort(strings.TrimSpace(*bind))
	if err != nil {
		return cli.Exit(2, "--bind 地址无效：%w", err)
	}
	pathValue := strings.TrimSpace(*endpointPath)
	if pathValue == "" || !strings.HasPrefix(pathValue, "/") {
		return cli.Exit(2, "--path 必须以 / 开头")
	}
	bearerToken := choose(*token, os.Getenv("MODAO_MCP_TOKEN"))
	if !mcp.IsLoopbackHost(host) && strings.TrimSpace(bearerToken) == "" {
		return cli.Exit(2, "绑定非本机地址 %s 时必须通过 --token 或 MODAO_MCP_TOKEN 设置 Bearer 鉴权令牌", host)
	}
	listener, err := net.Listen("tcp", strings.TrimSpace(*bind))
	if err != nil {
		return fmt.Errorf("MCP HTTP 监听失败：%w", err)
	}
	defer listener.Close()
	fmt.Fprintf(app.Stderr, "modao-d2c MCP HTTP 服务监听 http://%s%s（健康检查 http://%s/health）\n", listener.Addr(), pathValue, listener.Addr())
	return server.ServeHTTPListener(ctx, listener, mcp.HTTPConfig{
		Path:           pathValue,
		HealthPath:     "/health",
		BearerToken:    bearerToken,
		AllowedOrigins: normalizeExpandPath(allowedOrigins),
	})
}

func (r *mcpRuntime) outRoot() string {
	if r.defaultOutDir != "" {
		return r.defaultOutDir
	}
	return filepath.Join(r.baseConfig.Paths.Home, "out", "mcp")
}

func (r *mcpRuntime) resolveURL(args map[string]any) string {
	return choose(argString(args, "url"), r.defaultURL, os.Getenv("MODAO_SHARE_URL"))
}

func (r *mcpRuntime) resolveOffline(args map[string]any) bool {
	if value, ok, err := argOptionalBool(args, "offline"); err == nil && ok {
		return value
	}
	return r.defaultOffline
}

func (r *mcpRuntime) baseArgs(urlValue string) []string {
	var args []string
	if r.configPath != "" {
		args = append(args, "--config="+r.configPath)
	}
	if strings.TrimSpace(urlValue) != "" {
		args = append(args, "--url="+strings.TrimSpace(urlValue))
	}
	return args
}

func (r *mcpRuntime) buildServer(app *cli.App) *mcp.Server {
	urlSchema := func(props map[string]any, requireURL bool) map[string]any {
		schema := map[string]any{
			"type":       "object",
			"properties": props,
		}
		if requireURL && r.defaultURL == "" {
			schema["required"] = []string{"url"}
		}
		return schema
	}
	return &mcp.Server{
		Info: mcp.ServerInfo{
			Name:    toolName,
			Version: version.Version,
		},
		Instructions: "modao-d2c 提供零浏览器纯 Go 墨刀采稿能力。每次调用工具时直接传入目标墨刀分享链接 url 参数，可在多个设计稿之间自由切换。推荐流程：先用 modao_status 核对登录态，用 modao_boards 枚举画板或通过 find/children/text 定位分区与批注，再调用 modao_inspect 提取设计规范、modao_capture 生成完整采稿包、modao_slice 导出高清 PNG/SVG、modao_assets/modao_svg 提取素材，以及 modao_history/modao_diff 对比改稿差异。",
		Stdin:        app.Stdin,
		Stdout:       app.Stdout,
		Stderr:       app.Stderr,
		Tools: []mcp.Tool{
			{
				Name:        "modao_status",
				Title:       "检查墨刀登录与运行环境",
				Description: "检查本地墨刀登录态、纯 Go 渲染器、原生 GPU 可用性与守护进程状态；提供 url 或 verify=true 时同步执行零浏览器快速鉴权验活。",
				Annotations: &mcp.ToolAnnotations{ReadOnlyHint: mcp.BoolPtr(true), IdempotentHint: mcp.BoolPtr(true)},
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"url":         map[string]any{"type": "string", "description": "可选墨刀分享链接；提供时顺带验活访问权限"},
						"verify":      map[string]any{"type": "boolean", "description": "是否对默认或传入链接执行零浏览器快速验活"},
						"nativeProbe": map[string]any{"type": "boolean", "description": "是否执行原生 GPU 离屏渲染探针"},
					},
				},
				Handler: r.handleStatus,
			},
			{
				Name:        "modao_check",
				Title:       "检查设计稿更新与缓存状态",
				Description: "零浏览器检查墨刀分享稿的线上版本指纹（object_point、更新时间）与本地缓存状态，判断是否需要重新采集。",
				Annotations: &mcp.ToolAnnotations{ReadOnlyHint: mcp.BoolPtr(true), IdempotentHint: mcp.BoolPtr(true)},
				InputSchema: urlSchema(map[string]any{
					"url":            map[string]any{"type": "string", "description": "墨刀分享链接，直接作为参数传入"},
					"timeoutSeconds": map[string]any{"type": "integer", "description": "HTTP 检查超时秒数，默认 15"},
				}, true),
				Handler: r.handleCheck,
			},
			{
				Name:        "modao_boards",
				Title:       "枚举画板、定位节点与提取分区批注",
				Description: "零浏览器列出墨刀文档页面与画板、按关键词筛选，或通过精确节点 ID（find）批量定位节点、展开分区可见直属子项（children）及提取全局坐标与走查文字清单（text）。",
				Annotations: &mcp.ToolAnnotations{ReadOnlyHint: mcp.BoolPtr(true), IdempotentHint: mcp.BoolPtr(true)},
				InputSchema: urlSchema(map[string]any{
					"url":        map[string]any{"type": "string", "description": "墨刀分享链接，直接作为参数传入"},
					"allPages":   map[string]any{"type": "boolean", "description": "是否列出全部页面的顶层画板"},
					"page":       map[string]any{"type": "string", "description": "精确页面名称"},
					"filter":     map[string]any{"type": "string", "description": "按画板名称或节点 ID 子串筛选"},
					"find":       map[string]any{"type": "string", "description": "跨页精确定位节点 ID，多个 ID 用英文逗号分隔，例如 1:2,1:3"},
					"children":   map[string]any{"type": "boolean", "description": "配合 find 返回每个节点的可见直属子项（含类型与取整尺寸）"},
					"text":       map[string]any{"type": "boolean", "description": "配合 find 与 children 返回各子项的全局坐标与可见文字图层清单"},
					"expandId":   map[string]any{"type": "string", "description": "展开单个父图层 ID"},
					"expandPath": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "按顺序展开的多级父图层 ID"},
					"offline":    map[string]any{"type": "boolean", "description": "仅读取本地离线缓存"},
					"noCache":    map[string]any{"type": "boolean", "description": "跳过缓存强制重新解码"},
				}, true),
				Handler: r.handleBoards,
			},
			{
				Name:        "modao_inspect",
				Title:       "提取量化设计规范与可选代码",
				Description: "零浏览器提取画板的精确布局、尺寸、字号、行高、颜色、圆角、阴影与图片资源，落盘 design-spec.json、design-spec.md 和 dsl.json；开启 code 时同时生成 React/Vue/HTML 与 CSS 代码。",
				Annotations: &mcp.ToolAnnotations{ReadOnlyHint: mcp.BoolPtr(false), DestructiveHint: mcp.BoolPtr(false), IdempotentHint: mcp.BoolPtr(true)},
				InputSchema: urlSchema(map[string]any{
					"url":         map[string]any{"type": "string", "description": "墨刀分享链接（含 item-id 时可省略 boardId）"},
					"boardId":     map[string]any{"type": "string", "description": "画板或组件节点 ID"},
					"layerIds":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 1, "maxItems": 128, "description": "仅返回指定图层和相邻图层间距，按输入顺序量距，与 includeTree=true 互斥"},
					"name":        map[string]any{"type": "string", "description": "目标名称"},
					"page":        map[string]any{"type": "string", "description": "精确页面名称"},
					"code":        map[string]any{"type": "boolean", "description": "是否同时调用墨刀服务生成 JSX/Vue/HTML + CSS 代码"},
					"lang":        map[string]any{"type": "string", "enum": []string{"react", "vue", "html"}, "description": "代码目标语言，默认 react"},
					"outDir":      map[string]any{"type": "string", "description": "输出目录；省略时写入默认目录"},
					"includeTree": map[string]any{"type": "boolean", "description": "是否在响应中强制包含完整图层树；省略时超过 128 KiB 自动精简并保留磁盘文件路径"},
					"offline":     map[string]any{"type": "boolean", "description": "仅读取本地离线快照"},
					"noCache":     map[string]any{"type": "boolean", "description": "跳过缓存强制刷新"},
				}, true),
				Handler: r.handleInspect,
			},
			{
				Name:        "modao_capture",
				Title:       "采集画板完整资料包",
				Description: "采集单个或多个画板，输出整板纯 Go PNG、JSX/CSS、量化设计规范与哈希绑定证据包（pack.json）。支持内联 targets 批量采集、expandSection 自动展开分区与 resume 断点续采。",
				Annotations: &mcp.ToolAnnotations{ReadOnlyHint: mcp.BoolPtr(false), DestructiveHint: mcp.BoolPtr(false), IdempotentHint: mcp.BoolPtr(false)},
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"url":           map[string]any{"type": "string", "description": "墨刀分享链接"},
						"boardId":       map[string]any{"type": "string", "description": "单板采集时的画板 ID（与 targets/manifest 互斥）"},
						"name":          map[string]any{"type": "string", "description": "单板名称"},
						"size":          map[string]any{"type": "string", "description": "逻辑尺寸 WxH 或 auto（默认 auto）"},
						"page":          map[string]any{"type": "string", "description": "精确页面名称"},
						"targets":       map[string]any{"type": "array", "description": "批量采集目标数组，每项包含 name、id 及可选 size/page", "items": map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}, "id": map[string]any{"type": "string"}, "size": map[string]any{"type": "string"}, "page": map[string]any{"type": "string"}}, "required": []string{"name", "id"}}},
						"manifest":      map[string]any{"type": "string", "description": "已有 YAML/JSON manifest 文件路径"},
						"expandSection": map[string]any{"type": "boolean", "description": "命中分区（SECTION）时自动展开为子画板队列逐个采集"},
						"lang":          map[string]any{"type": "string", "enum": []string{"react", "vue", "html"}, "description": "D2C 目标语言，默认 react"},
						"skipScreens":   map[string]any{"type": "boolean", "description": "仅采集代码与设计规范，跳过整板截图"},
						"packDir":       map[string]any{"type": "string", "description": "指定采稿包输出目录"},
						"outDir":        map[string]any{"type": "string", "description": "输出根目录"},
						"resume":        map[string]any{"type": "boolean", "description": "复用已通过校验的结果"},
						"offline":       map[string]any{"type": "boolean", "description": "跳过远程文档拉取，仅用本地快照"},
						"noCache":       map[string]any{"type": "boolean", "description": "跳过缓存强制重采"},
						"dryRun":        map[string]any{"type": "boolean", "description": "仅校验参数与目标清单，不执行真实采集"},
						"includeImage":  map[string]any{"type": "boolean", "description": "单板采集完成后，附带内联 PNG 图片内容（超过 4 MiB 自动跳过）"},
					},
				},
				Handler: r.handleCapture,
			},
			{
				Name:        "modao_slice",
				Title:       "高清 PNG 与矢量 SVG 切图",
				Description: "零浏览器纯 Go 导出画板或任意子图层的 1×/2×/3× PNG 或矢量 SVG（无需预设切图），支持离线缓存、reuseOffline 校验复用与内联 PNG 预览图返回。",
				Annotations: &mcp.ToolAnnotations{ReadOnlyHint: mcp.BoolPtr(false), DestructiveHint: mcp.BoolPtr(false), IdempotentHint: mcp.BoolPtr(true)},
				InputSchema: urlSchema(map[string]any{
					"url":          map[string]any{"type": "string", "description": "墨刀分享链接，直接作为参数传入"},
					"boardId":      map[string]any{"type": "string", "description": "所属画板 ID（url 含 item-id 时可省略）"},
					"layerId":      map[string]any{"type": "string", "description": "目标图层 ID；默认取链接中的节点，显式传入画板 ID 可导出整板"},
					"size":         map[string]any{"type": "string", "description": "整板逻辑尺寸 WxH"},
					"layerSize":    map[string]any{"type": "string", "description": "子图层逻辑尺寸 WxH"},
					"format":       map[string]any{"type": "string", "enum": []string{"png", "svg"}, "description": "导出格式，默认 png"},
					"scale":        map[string]any{"type": "number", "description": "导出倍率，默认 1（图标高清常用 2 或 3）"},
					"out":          map[string]any{"type": "string", "description": "输出文件路径；省略时写入默认目录"},
					"offline":      map[string]any{"type": "boolean", "description": "使用本机缓存文档、图片与字体"},
					"reuseOffline": map[string]any{"type": "boolean", "description": "配合 offline 复用已验证的离线 PNG"},
					"noCache":      map[string]any{"type": "boolean", "description": "跳过缓存强制重新渲染"},
					"nativeOnly":   map[string]any{"type": "boolean", "description": "显式使用本机原生 GPU 渲染引擎"},
					"includeImage": map[string]any{"type": "boolean", "description": "当 format=png 时附带内联 PNG 图片内容（超过 4 MiB 自动跳过）"},
				}, true),
				Handler: r.handleSlice,
			},
			{
				Name:        "modao_assets",
				Title:       "批量提取画板原图与矢量图标",
				Description: "零浏览器直连 CDN 批量下载画板内全部无损位图原图，并可选同时导出全部矢量图标为无损 SVG。",
				Annotations: &mcp.ToolAnnotations{ReadOnlyHint: mcp.BoolPtr(false), DestructiveHint: mcp.BoolPtr(false), IdempotentHint: mcp.BoolPtr(true)},
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"url":     map[string]any{"type": "string", "description": "墨刀分享链接"},
						"boardId": map[string]any{"type": "string", "description": "画板 ID"},
						"svg":     map[string]any{"type": "boolean", "description": "是否同时导出画板内全部矢量图标为 .svg"},
						"packDir": map[string]any{"type": "string", "description": "从已有采稿 pack 目录扫描原图"},
						"dslPath": map[string]any{"type": "string", "description": "从单个 dsl.json 文件扫描原图"},
						"outDir":  map[string]any{"type": "string", "description": "原图输出目录；省略时写入默认目录"},
						"offline": map[string]any{"type": "boolean", "description": "仅读取本地 Kiwi 缓存"},
						"noCache": map[string]any{"type": "boolean", "description": "跳过本地 Kiwi 缓存"},
					},
				},
				Handler: r.handleAssets,
			},
			{
				Name:        "modao_svg",
				Title:       "无损导出矢量 SVG",
				Description: "零浏览器将单个矢量节点或整张画板内全部图标导出为无损 .svg 文件（无需切图预设）。",
				Annotations: &mcp.ToolAnnotations{ReadOnlyHint: mcp.BoolPtr(false), DestructiveHint: mcp.BoolPtr(false), IdempotentHint: mcp.BoolPtr(true)},
				InputSchema: urlSchema(map[string]any{
					"url":     map[string]any{"type": "string", "description": "墨刀分享链接，直接作为参数传入"},
					"nodeId":  map[string]any{"type": "string", "description": "单个矢量/图标节点 ID"},
					"boardId": map[string]any{"type": "string", "description": "画板 ID（批量导出整板图标；与 nodeId 二选一）"},
					"out":     map[string]any{"type": "string", "description": "输出文件路径（单节点）或输出目录（批量）"},
					"offline": map[string]any{"type": "boolean", "description": "仅读取本地 Kiwi 缓存"},
					"noCache": map[string]any{"type": "boolean", "description": "跳过本地 Kiwi 缓存"},
				}, true),
				Handler: r.handleSVG,
			},
			{
				Name:        "modao_history",
				Title:       "查询历史版本或导出历史画板",
				Description: "零浏览器列出墨刀文档历史版本，或导出指定历史版本（latest/prev/#N/版本 ID/版本名）的画板设计规范与可选代码。",
				Annotations: &mcp.ToolAnnotations{ReadOnlyHint: mcp.BoolPtr(true), IdempotentHint: mcp.BoolPtr(true)},
				InputSchema: urlSchema(map[string]any{
					"url":     map[string]any{"type": "string", "description": "墨刀分享链接，直接作为参数传入"},
					"boardId": map[string]any{"type": "string", "description": "导出指定历史版本时的画板 ID"},
					"version": map[string]any{"type": "string", "description": "目标版本（latest | prev | #N | 版本 ID | 版本名）；省略时返回版本列表"},
					"limit":   map[string]any{"type": "integer", "description": "列表模式最多返回条数，默认 30"},
					"code":    map[string]any{"type": "boolean", "description": "导出指定版本时是否同时生成代码"},
					"lang":    map[string]any{"type": "string", "enum": []string{"react", "vue", "html"}, "description": "代码目标语言，默认 react"},
					"outDir":  map[string]any{"type": "string", "description": "可选输出目录"},
				}, true),
				Handler: r.handleHistory,
			},
			{
				Name:        "modao_diff",
				Title:       "对比画板版本量化差异",
				Description: "零浏览器对比同一画板两个版本之间的结构、样式与文案变化（默认 prev 对比 current），可选输出 diff.json 与 diff.md。",
				Annotations: &mcp.ToolAnnotations{ReadOnlyHint: mcp.BoolPtr(true), IdempotentHint: mcp.BoolPtr(true)},
				InputSchema: urlSchema(map[string]any{
					"url":     map[string]any{"type": "string", "description": "墨刀分享链接，直接作为参数传入"},
					"boardId": map[string]any{"type": "string", "description": "画板 ID（url 含 item-id 时可省略）"},
					"from":    map[string]any{"type": "string", "description": "基准版本（prev | latest | current | #N | 版本 ID | 版本名），默认 prev"},
					"to":      map[string]any{"type": "string", "description": "目标版本（current | latest | prev | #N | 版本 ID | 版本名），默认 current"},
					"outDir":  map[string]any{"type": "string", "description": "可选输出目录（写入 diff.json 和 diff.md）"},
				}, true),
				Handler: r.handleDiff,
			},
			{
				Name:        "modao_capabilities",
				Title:       "查询代码生成能力与限制",
				Description: "返回支持的 12 种 Web/移动端代码生成目标、10 种 Starter 工程模板、输入格式、响应式断点约定与限制。",
				Annotations: &mcp.ToolAnnotations{ReadOnlyHint: mcp.BoolPtr(true), IdempotentHint: mcp.BoolPtr(true)},
				InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
				Handler:     r.handleCapabilities,
			},
			{
				Name:        "modao_tokens",
				Title:       "提取设计 Token 与色板",
				Description: "离线从本地 design-spec.json / dsl.json / Figma REST JSON、内联 nodes 或 Figma 链接提取颜色、间距、排版与变量 Token。",
				Annotations: &mcp.ToolAnnotations{ReadOnlyHint: mcp.BoolPtr(true), IdempotentHint: mcp.BoolPtr(true)},
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"inputPath": map[string]any{"type": "string", "description": "本地 design-spec.json / dsl.json / Figma JSON 路径"},
						"nodes":     map[string]any{"description": "内联 JSON 对象或节点数组（支持 Figma REST 或 design-spec）"},
						"url":       map[string]any{"type": "string", "description": "Figma 画板链接（需设置 FIGMA_TOKEN）"},
					},
				},
				Handler: r.handleTokens,
			},
			{
				Name:        "modao_codegen",
				Title:       "离线多目标代码生成",
				Description: "将本地 design-spec.json / dsl.json、内联 Figma REST JSON 或 Figma 链接转换为 12 种目标代码（html/react/vue/svelte/styled-components/tailwind/react-tailwind/vue-tailwind/twig/flutter/swiftui/compose），支持 Name @ 360 响应式断点与诊断。",
				Annotations: &mcp.ToolAnnotations{ReadOnlyHint: mcp.BoolPtr(true), IdempotentHint: mcp.BoolPtr(true)},
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"inputPath":            map[string]any{"type": "string", "description": "本地 design-spec.json / dsl.json / Figma JSON 路径"},
						"nodes":                map[string]any{"description": "内联 JSON 对象或节点数组"},
						"url":                  map[string]any{"type": "string", "description": "Figma 画板链接（需设置 FIGMA_TOKEN）"},
						"target":               map[string]any{"type": "string", "enum": modao.CodegenTargets, "description": "目标格式，默认 react-tailwind"},
						"layerId":              map[string]any{"type": "string", "description": "仅转换指定图层 ID 及其子树"},
						"responsive":           map[string]any{"type": "boolean", "description": "启用响应式约束布局"},
						"useTailwind4":         map[string]any{"type": "boolean", "description": "使用 Tailwind v4（默认 true）"},
						"customTailwindPrefix": map[string]any{"type": "string", "description": "自定义 Tailwind 前缀"},
						"tailwindSpacing":      map[string]any{"type": "string", "description": "Tailwind v4 自定义 --spacing（如 0.5rem 或 8px）"},
						"roundTailwindValues":  map[string]any{"type": "boolean", "description": "吸附尺寸/圆角到标准档位"},
						"roundTailwindColors":  map[string]any{"type": "boolean", "description": "吸附颜色到 Tailwind 调色板"},
						"embedVectors":         map[string]any{"type": "boolean", "description": "将矢量路径内联为 SVG"},
						"showLayerNames":       map[string]any{"type": "boolean", "description": "保留 data-layer 图层名"},
						"useColorVariables":    map[string]any{"type": "boolean", "description": "使用 CSS 颜色变量"},
					},
				},
				Handler: r.handleCodegen,
			},
		},
	}
}

func (r *mcpRuntime) invokeCLI(ctx context.Context, command string, args []string) (any, error) {
	worker := newApp()
	var stdout, stderr bytes.Buffer
	worker.Stdin = strings.NewReader("")
	worker.Stdout = &stdout
	worker.Stderr = &stderr
	if err := worker.Invoke(ctx, command, args); err != nil {
		return nil, err
	}
	raw := bytes.TrimSpace(stdout.Bytes())
	if len(raw) == 0 {
		return map[string]any{"ok": true}, nil
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return string(raw), nil
	}
	if result, exists := parsed["result"]; exists {
		return result, nil
	}
	return parsed, nil
}

func (r *mcpRuntime) handleStatus(ctx context.Context, args map[string]any) (any, error) {
	var cliArgs []string
	if r.configPath != "" {
		cliArgs = append(cliArgs, "--config="+r.configPath)
	}
	nativeProbe, _, err := argOptionalBool(args, "nativeProbe")
	if err != nil {
		return nil, err
	}
	if nativeProbe {
		cliArgs = append(cliArgs, "--native-only")
	}
	status, err := r.invokeCLI(ctx, "doctor", cliArgs)
	if err != nil {
		return nil, err
	}
	result, ok := status.(map[string]any)
	if !ok {
		return status, nil
	}
	explicitURL := argString(args, "url")
	verifyFlag, hasVerify, err := argOptionalBool(args, "verify")
	if err != nil {
		return nil, err
	}
	shouldVerify := (explicitURL != "" && (!hasVerify || verifyFlag)) || (hasVerify && verifyFlag)
	if shouldVerify && !nativeProbe {
		targetURL := choose(explicitURL, r.defaultURL, os.Getenv("MODAO_SHARE_URL"))
		if targetURL == "" {
			result["shareVerify"] = map[string]any{"ok": false, "error": "缺少分享链接，请传入 url 参数"}
		} else {
			vArgs := []string{"verify", "--fast", "--url=" + targetURL}
			if r.configPath != "" {
				vArgs = append(vArgs, "--config="+r.configPath)
			}
			verifyRes, verifyErr := r.invokeCLI(ctx, "auth", vArgs)
			if verifyErr != nil {
				result["shareVerify"] = map[string]any{"ok": false, "error": verifyErr.Error()}
			} else {
				result["shareVerify"] = verifyRes
			}
		}
	}
	return result, nil
}

func (r *mcpRuntime) handleCheck(ctx context.Context, args map[string]any) (any, error) {
	cliArgs := r.baseArgs(r.resolveURL(args))
	if timeoutSec, ok, err := argOptionalInt(args, "timeoutSeconds"); err != nil {
		return nil, err
	} else if ok {
		if timeoutSec <= 0 {
			return nil, fmt.Errorf("timeoutSeconds 必须大于 0")
		}
		cliArgs = append(cliArgs, fmt.Sprintf("--timeout=%ds", timeoutSec))
	}
	return r.invokeCLI(ctx, "check", cliArgs)
}

func (r *mcpRuntime) handleBoards(ctx context.Context, args map[string]any) (any, error) {
	cliArgs := r.baseArgs(r.resolveURL(args))
	findValue, err := argStringOrCSV(args, "find")
	if err != nil {
		return nil, err
	}
	if findValue != "" {
		cliArgs = append(cliArgs, "--find="+findValue)
	}
	for _, item := range []struct {
		arg  string
		flag string
	}{
		{"allPages", "--all-pages"},
		{"children", "--children"},
		{"text", "--text"},
		{"noCache", "--no-cache"},
	} {
		if value, ok, parseErr := argOptionalBool(args, item.arg); parseErr != nil {
			return nil, parseErr
		} else if ok && value {
			cliArgs = append(cliArgs, item.flag)
		}
	}
	if r.resolveOffline(args) {
		cliArgs = append(cliArgs, "--offline")
	}
	if page := argString(args, "page"); page != "" {
		cliArgs = append(cliArgs, "--page="+page)
	}
	if filter := argString(args, "filter"); filter != "" {
		cliArgs = append(cliArgs, "--filter="+filter)
	}
	if expandID := argString(args, "expandId"); expandID != "" {
		cliArgs = append(cliArgs, "--expand-id="+expandID)
	}
	expandPath, err := argStringSlice(args, "expandPath")
	if err != nil {
		return nil, err
	}
	for _, id := range expandPath {
		cliArgs = append(cliArgs, "--expand-path="+id)
	}
	return r.invokeCLI(ctx, "boards", cliArgs)
}

func (r *mcpRuntime) handleInspect(ctx context.Context, args map[string]any) (any, error) {
	includeTree, hasIncludeTree, err := argOptionalBool(args, "includeTree")
	if err != nil {
		return nil, err
	}
	ids, err := argStringSlice(args, "layerIds")
	if err != nil {
		return nil, err
	}
	if raw, ok := args["layerIds"]; ok {
		items, _ := raw.([]any)
		if len(ids) == 0 || len(ids) > 128 || len(items) != len(ids) || includeTree {
			return nil, fmt.Errorf("layerIds 需包含 1 至 128 个非空 ID，且不能同时指定 includeTree=true")
		}
	}
	targetURL := r.resolveURL(args)
	boardID := argString(args, "boardId")
	if boardID == "" {
		boardID = extractURLNodeID(targetURL)
	}
	cliArgs := r.baseArgs(targetURL)
	if boardID != "" {
		cliArgs = append(cliArgs, "--board-id="+boardID)
	}
	if name := argString(args, "name"); name != "" {
		cliArgs = append(cliArgs, "--name="+name)
	}
	if page := argString(args, "page"); page != "" {
		cliArgs = append(cliArgs, "--page="+page)
	}
	withCode, _, err := argOptionalBool(args, "code")
	if err != nil {
		return nil, err
	}
	if withCode {
		cliArgs = append(cliArgs, "--code")
		if lang := argString(args, "lang"); lang != "" {
			cliArgs = append(cliArgs, "--lang="+lang)
		}
	}
	if noCache, ok, parseErr := argOptionalBool(args, "noCache"); parseErr != nil {
		return nil, parseErr
	} else if ok && noCache {
		cliArgs = append(cliArgs, "--no-cache")
	}
	if offlineVal, ok, parseErr := argOptionalBool(args, "offline"); parseErr != nil {
		return nil, parseErr
	} else if (ok && offlineVal) || (!ok && r.defaultOffline && !withCode) {
		cliArgs = append(cliArgs, "--offline")
	}
	outDir := argString(args, "outDir")
	if outDir == "" && boardID != "" {
		outDir = filepath.Join(r.outRoot(), "inspect", modao.SafeName(boardID))
	}
	if outDir != "" {
		cliArgs = append(cliArgs, "--out="+outDir)
	}
	for _, id := range ids {
		cliArgs = append(cliArgs, "--layer-id="+id)
	}
	result, err := r.invokeCLI(ctx, "inspect", cliArgs)
	if err != nil {
		return nil, err
	}
	if resultMap, ok := result.(map[string]any); ok {
		trimInspectResult(resultMap, includeTree, hasIncludeTree)
	}
	return result, nil
}

func trimInspectResult(result map[string]any, includeTree, hasIncludeTree bool) {
	spec, ok := result["spec"].(map[string]any)
	if !ok {
		return
	}
	if hasIncludeTree && includeTree {
		return
	}
	shouldTrim := hasIncludeTree && !includeTree
	if !shouldTrim {
		encoded, err := json.Marshal(result)
		shouldTrim = err == nil && len(encoded) > maxInlineInspectBytes
	}
	if !shouldTrim {
		return
	}
	if _, hasTree := spec["tree"]; hasTree {
		delete(spec, "tree")
		result["treeOmitted"] = true
		if outDir, _ := result["outDir"].(string); outDir != "" {
			result["specFiles"] = map[string]string{
				"markdown": filepath.Join(outDir, "design-spec.md"),
				"json":     filepath.Join(outDir, "design-spec.json"),
				"dsl":      filepath.Join(outDir, "dsl.json"),
			}
		}
	}
}

func (r *mcpRuntime) handleCapture(ctx context.Context, args map[string]any) (any, error) {
	targetURL := r.resolveURL(args)
	cliArgs := r.baseArgs(targetURL)
	boardID := argString(args, "boardId")
	manifestPath := argString(args, "manifest")
	if boardID != "" && manifestPath != "" {
		return nil, fmt.Errorf("boardId 与 manifest 互斥")
	}
	rawTargets, hasTargets := args["targets"]
	if hasTargets && rawTargets != nil {
		if boardID != "" || manifestPath != "" {
			return nil, fmt.Errorf("targets 与 boardId、manifest 互斥")
		}
		tmpDir, tmpErr := os.MkdirTemp("", "modao-mcp-manifest-*")
		if tmpErr != nil {
			return nil, tmpErr
		}
		defer os.RemoveAll(tmpDir)
		writtenPath, buildErr := writeInlineCaptureManifest(tmpDir, targetURL, argString(args, "page"), rawTargets)
		if buildErr != nil {
			return nil, buildErr
		}
		manifestPath = writtenPath
	}
	if manifestPath != "" {
		cliArgs = append(cliArgs, "--manifest="+manifestPath)
	} else if boardID != "" {
		cliArgs = append(cliArgs, "--board-id="+boardID)
	}
	if name := argString(args, "name"); name != "" {
		cliArgs = append(cliArgs, "--name="+name)
	}
	if size := argString(args, "size"); size != "" {
		cliArgs = append(cliArgs, "--size="+size)
	}
	if page := argString(args, "page"); page != "" {
		cliArgs = append(cliArgs, "--page="+page)
	}
	if lang := argString(args, "lang"); lang != "" {
		cliArgs = append(cliArgs, "--lang="+lang)
	}
	if packDir := argString(args, "packDir"); packDir != "" {
		cliArgs = append(cliArgs, "--pack-dir="+packDir)
	} else {
		outDir := choose(argString(args, "outDir"), filepath.Join(r.outRoot(), "capture"))
		cliArgs = append(cliArgs, "--out="+outDir)
	}
	for _, item := range []struct {
		arg  string
		flag string
	}{
		{"expandSection", "--expand-section"},
		{"skipScreens", "--skip-screens"},
		{"resume", "--resume"},
		{"noCache", "--no-cache"},
		{"dryRun", "--dry-run"},
	} {
		if value, ok, parseErr := argOptionalBool(args, item.arg); parseErr != nil {
			return nil, parseErr
		} else if ok && value {
			cliArgs = append(cliArgs, item.flag)
		}
	}
	if r.resolveOffline(args) {
		cliArgs = append(cliArgs, "--offline")
	}
	result, err := r.invokeCLI(ctx, "capture", cliArgs)
	if err != nil {
		return nil, err
	}
	includeImage, _, err := argOptionalBool(args, "includeImage")
	if err != nil {
		return nil, err
	}
	if !includeImage {
		return result, nil
	}
	if resultMap, ok := result.(map[string]any); ok {
		if packDir, _ := resultMap["packDir"].(string); packDir != "" {
			if matches, globErr := filepath.Glob(filepath.Join(packDir, "design", "*.png")); globErr == nil && len(matches) == 1 {
				return attachPNGContent(resultMap, matches[0])
			}
		}
	}
	return result, nil
}

func writeInlineCaptureManifest(dir, shareURL, page string, raw any) (string, error) {
	items, ok := raw.([]any)
	if !ok || len(items) == 0 {
		return "", fmt.Errorf("targets 必须是非空数组")
	}
	targets := make([]modao.Target, 0, len(items))
	for index, entry := range items {
		obj, ok := entry.(map[string]any)
		if !ok {
			return "", fmt.Errorf("targets[%d] 必须是对象", index)
		}
		id := argString(obj, "id")
		name := choose(argString(obj, "name"), id)
		if id == "" {
			return "", fmt.Errorf("targets[%d].id 不能为空", index)
		}
		targets = append(targets, modao.Target{
			Name: name,
			ID:   id,
			Size: choose(argString(obj, "size"), modao.AutoSize),
			Page: argString(obj, "page"),
		})
	}
	manifest := modao.Manifest{
		SchemaVersion: 1,
		ShareURL:      shareURL,
		Page:          page,
		Targets:       targets,
	}
	encoded, err := yaml.Marshal(manifest)
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "manifest.yaml")
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		return "", err
	}
	return path, nil
}

func (r *mcpRuntime) handleSlice(ctx context.Context, args map[string]any) (any, error) {
	targetURL := r.resolveURL(args)
	boardID, layerID := sliceIDs(targetURL, argString(args, "boardId"), argString(args, "layerId"), false)
	if boardID == "" {
		return nil, fmt.Errorf("请提供 boardId 或带 item-id / node-id 的墨刀画板链接")
	}
	format := strings.ToLower(choose(argString(args, "format"), "png"))
	if format != "png" && format != "svg" {
		return nil, fmt.Errorf("format 仅支持 png 或 svg")
	}
	scale := 1.0
	if value, ok, err := argOptionalFloat(args, "scale"); err != nil {
		return nil, err
	} else if ok {
		if math.IsNaN(value) || math.IsInf(value, 0) || value <= 0 {
			return nil, fmt.Errorf("scale 必须是有限正数")
		}
		scale = value
	}
	outPath := argString(args, "out")
	if outPath == "" {
		scaleTag := strconv.FormatFloat(scale, 'f', -1, 64)
		outPath = filepath.Join(r.outRoot(), "slices", fmt.Sprintf("%s-%sx.%s", modao.SafeName(layerID), scaleTag, format))
		if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
			return nil, err
		}
	}

	cliArgs := append(r.baseArgs(targetURL), "--board-id="+boardID, "--layer-id="+layerID)
	if size := argString(args, "size"); size != "" {
		cliArgs = append(cliArgs, "--size="+size)
	}
	if layerSize := argString(args, "layerSize"); layerSize != "" {
		cliArgs = append(cliArgs, "--layer-size="+layerSize)
	}
	cliArgs = append(cliArgs, "--format="+format, "--scale="+strconv.FormatFloat(scale, 'f', -1, 64), "--out="+outPath)
	for _, item := range []struct {
		arg  string
		flag string
	}{
		{"reuseOffline", "--reuse-offline"},
		{"noCache", "--no-cache"},
		{"nativeOnly", "--native-only"},
	} {
		if value, ok, parseErr := argOptionalBool(args, item.arg); parseErr != nil {
			return nil, parseErr
		} else if ok && value {
			cliArgs = append(cliArgs, item.flag)
		}
	}
	if r.resolveOffline(args) {
		cliArgs = append(cliArgs, "--offline")
	}
	result, err := r.invokeCLI(ctx, "slice", cliArgs)
	if err != nil {
		return nil, err
	}
	includeImage, _, err := argOptionalBool(args, "includeImage")
	if err != nil {
		return nil, err
	}
	if includeImage && format == "png" {
		if resultMap, ok := result.(map[string]any); ok {
			pngPath := choose(argString(resultMap, "out"), outPath)
			return attachPNGContent(resultMap, pngPath)
		}
	}
	return result, nil
}

func attachPNGContent(result map[string]any, pngPath string) (any, error) {
	info, err := os.Stat(pngPath)
	if err != nil {
		return result, nil
	}
	if info.Size() > maxInlineMCPImageBytes {
		result["imageOmitted"] = "PNG 超过 4 MiB 内联上限，请直接读取文件路径"
		return result, nil
	}
	raw, err := os.ReadFile(pngPath)
	if err != nil {
		return result, nil
	}
	encoded, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return nil, err
	}
	return mcp.ToolResult{
		Content: []mcp.Content{
			mcp.TextContent(string(encoded)),
			mcp.ImageContent("image/png", raw),
		},
		StructuredContent: result,
	}, nil
}

func (r *mcpRuntime) handleAssets(ctx context.Context, args map[string]any) (any, error) {
	packDir := argString(args, "packDir")
	dslPath := argString(args, "dslPath")
	targetURL := ""
	if packDir == "" && dslPath == "" {
		targetURL = r.resolveURL(args)
	} else if explicitURL := argString(args, "url"); explicitURL != "" {
		targetURL = explicitURL
	}
	boardID := argString(args, "boardId")
	if boardID == "" && targetURL != "" {
		boardID = extractURLNodeID(targetURL)
	}
	outDir := argString(args, "outDir")
	if outDir == "" {
		outDir = filepath.Join(r.outRoot(), "assets", modao.SafeName(choose(boardID, "board")))
	}
	cliArgs := r.baseArgs(targetURL)
	if boardID != "" {
		cliArgs = append(cliArgs, "--board-id="+boardID)
	}
	if packDir != "" {
		cliArgs = append(cliArgs, "--pack="+packDir)
	}
	if dslPath != "" {
		cliArgs = append(cliArgs, "--dsl="+dslPath)
	}
	if withSVG, ok, err := argOptionalBool(args, "svg"); err != nil {
		return nil, err
	} else if ok && withSVG {
		cliArgs = append(cliArgs, "--svg")
	}
	if noCache, ok, err := argOptionalBool(args, "noCache"); err != nil {
		return nil, err
	} else if ok && noCache {
		cliArgs = append(cliArgs, "--no-cache")
	}
	if r.resolveOffline(args) {
		cliArgs = append(cliArgs, "--offline")
	}
	cliArgs = append(cliArgs, "--out="+outDir)
	return r.invokeCLI(ctx, "assets", cliArgs)
}

func (r *mcpRuntime) handleSVG(ctx context.Context, args map[string]any) (any, error) {
	targetURL := r.resolveURL(args)
	nodeID := argString(args, "nodeId")
	boardID := argString(args, "boardId")
	if nodeID == "" && boardID == "" {
		boardID = extractURLNodeID(targetURL)
	}
	cliArgs := r.baseArgs(targetURL)
	if nodeID != "" {
		cliArgs = append(cliArgs, "--node-id="+nodeID)
	}
	if boardID != "" {
		cliArgs = append(cliArgs, "--board-id="+boardID)
	}
	outPath := argString(args, "out")
	if outPath == "" {
		if nodeID != "" {
			outPath = filepath.Join(r.outRoot(), "svg", modao.SafeName(nodeID)+".svg")
		} else if boardID != "" {
			outPath = filepath.Join(r.outRoot(), "svg", modao.SafeName(boardID))
		}
	}
	if outPath != "" {
		cliArgs = append(cliArgs, "--out="+outPath)
	}
	if noCache, ok, err := argOptionalBool(args, "noCache"); err != nil {
		return nil, err
	} else if ok && noCache {
		cliArgs = append(cliArgs, "--no-cache")
	}
	if r.resolveOffline(args) {
		cliArgs = append(cliArgs, "--offline")
	}
	return r.invokeCLI(ctx, "svg", cliArgs)
}

func (r *mcpRuntime) handleHistory(ctx context.Context, args map[string]any) (any, error) {
	targetURL := r.resolveURL(args)
	cliArgs := r.baseArgs(targetURL)
	if boardID := argString(args, "boardId"); boardID != "" {
		cliArgs = append(cliArgs, "--board-id="+boardID)
	}
	if ver := argString(args, "version"); ver != "" {
		cliArgs = append(cliArgs, "--version="+ver)
	}
	if limit, ok, err := argOptionalInt(args, "limit"); err != nil {
		return nil, err
	} else if ok {
		cliArgs = append(cliArgs, "--limit="+strconv.Itoa(limit))
	}
	if withCode, ok, err := argOptionalBool(args, "code"); err != nil {
		return nil, err
	} else if ok && withCode {
		cliArgs = append(cliArgs, "--code")
		if lang := argString(args, "lang"); lang != "" {
			cliArgs = append(cliArgs, "--lang="+lang)
		}
	}
	if outDir := argString(args, "outDir"); outDir != "" {
		cliArgs = append(cliArgs, "--out="+outDir)
	}
	return r.invokeCLI(ctx, "history", cliArgs)
}

func (r *mcpRuntime) handleDiff(ctx context.Context, args map[string]any) (any, error) {
	targetURL := r.resolveURL(args)
	cliArgs := r.baseArgs(targetURL)
	if boardID := argString(args, "boardId"); boardID != "" {
		cliArgs = append(cliArgs, "--board-id="+boardID)
	}
	if fromRef := argString(args, "from"); fromRef != "" {
		cliArgs = append(cliArgs, "--from="+fromRef)
	}
	if toRef := argString(args, "to"); toRef != "" {
		cliArgs = append(cliArgs, "--to="+toRef)
	}
	if outDir := argString(args, "outDir"); outDir != "" {
		cliArgs = append(cliArgs, "--out="+outDir)
	}
	return r.invokeCLI(ctx, "diff", cliArgs)
}

func (r *mcpRuntime) handleCapabilities(_ context.Context, _ map[string]any) (any, error) {
	return modao.Capabilities(), nil
}

func (r *mcpRuntime) resolveCodegenInput(ctx context.Context, args map[string]any) ([]byte, error) {
	inputPath := argString(args, "inputPath")
	urlVal := argString(args, "url")
	rawNodes, hasNodes := args["nodes"]
	provided := 0
	if inputPath != "" {
		provided++
	}
	if urlVal != "" {
		provided++
	}
	if hasNodes && rawNodes != nil {
		provided++
	}
	if provided != 1 {
		return nil, fmt.Errorf("请仅提供 inputPath、nodes 或 url 其中一项")
	}
	if inputPath != "" {
		return os.ReadFile(inputPath)
	}
	if urlVal != "" {
		return modao.FetchFigmaDesign(ctx, urlVal, os.Getenv("FIGMA_TOKEN"))
	}
	return json.Marshal(rawNodes)
}

func (r *mcpRuntime) handleTokens(ctx context.Context, args map[string]any) (any, error) {
	data, err := r.resolveCodegenInput(ctx, args)
	if err != nil {
		return nil, err
	}
	return modao.ExtractDesignTokens(data)
}

func (r *mcpRuntime) handleCodegen(ctx context.Context, args map[string]any) (any, error) {
	data, err := r.resolveCodegenInput(ctx, args)
	if err != nil {
		return nil, err
	}
	opts := modao.CodegenOptions{
		Target:          argString(args, "target"),
		LayerID:         argString(args, "layerId"),
		TailwindPrefix:  argString(args, "customTailwindPrefix"),
		TailwindSpacing: argString(args, "tailwindSpacing"),
	}
	if v, ok, err := argOptionalBool(args, "responsive"); err != nil {
		return nil, err
	} else if ok {
		opts.Responsive = v
	}
	if v, ok, err := argOptionalBool(args, "useTailwind4"); err != nil {
		return nil, err
	} else if ok {
		opts.TailwindV4 = &v
	}
	if v, ok, err := argOptionalBool(args, "roundTailwindValues"); err != nil {
		return nil, err
	} else if ok {
		opts.RoundTailwindValues = v
	}
	if v, ok, err := argOptionalBool(args, "roundTailwindColors"); err != nil {
		return nil, err
	} else if ok {
		opts.RoundTailwindColors = v
	}
	if v, ok, err := argOptionalBool(args, "embedVectors"); err != nil {
		return nil, err
	} else if ok {
		opts.EmbedVectors = v
	}
	if v, ok, err := argOptionalBool(args, "showLayerNames"); err != nil {
		return nil, err
	} else if ok {
		opts.ShowLayerNames = v
	}
	if v, ok, err := argOptionalBool(args, "useColorVariables"); err != nil {
		return nil, err
	} else if ok {
		opts.UseColorVariables = v
	}
	return modao.ConvertDesign(ctx, data, opts)
}

func argString(args map[string]any, key string) string {
	value, ok := args[key]
	if !ok || value == nil {
		return ""
	}
	text, ok := value.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(text)
}

func argOptionalBool(args map[string]any, key string) (bool, bool, error) {
	value, ok := args[key]
	if !ok || value == nil {
		return false, false, nil
	}
	flagVal, ok := value.(bool)
	if !ok {
		return false, false, fmt.Errorf("参数 %s 必须是布尔值", key)
	}
	return flagVal, true, nil
}

func argOptionalInt(args map[string]any, key string) (int, bool, error) {
	value, ok := args[key]
	if !ok || value == nil {
		return 0, false, nil
	}
	num, ok := value.(float64)
	if !ok || math.Trunc(num) != num {
		return 0, false, fmt.Errorf("参数 %s 必须是整数", key)
	}
	return int(num), true, nil
}

func argOptionalFloat(args map[string]any, key string) (float64, bool, error) {
	value, ok := args[key]
	if !ok || value == nil {
		return 0, false, nil
	}
	num, ok := value.(float64)
	if !ok {
		return 0, false, fmt.Errorf("参数 %s 必须是数字", key)
	}
	return num, true, nil
}

func argStringSlice(args map[string]any, key string) ([]string, error) {
	value, ok := args[key]
	if !ok || value == nil {
		return nil, nil
	}
	items, ok := value.([]any)
	if !ok {
		return nil, fmt.Errorf("参数 %s 必须是字符串数组", key)
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		text, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("参数 %s 必须仅包含字符串", key)
		}
		if trimmed := strings.TrimSpace(text); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out, nil
}

func argStringOrCSV(args map[string]any, key string) (string, error) {
	value, ok := args[key]
	if !ok || value == nil {
		return "", nil
	}
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed), nil
	case []any:
		parts := make([]string, 0, len(typed))
		for _, item := range typed {
			text, ok := item.(string)
			if !ok {
				return "", fmt.Errorf("参数 %s 必须是字符串或字符串数组", key)
			}
			parts = append(parts, strings.TrimSpace(text))
		}
		return strings.Join(parts, ","), nil
	default:
		return "", fmt.Errorf("参数 %s 必须是字符串或字符串数组", key)
	}
}
