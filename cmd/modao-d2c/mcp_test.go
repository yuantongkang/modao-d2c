package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yuantongkang/modao-d2c/internal/mcp"
	"github.com/yuantongkang/modao-d2c/internal/modao"
)

func TestMCPFlagValidation(t *testing.T) {
	t.Setenv("MODAO_MCP_TOKEN", "")
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"invalid transport", []string{"mcp", "--transport", "ws"}, "仅支持 stdio 或 http"},
		{"http flags in stdio", []string{"mcp", "--transport", "stdio", "--bind", "127.0.0.1:9000"}, "仅支持 --transport http"},
		{"non-loopback requires token", []string{"mcp", "--transport", "http", "--bind", "0.0.0.0:8788"}, "MODAO_MCP_TOKEN"},
		{"invalid path", []string{"mcp", "--transport", "http", "--path", "mcp"}, "必须以 / 开头"},
		{"invalid bind", []string{"mcp", "--transport", "http", "--bind", "bad-addr"}, "--bind 地址无效"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := newApp()
			var stdout, stderr bytes.Buffer
			app.Stdout, app.Stderr = &stdout, &stderr
			code := app.Run(tc.args)
			if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), tc.want) {
				t.Fatalf("参数 %v 预期退出码 2 且包含 %q，实际 code=%d stderr=%q", tc.args, tc.want, code, stderr.String())
			}
		})
	}
}

func TestMCPCaptureRejectsConflictingTargets(t *testing.T) {
	r := &mcpRuntime{defaultOutDir: t.TempDir()}
	_, err := r.handleCapture(t.Context(), map[string]any{"boardId": "1:2", "manifest": "unused.yaml", "dryRun": true})
	if err == nil || !strings.Contains(err.Error(), "互斥") {
		t.Fatalf("不应静默忽略 boardId：%v", err)
	}
}

