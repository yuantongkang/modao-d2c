package modao

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/session"
)

const (
	offlineTestShareURL = "https://modao.cc/design/share/offlineShare123"
	offlineTestFileKey  = "fk-offline-test"
)

func offlineTestConfig(t *testing.T) Config {
	t.Helper()
	cfg := DefaultConfig()
	home := t.TempDir()
	cfg.Paths.Home = home
	cfg.Paths.Session = filepath.Join(home, "auth", "session.json")
	cfg.Browser.Origins = append([]string(nil), DefaultOrigins...)
	cfg.Browser.ShareURL = offlineTestShareURL
	return cfg
}

func offlineTestAuth() *session.Document {
	return &session.Document{Origins: []session.OriginState{
		{Origin: "https://modao.cc"},
		{Origin: "https://ps.modao.cc"},
	}}
}

func offlineTestRecordFileKey(t *testing.T, cfg Config, shareURL, fileKey string) string {
	t.Helper()
	shareID, err := ExtractShareID(shareURL)
	if err != nil {
		t.Fatalf("ExtractShareID(%q): %v", shareURL, err)
	}
	if err := OpenDocCache(cfg).RecordFileKey(shareID, fileKey); err != nil {
		t.Fatalf("RecordFileKey(%q, %q): %v", shareID, fileKey, err)
	}
	return shareID
}

func writeOfflineTestSnapshot(t *testing.T, cfg Config, fileName string, raw []byte, mod time.Time) string {
	t.Helper()
	dir := docBinaryCacheDir(cfg)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("MkdirAll(%q): %v", dir, err)
	}
	path := filepath.Join(dir, fileName)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("WriteFile(%q): %v", path, err)
	}
	if err := os.Chtimes(path, mod, mod); err != nil {
		t.Fatalf("Chtimes(%q): %v", path, err)
	}
	return path
}

func offlineTestSignalRaw(t *testing.T, payload string) []byte {
	t.Helper()
	schema, err := DefaultKiwiSchema()
	if err != nil {
		t.Fatalf("DefaultKiwiSchema: %v", err)
	}
	raw, err := schema.EncodeFileInitSignal(payload, 0, 0)
	if err != nil {
		t.Fatalf("EncodeFileInitSignal: %v", err)
	}
	if len(raw) < 32 {
		t.Fatalf("offline test snapshot too short: %d bytes", len(raw))
	}
	return raw
}

func resetOfflineMemCache() {
	memDocMu.Lock()
	memDocCache = map[string]*memDocEntry{}
	memDocMu.Unlock()
}

