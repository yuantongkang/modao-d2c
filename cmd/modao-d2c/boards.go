package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/cli"
	"github.com/yuantongkang/modao-d2c/internal/modao"
)

type boardEnumerator interface {
	SelectPage(context.Context, string) error
	EnsureD2CPlus(context.Context) error
	ExpandTree(context.Context, ...string) error
	Boards(context.Context, string) ([]modao.Board, error)
}

type boardExpandPathFlag = expandPathFlag

func listBoardsOnPage(
	ctx context.Context,
	automation boardEnumerator,
	page string,
	expandPath []string,
	expandID string,
	filter string,
) ([]modao.Board, error) {
	page = strings.TrimSpace(page)
	expansionIDs := (modao.Target{
		ExpandPath: normalizeExpandPath(expandPath),
		ExpandID:   strings.TrimSpace(expandID),
	}).ExpansionIDs()
	if page != "" {
		if err := automation.SelectPage(ctx, page); err != nil {
			return nil, fmt.Errorf("选择页面 %q 失败：%w", page, err)
		}
	}
	if err := automation.EnsureD2CPlus(ctx); err != nil {
		return nil, err
	}
	if page != "" {
		if err := automation.SelectPage(ctx, page); err != nil {
			return nil, fmt.Errorf("D2C⁺ 模式就绪后无法复核页面 %q：%w", page, err)
		}
	}
	if len(expansionIDs) > 0 {
		if err := automation.ExpandTree(ctx, expansionIDs...); err != nil {
			return nil, fmt.Errorf("展开父图层 %q 失败：%w", strings.Join(expansionIDs, ","), err)
		}
	} else {
		if err := automation.ExpandTree(ctx); err != nil {
			return nil, err
		}
	}
	return automation.Boards(ctx, filter)
}

func boardsPayload(
	page string,
	expandPath []string,
	expandID string,
	filter string,
	boards []modao.Board,
) map[string]any {
	return map[string]any{
		"total": len(boards), "filter": filter,
		"page":       strings.TrimSpace(page),
		"expandPath": normalizeExpandPath(expandPath),
		"expandId":   strings.TrimSpace(expandID),
		"boards":     boards,
	}
}

func runBoards(ctx context.Context, app *cli.App, args []string) error {
	set := cli.NewFlagSet("modao-d2c boards", app.Stderr)
	configPath := set.String("config", "", "可选 YAML 配置路径；日常直接用 --url")
	shareURL := set.String("url", "", "墨刀分享链接；省略时使用默认配置或 MODAO_SHARE_URL")
	filter := set.String("filter", "", "名称/id 子串过滤")
	page := set.String("page", "", "精确页面名称；指定后先选页并在 D2C 模式就绪后复核")
	expandID := set.String("expand-id", "", "单个精确父图层 node id；仅展开该节点")
	var expandPath boardExpandPathFlag
	set.Var(&expandPath, "expand-path", "按顺序展开的父图层 node id；可重复，多级父节点逐项传入")
	tag := set.String("tag", "boards", "Chrome profile 标签")
	headed := set.Bool("headed", false, "显示 Chrome 窗口")
	timeout := set.Duration("timeout", 3*time.Minute, "启动与就绪超时")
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
	chosenURL := choose(*shareURL, os.Getenv("MODAO_SHARE_URL"))
	if err := applyShareURLOverride(&config, chosenURL); err != nil {
		return err
	}
	runCtx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	profileTag := strings.TrimSpace(*tag)
	if profileTag == "" {
		profileTag = "boards"
	}
	automation, err := modao.Open(runCtx, config, nil, modao.OpenOptions{Tag: profileTag, Headless: !*headed})
	if err != nil {
		return err
	}
	defer automation.Close()
	requestedPage := strings.TrimSpace(*page)
	requestedExpandPath := normalizeExpandPath(expandPath)
	requestedExpandID := strings.TrimSpace(*expandID)
	boards, err := listBoardsOnPage(
		runCtx,
		automation,
		requestedPage,
		requestedExpandPath,
		requestedExpandID,
		*filter,
	)
	if err != nil {
		return err
	}
	return writeEnvelope(
		app,
		"boards",
		boardsPayload(requestedPage, requestedExpandPath, requestedExpandID, *filter, boards),
	)
}
