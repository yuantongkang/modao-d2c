package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yuantongkang/modao-d2c/internal/modao"
)

func TestEditorLinks(t *testing.T) {
	link := "https://pixso.cn/app/design/a_B-1?page-id=12%3A3&item-id=45%3A6"
	target, err := parsePixso(link, "")
	if err != nil || target != (pixsoTarget{"a_B-1", "12:3", "45:6"}) {
		t.Fatalf("%+v %v", target, err)
	}
	for _, bad := range []string{link + "&item-id=1:1", link + "&page-id=12:3", strings.Replace(link, "https:", "http:", 1), strings.Replace(link, "pixso.cn", "pixso.cn.invalid", 1), strings.Replace(link, "pixso.cn", "other@pixso.cn", 1), link + "x"} {
		if _, err := parsePixso(bad, ""); err == nil {
			t.Errorf("接受了无效链接 %s", bad)
		}
	}
	if _, err := parsePixso(link, "45:7"); err == nil {
		t.Fatal("接受了冲突节点")
	}
	if !modao.IsProtoEditor("https://modao.cc/proto/design/abc?mt=other") {
		t.Fatal("编辑项目链接没有被识别")
	}
	for _, bad := range []string{"https://modao.cc/proto/design/", "https://bad.modao.cc/proto/design/abc", "https://modao.cc/proto/design/a/b", "https://name@modao.cc/proto/design/id", "http://modao.cc/proto/design/id"} {
		if modao.IsProtoEditor(bad) {
			t.Error(bad)
		}
	}
}

func TestWebDesignRejectsUnsupportedOptions(t *testing.T) {
	t.Setenv("PIXSO_TOKEN", "")
	app := newApp()
	app.Stderr = io.Discard
	const pix = "https://pixso.cn/app/design/abc?item-id=1:2"
	const proto = "https://modao.cc/proto/design/abc?mt=def"
	for _, args := range [][]string{{"boards", "--url", pix, "--find", "3:4"}, {"slice", "--url", pix, "--out", "x.png", "--scale", "3"}, {"inspect", "--url", pix, "--offline"}, {"boards", "--url", proto, "--offline"}, {"boards", "--url", proto, "--browser", "--all-pages"}, {"inspect", "--url", proto, "--code"}, {"slice", "--url", proto, "--format", "svg"}, {"slice", "--url", proto, "--go-only", "--browser", "--board-id", "c1", "--out", "x.png"}, {"slice", "--url", pix, "--out", "preview.png"}} {
		if got := app.Run(args); got != 2 {
			t.Errorf("%v 退出码 %d", args, got)
		}
	}
}

type pixsoTransport func(*http.Request) (*http.Response, error)

func (f pixsoTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPixsoCLIWithMCP(t *testing.T) {
	t.Setenv("PIXSO_TOKEN", "test-only")
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewNRGBA(image.Rect(0, 0, 3, 4))); err != nil {
		t.Fatal(err)
	}
	orig := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = orig })
	var calls int
	http.DefaultTransport = pixsoTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.String() != "https://pixso.cn/mcp" || req.Header.Get("token") != "test-only" || req.Header.Get("Cookie") != "" {
			t.Fatal("请求来源或授权错误")
		}
		var msg struct {
			Method string
			Params struct {
				Name      string
				Arguments map[string]any
			}
		}
		if err := json.NewDecoder(req.Body).Decode(&msg); err != nil {
			t.Fatal(err)
		}
		h := http.Header{}
		body := ""
		switch msg.Method {
		case "initialize":
			h.Set("Mcp-Session-Id", "sample")
			body = `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26"}}`
		case "notifications/initialized":
		case "tools/call":
			args := msg.Params.Arguments
			if req.Header.Get("Mcp-Session-Id") != "sample" || args["file_key"] != "abc" {
				t.Fatal("未绑定会话和文件")
			}
			key := "guid"
			if msg.Params.Name == "get_metadata" {
				key = "nodeId"
			}
			if args[key] != "1:2" {
				t.Fatal(args)
			}
			content := `{"type":"text","text":"节点数据"}`
			if msg.Params.Name == "get_screenshot" {
				content = fmt.Sprintf(`{"type":"image","mimeType":"image/png","data":"%s"}`, base64.StdEncoding.EncodeToString(data.Bytes()))
			}
			h.Set("Content-Type", "text/event-stream")
			body = "data: {\"method\":\"notifications/progress\"}\n\ndata: " + `{"id":2,"result":{"content":[` + content + `]}}` + "\n\n"
		default:
			t.Fatal(msg.Method)
		}
		return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	out := t.TempDir()
	file := filepath.Join(out, "preview.png")
	for _, args := range [][]string{{"boards"}, {"inspect", "--out", out}, {"slice", "--out", file}} {
		app := newApp()
		var b bytes.Buffer
		app.Stdout = &b
		if code := app.Run(append(args, "--url", "https://pixso.cn/app/design/abc?item-id=1%3A2")); code != 0 || !json.Valid(b.Bytes()) || strings.Contains(b.String(), "test-only") {
			t.Fatalf("%v 返回 %d", args, code)
		}
	}
	if calls != 9 {
		t.Fatal(calls)
	}
	if raw, err := os.ReadFile(file); err != nil || !bytes.Equal(raw, data.Bytes()) {
		t.Fatal("PNG 输出错误")
	}
	if raw, err := os.ReadFile(filepath.Join(out, "pixso.json")); err != nil || !json.Valid(raw) {
		t.Fatal("节点输出错误")
	}
}

func TestPixsoRPCRejectsMismatches(t *testing.T) {
	for _, body := range []string{`{"id":3,"result":{}}`, `{"id":2,"error":{"code":403,"message":"private"}}`, `{"id":2,"result":null}`, `<html>`} {
		var result pixsoResponse
		if err := readPixsoRPC(strings.NewReader(body), false, 2, &result); err == nil || strings.Contains(err.Error(), "private") {
			t.Fatal(err)
		}
	}
}