func TestOfflineDocumentSnapshotSelectsNewestNonHistory(t *testing.T) {
	cfg := offlineTestConfig(t)
	shareID := offlineTestRecordFileKey(t, cfg, cfg.Browser.ShareURL, offlineTestFileKey)
	base := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	oldRaw := bytes.Repeat([]byte("old-"), 16)
	newRaw := bytes.Repeat([]byte("new-"), 16)
	historyRaw := bytes.Repeat([]byte("history-"), 16)
	prefix := SafeName(offlineTestFileKey) + "--"

	writeOfflineTestSnapshot(t, cfg, prefix+"old.pixkw", oldRaw, base)
	newPath := writeOfflineTestSnapshot(t, cfg, prefix+"new.pixkw", newRaw, base.Add(time.Hour))
	writeOfflineTestSnapshot(t, cfg, prefix+"ver-history.pixkw", historyRaw, base.Add(2*time.Hour))

	raw, path, rev, err := offlineDocumentSnapshot(cfg, cfg.Browser.ShareURL)
	if err != nil {
		t.Fatalf("offlineDocumentSnapshot failed: %v", err)
	}
	if !bytes.Equal(raw, newRaw) {
		t.Fatalf("expected newest non-history content, got %q", raw)
	}
	if path != newPath {
		t.Fatalf("expected path %q, got %q", newPath, path)
	}
	if rev.ShareID != shareID || rev.FileKey != offlineTestFileKey {
		t.Fatalf("unexpected revision identity: %+v", rev)
	}
	if rev.RevisionKey != "offline-sha256:"+SHA256Bytes(newRaw) {
		t.Fatalf("unexpected revision key: %q", rev.RevisionKey)
	}
	if rev.ObjectPoint != "" || rev.ModifyAt != "" {
		t.Fatalf("offline revision must not fabricate server pointers: %+v", rev)
	}

	changedRaw := bytes.Repeat([]byte("changed-"), 16)
	if err := os.WriteFile(newPath, changedRaw, 0o600); err != nil {
		t.Fatalf("rewrite snapshot: %v", err)
	}
	changedAt := base.Add(3 * time.Hour)
	if err := os.Chtimes(newPath, changedAt, changedAt); err != nil {
		t.Fatalf("touch rewritten snapshot: %v", err)
	}

	rawChanged, pathChanged, revChanged, err := offlineDocumentSnapshot(cfg, "")
	if err != nil {
		t.Fatalf("offlineDocumentSnapshot after content change failed: %v", err)
	}
	if !bytes.Equal(rawChanged, changedRaw) {
		t.Fatalf("expected changed snapshot content, got %q", rawChanged)
	}
	if pathChanged != newPath {
		t.Fatalf("expected changed snapshot path %q, got %q", newPath, pathChanged)
	}
	if revChanged.RevisionKey == rev.RevisionKey {
		t.Fatalf("revision key did not change with snapshot content: %q", revChanged.RevisionKey)
	}
	if revChanged.RevisionKey != "offline-sha256:"+SHA256Bytes(changedRaw) {
		t.Fatalf("unexpected changed revision key: %q", revChanged.RevisionKey)
	}
}

func TestOfflineDocumentSnapshotMissing(t *testing.T) {
	t.Run("missing session", func(t *testing.T) {
		cfg := offlineTestConfig(t)
		_, err := LoadAuth(cfg)
		if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "auth path") || !strings.Contains(err.Error(), "--config") {
			t.Fatalf("缺少登录文件时应保留原始错误并提示核对配置：%v", err)
		}
	})

	t.Run("share mapping", func(t *testing.T) {
		cfg := offlineTestConfig(t)
		if _, _, _, err := offlineDocumentSnapshot(cfg, cfg.Browser.ShareURL); err == nil || !strings.Contains(err.Error(), "映射") || strings.Contains(err.Error(), "offlineShare123") {
			t.Fatalf("缺少映射时应提示检查配置并隐去分享标识：%v", err)
		}
	})

	t.Run("snapshot file", func(t *testing.T) {
		cfg := offlineTestConfig(t)
		offlineTestRecordFileKey(t, cfg, cfg.Browser.ShareURL, offlineTestFileKey)
		if _, _, _, err := offlineDocumentSnapshot(cfg, cfg.Browser.ShareURL); err == nil || !strings.Contains(err.Error(), "本地文档") || strings.Contains(err.Error(), offlineTestFileKey) {
			t.Fatalf("缺少快照时应提示更新缓存并隐去文档标识：%v", err)
		}
	})

	t.Run("history only", func(t *testing.T) {
		cfg := offlineTestConfig(t)
		offlineTestRecordFileKey(t, cfg, cfg.Browser.ShareURL, offlineTestFileKey)
		fileName := SafeName(offlineTestFileKey) + "--ver-only.pixkw"
		writeOfflineTestSnapshot(t, cfg, fileName, bytes.Repeat([]byte("history-"), 16), time.Now())
		if _, _, _, err := offlineDocumentSnapshot(cfg, cfg.Browser.ShareURL); err == nil {
			t.Fatal("expected history-only snapshot to be excluded")
		}
	})
}

