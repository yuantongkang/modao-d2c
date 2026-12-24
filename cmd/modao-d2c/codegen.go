package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/yuantongkang/modao-d2c/internal/cli"
	"github.com/yuantongkang/modao-d2c/internal/modao"
)

func runCodegen(ctx context.Context, app *cli.App, args []string) error {
	set := cli.NewFlagSet("modao-d2c codegen", app.Stderr)
	input := set.String("input", "", "本地 design-spec.json / dsl.json / Figma REST JSON 路径、'-'（stdin）或 Figma 链接")
	out := set.String("out", "", "新建输出目录（或 --zip 时的 .zip 文件路径）；与 --json/--stdout 二选一")
	layer := set.String("layer-id", "", "仅生成指定图层及其子树")
	target := set.String("target", "", "目标代码格式："+strings.Join(modao.CodegenTargets, " | "))
	responsive := set.Bool("responsive", false, "根节点按容器宽度布局，使用设计稿的拉伸和定位约束")
	jsonOut := set.Bool("json", false, "输出完整结构化 JSON（含 code/files/tokens/palette/diagnostics）到 stdout")
	stdoutOnly := set.Bool("stdout", false, "仅输出生成代码到 stdout，诊断信息输出到 stderr")
	projectFmt := set.String("project", "", "导出完整可运行 Starter 工程模板："+strings.Join(modao.ProjectFormats, " | "))
	zipOut := set.Bool("zip", false, "配合 --project 将工程打包为 .zip 文件输出到 --out")
	twV3 := set.Bool("tailwind-v3", false, "使用 Tailwind v3 语法（默认 v4）")
	twPrefix := set.String("tailwind-prefix", "", "Tailwind 自定义前缀（v3 如 tw-，v4 如 tw）")
	twSpacing := set.String("tailwind-spacing", "", "Tailwind v4 自定义 --spacing（如 0.5rem 或 8px）")
	roundValues := set.Bool("round-values", false, "Tailwind 尺寸/圆角吸附到最近标准档位")
	roundColors := set.Bool("round-colors", false, "Tailwind 颜色吸附到最近调色板颜色")
	embedImages := set.Bool("embed-images", false, "将 --asset PNG 内联为 Base64 data URI")
	embedVectors := set.Bool("embed-vectors", false, "将矢量路径内联为 SVG")
	showNames := set.Bool("show-layer-names", false, "在生成的元素上保留 data-layer 图层名称")
	useVars := set.Bool("use-color-variables", false, "优先使用颜色变量 var(--name, fallback)")
	flutterMode := set.String("flutter-mode", "snippet", "Flutter 生成模式：snippet | stateless | fullApp")
	swiftMode := set.String("swiftui-mode", "snippet", "SwiftUI 生成模式：snippet | struct | preview")
	composeMode := set.String("compose-mode", "snippet", "Compose 生成模式：snippet | composable | screen")
	paths := map[string]string{}
	set.Func("asset", "指定图层切图，格式为 图层ID=文件.png，可重复", func(v string) error {
		id, path, ok := strings.Cut(v, "=")
		if !ok || id == "" || path == "" || paths[id] != "" {
			return fmt.Errorf("请使用唯一图层ID=文件.png")
		}
		paths[id] = path
		return nil
	})
	if err := set.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if err := cli.RejectArgs(set); err != nil {
		return err
	}
	if strings.TrimSpace(*input) == "" {
		return cli.Exit(2, "需要 --input")
	}
	if !*jsonOut && !*stdoutOnly && strings.TrimSpace(*out) == "" {
		return cli.Exit(2, "需要 --out（或指定 --json / --stdout）")
	}
	if *zipOut && strings.TrimSpace(*out) == "" {
		return cli.Exit(2, "使用 --zip 时必须指定 --out 输出路径")
	}

	data, err := readCodegenInputBytes(ctx, app, strings.TrimSpace(*input))
	if err != nil {
		return err
	}
	assets, err := loadCodegenAssets(paths)
	if err != nil {
		return err
	}

	// Legacy bundle mode: when no new multi-target/project/stdout/json flags are set
	// and input is a standard Modao design-spec.json, preserve exact v0.21/v0.22 output.
	useMultiTarget := strings.TrimSpace(*target) != "" || strings.TrimSpace(*projectFmt) != "" ||
		*zipOut || *jsonOut || *stdoutOnly || *twV3 || *twPrefix != "" || *twSpacing != "" ||
		*roundValues || *roundColors || *embedImages || *embedVectors || *showNames || *useVars ||
		*flutterMode != "snippet" || *swiftMode != "snippet" || *composeMode != "snippet"

	if !useMultiTarget {
		var spec modao.DesignSpec
		if json.Unmarshal(data, &spec) == nil && spec.SchemaVersion == 1 && spec.Tree != nil {
			bundle, err := modao.GenerateWebCode(ctx, &spec, strings.TrimSpace(*layer), assets, *responsive)
			if err != nil {
				return err
			}
			dir := filepath.Clean(*out)
			if err := os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
				return err
			}
			if err := os.Mkdir(dir, 0700); err != nil {
				return fmt.Errorf("请指定可新建的输出目录：%w", err)
			}
			for name, content := range bundle.Files {
				if err := os.WriteFile(filepath.Join(dir, name), content, 0600); err != nil {
					return fmt.Errorf("输出不完整，写入 %s 失败：%w", name, err)
				}
			}
			return writeEnvelope(app, "codegen", map[string]any{
				"outDir": dir, "entry": filepath.Join(dir, "index.html"),
				"nodes": bundle.Nodes, "tokens": bundle.Tokens, "warnings": bundle.Warnings,
			})
		}
	}

	twV4 := !*twV3
	opts := modao.CodegenOptions{
		Target:              strings.TrimSpace(*target),
		LayerID:             strings.TrimSpace(*layer),
		Responsive:          *responsive,
		Assets:              assets,
		EmbedImages:         *embedImages,
		EmbedVectors:        *embedVectors,
		ShowLayerNames:      *showNames,
		UseColorVariables:   *useVars,
		TailwindV4:          &twV4,
		TailwindPrefix:      strings.TrimSpace(*twPrefix),
		TailwindSpacing:     strings.TrimSpace(*twSpacing),
		RoundTailwindValues: *roundValues,
		RoundTailwindColors: *roundColors,
		FlutterMode:         strings.TrimSpace(*flutterMode),
		SwiftUIMode:         strings.TrimSpace(*swiftMode),
		ComposeMode:         strings.TrimSpace(*composeMode),
		ProjectFormat:       strings.TrimSpace(*projectFmt),
	}
	if opts.ProjectFormat != "" && opts.Target == "" {
		opts.Target = defaultTargetForProject(opts.ProjectFormat)
	}
	if opts.ProjectFormat == "flutter" && opts.FlutterMode == "snippet" {
		opts.FlutterMode = "fullApp"
	}
	if opts.ProjectFormat == "swiftui" && opts.SwiftUIMode == "snippet" {
		opts.SwiftUIMode = "preview"
	}
	if opts.ProjectFormat == "compose" && opts.ComposeMode == "snippet" {
		opts.ComposeMode = "screen"
	}

	res, err := modao.ConvertDesign(ctx, data, opts)
	if err != nil {
		return err
	}

	if *jsonOut {
		return cli.WriteJSON(app.Stdout, res)
	}
	if *stdoutOnly {
		for _, w := range res.Diagnostics {
			fmt.Fprintln(app.Stderr, w)
		}
		_, err = fmt.Fprintln(app.Stdout, res.Code)
		return err
	}

	if opts.ProjectFormat != "" || *zipOut {
		projFiles, err := modao.BuildStarterProjectFiles(res, opts)
		if err != nil {
			return err
		}
		if *zipOut {
			zipBytes, err := modao.PackFilesToZIP(projFiles)
			if err != nil {
				return err
			}
			outPath := filepath.Clean(*out)
			if err := os.MkdirAll(filepath.Dir(outPath), 0700); err != nil {
				return err
			}
			if _, err := os.Lstat(outPath); !os.IsNotExist(err) {
				return fmt.Errorf("输出文件已存在：%s", outPath)
			}
			if err := os.WriteFile(outPath, zipBytes, 0600); err != nil {
				return err
			}
			return writeEnvelope(app, "codegen", map[string]any{
				"target": res.Target, "projectFormat": choose(opts.ProjectFormat, "auto"),
				"zip": outPath, "bytes": len(zipBytes), "files": len(projFiles),
				"nodes": res.Nodes, "diagnostics": res.Diagnostics,
			})
		}
		dir := filepath.Clean(*out)
		if err := writeFilesToNewDir(dir, projFiles); err != nil {
			return err
		}
		return writeEnvelope(app, "codegen", map[string]any{
			"target": res.Target, "projectFormat": opts.ProjectFormat,
			"outDir": dir, "files": len(projFiles),
			"nodes": res.Nodes, "diagnostics": res.Diagnostics,
		})
	}

	// Single-target output to directory
	outFiles := map[string][]byte{}
	entryName := defaultEntryFileName(res.Target)
	outFiles[entryName] = []byte(res.Code + "\n")
	for _, f := range res.Files {
		outFiles[f.Name] = []byte(f.Code + "\n")
	}
	if tokensBytes, err := json.MarshalIndent(res.Tokens, "", "  "); err == nil {
		outFiles["tokens.json"] = append(tokensBytes, '\n')
	}
	for name, b := range res.BinaryFiles {
		outFiles[name] = b
	}
	dir := filepath.Clean(*out)
	if err := writeFilesToNewDir(dir, outFiles); err != nil {
		return err
	}
	return writeEnvelope(app, "codegen", map[string]any{
		"target": res.Target, "outDir": dir, "entry": filepath.Join(dir, entryName),
		"nodes": res.Nodes, "tokens": len(res.Tokens.Colors) + len(res.Tokens.Spacing) + len(res.Tokens.Typography),
		"diagnostics": res.Diagnostics, "warnings": res.Diagnostics,
	})
}

