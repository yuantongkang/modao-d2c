package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/update"
)

func TestUpdateCommandFlagsCheckDismissAndDryRun(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("MODAO_D2C_HOME", "")
	t.Setenv("MODAO_D2C_CONFIG", "")
	t.Setenv("MODAO_MANAGED_BY_NPM", "1")

	npmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"dist-tags": map[string]string{"latest": "9.9.9"},
			"versions": map[string]any{
				"9.9.9": map[string]any{
					"dist": map[string]string{
						"tarball":   "https://registry.npmjs.org/@yuantongkang/modao-d2c/-/modao-d2c-9.9.9.tgz",
						"integrity": "sha512-ready",
					},
				},
			},
		})
	}))
	defer npmSrv.Close()

	// Invalid method fails with exit code 2
	app := newApp()
	var stdout, stderr bytes.Buffer
	app.Stdout, app.Stderr = &stdout, &stderr
	if code := app.Run([]string{"update", "--method", "invalid"}); code != 2 {
		t.Fatalf("无效 --method 应返回退出码 2，实际 %d", code)
	}

	// --check queries npm registry and writes version.json cache
	stdout.Reset()
	stderr.Reset()
	if code := app.Run([]string{"update", "--check", "--registry", npmSrv.URL}); code != 0 {
		t.Fatalf("update --check 失败：code=%d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"latestVersion": "9.9.9"`) || !strings.Contains(stdout.String(), `"method": "npm"`) {
		t.Fatalf("update --check 输出不符合预期：%s", stdout.String())
	}

	// --dry-run previews npm install command without running it
	stdout.Reset()
	stderr.Reset()
	if code := app.Run([]string{"update", "--dry-run", "--registry", npmSrv.URL}); code != 0 {
		t.Fatalf("update --dry-run 失败：code=%d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"dryRun": true`) || !strings.Contains(stdout.String(), "npm install -g @yuantongkang/modao-d2c@9.9.9") {
		t.Fatalf("update --dry-run 输出不符合预期：%s", stdout.String())
	}

	// --dismiss persists dismissedVersion in version.json
	stdout.Reset()
	stderr.Reset()
	if code := app.Run([]string{"update", "--dismiss"}); code != 0 {
		t.Fatalf("update --dismiss 失败：code=%d stderr=%s", code, stderr.String())
	}
	cached, err := update.ReadCache(home + "/.modao-d2c-cli")
	if err != nil || cached.DismissedVersion != "9.9.9" {
		t.Fatalf("dismissedVersion 未持久化：%+v err=%v", cached, err)
	}
}

func TestStartupUpdateCheckFiltersAndNotice(t *testing.T) {
	env := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	if shouldCheckUpdateOnStartup([]string{"boards"}, "dev", env(nil)) {
		t.Fatal("dev 版本不应自动检查更新")
	}
	if shouldCheckUpdateOnStartup([]string{"mcp"}, "0.9.0", env(nil)) {
		t.Fatal("mcp 模式不应输出更新提示")
	}
	if shouldCheckUpdateOnStartup([]string{"boards", "--offline"}, "0.9.0", env(nil)) {
		t.Fatal("离线模式不应触发自动检查")
	}
	if shouldCheckUpdateOnStartup([]string{"boards"}, "0.9.0", env(map[string]string{"MODAO_NO_UPDATE_CHECK": "1"})) {
		t.Fatal("设置 MODAO_NO_UPDATE_CHECK=1 后不应自动检查")
	}
	if !shouldCheckUpdateOnStartup([]string{"boards", "--url", "https://modao.cc/design/share/a"}, "0.9.0", env(nil)) {
		t.Fatal("正式版常规命令应允许被动更新检查")
	}
	if !update.NeedsRefresh(&update.CacheInfo{LastCheckedAt: time.Now().Add(-21 * time.Hour)}, time.Now()) {
		t.Fatal("超过 20 小时的缓存应触发刷新")
	}
}
