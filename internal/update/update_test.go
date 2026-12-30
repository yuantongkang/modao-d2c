package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSemverAndSourceBuild(t *testing.T) {
	if !IsSourceBuild("dev") || !IsSourceBuild("0.0.0") || !IsSourceBuild("") {
		t.Fatal("dev/0.0.0 应识别为源码构建")
	}
	if IsSourceBuild("0.9.0") {
		t.Fatal("0.9.0 不应识别为源码构建")
	}
	if newer, ok := IsNewer("0.10.0", "0.9.0"); !ok || !newer {
		t.Fatal("0.10.0 应高于 0.9.0")
	}
	if newer, ok := IsNewer("v0.9.0", "0.9.0"); !ok || newer {
		t.Fatal("相同版本不应提示更新")
	}
	if _, ok := IsNewer("0.10.0-beta.1", "0.9.0"); ok {
		t.Fatal("预发布版本不应视为稳定更新")
	}
}

func TestDetectMethodPriority(t *testing.T) {
	noLook := func(string) (string, error) { return "", errors.New("not found") }
	hasNPM := func(name string) (string, error) {
		if name == "npm" {
			return "/usr/local/bin/npm", nil
		}
		return "", errors.New("not found")
	}
	envMap := func(values map[string]string) func(string) string {
		return func(key string) string { return values[key] }
	}

	if got := DetectMethod("/any/bin", envMap(map[string]string{"MODAO_MANAGED_BY_PNPM": "1"}), noLook, "0.9.0"); got != MethodPNPM {
		t.Fatalf("应优先识别 pnpm，得到 %s", got)
	}
	if got := DetectMethod("/any/bin", envMap(map[string]string{"MODAO_MANAGED_BY_BUN": "1"}), noLook, "0.9.0"); got != MethodBun {
		t.Fatalf("应优先识别 bun，得到 %s", got)
	}
	if got := DetectMethod("/any/bin", envMap(map[string]string{"MODAO_MANAGED_BY_NPM": "1"}), noLook, "0.9.0"); got != MethodNPM {
		t.Fatalf("应优先识别 npm，得到 %s", got)
	}
	if got := DetectMethod("/usr/local/lib/node_modules/@yuantongkang/modao-d2c/dist/darwin-arm64/modao-d2c", envMap(nil), noLook, "0.9.0"); got != MethodNPM {
		t.Fatalf("node_modules 路径应识别为 npm，得到 %s", got)
	}
	if got := DetectMethod("/usr/local/lib/node_modules/@yuantongkang/modao-d2c-darwin-arm64/bin/modao-d2c", envMap(nil), noLook, "0.19.0"); got != MethodNPM {
		t.Fatalf("平台可选依赖包路径应识别为 npm，得到 %s", got)
	}
	if got := DetectMethod("/Users/demo/.local/share/pnpm/global/5/.pnpm/@yuantongkang+modao-d2c-darwin-arm64@0.19.0/node_modules/@yuantongkang/modao-d2c-darwin-arm64/bin/modao-d2c", envMap(nil), noLook, "0.19.0"); got != MethodPNPM {
		t.Fatalf("pnpm 平台包路径应识别为 pnpm，得到 %s", got)
	}
	if got := DetectMethod("/Users/demo/go/bin/modao-d2c", envMap(map[string]string{"GOPATH": "/Users/demo/go"}), noLook, "0.9.0"); got != MethodGo {
		t.Fatalf("GOPATH/bin 应识别为 go，得到 %s", got)
	}
	if got := DetectMethod("/tmp/modao-d2c", envMap(nil), hasNPM, "dev"); got != MethodNPM {
		t.Fatalf("源码构建且本机有 npm 时应优先 npm，得到 %s", got)
	}
	if got := DetectMethod("/usr/local/bin/modao-d2c", envMap(nil), hasNPM, "0.9.0"); got != MethodGitHub {
		t.Fatalf("独立安装的正式版二进制应识别为 github 自替换，得到 %s", got)
	}
}

func TestCacheTTLAndDismissal(t *testing.T) {
	home := t.TempDir()
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	if !NeedsRefresh(nil, now) {
		t.Fatal("空缓存应触发刷新")
	}
	info := CacheInfo{LatestVersion: "0.10.0", LastCheckedAt: now.Add(-5 * time.Hour), Source: "npm"}
	if err := WriteCache(home, info); err != nil {
		t.Fatal(err)
	}
	readBack, err := ReadCache(home)
	if err != nil || readBack.LatestVersion != "0.10.0" {
		t.Fatalf("缓存读取异常：%+v err=%v", readBack, err)
	}
	if NeedsRefresh(&readBack, now) {
		t.Fatal("5 小时内的缓存不应刷新")
	}
	if !NeedsRefresh(&readBack, now.Add(21*time.Hour)) {
		t.Fatal("超过 20 小时的缓存应刷新")
	}
	if err := DismissVersion(home, "v0.10.0", now); err != nil {
		t.Fatal(err)
	}
	dismissed, err := ReadCache(home)
	if err != nil || dismissed.DismissedVersion != "0.10.0" || dismissed.LatestVersion != "0.10.0" {
		t.Fatalf("忽略版本写入异常：%+v err=%v", dismissed, err)
	}
}

