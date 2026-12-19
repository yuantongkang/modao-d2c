package modao

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMaterializeCachedSliceRejectsChangedSourceWithoutClobberingTarget(t *testing.T) {
	const original = `<svg viewBox="0 0 10 10"><rect width="10" height="10"/></svg>`
	const tampered = `<svg viewBox="0 0 10 10"><circle r="5"/></svg>`
	entryFor := func(source string) CachedSliceEntry {
		return CachedSliceEntry{Result: SliceResult{
			LayerID:    "10:20",
			Format:     "svg",
			Scale:      1,
			Out:        source,
			SHA256:     SHA256Bytes([]byte(original)),
			SourcePath: "native-gl:test",
		}}
	}
	write := func(t *testing.T, path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	read := func(t *testing.T, path string) string {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}

	t.Run("different target keeps old output", func(t *testing.T) {
		dir := t.TempDir()
		source := filepath.Join(dir, "source.svg")
		target := filepath.Join(dir, "target.svg")
		write(t, source, original)
		write(t, target, "previous")

		// Simulate a tamper between LookupSlice verification and materialization.
		write(t, source, tampered)
		if _, err := MaterializeCachedSlice(entryFor(source), target); err == nil {
			t.Fatal("expected changed source to fail verification")
		}
		if got := read(t, target); got != "previous" {
			t.Fatalf("verification failure overwrote target: %q", got)
		}
		if got := read(t, source); got != tampered {
			t.Fatalf("source was rewritten during verification: %q", got)
		}
	})

	t.Run("empty out verifies in place", func(t *testing.T) {
		dir := t.TempDir()
		source := filepath.Join(dir, "source.svg")
		write(t, source, original)
		write(t, source, tampered)

		if _, err := MaterializeCachedSlice(entryFor(source), ""); err == nil {
			t.Fatal("expected changed source to fail in-place verification")
		}
		if got := read(t, source); got != tampered {
			t.Fatalf("in-place verification rewrote the source: %q", got)
		}
	})

	t.Run("same path verifies without rewriting", func(t *testing.T) {
		dir := t.TempDir()
		source := filepath.Join(dir, "source.svg")
		write(t, source, original)
		info, err := os.Stat(source)
		if err != nil {
			t.Fatal(err)
		}
		write(t, source, tampered)
		if err := os.Chtimes(source, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}

		if _, err := MaterializeCachedSlice(entryFor(source), source); err == nil {
			t.Fatal("expected same-size changed source to fail SHA-256 verification")
		}
		if got := read(t, source); got != tampered {
			t.Fatalf("same-path verification rewrote the source: %q", got)
		}
	})
}

func TestMaterializeCachedSliceAfterLookupRejectsChangedSource(t *testing.T) {
	const original = `<svg viewBox="0 0 8 8"><path d="M0 0h8v8H0z"/></svg>`
	const tampered = `<svg viewBox="0 0 8 8"><path d="M0 0h8v8H0x"/></svg>`
	cfg := DefaultConfig()
	cfg.Paths.Home = t.TempDir()
	cache := OpenDocCache(cfg)
	rev := DocumentRevision{FileKey: "fk-materialize", ObjectPoint: "op", RevisionKey: "rev"}
	source := filepath.Join(cfg.Paths.Home, "slice.svg")
	if err := os.WriteFile(source, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := cache.RecordSlice(rev, SliceResult{
		LayerID: "1:2",
		Format:  "svg",
		Scale:   1,
		Out:     source,
		SHA256:  SHA256Bytes([]byte(original)),
	}); err != nil {
		t.Fatal(err)
	}
	entry, ok := cache.LookupSlice(rev, "1:2", "svg", 1)
	if !ok {
		t.Fatal("expected verified cache hit before tampering")
	}
	if err := os.WriteFile(source, []byte(tampered), 0o644); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(cfg.Paths.Home, "copy.svg")
	if err := os.WriteFile(target, []byte("previous"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := MaterializeCachedSlice(entry, target); err == nil {
		t.Fatal("expected materialization to reject content changed after lookup")
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "previous" {
		t.Fatalf("target changed after failed materialization: %q err=%v", got, err)
	}
}

func TestRestoreSliceSkipsIdenticalTargetAndChecksSource(t *testing.T) {
	cfg := offlineTestConfig(t)
	cache := OpenDocCache(cfg)
	rev := DocumentRevision{FileKey: "demo", ObjectPoint: "point", RevisionKey: "rev"}
	src := filepath.Join(cfg.Paths.Home, "source.svg")
	dst := filepath.Join(cfg.Paths.Home, "target.svg")
	data := []byte("<svg/>")
	for _, path := range []string{src, dst} {
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := cache.RecordSlice(rev, SliceResult{LayerID: "1:2", Format: "svg", Scale: 1, Out: src, SHA256: SHA256Bytes(data)}); err != nil {
		t.Fatal(err)
	}
	opts := SliceOptions{LayerID: "1:2", Scale: 1, Out: dst, Format: "svg"}
	before, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := cache.RestoreSlice(rev, opts); !ok || got.Out != dst {
		t.Fatalf("未命中相同内容：%+v", got)
	}
	if after, err := os.Stat(dst); err != nil || !os.SameFile(before, after) {
		t.Fatal("相同内容被重复写入")
	}
	if err := os.WriteFile(src, []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, ok := cache.RestoreSlice(rev, opts); ok {
		t.Fatal("源文件损坏不应命中缓存")
	}
}

func TestMaterializeCachedSlicePublishesVerifiedBytes(t *testing.T) {
	const original = `<svg viewBox="0 0 4 4"><rect width="4" height="4"/></svg>`
	dir := t.TempDir()
	source := filepath.Join(dir, "source.svg")
	if err := os.WriteFile(source, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	entry := CachedSliceEntry{Result: SliceResult{
		LayerID:    "4:5",
		Format:     "svg",
		Scale:      1,
		Out:        source,
		SHA256:     SHA256Bytes([]byte(original)),
		SourcePath: "native-gl:test",
	}}
	target := filepath.Join(dir, "nested", "copy.svg")
	result, err := MaterializeCachedSlice(entry, target)
	if err != nil {
		t.Fatal(err)
	}
	if result.Out != target || !strings.HasPrefix(result.SourcePath, "version-cache:") {
		t.Fatalf("unexpected materialized result: %+v", result)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != original || SHA256Bytes(got) != entry.Result.SHA256 {
		t.Fatalf("published bytes do not match verified content: %q", got)
	}
}

func TestMaterializeCachedSliceRequiresDigestAndSource(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source.svg")
	if err := os.WriteFile(source, []byte("content"), 0o644); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "target.svg")
	if _, err := MaterializeCachedSlice(CachedSliceEntry{Result: SliceResult{Out: source}}, target); err == nil {
		t.Fatal("expected missing SHA-256 to be rejected")
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("missing digest should not create output: %v", err)
	}
	if _, err := MaterializeCachedSlice(CachedSliceEntry{Result: SliceResult{SHA256: SHA256Bytes([]byte("content"))}}, target); err == nil {
		t.Fatal("expected missing source path to be rejected")
	}
}