func TestFetchDocumentZeroBrowserOfflineUsesLocalSnapshotWithoutNetwork(t *testing.T) {
	resetOfflineMemCache()
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Error(w, "offline path must not use network", http.StatusInternalServerError)
	}))
	defer srv.Close()

	cfg := offlineTestConfig(t)
	shareID := offlineTestRecordFileKey(t, cfg, cfg.Browser.ShareURL, offlineTestFileKey)
	raw := offlineTestSignalRaw(t, strings.Repeat("offline-payload-", 4))
	snapshotPath := writeOfflineTestSnapshot(t, cfg, SafeName(offlineTestFileKey)+"--snapshot.pixkw", raw, time.Now())

	result, err := FetchDocumentZeroBrowser(context.Background(), cfg, offlineTestAuth(), cfg.Browser.ShareURL, ZeroBrowserDocOptions{
		Offline:   true,
		ModOrigin: srv.URL,
		PixOrigin: srv.URL,
	})
	if err != nil {
		t.Fatalf("FetchDocumentZeroBrowser offline failed: %v", err)
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("offline path made %d network requests", got)
	}
	if result.Doc == nil {
		t.Fatal("offline path returned nil document")
	}
	if !result.CacheHit || result.MemHit {
		t.Fatalf("unexpected cache flags: %+v", result)
	}
	if result.CachePath != snapshotPath || result.RawBytes != len(raw) {
		t.Fatalf("unexpected snapshot result: path=%q bytes=%d", result.CachePath, result.RawBytes)
	}
	if result.Revision.ShareID != shareID || result.Revision.FileKey != offlineTestFileKey {
		t.Fatalf("unexpected revision identity: %+v", result.Revision)
	}
	if result.Revision.RevisionKey != "offline-sha256:"+SHA256Bytes(raw) {
		t.Fatalf("unexpected revision key: %q", result.Revision.RevisionKey)
	}
	if result.Revision.ObjectPoint != "" || result.Revision.ModifyAt != "" {
		t.Fatalf("offline revision must not fabricate server pointers: %+v", result.Revision)
	}
}

func TestFetchDocumentZeroBrowserOfflineMissDoesNotFallBackToNetwork(t *testing.T) {
	resetOfflineMemCache()
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Error(w, "offline miss must not use network", http.StatusInternalServerError)
	}))
	defer srv.Close()

	cfg := offlineTestConfig(t)
	if _, err := FetchDocumentZeroBrowser(context.Background(), cfg, offlineTestAuth(), cfg.Browser.ShareURL, ZeroBrowserDocOptions{
		Offline:   true,
		ModOrigin: srv.URL,
		PixOrigin: srv.URL,
	}); err == nil {
		t.Fatal("expected offline miss to fail")
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("offline miss made %d network requests", got)
	}
}

func TestFetchDocumentZeroBrowserOfflinePreservesSessionValidation(t *testing.T) {
	resetOfflineMemCache()
	cfg := offlineTestConfig(t)
	offlineTestRecordFileKey(t, cfg, cfg.Browser.ShareURL, offlineTestFileKey)
	raw := offlineTestSignalRaw(t, strings.Repeat("offline-session-", 4))
	writeOfflineTestSnapshot(t, cfg, SafeName(offlineTestFileKey)+"--snapshot.pixkw", raw, time.Now())

	if _, err := FetchDocumentZeroBrowser(context.Background(), cfg, &session.Document{}, cfg.Browser.ShareURL, ZeroBrowserDocOptions{Offline: true}); err == nil {
		t.Fatal("expected offline fetch to reject an invalid session")
	}
}

