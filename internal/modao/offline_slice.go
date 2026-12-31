package modao

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"

	"github.com/yuantongkang/modao-d2c/internal/report"
	"github.com/yuantongkang/modao-d2c/internal/securefs"
)

type offlineSliceReceipt struct {
	RequestKey string      `json:"requestKey"`
	Snapshot   string      `json:"snapshot"`
	Result     SliceResult `json:"result"`
}

// ExportSnapshotPNG 在解码前核对本地快照与回执，未命中时直接使用同一份字节渲染。
func ExportSnapshotPNG(ctx context.Context, config Config, path, schemaPath string, options SliceOptions, force bool, log io.Writer) (SliceResult, error) {
	if !strings.EqualFold(filepath.Ext(path), ".pixkw") || strings.Contains(path, "://") || options.Format != "png" || !options.GoOnly || options.GPUOnly {
		return SliceResult{}, fmt.Errorf("快照复用仅支持本地 .pixkw 文件和纯 Go PNG 导出")
	}
	if err := ctx.Err(); err != nil {
		return SliceResult{}, err
	}
	if options.LayerID == "" {
		options.LayerID = options.Board.ID
	}
	if err := validateSliceScale(options.Scale); err != nil {
		return SliceResult{}, err
	}
	raw, err := readPixsoFile(path)
	if err != nil {
		return SliceResult{}, err
	}
	if len(raw) < 4 || string(raw[:2]) == "PK" {
		return SliceResult{}, fmt.Errorf("复用需要裸 .pixkw 快照")
	}
	// 大快照的内容校验和 schema 解析互不依赖。两项都完成后才能查回执。
	var digest string
	var wg sync.WaitGroup
	if len(raw) >= 1<<20 {
		wg.Go(func() { digest = SHA256Bytes(raw) })
	} else {
		digest = SHA256Bytes(raw)
	}
	schema, err := loadPixsoSchema(ctx, config, schemaPath)
	wg.Wait()
	if err != nil {
		return SliceResult{}, err
	}
	rev := DocumentRevision{FileKey: "pixkw", ShareID: schema.fingerprint, RevisionKey: "offline-sha256:" + digest}
	key, err := offlineSliceRequestKey(rev, options)
	if err != nil {
		return SliceResult{}, err
	}
	receipt := filepath.Join(nativeCacheHome(config), "cache", "pixkw-slices-v1", key+".json")
	if err := ctx.Err(); err != nil {
		return SliceResult{}, err
	}
	if !force {
		if result, ok := replayOfflineSlice(receipt, key, rev.RevisionKey, options); ok {
			return result, nil
		}
	}
	// 回执命中无需初始化设备。未命中时，首次绘制通过 sync.Once 等待就绪。
	go InspectGoGPU()
	doc, err := safeDecodePixsoDoc(func() (*KiwiDoc, error) {
		return decodeScopedDoc(config, schema, raw, rev, ZeroBrowserDocOptions{Scope: sliceScope(options), Transient: true, Offline: true, NoCache: force})
	})
	if err != nil {
		return SliceResult{}, err
	}
	result, err := (SliceRenderer{Config: config, NoCache: force}).ExportSlice(ctx, nil, &ZeroBrowserDocResult{Doc: doc, Revision: rev}, options, true, log)
	if err == nil {
		saveOfflineReceipt(receipt, key, rev.RevisionKey, result, log)
	}
	return result, err
}

func offlineSliceRequestKey(rev DocumentRevision, options SliceOptions) (string, error) {
	options.Out, options.DiagnosticsDir = "", ""
	encoded, err := json.Marshal(options)
	if err != nil {
		return "", err
	}
	return SHA256Bytes([]byte(rev.ShareID), []byte(rev.FileKey), encoded), nil
}