func TestMCPStdioToolsListStatusAndCaptureDryRun(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("MODAO_D2C_HOME", "")
	t.Setenv("MODAO_D2C_CONFIG", "")
	t.Setenv("MODAO_SHARE_URL", "")
	t.Setenv("MODAO_GO_GPU", "0")

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"modao_status","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"modao_capture","arguments":{"url":"https://modao.cc/design/share/example","boardId":"1:2","name":"首页","dryRun":true}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"modao_capture","arguments":{"url":"https://modao.cc/design/share/example","targets":[{"name":"首页","id":"1:2"},{"name":"详情","id":"1:4","size":"1440x900"}],"dryRun":true}}}`,
	}, "\n") + "\n"

	app := newApp()
	var stdout, stderr bytes.Buffer
	app.Stdin = strings.NewReader(input)
	app.Stdout = &stdout
	app.Stderr = &stderr

	if code := app.Run([]string{"mcp", "--transport", "stdio"}); code != 0 {
		t.Fatalf("modao-d2c mcp stdio 失败：code=%d stderr=%s", code, stderr.String())
	}

	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 5 {
		t.Fatalf("预期 5 条 JSON-RPC 响应，实际 %d 条：\n%s", len(lines), stdout.String())
	}

	var listResp struct {
		Result struct {
			Tools []struct {
				Name        string         `json:"name"`
				InputSchema map[string]any `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &listResp); err != nil {
		t.Fatal(err)
	}
	wantTools := []string{
		"modao_status", "modao_check", "modao_boards", "modao_inspect",
		"modao_capture", "modao_slice", "modao_assets", "modao_svg",
		"modao_history", "modao_diff", "modao_capabilities", "modao_tokens",
		"modao_codegen",
	}
	if len(listResp.Result.Tools) != len(wantTools) {
		t.Fatalf("工具数量不符：got=%d want=%d", len(listResp.Result.Tools), len(wantTools))
	}
	for i, want := range wantTools {
		if listResp.Result.Tools[i].Name != want {
			t.Fatalf("第 %d 个工具预期 %s，实际 %s", i, want, listResp.Result.Tools[i].Name)
		}
	}
	if req, _ := listResp.Result.Tools[2].InputSchema["required"].([]any); len(req) != 1 || req[0] != "url" {
		t.Fatalf("未设置默认链接时 modao_boards 应声明 url 为必填参数：%v", listResp.Result.Tools[2].InputSchema)
	}

	if !strings.Contains(lines[2], `"goRenderer"`) || !strings.Contains(lines[2], modao.GoPNGRenderer) {
		t.Fatalf("modao_status 缺少纯 Go 渲染器信息：%s", lines[2])
	}
	if !strings.Contains(lines[3], `"goOnly":true`) || !strings.Contains(lines[3], `"1:2"`) {
		t.Fatalf("单板 capture dryRun 结果异常：%s", lines[3])
	}
	if !strings.Contains(lines[4], `"1:4"`) || !strings.Contains(lines[4], `"1440x900"`) {
		t.Fatalf("内联 targets capture dryRun 结果异常：%s", lines[4])
	}
}

func TestMCPHTTPEndToEnd(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("MODAO_D2C_HOME", "")
	t.Setenv("MODAO_D2C_CONFIG", "")
	t.Setenv("MODAO_SHARE_URL", "")

	cfg, err := loadConfig("")
	if err != nil {
		t.Fatal(err)
	}
	runtime := &mcpRuntime{
		baseConfig: cfg,
		defaultURL: "https://modao.cc/design/share/example",
	}
	app := newApp()
	app.Stdout, app.Stderr = io.Discard, io.Discard
	server := runtime.buildServer(app)
	ts := httptest.NewServer(server.HTTPHandler(mcp.HTTPConfig{
		Path:        "/mcp",
		BearerToken: "test-token",
	}))
	defer ts.Close()

	post := func(body string, sessionID string) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/mcp", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer test-token")
		if sessionID != "" {
			req.Header.Set(mcp.HeaderSessionID, sessionID)
			req.Header.Set(mcp.HeaderProtocolVersion, "2025-11-25")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	initResp := post(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`, "")
	sessionID := initResp.Header.Get(mcp.HeaderSessionID)
	initResp.Body.Close()
	if initResp.StatusCode != http.StatusOK || sessionID == "" {
		t.Fatalf("HTTP initialize 失败：status=%d sid=%q", initResp.StatusCode, sessionID)
	}

	callResp := post(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"modao_capture","arguments":{"boardId":"1:2","dryRun":true}}}`, sessionID)
	body, _ := io.ReadAll(callResp.Body)
	callResp.Body.Close()
	if callResp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"1:2"`) {
		t.Fatalf("HTTP 工具调用失败：status=%d body=%s", callResp.StatusCode, body)
	}
}

func TestTrimInspectResultAndAttachPNG(t *testing.T) {
	huge := strings.Repeat("a", maxInlineInspectBytes+1024)
	res := map[string]any{
		"outDir": "/tmp/spec",
		"spec":   map[string]any{"board": map[string]any{"id": "1:2"}, "tree": map[string]any{"blob": huge}},
	}
	trimInspectResult(res, false, false)
	if res["treeOmitted"] != true {
		t.Fatal("超大 spec 应自动省略 tree")
	}
	if _, exists := res["spec"].(map[string]any)["tree"]; exists {
		t.Fatal("spec.tree 应已删除")
	}

	kept := map[string]any{
		"outDir": "/tmp/spec",
		"spec":   map[string]any{"tree": map[string]any{"blob": huge}},
	}
	trimInspectResult(kept, true, true)
	if _, exists := kept["spec"].(map[string]any)["tree"]; !exists {
		t.Fatal("显式 includeTree=true 时应保留 spec.tree")
	}

	pngPath := filepath.Join(t.TempDir(), "icon.png")
	if err := os.WriteFile(pngPath, []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a}, 0o644); err != nil {
		t.Fatal(err)
	}
	attached, err := attachPNGContent(map[string]any{"out": pngPath}, pngPath)
	if err != nil {
		t.Fatal(err)
	}
	toolRes, ok := attached.(mcp.ToolResult)
	if !ok || len(toolRes.Content) != 2 || toolRes.Content[1].Type != "image" || toolRes.Content[1].MIMEType != "image/png" {
		t.Fatalf("未正确附加内联 PNG 内容：%+v", attached)
	}
}