func readCodegenInputBytes(ctx context.Context, app *cli.App, src string) ([]byte, error) {
	const limit = 64 << 20
	if modao.IsFigmaURL(src) {
		return modao.FetchFigmaDesign(ctx, src, os.Getenv("FIGMA_TOKEN"))
	}
	var reader io.Reader
	if src == "-" {
		reader = app.Stdin
	} else {
		f, err := os.Open(src)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		reader = f
	}
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, fmt.Errorf("输入文件超过 64 MiB")
	}
	return data, nil
}

func loadCodegenAssets(paths map[string]string) (map[string][]byte, error) {
	const limit = 64 << 20
	assets := map[string][]byte{}
	remaining := int64(limit)
	for id, path := range paths {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		b, err := io.ReadAll(io.LimitReader(f, remaining+1))
		f.Close()
		if err != nil {
			return nil, err
		}
		remaining -= int64(len(b))
		if remaining < 0 {
			return nil, fmt.Errorf("切图合计超过 64 MiB")
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(b))
		if err != nil || cfg.Width > 32768 || cfg.Height > 32768 || int64(cfg.Width)*int64(cfg.Height) > 24<<20 {
			return nil, fmt.Errorf("图层 %s 的 PNG 无效或过大", id)
		}
		if _, err := png.Decode(bytes.NewReader(b)); err != nil {
			return nil, fmt.Errorf("图层 %s 的 PNG 损坏：%w", id, err)
		}
		assets[id] = b
	}
	return assets, nil
}