func TestCheckLatestPrefersNPMAndVerifiesReadiness(t *testing.T) {
	npmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawPath != "/@yuantongkang%2fmodao-d2c" && r.URL.Path != "/@yuantongkang/modao-d2c" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"dist-tags": map[string]string{"latest": "0.10.0"},
			"versions": map[string]any{
				"0.10.0": map[string]any{
					"dist": map[string]string{
						"tarball":   "https://registry.npmjs.org/@yuantongkang/modao-d2c/-/modao-d2c-0.10.0.tgz",
						"integrity": "sha512-ready",
					},
				},
			},
		})
	}))
	defer npmSrv.Close()

	home := t.TempDir()
	res, err := CheckLatest(context.Background(), CheckOptions{
		CurrentVersion: "0.9.0",
		HomeDir:        home,
		Method:         MethodNPM,
		RegistryURL:    npmSrv.URL,
		HTTPClient:     npmSrv.Client(),
	})
	if err != nil {
		t.Fatalf("CheckLatest 失败：%v", err)
	}
	if !res.UpdateAvailable || !res.NPMReady || res.LatestVersion != "0.10.0" || res.Source != "npm" {
		t.Fatalf("CheckLatest 结果不符：%+v", res)
	}
	if !strings.Contains(res.Command, "npm install -g @yuantongkang/modao-d2c@0.10.0") {
		t.Fatalf("更新命令不符：%q", res.Command)
	}
}

func TestApplyNPMRunsPackageManagerCommand(t *testing.T) {
	npmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"dist-tags": map[string]string{"latest": "0.10.0"},
			"versions": map[string]any{
				"0.10.0": map[string]any{
					"dist": map[string]string{
						"tarball":   "https://registry.npmjs.org/@yuantongkang/modao-d2c/-/modao-d2c-0.10.0.tgz",
						"integrity": "sha512-ready",
					},
				},
			},
		})
	}))
	defer npmSrv.Close()

	var gotCmd string
	var gotArgs []string
	res, err := Apply(context.Background(), ApplyOptions{
		CheckOptions: CheckOptions{
			CurrentVersion: "0.9.0",
			HomeDir:        t.TempDir(),
			Method:         MethodNPM,
			RegistryURL:    npmSrv.URL,
			HTTPClient:     npmSrv.Client(),
		},
		Runner: func(_ context.Context, name string, args []string) error {
			gotCmd = name
			gotArgs = slices.Clone(args)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Apply npm 失败：%v", err)
	}
	if !res.Updated || res.TargetVersion != "0.10.0" || gotCmd != "npm" {
		t.Fatalf("Apply npm 结果不符：%+v cmd=%q args=%v", res, gotCmd, gotArgs)
	}
}

func makeTestTarball(t *testing.T, entryName string, payload []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{
		Name:     entryName,
		Mode:     0o755,
		Size:     int64(len(payload)),
		Typeflag: tar.TypeReg,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestGitHubRetryPinnedReleaseAfterLatestFailure(t *testing.T) {
	tag := "v0.10.0"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/yuantongkang/modao-d2c/releases/latest":
			w.WriteHeader(http.StatusBadGateway)
		case "/@yuantongkang/modao-d2c":
			fmt.Fprint(w, `{"dist-tags":{"latest":"0.10.0"},"versions":{"0.10.0":{"dist":{"tarball":"npm-main","integrity":"sha512-ready"}}}}`)
		case "/repos/yuantongkang/modao-d2c/releases/tags/v0.10.0":
			fmt.Fprintf(w, `{"tag_name":%q,"html_url":"release","assets":[{"name":"yuantongkang-modao-d2c-linux-x64-0.10.0.tgz","browser_download_url":"binary"},{"name":"SHA256SUMS","browser_download_url":"sums"}]}`, tag)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	opts := ApplyOptions{DryRun: true, CheckOptions: CheckOptions{Method: MethodGitHub, CurrentVersion: "0.9.0", HomeDir: t.TempDir(), RegistryURL: srv.URL, GitHubAPIURL: srv.URL, GOOS: "linux", GOARCH: "amd64"}}
	result, err := Apply(t.Context(), opts)
	if err != nil || result.ReleaseURL != "release" || result.Source != "github" {
		t.Fatalf("按标签重查失败：%+v %v", result, err)
	}
	tag = "v0.11.0"
	if _, err := Apply(t.Context(), opts); err == nil {
		t.Fatal("应拒绝不匹配的版本")
	}
}

func TestApplyGitHubVerifiesSHA256AndReplacesBinary(t *testing.T) {
	newBinary := []byte("#!/bin/sh\necho v0.10.0\n")
	tgz := makeTestTarball(t, "package/dist/darwin-arm64/modao-d2c", newBinary)
	sum := sha256.Sum256(tgz)
	sumHex := hex.EncodeToString(sum[:])
	tamper := false

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/yuantongkang/modao-d2c/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v0.10.0",
				"html_url": "https://github.com/yuantongkang/modao-d2c/releases/tag/v0.10.0",
				"assets": []map[string]any{
					{"name": "yuantongkang-modao-d2c-0.10.0.tgz", "browser_download_url": srv.URL + "/download/pkg.tgz"},
					{"name": "SHA256SUMS", "browser_download_url": srv.URL + "/download/SHA256SUMS"},
				},
			})
		case "/download/SHA256SUMS":
			expected := sumHex
			if tamper {
				expected = strings.Repeat("0", 64)
			}
			_, _ = fmt.Fprintf(w, "%s  yuantongkang-modao-d2c-0.10.0.tgz\n", expected)
		case "/download/pkg.tgz":
			_, _ = w.Write(tgz)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	exePath := filepath.Join(t.TempDir(), "modao-d2c")
	if err := os.WriteFile(exePath, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}

	tamper = true
	if _, err := Apply(context.Background(), ApplyOptions{
		CheckOptions: CheckOptions{
			CurrentVersion: "0.9.0",
			HomeDir:        t.TempDir(),
			Method:         MethodGitHub,
			GitHubAPIURL:   srv.URL,
			ExecutablePath: exePath,
			HTTPClient:     srv.Client(),
		},
		GOOS:   "darwin",
		GOARCH: "arm64",
	}); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("校验和不匹配时应拒绝替换，实际 err=%v", err)
	}

	tamper = false
	res, err := Apply(context.Background(), ApplyOptions{
		CheckOptions: CheckOptions{
			CurrentVersion: "0.9.0",
			HomeDir:        t.TempDir(),
			Method:         MethodGitHub,
			GitHubAPIURL:   srv.URL,
			ExecutablePath: exePath,
			HTTPClient:     srv.Client(),
		},
		GOOS:   "darwin",
		GOARCH: "arm64",
	})
	if err != nil {
		t.Fatalf("GitHub 自替换失败：%v", err)
	}
	if !res.Updated || res.SHA256 != sumHex {
		t.Fatalf("GitHub 自替换回执异常：%+v", res)
	}
	replaced, err := os.ReadFile(exePath)
	if err != nil || !bytes.Equal(replaced, newBinary) {
		t.Fatalf("替换后的二进制内容不符：%q err=%v", replaced, err)
	}
}

