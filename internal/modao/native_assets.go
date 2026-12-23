package modao

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/securefs"
	"github.com/yuantongkang/modao-d2c/internal/session"
)

// EnsureFusionCoreWASM resolves or downloads the versioned FusionCore JS/WASM bundle
// into ~/.modao-d2c/cache/wasm/ (0700 dir, 0600 files). Works fully offline once cached.
func EnsureFusionCoreWASM(ctx context.Context, config Config, offline bool, log io.Writer) (FusionCoreBundle, error) {
	// Optional override dir for tests or pre-seeded offline environments.
	if envDir := strings.TrimSpace(os.Getenv("MODAO_FUSIONCORE_DIR")); envDir != "" {
		if b, ok := findFusionCoreInDir(envDir); ok {
			return b, nil
		}
	}

	cacheDir := filepath.Join(nativeCacheHome(config), "cache", "wasm")
	if err := securefs.EnsurePrivateDir(cacheDir); err != nil {
		return FusionCoreBundle{}, err
	}
	statePath := filepath.Join(cacheDir, "current.json")

	var cached FusionCoreBundle
	hasCached := false
	if raw, err := securefs.ReadPrivateFile(statePath, 16<<10); err == nil {
		if json.Unmarshal(raw, &cached) == nil &&
			fileExistsNonEmpty(cached.JSPath) &&
			fileExistsNonEmpty(cached.WASMPath) {
			hasCached = true
		}
	}
	if hasCached && (offline || time.Since(cached.CheckedAt) < nativeWASMCheckTTL) {
		return cached, nil
	}
	if offline {
		if b, ok := findFusionCoreInDir(cacheDir); ok {
			return b, nil
		}
		return FusionCoreBundle{}, fmt.Errorf("离线模式下本地缺少 FusionCore WASM 缓存（%s）", cacheDir)
	}

	client := sharedModaoHTTPClient(60 * time.Second)
	verBody, err := fetchPublicAsset(ctx, client, fusionCoreVersionURL, 16<<10)
	if err != nil {
		if hasCached {
			return cached, nil
		}
		return FusionCoreBundle{}, fmt.Errorf("获取 FusionCore.version 失败：%w", err)
	}
	var manifest struct {
		Hash    string `json:"hash"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(verBody, &manifest); err != nil || !wasmHashPattern.MatchString(manifest.Hash) {
		if hasCached {
			return cached, nil
		}
		return FusionCoreBundle{}, fmt.Errorf("FusionCore.version 返回无效 hash")
	}

	jsPath := filepath.Join(cacheDir, fmt.Sprintf("FusionCore.%s.js", manifest.Hash))
	wasmPath := filepath.Join(cacheDir, fmt.Sprintf("FusionCore.%s.wasm", manifest.Hash))

	if !fileExistsNonEmpty(jsPath) {
		logf(log, "⬇ 首次下载零浏览器渲染引擎 FusionCore.%s.js...", manifest.Hash)
		data, err := fetchPublicAsset(ctx, client, fusionCoreBaseURL+"FusionCore."+manifest.Hash+".js", maxFusionCoreJSBytes)
		if err != nil {
			if hasCached {
				return cached, nil
			}
			return FusionCoreBundle{}, fmt.Errorf("下载 FusionCore.js 失败：%w", err)
		}
		if err := securefs.WriteFileAtomic(jsPath, data, 0o600); err != nil {
			return FusionCoreBundle{}, err
		}
	}
	if !fileExistsNonEmpty(wasmPath) {
		logf(log, "⬇ 首次下载零浏览器渲染引擎 FusionCore.%s.wasm（仅首次，后续永久缓存）...", manifest.Hash)
		data, err := fetchPublicAsset(ctx, client, fusionCoreBaseURL+"FusionCore."+manifest.Hash+".wasm", maxFusionCoreBinSize)
		if err != nil {
			if hasCached {
				return cached, nil
			}
			return FusionCoreBundle{}, fmt.Errorf("下载 FusionCore.wasm 失败：%w", err)
		}
		if err := securefs.WriteFileAtomic(wasmPath, data, 0o600); err != nil {
			return FusionCoreBundle{}, err
		}
	}

	bundle := FusionCoreBundle{
		Hash:      manifest.Hash,
		Version:   manifest.Version,
		JSPath:    jsPath,
		WASMPath:  wasmPath,
		CheckedAt: time.Now(),
	}
	if encoded, err := json.MarshalIndent(bundle, "", "  "); err == nil {
		_ = securefs.WriteFileAtomic(statePath, encoded, 0o600)
	}
	return bundle, nil
}

func findFusionCoreInDir(dir string) (FusionCoreBundle, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return FusionCoreBundle{}, false
	}
	var jsFile, wasmFile string
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, "FusionCore.") && strings.HasSuffix(name, ".js") {
			jsFile = filepath.Join(dir, name)
		} else if strings.HasPrefix(name, "FusionCore.") && strings.HasSuffix(name, ".wasm") {
			wasmFile = filepath.Join(dir, name)
		}
	}
	if fileExistsNonEmpty(jsFile) && fileExistsNonEmpty(wasmFile) {
		return FusionCoreBundle{JSPath: jsFile, WASMPath: wasmFile, CheckedAt: time.Now()}, true
	}
	return FusionCoreBundle{}, false
}

func fetchPublicAsset(ctx context.Context, client *http.Client, rawURL string, maxBytes int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "modao-d2c/native-gl")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > maxBytes {
		return nil, fmt.Errorf("响应超出上限（%d bytes）", maxBytes)
	}
	return body, nil
}

// EnsureCachedImages ensures all requested SHA-1 Modao image hashes exist in
// ~/.modao-d2c/cache/images/<sha1>.bin (0600) using zero-browser authenticated HTTP.
func EnsureCachedImages(
	ctx context.Context,
	config Config,
	auth *session.Document,
	hashes []string,
	offline bool,
) map[string]string {
	out := make(map[string]string)
	if len(hashes) == 0 {
		return out
	}
	cacheDir := filepath.Join(nativeCacheHome(config), "cache", "images")
	if err := securefs.EnsurePrivateDir(cacheDir); err != nil {
		return out
	}

	var missing []string
	seen := make(map[string]struct{}, len(hashes))
	for _, raw := range hashes {
		h := strings.TrimSpace(strings.ToLower(raw))
		if !assetHashPattern.MatchString(h) {
			continue
		}
		if _, ok := seen[h]; ok {
			continue
		}
		seen[h] = struct{}{}
		p := filepath.Join(cacheDir, h+".bin")
		if fileExistsNonEmpty(p) {
			out[h] = p
		} else if !offline {
			missing = append(missing, h)
		}
	}
	if len(missing) == 0 {
		return out
	}

	if auth == nil {
		loaded, err := LoadAuth(config)
		if err != nil {
			return out
		}
		auth = loaded
	}

	client := sharedModaoHTTPClient(30 * time.Second)
	var mu sync.Mutex
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	for _, h := range missing {
		sem <- struct{}{}
		wg.Add(1)
		go func(hash string) {
			defer wg.Done()
			defer func() { <-sem }()
			endpoint := "https://ps.modao.cc/api/pix/image-url/" + hash
			body, status, err := doModaoAuthedGET(ctx, client, auth, config.Browser.Origins, endpoint, 32<<20)
			if err != nil || status != http.StatusOK || len(body) == 0 {
				return
			}
			// Verify payload is a real image (PNG/JPEG/WebP/GIF) before caching.
			if ext, _, _, _ := sniffImagePayload(body); ext == "" && !bytes.HasPrefix(body, []byte("RIFF")) {
				return
			}
			p := filepath.Join(cacheDir, hash+".bin")
			if err := securefs.WriteFileAtomic(p, body, 0o600); err != nil {
				return
			}
			mu.Lock()
			out[hash] = p
			mu.Unlock()
		}(h)
	}
	wg.Wait()
	return out
}

// EnsureCachedFont downloads a Pixso cloud web font on demand into ~/.modao-d2c/cache/fonts/ (0600).
// Supports both FusionCore v3.0.10+ 40-char SHA-1 font IDs and legacy filenames/base names.
func EnsureCachedFont(ctx context.Context, config Config, fontID string, offline bool) (string, bool) {
	id := strings.TrimSpace(fontID)
	if id == "" {
		return "", false
	}
	res := EnsureCachedFonts(ctx, config, []string{id}, offline)
	p, ok := res[id]
	return p, ok && p != ""
}
