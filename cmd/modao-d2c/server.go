package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/cli"
	"github.com/yuantongkang/modao-d2c/internal/modao"
	"github.com/yuantongkang/modao-d2c/internal/version"
)

const taskTimeout = 10 * time.Minute

type designServer struct {
	config     modao.Config
	configPath string
	shares     map[string]bool
	token      string
	busy       chan struct{}
}

func runServer(ctx context.Context, app *cli.App, args []string) error {
	set := cli.NewFlagSet("modao-d2c server", app.Stderr)
	bind := set.String("bind", "127.0.0.1:8787", "服务端具体 IP 和端口，例如 192.168.1.20:8787")
	configPath := set.String("config", modao.DefaultConfigPath(), "服务端墨刀配置路径")
	state := set.String("state-dir", "", "配对凭证的独立目录，默认位于工具主目录的 server 子目录")
	var shares expandPathFlag
	set.Var(&shares, "url", "允许访问的墨刀分享链接，可重复；缺省使用配置中的分享稿")
	if err := set.Parse(args); err != nil {
		return err
	}
	if err := cli.RejectArgs(set); err != nil {
		return err
	}
	config, err := loadConfig(*configPath)
	if err != nil {
		return err
	}
	if len(shares) == 0 {
		shares = append(shares, choose(config.Browser.ShareURL, os.Getenv("MODAO_SHARE_URL")))
	}
	handler := &designServer{config: config, configPath: *configPath, shares: make(map[string]bool), busy: make(chan struct{}, 1)}
	for _, raw := range shares {
		share, err := canonicalShare(raw)
		if err != nil {
			return cli.Exit(2, "请用 --url 指定允许访问的墨刀分享稿：%w", err)
		}
		handler.shares[share] = true
	}
	host, _, err := net.SplitHostPort(*bind)
	if err != nil {
		return cli.Exit(2, "监听地址无效：%w", err)
	}
	if _, err := identityIP(host); err != nil {
		return cli.Exit(2, "%w", err)
	}
	listener, err := net.Listen("tcp", *bind)
	if err != nil {
		return fmt.Errorf("监听失败：%w", err)
	}
	defer listener.Close()
	dir := choose(*state, filepath.Join(config.Paths.Home, "server"))
	identity, token, err := loadServerIdentity(dir, host)
	if err != nil {
		return err
	}
	handler.token = token
	server := &http.Server{
		Handler: handler, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: taskTimeout + time.Minute, IdleTimeout: time.Minute, MaxHeaderBytes: 32 << 10,
		BaseContext: func(net.Listener) context.Context { return ctx },
		TLSConfig:   &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{identity}},
	}
	fmt.Fprintf(app.Stderr, "墨刀服务监听 https://%s，已登记 %d 份分享稿，客户端凭证位于 %s\n", listener.Addr(), len(handler.shares), filepath.Join(dir, "client.json"))
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()
	err = server.ServeTLS(listener, "", "")
	if errors.Is(err, http.ErrServerClosed) {
		handler.busy <- struct{}{}
		return nil
	}
	return err
}

func canonicalShare(raw string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || (parsed.Host != "modao.cc" && parsed.Host != "ps.modao.cc") {
		return "", errors.New("链接必须来自墨刀 HTTPS 站点")
	}
	id, err := modao.ExtractShareID(parsed.String())
	if err != nil || strings.TrimSuffix(parsed.Path, "/") != "/design/share/"+id {
		return "", errors.New("分享稿路径无效")
	}
	return "https://" + parsed.Host + "/design/share/" + id, nil
}

func (server *designServer) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if server.token == "" || subtle.ConstantTimeCompare([]byte(req.Header.Get("Authorization")), []byte("Bearer "+server.token)) != 1 {
		http.Error(w, "客户端配对凭证无效", http.StatusUnauthorized)
		return
	}
	if req.Method == http.MethodGet && req.URL.Path == "/v1/health" {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true, "version": version.Version, "busy": len(server.busy) != 0,
			"sessionReady": modao.InspectAuth(server.config).OK, "nativeAvailable": modao.NativeRendererAvailable(server.config),
			"goRenderer": modao.GoPNGRenderer,
			"goGPU":      modao.InspectGoGPU(),
			"shareCount": len(server.shares),
		})
		return
	}
	operation, ok := strings.CutPrefix(req.URL.Path, "/v1/")
	if !ok || req.Method != http.MethodPost || !remoteOperation(operation) {
		http.Error(w, "未知服务接口", http.StatusNotFound)
		return
	}
	var task *remoteTask
	decoder := json.NewDecoder(http.MaxBytesReader(w, req.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&task) != nil || task == nil || decoder.Decode(new(any)) != io.EOF {
		http.Error(w, "请求必须是单个 JSON 对象，最大 1 MiB，请检查参数", http.StatusBadRequest)
		return
	}
	if task.URL == "" && len(server.shares) == 1 {
		for share := range server.shares {
			task.URL = share
		}
	}
	share, err := canonicalShare(task.URL)
	if err != nil || !server.shares[share] {
		http.Error(w, "请指定已登记的分享稿", http.StatusForbidden)
		return
	}
	if task.BoardID == "" && len(task.Targets) == 0 {
		task.BoardID = extractURLNodeID(task.URL)
	}
	task.URL = share
	if err := task.validate(operation); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	select {
	case server.busy <- struct{}{}:
		defer func() { <-server.busy }()
	default:
		http.Error(w, "服务正在执行其他任务，请稍后重试", http.StatusTooManyRequests)
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), taskTimeout)
	defer cancel()
	root, err := os.MkdirTemp("", "modao-task-*")
	if err != nil {
		http.Error(w, "无法创建采稿目录", http.StatusInternalServerError)
		return
	}
	defer os.RemoveAll(root)
	var result bytes.Buffer
	worker := newApp()
	worker.Stdout, worker.Stderr = &result, io.Discard
	if err := server.execute(ctx, worker, operation, *task, root); err != nil {
		switch {
		case ctx.Err() != nil:
			http.Error(w, "采稿超时或请求取消", http.StatusGatewayTimeout)
		case errors.Is(err, modao.ErrFastAuthRequired) || !modao.InspectAuth(server.config).OK:
			http.Error(w, "请在服务端重新登录墨刀并检查分享权限", http.StatusUnauthorized)
		case errors.Is(err, modao.ErrGoRenderUnsupported):
			http.Error(w, "纯 Go 渲染暂不支持该图层，请检查节点类型、混合模式与资源", http.StatusUnprocessableEntity)
		default:
			http.Error(w, "墨刀任务失败，请检查节点、版本、分享权限和服务端渲染环境", http.StatusBadGateway)
		}
		return
	}
	if !archiveOperation(operation) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(result.Bytes())
		return
	}
	if err := os.WriteFile(filepath.Join(root, "result.json"), result.Bytes(), 0o600); err != nil {
		http.Error(w, "无法写入任务清单", http.StatusInternalServerError)
		return
	}
	if err := sendResultArchive(ctx, w, root); err != nil && w.Header().Get(resultArchiveHashHeader) == "" {
		http.Error(w, "生成结果压缩包失败，请检查任务大小", http.StatusInternalServerError)
	}
}