func TestFetchDocumentZeroBrowserOfflineNoCacheBypassesRAM(t *testing.T) {
	resetOfflineMemCache()
	cfg := offlineTestConfig(t)
	offlineTestRecordFileKey(t, cfg, cfg.Browser.ShareURL, offlineTestFileKey)
	raw := offlineTestSignalRaw(t, strings.Repeat("offline-nocache-", 4))
	writeOfflineTestSnapshot(t, cfg, SafeName(offlineTestFileKey)+"--snapshot.pixkw", raw, time.Now())

	_, _, rev, err := offlineDocumentSnapshot(cfg, cfg.Browser.ShareURL)
	if err != nil {
		t.Fatalf("offlineDocumentSnapshot: %v", err)
	}
	key := docMemKey(cfg, rev)
	sentinel := &KiwiDoc{SchemaVersion: "sentinel"}
	putMemDoc(key, sentinel, 7)

	result, err := FetchDocumentZeroBrowser(context.Background(), cfg, offlineTestAuth(), cfg.Browser.ShareURL, ZeroBrowserDocOptions{
		Offline: true,
		NoCache: true,
	})
	if err != nil {
		t.Fatalf("FetchDocumentZeroBrowser NoCache offline failed: %v", err)
	}
	if result.MemHit {
		t.Fatal("NoCache still read the RAM cache")
	}
	if result.RawBytes != len(raw) {
		t.Fatalf("NoCache did not decode disk snapshot: bytes=%d want=%d", result.RawBytes, len(raw))
	}
	if got, n, hit := getMemDoc(key); !hit || got != sentinel || n != 7 {
		t.Fatal("NoCache overwrote the RAM cache")
	}

	second, err := FetchDocumentZeroBrowser(context.Background(), cfg, offlineTestAuth(), cfg.Browser.ShareURL, ZeroBrowserDocOptions{Offline: true})
	if err != nil {
		t.Fatalf("FetchDocumentZeroBrowser cached offline failed: %v", err)
	}
	if !second.MemHit || second.RawBytes != 7 {
		t.Fatalf("RAM cache was not reachable without NoCache: %+v", second)
	}
}

func TestFetchDocumentZeroBrowserOfflineMemCacheIsolatedByConfig(t *testing.T) {
	resetOfflineMemCache()
	cfgA := offlineTestConfig(t)
	cfgB := offlineTestConfig(t)
	raw := offlineTestSignalRaw(t, strings.Repeat("offline-isolation-", 4))
	for _, cfg := range []Config{cfgA, cfgB} {
		offlineTestRecordFileKey(t, cfg, cfg.Browser.ShareURL, offlineTestFileKey)
		writeOfflineTestSnapshot(t, cfg, SafeName(offlineTestFileKey)+"--snapshot.pixkw", raw, time.Now())
	}

	_, _, revA, err := offlineDocumentSnapshot(cfgA, cfgA.Browser.ShareURL)
	if err != nil {
		t.Fatalf("offlineDocumentSnapshot cfgA: %v", err)
	}
	_, _, revB, err := offlineDocumentSnapshot(cfgB, cfgB.Browser.ShareURL)
	if err != nil {
		t.Fatalf("offlineDocumentSnapshot cfgB: %v", err)
	}
	keyA := docMemKey(cfgA, revA)
	keyB := docMemKey(cfgB, revB)
	if keyA == keyB {
		t.Fatalf("memory cache key does not include config path: %q", keyA)
	}
	sentinel := &KiwiDoc{SchemaVersion: "cfg-a-sentinel"}
	putMemDoc(keyA, sentinel, 7)

	resultB, err := FetchDocumentZeroBrowser(context.Background(), cfgB, offlineTestAuth(), cfgB.Browser.ShareURL, ZeroBrowserDocOptions{Offline: true})
	if err != nil {
		t.Fatalf("FetchDocumentZeroBrowser cfgB failed: %v", err)
	}
	if resultB.MemHit || resultB.Doc == sentinel || resultB.RawBytes != len(raw) {
		t.Fatalf("cfgB reused cfgA memory snapshot: %+v", resultB)
	}

	resultA, err := FetchDocumentZeroBrowser(context.Background(), cfgA, offlineTestAuth(), cfgA.Browser.ShareURL, ZeroBrowserDocOptions{Offline: true})
	if err != nil {
		t.Fatalf("FetchDocumentZeroBrowser cfgA failed: %v", err)
	}
	if !resultA.MemHit || resultA.RawBytes != 7 {
		t.Fatalf("cfgA did not hit its own memory snapshot: %+v", resultA)
	}
}
