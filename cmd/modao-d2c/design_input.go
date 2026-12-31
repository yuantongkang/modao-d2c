package main

import (
	"context"
	"flag"
	"math"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"github.com/yuantongkang/modao-d2c/internal/cli"
	"github.com/yuantongkang/modao-d2c/internal/modao"
)

type designInput struct {
	source, schema string
	prototype      bool
	noCache, reuse bool
}

func validateWebFlags(set *flag.FlagSet, allowed ...string) error {
	var invalid string
	set.Visit(func(f *flag.Flag) {
		if !slices.Contains([]string{"url", "config", "timeout"}, f.Name) && !slices.Contains(allowed, f.Name) {
			invalid = f.Name
		}
	})
	if invalid != "" {
		return cli.Exit(2, "此网页链接不支持 --%s", invalid)
	}
	return nil
}

func registerDesignInput(set *flag.FlagSet) *designInput {
	input := new(designInput)
	set.StringVar(&input.source, "input", "", "Pixso .pix/.pixkw 文件或直链，或墨刀原型 .pak/.flpak 文件")
	set.StringVar(&input.schema, "schema", "", "裸 .pixkw 对应的二进制 schema 文件")
	return input
}

func (input *designInput) resolve(link string) bool {
	if input.source == "" && input.schema == "" {
		parsed, err := url.Parse(link)
		if err != nil || parsed.Scheme != "https" || parsed.Host != "modao.cc" {
			return false
		}
		for _, prefix := range []string{"/p2mkt_view/", "/com24/details/", "/flpak/w-pakget/"} {
			if strings.HasPrefix(parsed.Path, prefix) {
				input.source = link
				input.prototype = true
				return true
			}
		}
		return false
	}
	ext := strings.ToLower(filepath.Ext(input.source))
	input.prototype = ext == ".pak" || ext == ".flpak"
	return true
}

func (input designInput) validate(set *flag.FlagSet, link string, allowed ...string) error {
	if input.source == "" || link != "" && link != input.source {
		return cli.Exit(2, "请指定 --input 或 --url 其中一项")
	}
	if input.prototype && input.schema != "" {
		return cli.Exit(2, "原型不支持 --schema")
	}
	var invalid string
	set.Visit(func(item *flag.Flag) {
		if !slices.Contains([]string{"input", "schema", "config", "url", "timeout", "no-daemon", "no-cache"}, item.Name) && !slices.Contains(allowed, item.Name) {
			invalid = item.Name
		}
	})
	if invalid != "" {
		return cli.Exit(2, "此输入格式不支持 --%s", invalid)
	}
	return nil
}

func (input designInput) export(ctx context.Context, app *cli.App, config modao.Config, opts modao.SliceOptions) error {
	if opts.Board.ID == "" || opts.Out == "" || opts.Scale <= 0 || opts.Scale > 8 || math.IsNaN(opts.Scale) {
		return cli.Exit(2, "请提供 --board-id、--out 和有效倍率（大于 0 且不超过 8）")
	}
	if input.prototype {
		if opts.Format != "png" || opts.LayerID != "" {
			return cli.Exit(2, "原型只支持整张画布 PNG 导出")
		}
		project, err := modao.LoadPrototype(ctx, input.source)
		if err != nil {
			return err
		}
		result, err := project.ExportPNG(ctx, opts)
		if err != nil {
			return err
		}
		return writeEnvelope(app, "slice", struct {
			modao.SliceResult
			Warnings []string `json:"warnings"`
		}{result, []string{"原型静态预览，动态组件、交互状态和部分矢量效果可能缺失。"}})
	}
	if input.reuse {
		result, err := modao.ExportSnapshotPNG(ctx, config, input.source, input.schema, opts, input.noCache, app.Stderr)
		if err != nil {
			return err
		}
		return writeEnvelope(app, "slice", result)
	}
	var scope *modao.KiwiScope
	if !input.noCache {
		scope = &modao.KiwiScope{Roots: []string{choose(opts.LayerID, opts.Board.ID)}}
	}
	if opts.Format == "png" && !opts.GPUOnly && ctx.Err() == nil {
		// 让设备初始化和着色器准备与快照读取、解码重叠。
		go modao.InspectGoGPU()
	}
	doc, err := modao.LoadPixsoScope(ctx, config, input.source, input.schema, scope)
	if err != nil {
		return err
	}
	renderer := modao.SliceRenderer{Config: config, NoCache: input.noCache}
	result, err := renderer.ExportSlice(ctx, nil, &modao.ZeroBrowserDocResult{Doc: doc}, opts, true, app.Stderr)
	if err != nil {
		return err
	}
	return writeEnvelope(app, "slice", struct {
		modao.SliceResult
		Warnings []string `json:"warnings,omitempty"`
	}{result, doc.ImportWarnings})
}
