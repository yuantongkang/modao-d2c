package modao

import (
	"bytes"
	"context"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/report"
	"github.com/yuantongkang/modao-d2c/internal/securefs"
	"github.com/yuantongkang/modao-d2c/internal/session"
)

var assetHashPattern = regexp.MustCompile(`^[A-Fa-f0-9]{16,64}$`)

type DownloadedAsset struct {
	ImageHash string `json:"imageHash"`
	NodeID    string `json:"nodeId,omitempty"`
	NodeName  string `json:"nodeName,omitempty"`
	URL       string `json:"url"`
	Path      string `json:"path,omitempty"`
	Format    string `json:"format,omitempty"`
	Bytes     int    `json:"bytes"`
	Width     int    `json:"width,omitempty"`
	Height    int    `json:"height,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
	ElapsedMS int64  `json:"elapsedMs"`
	Error     string `json:"error,omitempty"`
}

type AssetFetchSummary struct {
	OutDir     string            `json:"outDir"`
	Total      int               `json:"total"`
	Succeeded  int               `json:"succeeded"`
	Failed     int               `json:"failed"`
	DurationMS int64             `json:"durationMs"`
	Assets     []DownloadedAsset `json:"assets"`
}

// FetchDSLAssets downloads original lossless images referenced by DSL image hashes
// concurrently via /api/pix/image-url/<hash> (50x-200x faster than UI slice).
func FetchDSLAssets(
	ctx context.Context,
	config Config,
	auth *session.Document,
	assets []DSLImageAsset,
	outDir string,
	pixOrigin string,
	httpClient *http.Client,
) (AssetFetchSummary, error) {
	started := time.Now()
	if len(assets) == 0 {
		return AssetFetchSummary{}, fmt.Errorf("没有可下载的原图 imageHash")
	}
	if strings.TrimSpace(outDir) == "" {
		return AssetFetchSummary{}, fmt.Errorf("必须指定输出目录 --out")
	}
	if auth == nil {
		loaded, err := LoadAuth(config)
		if err != nil {
			return AssetFetchSummary{}, fmt.Errorf("读取墨刀登录态失败：%w", err)
		}
		auth = loaded
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	if strings.TrimSpace(pixOrigin) == "" {
		pixOrigin = "https://ps.modao.cc"
	}
	pixOrigin = strings.TrimRight(pixOrigin, "/")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return AssetFetchSummary{}, err
	}

	// Deduplicate by imageHash while keeping first node metadata.
	unique := make([]DSLImageAsset, 0, len(assets))
	seen := map[string]struct{}{}
	for _, a := range assets {
		h := strings.TrimSpace(a.ImageHash)
		if !assetHashPattern.MatchString(h) {
			continue
		}
		if _, ok := seen[h]; ok {
			continue
		}
		seen[h] = struct{}{}
		a.ImageHash = h
		unique = append(unique, a)
	}
	if len(unique) == 0 {
		return AssetFetchSummary{}, fmt.Errorf("没有合法的 imageHash")
	}

	results := make([]DownloadedAsset, len(unique))
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	for i, item := range unique {
		wg.Add(1)
		go func(idx int, asset DSLImageAsset) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			t0 := time.Now()
			endpoint := pixOrigin + "/api/pix/image-url/" + asset.ImageHash
			res := DownloadedAsset{
				ImageHash: asset.ImageHash,
				NodeID:    asset.NodeID,
				NodeName:  asset.NodeName,
				URL:       endpoint,
			}
			body, status, err := doModaoAuthedGET(ctx, httpClient, auth, config.Browser.Origins, endpoint, 32<<20)
			res.ElapsedMS = time.Since(t0).Milliseconds()
			if err != nil {
				res.Error = err.Error()
				results[idx] = res
				return
			}
			if status != http.StatusOK {
				res.Error = fmt.Sprintf("HTTP %d", status)
				results[idx] = res
				return
			}
			ext, format, w, h := sniffImagePayload(body)
			if ext == "" {
				res.Error = "响应不是有效图片格式"
				results[idx] = res
				return
			}
			namePrefix := SafeName(asset.NodeName)
			if namePrefix == "" || namePrefix == "unnamed" {
				namePrefix = "asset"
			}
			shortHash := asset.ImageHash
			if len(shortHash) > 12 {
				shortHash = shortHash[:12]
			}
			outPath := filepath.Join(outDir, fmt.Sprintf("%s--%s.%s", namePrefix, shortHash, ext))
			if err := securefs.WriteFileAtomic(outPath, body, 0o644); err != nil {
				res.Error = err.Error()
				results[idx] = res
				return
			}
			res.Path = outPath
			res.Format = format
			res.Bytes = len(body)
			res.Width = w
			res.Height = h
			res.SHA256 = SHA256Bytes(body)
			results[idx] = res
		}(i, item)
	}
	wg.Wait()

	summary := AssetFetchSummary{
		OutDir:     outDir,
		Total:      len(results),
		DurationMS: time.Since(started).Milliseconds(),
		Assets:     results,
	}
	for _, r := range results {
		if r.Error == "" {
			summary.Succeeded++
		} else {
			summary.Failed++
		}
	}
	_ = report.WriteJSON(filepath.Join(outDir, "assets-index.json"), summary)
	if summary.Succeeded == 0 {
		return summary, fmt.Errorf("所有 %d 个原图下载均失败", summary.Total)
	}
	return summary, nil
}

func sniffImagePayload(data []byte) (ext, format string, w, h int) {
	if len(data) < 4 {
		return "", "", 0, 0
	}
	if cfg, fmtName, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
		ext := fmtName
		if ext == "jpeg" {
			ext = "jpg"
		}
		return ext, fmtName, cfg.Width, cfg.Height
	}
	if len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		return "webp", "webp", 0, 0
	}
	trimmed := bytes.TrimSpace(data)
	if bytes.HasPrefix(trimmed, []byte("<svg")) || (bytes.HasPrefix(trimmed, []byte("<?xml")) && bytes.Contains(trimmed[:min(512, len(trimmed))], []byte("<svg"))) {
		return "svg", "svg", 0, 0
	}
	return "", "", 0, 0
}
