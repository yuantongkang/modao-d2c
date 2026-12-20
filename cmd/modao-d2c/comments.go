package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/cli"
	"github.com/yuantongkang/modao-d2c/internal/modao"
	"github.com/yuantongkang/modao-d2c/internal/securefs"
)

func runComments(ctx context.Context, app *cli.App, args []string) error {
	set := cli.NewFlagSet("modao-d2c comments", app.Stderr)
	path := set.String("config", "", "YAML 配置路径，可用 paths.session 指定已授权的登录文件")
	link := set.String("url", "", "墨刀设计分享链接（读取整份文档）")
	out := set.String("out", "", "私有输出文件 .md 或 .json；省略时向标准输出写入 JSON")
	timeout := set.Duration("timeout", 45*time.Second, "读取超时")
	if err := set.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if err := cli.RejectArgs(set); err != nil {
		return err
	}
	ext := strings.ToLower(filepath.Ext(*out))
	if *timeout <= 0 || (*out != "" && ext != ".md" && ext != ".json") {
		return cli.Exit(2, "--timeout 必须为正，--out 须指定 .md 或 .json 文件")
	}
	config, err := loadConfig(*path)
	if err != nil {
		return err
	}
	if err := applyShareURLOverride(&config, choose(*link, os.Getenv("MODAO_SHARE_URL"))); err != nil {
		return err
	}
	if _, err := modao.ExtractShareID(config.Browser.ShareURL); err != nil {
		return cli.Exit(2, "--url：%w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	result, err := modao.FetchComments(ctx, config)
	if err != nil {
		return cli.Exit(3, "评论读取失败，数量未知：%w", err)
	}
	if *out == "" {
		return writeEnvelope(app, "comments", result)
	}
	var data []byte
	if ext == ".json" {
		data, err = json.MarshalIndent(result, "", "  ")
		if err != nil {
			return err
		}
	} else {
		data = []byte(result.Markdown())
	}
	if err := securefs.WriteFileAtomic(*out, data, 0600); err != nil {
		return err
	}
	return writeEnvelope(app, "comments", map[string]any{"total": len(result.Comments), "rootCount": result.RootCount, "out": *out})
}
