package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yuantongkang/modao-d2c/internal/modao"
)

func testDesignServer(t *testing.T) *designServer {
	t.Helper()
	config := modao.DefaultConfig()
	config.Paths.Session = filepath.Join(t.TempDir(), "session.json")
	return &designServer{
		config: config, shares: map[string]bool{"https://modao.cc/design/share/example": true},
		token: "test-only", busy: make(chan struct{}, 1),
	}
}

func TestServerAccessAndIsolation(t *testing.T) {
	server := testDesignServer(t)
	for _, test := range []struct {
		path, body string
		status     int
	}{
		{"/v1/shutdown", `{}`, 404},
		{"/v1/boards", `null`, 400},
		{"/v1/boards", `{} {}`, 400},
		{"/v1/boards", `{"url":"https://modao.cc/design/share/example/other"}`, 403},
		{"/v1/boards", `{"url":"https://modao.cc/design/share/other"}`, 403},
		{"/v1/boards", `{"url":"https://modao.cc@example.org/design/share/example"}`, 403},
		{"/v1/boards", `{"filter":"` + strings.Repeat("a", 1<<20) + `"}`, 400},
		{"/v1/capture", `{"packDir":"C:/other"}`, 400},
		{"/v1/capture", `{"targets":[{"name":"test","id":"../test"}]}`, 400},
		{"/v1/slice", `{"boardId":"1:2","format":"../../file"}`, 400},
		{"/v1/slice", `{"boardId":"1:2","format":"svg","goOnly":true}`, 401},
		{"/v1/capture", `{"boardId":"1:2","skipScreens":true,"goOnly":true}`, 400},
		{"/v1/slice", `{"boardId":"1:2","goOnly":true}`, 401},
		{"/v1/inspect", `{"boardId":"1:2","outDir":"../other"}`, 400},
		{"/v1/inspect", `{"boardId":"1:2"}`, 401},
	} {
		req := httptest.NewRequest(http.MethodPost, test.path, strings.NewReader(test.body))
		req.Header.Set("Authorization", "Bearer "+server.token)
		response := httptest.NewRecorder()
		server.ServeHTTP(response, req)
		if response.Code != test.status {
			t.Fatalf("%s 预期 %d，实际 %d", test.path, test.status, response.Code)
		}
	}
	server.busy <- struct{}{}
	req := httptest.NewRequest(http.MethodPost, "/v1/boards", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer "+server.token)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, req)
	if response.Code != http.StatusTooManyRequests {
		t.Fatalf("忙时状态码错误：%d", response.Code)
	}
	for _, path := range []string{"/v1/health", "/v1/boards"} {
		response := httptest.NewRecorder()
		server.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("%s 允许了未配对请求", path)
		}
	}
}

func TestRemoteHealthThroughCLI(t *testing.T) {
	server := testDesignServer(t)
	dir := t.TempDir()
	cert, token, err := loadServerIdentity(dir, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	server.token = token
	endpoint := httptest.NewUnstartedServer(server)
	endpoint.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	endpoint.StartTLS()
	defer endpoint.Close()
	app := newApp()
	var output, stderr bytes.Buffer
	app.Stdout, app.Stderr = &output, &stderr
	if code := app.Run([]string{"remote", "health", "--server", endpoint.URL, "--profile", filepath.Join(dir, "client.json")}); code != 0 {
		t.Fatalf("配对检查失败：%d %s", code, stderr.String())
	}
	if !strings.Contains(output.String(), `"sessionReady":false`) || strings.Contains(output.String(), token) {
		t.Fatal("未正确区分服务状态和墨刀登录状态")
	}
}

func TestServerArchivePaths(t *testing.T) {
	dir := t.TempDir()
	metadata, err := json.Marshal(map[string]any{"entries": []any{map[string]string{"path": filepath.Join(dir, "files", "raw.txt")}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "result.json"), metadata, 0o600); err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	if err := sendResultArchive(context.Background(), recorder, dir); err != nil {
		t.Fatal(err)
	}
	entries := readZIPEntries(t, recorder.Body.Bytes())
	if strings.TrimSpace(string(entries["result.json"])) != `{"entries":[{"path":"files/raw.txt"}]}` {
		t.Fatal("归档内任务路径没有转换为相对路径")
	}
}
