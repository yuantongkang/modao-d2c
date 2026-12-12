package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/cli"
	"github.com/yuantongkang/modao-d2c/internal/modao"
)

type remoteTask struct {
	URL         string         `json:"url,omitempty"`
	BoardID     string         `json:"boardId,omitempty"`
	Page        string         `json:"page,omitempty"`
	Find        string         `json:"find,omitempty"`
	Filter      string         `json:"filter,omitempty"`
	AllPages    bool           `json:"allPages,omitempty"`
	Code        bool           `json:"code,omitempty"`
	Lang        string         `json:"lang,omitempty"`
	Size        string         `json:"size,omitempty"`
	SkipScreens bool           `json:"skipScreens,omitempty"`
	Targets     []modao.Target `json:"targets,omitempty"`
	LayerID     string         `json:"layerId,omitempty"`
	Scale       float64        `json:"scale,omitempty"`
	Format      string         `json:"format,omitempty"`
	GoOnly      bool           `json:"goOnly,omitempty"`
	SVG         bool           `json:"svg,omitempty"`
	Version     string         `json:"version,omitempty"`
	From        string         `json:"from,omitempty"`
	To          string         `json:"to,omitempty"`
}

func remoteOperation(name string) bool {
	switch name {
	case "check", "boards", "inspect", "capture", "slice", "assets", "svg", "history", "diff":
		return true
	}
	return false
}

func archiveOperation(name string) bool {
	return name != "health" && name != "check" && name != "boards"
}

func (task *remoteTask) validate(operation string) error {
	if task.GoOnly && (operation != "slice" && operation != "capture" || task.SkipScreens) {
		return errors.New("goOnly 仅支持切图和带截图的采稿")
	}
	if len(task.Targets) > 0 {
		if operation != "capture" || task.BoardID != "" || len(task.Targets) > 32 {
			return errors.New("批量采稿最多支持 32 个画板，不能同时指定 boardId")
		}
		manifest := modao.Manifest{Targets: task.Targets}
		if err := manifest.Validate(); err != nil {
			return err
		}
	} else if operation != "check" && operation != "boards" && operation != "history" && task.BoardID == "" {
		return errors.New("请指定画板 ID")
	}
	for _, id := range []string{task.BoardID, task.LayerID} {
		if id != "" && !urlNodeIDPattern.MatchString(id) {
			return errors.New("节点 ID 必须形如 1:2")
		}
	}
	if task.Lang == "" {
		task.Lang = "react"
	}
	if task.Lang != "react" && task.Lang != "html" && task.Lang != "vue" {
		return errors.New("代码语言仅支持 react、html 或 vue")
	}
	if task.Size == "" {
		task.Size = modao.AutoSize
	}
	if task.Size != modao.AutoSize {
		if err := checkRemoteSize(task.Size); err != nil {
			return err
		}
	}
	for _, target := range task.Targets {
		if !target.IsAutoSize() {
			if err := checkRemoteSize(target.Size); err != nil {
				return err
			}
		}
	}
	if operation == "slice" {
		if task.Format == "" {
			task.Format = "png"
		}
		if task.Scale == 0 {
			task.Scale = 1
		}
		if (task.Format != "png" && task.Format != "svg") || task.Scale < 0 || task.Scale > 4 {
			return errors.New("切图需使用 png 或 svg，倍率范围为大于 0 且不超过 4")
		}
	}
	return nil
}

func checkRemoteSize(size string) error {
	width, height, err := modao.ParseSize(size)
	if err != nil || width > 32768 || height > 32768 {
		return errors.New("请提供有效的画板尺寸，单边上限 32768 像素")
	}
	return nil
}