func writeFilesToNewDir(dir string, files map[string][]byte) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return fmt.Errorf("请指定可新建的输出目录：%w", err)
	}
	for rel, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			return err
		}
		if err := os.WriteFile(full, content, 0600); err != nil {
			return fmt.Errorf("输出不完整，写入 %s 失败：%w", rel, err)
		}
	}
	return nil
}

func defaultEntryFileName(target string) string {
	switch target {
	case "html", "tailwind":
		return "index.html"
	case "react", "react-tailwind", "styled-components":
		return "Design.jsx"
	case "vue", "vue-tailwind":
		return "Design.vue"
	case "svelte":
		return "Design.svelte"
	case "twig":
		return "index.twig"
	case "flutter":
		return "main.dart"
	case "swiftui":
		return "ContentView.swift"
	case "compose":
		return "GeneratedScreen.kt"
	default:
		return "output.txt"
	}
}

func defaultTargetForProject(projectFmt string) string {
	switch projectFmt {
	case "html":
		return "html"
	case "twig":
		return "twig"
	case "vue-vite":
		return "vue-tailwind"
	case "svelte":
		return "svelte"
	case "styled-components":
		return "styled-components"
	case "flutter":
		return "flutter"
	case "swiftui":
		return "swiftui"
	case "compose":
		return "compose"
	default:
		return "react-tailwind"
	}
}