func replayOfflineSlice(path, key, snapshot string, options SliceOptions) (SliceResult, bool) {
	raw, err := securefs.ReadPrivateFile(path, 64<<10)
	var receipt offlineSliceReceipt
	if err != nil || json.Unmarshal(raw, &receipt) != nil || receipt.RequestKey != key || receipt.Snapshot != snapshot {
		return SliceResult{}, false
	}
	result := receipt.Result
	if !options.acceptsRenderer(result.SourcePath) {
		return SliceResult{}, false
	}
	if strings.TrimSpace(options.LayerSize) != "" {
		width, height, err := ParseSliceLayerSize(options.LayerSize)
		if err != nil || result.LogicalWidth != width || result.LogicalHeight != height {
			return SliceResult{}, false
		}
	}
	if !result.PNGValidated || !result.DimensionsValidated || result.Format != "png" || result.Scale != options.Scale || result.LayerID != options.LayerID || result.BoardID != options.Board.ID || !matchesSlicePixels(result.LogicalWidth, result.LogicalHeight, result.Scale, result.Width, result.Height) {
		return SliceResult{}, false
	}
	result, err = MaterializeCachedSlice(CachedSliceEntry{Result: result}, options.Out)
	if err != nil {
		return SliceResult{}, false
	}
	result.SourcePath = "offline-replay:" + receipt.Result.SourcePath
	result.DiagnosticsDir = options.DiagnosticsDir
	return result, true
}

func ExportOfflineReplayPNG(ctx context.Context, config Config, shareURL string, options SliceOptions, force bool, log io.Writer) (SliceResult, error) {
	if options.Format != "png" || !targetIDPattern.MatchString(options.LayerID) || !targetIDPattern.MatchString(options.Board.ID) {
		return SliceResult{}, fmt.Errorf("离线复用仅支持已指定画板和图层的 PNG")
	}
	if err := validateSliceScale(options.Scale); err != nil {
		return SliceResult{}, err
	}
	auth, err := LoadAuth(config)
	if err != nil {
		return SliceResult{}, err
	}
	if err := auth.Validate(SessionPolicy(config)); err != nil {
		return SliceResult{}, err
	}
	raw, _, rev, err := offlineDocumentSnapshot(config, shareURL)
	if err != nil {
		return SliceResult{}, err
	}
	key, err := offlineSliceRequestKey(rev, options)
	if err != nil {
		return SliceResult{}, err
	}
	receiptPath := filepath.Join(nativeCacheHome(config), "cache", "offline-slices-v1", key+".json")
	if strings.TrimSpace(options.Out) == "" {
		options.Out = filepath.Join(config.Paths.OutRoot, "slices", SafeName(options.LayerID)+".png")
	}
	if err := ctx.Err(); err != nil {
		return SliceResult{}, err
	}
	if !force {
		if result, ok := replayOfflineSlice(receiptPath, key, rev.RevisionKey, options); ok {
			return result, nil
		}
	}
	schema, err := loadSchemaForDoc(ctx, config, "")
	if err != nil {
		return SliceResult{}, err
	}
	doc, err := decodeScopedDoc(config, schema, raw, rev, ZeroBrowserDocOptions{
		Scope: sliceScope(options), Transient: true, Offline: true, NoCache: force,
	})
	if err != nil {
		return SliceResult{}, err
	}
	renderer := SliceRenderer{Config: config, transient: true, snapshot: raw, NoCache: force}
	result, err := renderer.ExportSlice(ctx, auth, &ZeroBrowserDocResult{Doc: doc, Revision: rev}, options, true, log)
	if err == nil {
		saveOfflineReceipt(receiptPath, key, rev.RevisionKey, result, log)
	}
	return result, err
}

func saveOfflineReceipt(receiptPath, key, snapshot string, result SliceResult, log io.Writer) {
	if !result.PNGValidated || !result.DimensionsValidated {
		return
	}
	receipt := offlineSliceReceipt{RequestKey: key, Snapshot: snapshot, Result: result}
	var err error
	receipt.Result.Out, err = filepath.Abs(result.Out)
	if err == nil {
		err = report.WritePrivateJSON(receiptPath, receipt)
	}
	if err != nil && log != nil {
		fmt.Fprintf(log, "已导出 PNG，但未能保存离线复用回执：%v\n", err)
	}
}
