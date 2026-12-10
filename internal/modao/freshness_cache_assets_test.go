package modao

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/session"
)

func makeTestAuth(t *testing.T) *session.Document {
	t.Helper()
	return &session.Document{
		SavedAt: time.Now().UTC().Format(time.RFC3339),
		Origins: []session.OriginState{
			{Origin: "https://modao.cc"},
			{Origin: "https://ps.modao.cc"},
		},
		Cookies: []session.Cookie{
			{Name: "session_test", Value: "val1", Domain: ".modao.cc", Path: "/"},
		},
	}
}

func makeTestConfig(t *testing.T) Config {
	t.Helper()
	home := t.TempDir()
	cfg := DefaultConfig()
	cfg.Paths.Home = home
	cfg.Paths.OutRoot = filepath.Join(home, "out")
	cfg.Paths.Session = filepath.Join(home, "auth", "session.json")
	cfg.Browser.ShareURL = "https://modao.cc/design/share/TestShare123"
	return cfg
}

func makeSmallPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 16, G: 112, B: 224, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestExtractShareID(t *testing.T) {
	id, err := ExtractShareID("https://modao.cc/design/share/ExampleShareId123456?item-id=2143:147")
	if err != nil || id != "ExampleShareId123456" {
		t.Fatalf("unexpected shareId: id=%q err=%v", id, err)
	}
	for _, bad := range []string{
		"http://modao.cc/design/share/abc",
		"https://modao.cc/other/path",
		"not-a-url",
	} {
		if _, err := ExtractShareID(bad); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}

func TestFreshnessClientCachesFileKeyAndDetectsAuthFailure(t *testing.T) {
	var previewCalls atomic.Int32
	var accessCalls atomic.Int32
	var objectPoint atomic.Value
	objectPoint.Store("pt-v1")
	var authStatus atomic.Int32
	authStatus.Store(http.StatusOK)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if int(authStatus.Load()) != http.StatusOK {
			w.WriteHeader(int(authStatus.Load()))
			return
		}
		switch r.URL.Path {
		case "/api/design/web_v1/entry/preview/TestShare123":
			previewCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"design_meta": map[string]any{
					"file_key": "FK_PORTAL_1",
					"name":     "Portal Doc",
				},
			})
		case "/api/pix/file/FK_PORTAL_1/access":
			accessCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 200,
				"data": map[string]any{
					"file_key":     "FK_PORTAL_1",
					"name":         "Portal Doc",
					"object_point": objectPoint.Load().(string),
					"modify_at":    "2026-12-07T14:10:09+08:00",
					"updated_at":   "2026-12-07T14:10:09+08:00",
					"meta":         `{"bg":"#fff"}`,
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := makeTestConfig(t)
	auth := makeTestAuth(t)
	client := &FreshnessClient{
		HTTPClient:  srv.Client(),
		ModaoOrigin: srv.URL,
		PixOrigin:   srv.URL,
	}

	rev1, err := client.Check(context.Background(), cfg, auth, cfg.Browser.ShareURL)
	if err != nil {
		t.Fatalf("first Check failed: %v", err)
	}
	if rev1.FileKey != "FK_PORTAL_1" || rev1.ObjectPoint != "pt-v1" || !rev1.Cacheable() {
		t.Fatalf("unexpected rev1: %+v", rev1)
	}
	if previewCalls.Load() != 1 || accessCalls.Load() != 1 {
		t.Fatalf("expected 1 preview + 1 access, got %d/%d", previewCalls.Load(), accessCalls.Load())
	}

	// Second check should skip /entry/preview via cached shareID->fileKey.
	rev2, err := client.Check(context.Background(), cfg, auth, cfg.Browser.ShareURL)
	if err != nil {
		t.Fatalf("second Check failed: %v", err)
	}
	if previewCalls.Load() != 1 || accessCalls.Load() != 2 {
		t.Fatalf("expected preview skipped (1/2), got %d/%d", previewCalls.Load(), accessCalls.Load())
	}
	if rev2.RevisionKey != rev1.RevisionKey {
		t.Fatalf("same snapshot produced different revisionKey: %s vs %s", rev1.RevisionKey, rev2.RevisionKey)
	}

	// Server object_point bump MUST change RevisionKey!
	objectPoint.Store("pt-v2")
	rev3, err := client.Check(context.Background(), cfg, auth, cfg.Browser.ShareURL)
	if err != nil {
		t.Fatalf("third Check failed: %v", err)
	}
	if rev3.RevisionKey == rev1.RevisionKey {
		t.Fatalf("revisionKey did not invalidate after object_point changed")
	}

	// 401 returns ErrFastAuthRequired.
	authStatus.Store(http.StatusUnauthorized)
	_, err = client.Check(context.Background(), cfg, auth, cfg.Browser.ShareURL)
	if !errors.Is(err, ErrFastAuthRequired) {
		t.Fatalf("expected ErrFastAuthRequired on 401, got %v", err)
	}
}

func TestDocCacheVersionInvalidationTamperProofAndMaterialize(t *testing.T) {
	cfg := makeTestConfig(t)
	cache := OpenDocCache(cfg)
	revV1 := DocumentRevision{
		ShareID: "TestShare123", FileKey: "FK1", ObjectPoint: "op1",
		ModifyAt: "2026-12-07T14:00:00+08:00", RevisionKey: "rev-v1",
	}
	revV2 := DocumentRevision{
		ShareID: "TestShare123", FileKey: "FK1", ObjectPoint: "op2",
		ModifyAt: "2026-12-07T15:00:00+08:00", RevisionKey: "rev-v2",
	}

	// 1. Boards cache hit & version invalidation
	boards := []Board{{ID: "2143:147", Name: "登录框"}}
	if err := cache.RecordBoards(revV1, "PageA", nil, boards); err != nil {
		t.Fatal(err)
	}
	got, ok := cache.LookupBoards(revV1, "PageA", nil)
	if !ok || len(got) != 1 || got[0].ID != "2143:147" {
		t.Fatalf("expected boards cache hit, got ok=%v boards=%+v", ok, got)
	}
	if _, ok := cache.LookupBoards(revV2, "PageA", nil); ok {
		t.Fatalf("boards cache must miss after revision bump")
	}

	// 2. Pack target cache + tamper proof + materialize
	pack1 := filepath.Join(cfg.Paths.OutRoot, "pack-source")
	target := Target{Name: "登录框", ID: "2143:147", Size: "40x30", Page: "PageA"}
	d2cDir := filepath.Join(pack1, "d2c", target.DirName())
	designDir := filepath.Join(pack1, "design")
	if err := os.MkdirAll(designDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sampleDSL := []byte(`{"pixTreeDslNodes":[{"guid":"2143:147","name":"登录框","type":"FRAME","width":40,"height":30,"childNode":[]}]}`)
	jsxSrc := "export default function Login() { return <div />; }\n"
	cssSrc := ".root{width:40px;}\n"
	capRes := D2CCapture{
		Package: D2CPackage{
			JSX: jsxSrc, CSS: cssSrc,
			Source: "dsl2code-response", TaskID: "task-1",
			Binding:      Binding{TargetID: "tgt-1", RequestID: "req-1", BoardID: "2143:147", CaptureEpoch: "ep-1"},
			JSXBytes:     len(jsxSrc),
			CSSBytes:     len(cssSrc),
			JSXHash:      SHA256Bytes([]byte(jsxSrc)),
			CSSHash:      SHA256Bytes([]byte(cssSrc)),
			CombinedHash: SHA256Bytes([]byte(jsxSrc), []byte(cssSrc)),
		},
		RawDSL: sampleDSL,
	}
	if err := SaveCaptureDirectory(d2cDir, target, capRes); err != nil {
		t.Fatal(err)
	}
	pngBytes := makeSmallPNG(t, 40, 30)
	pngPath := filepath.Join(designDir, target.PNGName())
	rawPath := filepath.Join(designDir, target.DirName()+"-raw.png")
	if err := os.WriteFile(pngPath, pngBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rawPath, pngBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	summary := PackSummary{Status: "ok", PackDir: pack1, Targets: []Target{target}}
	if err := cache.RecordPackTargets(revV1, summary); err != nil {
		t.Fatal(err)
	}

	// Hit for matching revision & auto size
	queryTarget := Target{Name: "自定义别名", ID: "2143:147", Size: AutoSize, Page: "PageA"}
	hit, ok := cache.LookupTarget(revV1, "PageA", queryTarget, false)
	if !ok {
		t.Fatalf("expected target cache hit")
	}
	// Miss for v2 revision
	if _, ok := cache.LookupTarget(revV2, "PageA", queryTarget, false); ok {
		t.Fatalf("target cache must miss on new revision")
	}

	// Materialize into a brand-new pack dir
	pack2 := filepath.Join(cfg.Paths.OutRoot, "pack-materialized")
	matManifest := Manifest{SchemaVersion: 1, ShareURL: cfg.Browser.ShareURL, Page: "PageA", Targets: []Target{queryTarget}}
	matOpts := PackOptions{OutRoot: cfg.Paths.OutRoot, PackDir: pack2}
	matSummary, err := MaterializeCachedPack(matManifest, matOpts, cfg.Browser.ShareURL, revV1, []CachedTargetEntry{hit}, time.Now())
	if err != nil {
		t.Fatalf("MaterializeCachedPack failed: %v", err)
	}
	if matSummary.Status != "ok" || matSummary.Mode != "version-cache" {
		t.Fatalf("unexpected materialized summary: %+v", matSummary)
	}
	for _, rel := range []string{
		"pack.json", "revision.json", "d2c/scan-result.json", "design/capture-result.json",
		filepath.Join("d2c", queryTarget.DirName(), "raw.txt"),
		filepath.Join("d2c", queryTarget.DirName(), "dsl.json"),
		filepath.Join("d2c", queryTarget.DirName(), "design-spec.md"),
		filepath.Join("d2c", queryTarget.DirName(), "pair.json"),
		filepath.Join("design", queryTarget.PNGName()),
	} {
		if _, err := os.Stat(filepath.Join(pack2, rel)); err != nil {
			t.Fatalf("materialized pack missing %s: %v", rel, err)
		}
	}

	// Tamper raw.txt -> LookupTarget MUST reject!
	if err := os.WriteFile(filepath.Join(d2cDir, "raw.txt"), []byte("tampered!"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := cache.LookupTarget(revV1, "PageA", queryTarget, false); ok {
		t.Fatalf("cache hit must fail closed after file tampering")
	}
}

func TestFetchDSLAssetsConcurrentDedupeAndValidation(t *testing.T) {
	pngBytes := makeSmallPNG(t, 12, 8)
	svgBytes := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="16" height="16"></svg>`)
	h1 := "0123456789abcdef0123456789abcdef"
	h2 := "fedcba9876543210fedcba9876543210"
	hBad := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/pix/image-url/" + h1:
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		case "/api/pix/image-url/" + h2:
			w.Header().Set("Content-Type", "image/svg+xml")
			_, _ = w.Write(svgBytes)
		case "/api/pix/image-url/" + hBad:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("not an image"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := makeTestConfig(t)
	auth := makeTestAuth(t)
	outDir := filepath.Join(t.TempDir(), "assets")
	assets := []DSLImageAsset{
		{NodeID: "1:1", NodeName: "Hero Banner", ImageHash: h1},
		{NodeID: "1:2", NodeName: "Duplicate Banner", ImageHash: h1},
		{NodeID: "1:3", NodeName: "Icon Vector", ImageHash: h2},
		{NodeID: "1:4", NodeName: "Bad Payload", ImageHash: hBad},
		{NodeID: "1:5", NodeName: "Invalid Hash", ImageHash: "../etc/passwd"},
	}

	summary, err := FetchDSLAssets(context.Background(), cfg, auth, assets, outDir, srv.URL, srv.Client())
	if err != nil {
		t.Fatalf("FetchDSLAssets failed: %v", err)
	}
	if summary.Total != 3 || summary.Succeeded != 2 || summary.Failed != 1 {
		t.Fatalf("unexpected asset fetch summary: total=%d ok=%d fail=%d", summary.Total, summary.Succeeded, summary.Failed)
	}
	if summary.Assets[0].Format != "png" || summary.Assets[0].Width != 12 || summary.Assets[0].Height != 8 {
		t.Fatalf("unexpected png asset metadata: %+v", summary.Assets[0])
	}
	if summary.Assets[1].Format != "svg" {
		t.Fatalf("unexpected svg asset metadata: %+v", summary.Assets[1])
	}
	if _, err := os.Stat(filepath.Join(outDir, "assets-index.json")); err != nil {
		t.Fatalf("missing assets-index.json: %v", err)
	}
}
