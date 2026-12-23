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
	input := set.String("input", "", "本地 design-spec.json 路径")
	out := set.String("out", "", "新建输出目录，不覆盖已有目录")
	layer := set.String("layer-id", "", "仅生成指定图层及其子树")
	responsive := set.Bool("responsive", false, "根节点按容器宽度布局，使用设计稿的拉伸和定位约束")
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
	if *input == "" || *out == "" {
		return cli.Exit(2, "需要 --input 和 --out")
	}
	file, err := os.Open(*input)
	if err != nil {
		return err
	}
	defer file.Close()
	const limit = 64 << 20
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return err
	}
	if len(data) > limit {
		return fmt.Errorf("规范文件超过 64 MiB")
	}
	var spec modao.DesignSpec
	if err := json.Unmarshal(data, &spec); err != nil {
		return fmt.Errorf("解析设计规范失败：%w", err)
	}
	assets := map[string][]byte{}
	remaining := int64(limit)
	for id, path := range paths {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		b, err := io.ReadAll(io.LimitReader(f, remaining+1))
		f.Close()
		if err != nil {
			return err
		}
		remaining -= int64(len(b))
		if remaining < 0 {
			return fmt.Errorf("切图合计超过 64 MiB")
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(b))
		if err != nil || cfg.Width > 32768 || cfg.Height > 32768 || int64(cfg.Width)*int64(cfg.Height) > 24<<20 {
			return fmt.Errorf("图层 %s 的 PNG 无效或过大", id)
		}
		if _, err := png.Decode(bytes.NewReader(b)); err != nil {
			return fmt.Errorf("图层 %s 的 PNG 损坏：%w", id, err)
		}
		assets[id] = b
	}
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
	return writeEnvelope(app, "codegen", map[string]any{"outDir": dir, "entry": filepath.Join(dir, "index.html"), "nodes": bundle.Nodes, "tokens": bundle.Tokens, "warnings": bundle.Warnings})
}