func (server *designServer) execute(ctx context.Context, app *cli.App, operation string, task remoteTask, root string) error {
	if _, err := modao.LoadAuth(server.config); err != nil {
		return modao.ErrFastAuthRequired
	}
	args := []string{"--url=" + task.URL, "--config=" + server.configPath}
	dest := filepath.Join(root, "files")
	board := modao.Target{Name: task.BoardID, ID: task.BoardID, Page: task.Page, Size: task.Size}
	if operation != "boards" && operation != "check" && task.BoardID != "" {
		args = append(args, "--board-id="+task.BoardID)
	}
	switch operation {
	case "capture":
		targets := task.Targets
		if len(targets) == 0 {
			targets = []modao.Target{board}
		}
		manifest := modao.Manifest{ShareURL: task.URL, Page: task.Page, Targets: targets}
		summary, err := modao.CapturePack(ctx, server.config, manifest, modao.PackOptions{
			PackDir: dest, Headless: true, ZeroBrowserD2C: true, Language: task.Lang,
			SkipScreens: task.SkipScreens, Tag: "server", GoOnly: true,
		})
		if err != nil {
			return err
		}
		return writeEnvelope(app, operation, summary)
	case "slice":
		out := filepath.Join(root, "slice."+task.Format)
		layer := choose(task.LayerID, task.BoardID)
		doc, err := modao.FetchDocumentZeroBrowser(ctx, server.config, nil, task.URL, modao.ZeroBrowserDocOptions{})
		if err != nil {
			return err
		}
		if task.Size == modao.AutoSize {
			location, err := modao.LocateNodeInKiwiDoc(doc.Doc, task.BoardID)
			if err != nil {
				return err
			}
			board.Size = fmt.Sprintf("%.0fx%.0f", location.Width, location.Height)
			if err := checkRemoteSize(board.Size); err != nil {
				return err
			}
		}
		renderer := modao.SliceRenderer{Config: server.config}
		result, err := renderer.ExportSlice(ctx, nil, doc, modao.SliceOptions{GoOnly: true, Board: board, LayerID: layer, Page: task.Page, Scale: task.Scale, Format: task.Format, Out: out}, false, nil)
		if err != nil {
			return err
		}
		return writeEnvelope(app, operation, result)
	case "boards":
		args = append(args, "--no-daemon", "--find="+task.Find, "--page="+task.Page, "--filter="+task.Filter, "--all-pages="+strconv.FormatBool(task.AllPages))
	case "inspect", "history":
		args = append(args, "--lang="+task.Lang, "--code="+strconv.FormatBool(task.Code), "--out="+dest)
		if operation == "inspect" {
			args = append(args, "--no-daemon", "--page="+task.Page)
			return inspectBoard(ctx, app, args, false)
		} else {
			args = append(args, "--version="+task.Version)
		}
	case "assets":
		args = append(args, "--svg="+strconv.FormatBool(task.SVG), "--out="+dest)
	case "svg":
		args = append(args, "--out="+dest)
	case "diff":
		args = append(args, "--from="+choose(task.From, "prev"), "--to="+choose(task.To, "current"), "--out="+dest)
	case "check":
	default:
		return errors.New("未允许的远程操作")
	}
	return app.Commands[operation].Run(ctx, args)
}

