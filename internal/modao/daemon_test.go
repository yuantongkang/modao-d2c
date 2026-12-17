package modao

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestNormalizeDaemonBaseURLStripsItemAndNodeIDs(t *testing.T) {
	got := NormalizeDaemonBaseURL("https://modao.cc/design/share/ExampleShareId123456?page-id=0:1&item-id=2143:147&node-id=99:1#frag")
	want := "https://modao.cc/design/share/ExampleShareId123456?page-id=0%3A1"
	if got != want {
		t.Fatalf("NormalizeDaemonBaseURL mismatch:\n got=%s\nwant=%s", got, want)
	}
}

func TestDaemonHealthAuthAndShutdown(t *testing.T) {
	cfg := makeTestConfig(t)
	daemon, err := NewDaemon(cfg, DaemonOptions{
		Bind: "127.0.0.1:0", Idle: 5 * time.Minute, MaxTabs: 3, Token: "0123456789abcdef0123456789abcdef",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer daemon.Close()

	srv := httptest.NewServer(daemon.Handler())
	defer srv.Close()

	// Health endpoint works with DaemonClient
	client := &DaemonClient{BaseURL: srv.URL, Token: "0123456789abcdef0123456789abcdef", Client: srv.Client()}
	health, err := client.Health(context.Background())
	if err != nil {
		t.Fatalf("Health failed: %v", err)
	}
	if !health.OK || health.Service != "modao-d2c-daemon" || health.MaxTabs != 3 || health.GoRenderer != GoPNGRenderer {
		t.Fatalf("unexpected health response: %+v", health)
	}
	t.Setenv("MODAO_DAEMON_URL", srv.URL)
	if discovered := DiscoverDaemon(context.Background(), cfg); discovered == nil || !discovered.CurrentKiwiDSL {
		t.Fatal("当前守护进程未声明兼容的 Kiwi DSL 版本")
	}

	// Missing or invalid token on protected endpoint returns 401
	badClient := &DaemonClient{BaseURL: srv.URL, Token: "wrong-token", Client: srv.Client()}
	if _, err := badClient.Boards(context.Background(), DaemonBoardsRequest{ShareURL: cfg.Browser.ShareURL}); err == nil {
		t.Fatalf("expected 401 for wrong bearer token")
	}

	// Direct HTTP check confirms 401 status code
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/shutdown", nil)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected HTTP 401 without token, got %d", resp.StatusCode)
	}

	// Authorized shutdown succeeds
	if err := client.Shutdown(context.Background()); err != nil {
		t.Fatalf("authorized shutdown failed: %v", err)
	}
}

func TestDiscoverLegacyDaemonForManagement(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeServiceJSON(w, http.StatusOK, map[string]any{"ok": true, "goRenderer": GoPNGRenderer})
	}))
	defer srv.Close()
	t.Setenv("MODAO_DAEMON_URL", srv.URL)
	client := DiscoverDaemon(context.Background(), makeTestConfig(t))
	if client == nil || client.CurrentKiwiDSL {
		t.Fatal("旧守护进程应可管理，同时跳过旧版 DSL 采集")
	}
}
