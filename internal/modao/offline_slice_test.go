package modao

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yuantongkang/modao-d2c/internal/report"
)

func TestOfflineSliceRequestIdentity(t *testing.T) {
	rev := DocumentRevision{FileKey: "doc", ShareID: "share"}
	options := SliceOptions{LayerID: "1:2", Board: Target{ID: "1:1"}, Format: "png", Scale: 2}
	key, err := offlineSliceRequestKey(rev, options)
	if err != nil {
		t.Fatal(err)
	}
	options.Out, options.DiagnosticsDir = "another.png", "another-dir"
	if got, err := offlineSliceRequestKey(rev, options); err != nil || got != key {
		t.Fatal("更换输出路径不应改变图像身份")
	}
	for _, change := range []func(*SliceOptions){
		func(opts *SliceOptions) { opts.LayerID = "1:3" },
		func(opts *SliceOptions) { opts.Board.ID = "1:4" },
		func(opts *SliceOptions) { opts.Board.Size = "100x200" },
		func(opts *SliceOptions) { opts.LayerSize = "10x20" },
		func(opts *SliceOptions) { opts.Scale = 2.0001 },
	} {
		modified := options
		change(&modified)
		if got, err := offlineSliceRequestKey(rev, modified); err != nil || got == key {
			t.Fatalf("未区分请求：%+v", modified)
		}
	}
}

func TestOfflineReplayRequiresMatchingSnapshotAndVerifiedArtifact(t *testing.T) {
	dir := t.TempDir()
	source, out := filepath.Join(dir, "source.png"), filepath.Join(dir, "out.png")
	raw := makeSmallPNG(t, 10, 20)
	if err := os.WriteFile(source, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	options := SliceOptions{Board: Target{ID: "1:1"}, LayerID: "1:2", Format: "png", Scale: 2, Out: out}
	proof := offlineSliceReceipt{RequestKey: "key", Snapshot: "snapshot", Result: SliceResult{
		BoardID: "1:1", LayerID: "1:2", Scale: 2, Format: "png", Width: 10, Height: 20, LogicalWidth: 5, LogicalHeight: 10,
		PNGValidated: true, DimensionsValidated: true, SHA256: SHA256Bytes(raw), Out: source, SourcePath: "native-gl:test",
	}}
	path := filepath.Join(dir, "cache", "receipt.json")
	if err := report.WritePrivateJSON(path, proof); err != nil {
		t.Fatal(err)
	}
	if _, ok := replayOfflineSlice(path, "key", "new snapshot", options); ok {
		t.Fatal("快照变更不能命中")
	}
	wrongSize := options
	wrongSize.LayerSize = "100x200"
	if _, ok := replayOfflineSlice(path, "key", "snapshot", wrongSize); ok {
		t.Fatal("指定尺寸与回执不符不能命中")
	}
	unverified := proof
	unverified.Result.DimensionsValidated = false
	if err := report.WritePrivateJSON(path, unverified); err != nil {
		t.Fatal(err)
	}
	if _, ok := replayOfflineSlice(path, "key", "snapshot", options); ok {
		t.Fatal("尺寸未验证不能复用")
	}
	if err := report.WritePrivateJSON(path, proof); err != nil {
		t.Fatal(err)
	}
	got, ok := replayOfflineSlice(path, "key", "snapshot", options)
	if !ok || !strings.HasPrefix(got.SourcePath, "offline-replay:") || got.Out != out {
		t.Fatalf("未命中正确回执：%+v", got)
	}
	if err := os.WriteFile(source, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := replayOfflineSlice(path, "key", "snapshot", options); ok {
		t.Fatal("源产物变更不能命中")
	}
	if got, err := os.ReadFile(out); err != nil || !bytes.Equal(got, raw) {
		t.Fatal("未验证的图像不得覆盖目标")
	}
}