func runRemote(ctx context.Context, app *cli.App, args []string) error {
	const usage = "用法：modao-d2c remote health|check|boards|inspect|capture|slice|assets|svg|history|diff --server https://IP:8787 --profile client.json [--out 结果.zip]"
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprintln(app.Stderr, usage)
		return nil
	}
	operation := args[0]
	if operation != "health" && !remoteOperation(operation) {
		return cli.Exit(2, "%s", usage)
	}
	set := cli.NewFlagSet("modao-d2c remote "+operation, app.Stderr)
	endpoint := set.String("server", os.Getenv("MODAO_SERVER_URL"), "服务端 HTTPS 地址")
	profile := set.String("profile", os.Getenv("MODAO_SERVER_PROFILE"), "配对文件 client.json 的路径")
	var task remoteTask
	var out, manifestPath string
	if operation != "health" {
		set.StringVar(&task.URL, "url", "", "服务端登记的分享链接，仅登记一份时可省略")
	}
	if archiveOperation(operation) {
		set.StringVar(&out, "out", "", "本机新建的 ZIP 文件路径")
		set.StringVar(&task.BoardID, "board-id", "", "画板节点 ID")
	}
	if operation == "inspect" || operation == "history" || operation == "capture" {
		set.StringVar(&task.Lang, "lang", "react", "代码语言 react、vue 或 html")
	}
	if operation == "inspect" || operation == "history" {
		set.BoolVar(&task.Code, "code", false, "同时导出代码")
	}
	if operation == "capture" || operation == "slice" {
		set.BoolVar(&task.GoOnly, "go-only", false, "服务端使用纯 Go 渲染（默认）")
		set.StringVar(&task.Size, "size", "auto", "画板尺寸 WxH 或 auto")
	}
	if operation == "boards" || operation == "inspect" || operation == "capture" || operation == "slice" {
		set.StringVar(&task.Page, "page", "", "精确页面名")
	}
	switch operation {
	case "boards":
		set.StringVar(&task.Find, "find", "", "精确节点 ID，多个用英文逗号分隔")
		set.StringVar(&task.Filter, "filter", "", "按名称或 ID 过滤")
		set.BoolVar(&task.AllPages, "all-pages", false, "列出全部页面")
	case "capture":
		set.StringVar(&manifestPath, "manifest", "", "从本机清单读取分享稿、页面及目标列表")
		set.BoolVar(&task.SkipScreens, "skip-screens", false, "只采集代码和规范")
	case "slice":
		set.StringVar(&task.LayerID, "layer-id", "", "子图层节点 ID")
		set.StringVar(&task.Format, "format", "png", "png 或 svg")
		set.Float64Var(&task.Scale, "scale", 1, "导出倍率")
	case "assets":
		set.BoolVar(&task.SVG, "svg", false, "同时导出矢量图标")
	case "history":
		set.StringVar(&task.Version, "version", "", "要读取的历史版本，默认列出版本")
	case "diff":
		set.StringVar(&task.From, "from", "prev", "基准版本")
		set.StringVar(&task.To, "to", "current", "目标版本")
	}
	if err := set.Parse(args[1:]); err != nil {
		return err
	}
	if err := cli.RejectArgs(set); err != nil {
		return err
	}
	if manifestPath != "" {
		manifest, err := modao.LoadManifest(manifestPath)
		if err != nil {
			return err
		}
		task.URL = choose(task.URL, manifest.ShareURL)
		task.Page = choose(task.Page, manifest.Page)
		task.Targets = manifest.Targets
		for index := range task.Targets {
			target := &task.Targets[index]
			if target.ExpandID == "" {
				target.ExpandID = manifest.ExpandID
			}
			if len(target.ExpandPath) == 0 {
				target.ExpandPath = manifest.ExpandPath
			}
		}
		task.SkipScreens = task.SkipScreens || manifest.Options.SkipScreens
	}
	if operation == "slice" || operation == "capture" && !task.SkipScreens {
		task.GoOnly = true
	}
	if task.URL != "" {
		if task.BoardID == "" && len(task.Targets) == 0 {
			task.BoardID = extractURLNodeID(task.URL)
		}
		share, err := canonicalShare(task.URL)
		if err != nil {
			return err
		}
		task.URL = share
	}
	if archiveOperation(operation) {
		if strings.TrimSpace(out) == "" {
			return cli.Exit(2, "请指定 --out 结果.zip")
		}
		if _, err := os.Lstat(out); !os.IsNotExist(err) {
			return cli.Exit(2, "输出路径已存在或不可访问：%s", out)
		}
	}
	base, err := url.Parse(*endpoint)
	if err != nil || base.Scheme != "https" || base.Host == "" || base.User != nil || strings.Trim(base.Path, "/") != "" || base.RawQuery != "" || base.Fragment != "" {
		return cli.Exit(2, "请用 --server 指定 HTTPS 服务地址，例如 https://192.168.1.20:8787")
	}
	identity, token, err := loadClientIdentity(*profile)
	if err != nil {
		return err
	}
	client := &http.Client{
		Timeout: taskTimeout + time.Minute, Transport: &http.Transport{TLSClientConfig: identity},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()
	method := http.MethodPost
	var body io.Reader
	if operation == "health" {
		method = http.MethodGet
	} else {
		data, err := json.Marshal(task)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://"+base.Host+"/v1/"+operation, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("连接墨刀服务失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		message, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("服务端返回 HTTP %d：%s", resp.StatusCode, strings.TrimSpace(string(message)))
	}
	if !archiveOperation(operation) {
		_, err := io.Copy(app.Stdout, resp.Body)
		return err
	}
	digest, err := receiveResultArchive(ctx, resp, out)
	if err != nil {
		return err
	}
	return writeEnvelope(app, "remote", map[string]any{"operation": operation, "out": out, "sha256": digest, "bytes": resp.ContentLength})
}