func TestApplyGitHubPrefersPlatformTarball(t *testing.T) {
	newBinary := []byte("#!/bin/sh\necho v0.19.0-platform\n")
	tgz := makeTestTarball(t, "package/bin/modao-d2c", newBinary)
	sum := sha256.Sum256(tgz)
	sumHex := hex.EncodeToString(sum[:])

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/yuantongkang/modao-d2c/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v0.19.0",
				"html_url": "https://github.com/yuantongkang/modao-d2c/releases/tag/v0.19.0",
				"assets": []map[string]any{
					{"name": "yuantongkang-modao-d2c-0.19.0.tgz", "browser_download_url": srv.URL + "/download/main.tgz"},
					{"name": "yuantongkang-modao-d2c-darwin-arm64-0.19.0.tgz", "browser_download_url": srv.URL + "/download/darwin-arm64.tgz"},
					{"name": "SHA256SUMS", "browser_download_url": srv.URL + "/download/SHA256SUMS"},
				},
			})
		case "/download/SHA256SUMS":
			_, _ = fmt.Fprintf(w, "%s  yuantongkang-modao-d2c-darwin-arm64-0.19.0.tgz\n", sumHex)
		case "/download/darwin-arm64.tgz":
			_, _ = w.Write(tgz)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	exePath := filepath.Join(t.TempDir(), "modao-d2c")
	if err := os.WriteFile(exePath, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}

	res, err := Apply(context.Background(), ApplyOptions{
		CheckOptions: CheckOptions{
			CurrentVersion: "0.18.0",
			HomeDir:        t.TempDir(),
			Method:         MethodGitHub,
			GitHubAPIURL:   srv.URL,
			ExecutablePath: exePath,
			HTTPClient:     srv.Client(),
		},
		GOOS:   "darwin",
		GOARCH: "arm64",
	})
	if err != nil {
		t.Fatalf("GitHub 平台包自替换失败：%v", err)
	}
	if !res.Updated || res.SHA256 != sumHex {
		t.Fatalf("GitHub 平台包自替换回执异常：%+v", res)
	}
	replaced, err := os.ReadFile(exePath)
	if err != nil || !bytes.Equal(replaced, newBinary) {
		t.Fatalf("替换后的平台二进制内容不符：%q err=%v", replaced, err)
	}
}
