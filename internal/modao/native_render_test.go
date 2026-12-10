package modao

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/securefs"
)

func TestResolveNativeGLAssetsAndOverrideDir(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("native Metal-GL assets only run on darwin")
	}
	tmp := t.TempDir()
	addon := filepath.Join(tmp, "modao_gl.node")
	worker := filepath.Join(tmp, "render_worker.mjs")
	if err := os.WriteFile(addon, []byte("stub-addon"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(worker, []byte("// stub worker\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MODAO_NATIVE_GL_DIR", tmp)

	cfg := DefaultConfig()
	cfg.Paths.Home = t.TempDir()
	assets, err := ResolveNativeGLAssets(cfg)
	if err != nil {
		t.Fatalf("expected assets to resolve via MODAO_NATIVE_GL_DIR, got err=%v", err)
	}
	if assets.AddonPath != addon || assets.WorkerScript != worker {
		t.Fatalf("unexpected assets: %+v", assets)
	}
	if !NativeRendererAvailable(cfg) {
		t.Fatal("expected NativeRendererAvailable=true")
	}
}

func TestResolveWindowsNativeGLRequiresAdjacentDLLs(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("requires Windows asset discovery")
	}
	root := t.TempDir()
	node := filepath.Join(root, "node.exe")
	t.Setenv("MODAO_NODE_BIN", node)
	t.Setenv("MODAO_NATIVE_GL_DIR", root)
	writeStub := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte("stub"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"node.exe", "modao_gl.node", "render_worker.mjs", "libEGL.dll"} {
		writeStub(name)
	}
	config := DefaultConfig()
	config.Paths.Home = t.TempDir()
	if assets, err := ResolveNativeGLAssets(config); err == nil && filepath.Dir(assets.AddonPath) == root {
		t.Fatal("incomplete override directory should not be selected")
	}
	writeStub("libGLESv2.dll")
	assets, err := ResolveNativeGLAssets(config)
	if err != nil || assets.NodeBin != node || filepath.Dir(assets.AddonPath) != root {
		t.Fatalf("failed to select complete Windows runtime: %+v, %v", assets, err)
	}
}

func TestTransientKiwiDocumentDoesNotEnterMemoryCache(t *testing.T) {
	key := t.Name()
	doc := &KiwiDoc{}
	t.Cleanup(func() {
		memDocMu.Lock()
		defer memDocMu.Unlock()
		delete(memDocCache, key)
	})
	transient := ZeroBrowserDocOptions{Transient: true}
	memoizeDoc(transient, key, doc, 123)
	if _, _, hit := getMemDoc(key); hit {
		t.Fatal("transient documents must not survive in the shared cache")
	}
	persistent := ZeroBrowserDocOptions{}
	memoizeDoc(persistent, key, doc, 123)
	if _, _, hit := findMemoizedDoc(transient, key); hit {
		t.Fatal("transient runs must not borrow globally retained documents")
	}
	if got, size, hit := findMemoizedDoc(persistent, key); !hit || got != doc || size != 123 {
		t.Fatal("persistent runs must retain cached documents")
	}
}

func TestEnsureFusionCoreWASMOfflineAndCacheHit(t *testing.T) {
	home := t.TempDir()
	cfg := DefaultConfig()
	cfg.Paths.Home = home
	t.Setenv("MODAO_FUSIONCORE_DIR", "")

	// Offline with empty cache fails closed.
	if _, err := EnsureFusionCoreWASM(context.Background(), cfg, true, nil); err == nil {
		t.Fatal("expected offline EnsureFusionCoreWASM without cache to fail")
	}

	// Pre-populate private cache directory + current.json.
	cacheDir := filepath.Join(home, "cache", "wasm")
	if err := securefs.EnsurePrivateDir(cacheDir); err != nil {
		t.Fatal(err)
	}
	jsPath := filepath.Join(cacheDir, "FusionCore.abcd1234.js")
	wasmPath := filepath.Join(cacheDir, "FusionCore.abcd1234.wasm")
	if err := securefs.WriteFileAtomic(jsPath, []byte("module.exports={};"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := securefs.WriteFileAtomic(wasmPath, []byte("\x00asm\x01\x00\x00\x00"), 0o600); err != nil {
		t.Fatal(err)
	}
	state := FusionCoreBundle{
		Hash:      "abcd1234",
		Version:   "v3.0.5.2",
		JSPath:    jsPath,
		WASMPath:  wasmPath,
		CheckedAt: time.Now(),
	}
	rawState, _ := json.Marshal(state)
	if err := securefs.WriteFileAtomic(filepath.Join(cacheDir, "current.json"), rawState, 0o600); err != nil {
		t.Fatal(err)
	}

	// Both offline and online (within 24h TTL) hit cache with zero network!
	got, err := EnsureFusionCoreWASM(context.Background(), cfg, false, nil)
	if err != nil {
		t.Fatalf("expected TTL cache hit, got err=%v", err)
	}
	if got.Hash != "abcd1234" || got.JSPath != jsPath || got.WASMPath != wasmPath {
		t.Fatalf("unexpected bundle: %+v", got)
	}
}

func TestEnsureCachedImagesAndFontsSafetyAndOfflineHit(t *testing.T) {
	home := t.TempDir()
	cfg := DefaultConfig()
	cfg.Paths.Home = home

	imgDir := filepath.Join(home, "cache", "images")
	if err := securefs.EnsurePrivateDir(imgDir); err != nil {
		t.Fatal(err)
	}
	validHash := "09b0576e59475336eeaf12b28229b1f98a1720cc"
	imgFile := filepath.Join(imgDir, validHash+".bin")
	if err := securefs.WriteFileAtomic(imgFile, []byte("\x89PNG\r\n\x1a\nstub"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Path traversal and malformed hashes must be rejected; valid hash hits cache offline.
	got := EnsureCachedImages(context.Background(), cfg, nil, []string{
		"../etc/passwd",
		"not-a-hash",
		strings.ToUpper(validHash),
	}, true)
	if len(got) != 1 || got[validHash] != imgFile {
		t.Fatalf("unexpected cached images map: %+v", got)
	}

	// Font cache safety + mapping check.
	fontDir := filepath.Join(home, "cache", "fonts")
	if err := securefs.EnsurePrivateDir(fontDir); err != nil {
		t.Fatal(err)
	}
	notoFile := filepath.Join(fontDir, "NotoSansSC-VariableFont_wght_2.ttf")
	interFile := filepath.Join(fontDir, "Inter-Regular.otf")
	_ = securefs.WriteFileAtomic(notoFile, make([]byte, 512), 0o600)
	_ = securefs.WriteFileAtomic(interFile, make([]byte, 512), 0o600)

	if _, ok := EnsureCachedFont(context.Background(), cfg, "../../secret", true); ok {
		t.Fatal("expected traversal fontID to be rejected")
	}
	if p, ok := EnsureCachedFont(context.Background(), cfg, "NotoSansSC-Regular_1", true); !ok || p != notoFile {
		t.Fatalf("expected NotoSansSC mapping hit, got ok=%v path=%q", ok, p)
	}
	if p, ok := EnsureCachedFont(context.Background(), cfg, "Inter-Regular", true); !ok || p != interFile {
		t.Fatalf("expected Inter .otf mapping hit, got ok=%v path=%q", ok, p)
	}
}

func TestResolveSliceDimensionsFromDoc(t *testing.T) {
	doc := &KiwiDoc{
		ByID: map[string]*KiwiNode{
			"2143:163": {Size: &KiwiVec2{X: 849.2, Y: 313.8}},
		},
	}
	// 1. Explicit LayerSize wins.
	d1, err := resolveSliceDimensionsFromDoc(doc, SliceOptions{LayerID: "2143:163", LayerSize: "100x50", Format: "png", Scale: 3})
	if err != nil || !d1.Known || d1.ExpectedWidth != 300 || d1.ExpectedHeight != 150 || d1.Source != "layer-size" {
		t.Fatalf("unexpected d1: %+v", d1)
	}
	// 2. KiwiDoc node bounds win when LayerSize is empty.
	d2, err := resolveSliceDimensionsFromDoc(doc, SliceOptions{LayerID: "2143:163"})
	if err != nil || d2.Source != "kiwi-node" || !matchesSlicePixels(d2.Width, d2.Height, 2, 1698, 628) || matchesSlicePixels(d2.Width, d2.Height, 2, 1699, 628) {
		t.Fatalf("unexpected d2: %+v", d2)
	}
	// 3. Board size fallback when node is not in doc.
	d3, err := resolveSliceDimensionsFromDoc(doc, SliceOptions{
		Board: Target{ID: "9:9", Size: "1440x900"}, LayerID: "9:9",
	})
	if err != nil || d3.Width != 1440 || d3.Height != 900 || d3.Source != "board-size" {
		t.Fatalf("unexpected d3: %+v", d3)
	}
}

func TestNativeRenderPoolJSONRPCLifecycleAndResourceCallback(t *testing.T) {
	if runtime.GOOS != "darwin" || findNodeBinary() == "" {
		t.Skip("requires darwin + node")
	}
	home := t.TempDir()
	cfg := DefaultConfig()
	cfg.Paths.Home = home

	// Prepare stub native-gl worker + FusionCore cache + cached image + dummy .pixkw doc.
	glDir := filepath.Join(home, "native-gl")
	wasmDir := filepath.Join(home, "cache", "wasm")
	imgDir := filepath.Join(home, "cache", "images")
	_ = securefs.EnsurePrivateDir(glDir)
	_ = securefs.EnsurePrivateDir(wasmDir)
	_ = securefs.EnsurePrivateDir(imgDir)

	_ = os.WriteFile(filepath.Join(glDir, "modao_gl.node"), []byte("stub"), 0o600)
	workerCode := `
import fs from "node:fs";
import readline from "node:readline";
process.stdout.write(JSON.stringify({event:"ready",renderer:"MockMetal",version:"4.1"}) + "\n");
const rl = readline.createInterface({input: process.stdin});
let pendingExport = null;
rl.on("line", (line) => {
  const m = JSON.parse(line);
  if (m.cmd === "load_doc") {
    process.stdout.write(JSON.stringify({id:m.id, ok:true, fileKey:m.fileKey, bootMs:12, ready:true}) + "\n");
  } else if (m.cmd === "export") {
    if (!m.images || !m.images["09b0576e59475336eeaf12b28229b1f98a1720cc"]) {
      pendingExport = m;
      process.stdout.write(JSON.stringify({id:m.id, event:"need_resources", images:["09b0576e59475336eeaf12b28229b1f98a1720cc"], fonts:[]}) + "\n");
      return;
    }
    fs.writeFileSync(m.outPath, Buffer.from("<svg viewBox=\"0 0 100 50\"></svg>"));
    process.stdout.write(JSON.stringify({id:m.id, ok:true, guid:m.guid, format:m.format, width:100, height:50, bytes:33, tiles:0, imagesLoaded:0, exportMs:5}) + "\n");
  } else if (m.cmd === "provide_resources" && pendingExport) {
    const exp = pendingExport; pendingExport = null;
    const loaded = (m.images && m.images["09b0576e59475336eeaf12b28229b1f98a1720cc"]) ? 1 : 0;
    fs.writeFileSync(exp.outPath, Buffer.from("<svg viewBox=\"0 0 100 50\"></svg>"));
    process.stdout.write(JSON.stringify({id:exp.id, ok:true, guid:exp.guid, format:exp.format, width:100, height:50, bytes:33, tiles:0, imagesLoaded:loaded, exportMs:9}) + "\n");
  } else if (m.cmd === "shutdown") {
    process.stdout.write(JSON.stringify({id:m.id, ok:true}) + "\n");
    process.exit(0);
  }
});
`
	if err := os.WriteFile(filepath.Join(glDir, "render_worker.mjs"), []byte(workerCode), 0o600); err != nil {
		t.Fatal(err)
	}
	jsPath := filepath.Join(wasmDir, "FusionCore.12345678.js")
	wasmPath := filepath.Join(wasmDir, "FusionCore.12345678.wasm")
	_ = securefs.WriteFileAtomic(jsPath, []byte("module.exports={};"), 0o600)
	_ = securefs.WriteFileAtomic(wasmPath, []byte("\x00asm"), 0o600)
	rawState, _ := json.Marshal(FusionCoreBundle{Hash: "12345678", JSPath: jsPath, WASMPath: wasmPath, CheckedAt: time.Now()})
	_ = securefs.WriteFileAtomic(filepath.Join(wasmDir, "current.json"), rawState, 0o600)

	imgHash := "09b0576e59475336eeaf12b28229b1f98a1720cc"
	_ = securefs.WriteFileAtomic(filepath.Join(imgDir, imgHash+".bin"), []byte("\x89PNG\r\n\x1a\n"), 0o600)

	docPath := filepath.Join(home, "doc.pixkw")
	_ = os.WriteFile(docPath, []byte("mock-doc"), 0o600)

	t.Setenv("MODAO_NATIVE_GL_DIR", glDir)
	t.Setenv("MODAO_FUSIONCORE_DIR", "")

	pool, err := NewNativeRenderPool(cfg)
	if err != nil {
		t.Fatalf("NewNativeRenderPool failed: %v", err)
	}
	defer pool.Close()

	// Call 1 (cold boot + on-demand need_resources callback).
	out1 := filepath.Join(home, "out1.svg")
	r1, err := pool.RenderLayer(context.Background(), nil, NativeRenderRequest{
		FileKey: "fk1", DocPath: docPath, GUID: "2143:147", Format: "svg", Scale: 1, OutPath: out1, Offline: true,
	}, nil)
	if err != nil {
		t.Fatalf("RenderLayer call 1 failed: %v", err)
	}
	if r1.WarmHit || r1.ImagesLoaded != 1 || r1.Width != 100 || r1.Height != 50 || r1.Renderer != "MockMetal" {
		t.Fatalf("unexpected r1: %+v", r1)
	}

	// Call 2 (warm worker reuse with pre-supplied image hash -> 0ms boot).
	out2 := filepath.Join(home, "out2.svg")
	r2, err := pool.RenderLayer(context.Background(), nil, NativeRenderRequest{
		FileKey: "fk1", DocPath: docPath, GUID: "2143:147", Format: "svg", Scale: 1, OutPath: out2,
		ImageHashes: []string{imgHash}, Offline: true,
	}, nil)
	if err != nil {
		t.Fatalf("RenderLayer call 2 failed: %v", err)
	}
	if !r2.WarmHit || r2.BootMS != 0 {
		t.Fatalf("expected warm worker reuse, got r2=%+v", r2)
	}
	st := pool.Status()
	if !st.Available || len(st.WarmWorkers) != 1 || st.WASMHash != "12345678" {
		t.Fatalf("unexpected pool status: %+v", st)
	}
}

func TestWebFontCatalogLookupAndSubset(t *testing.T) {
	// SHA-1 lookup (FusionCore v3.0.10+)
	if fn, ok := ResolveWebFontFileName(defaultCJKFontHash); !ok || fn != defaultCJKFontFile {
		t.Fatalf("expected SHA-1 lookup -> %q, got ok=%v fn=%q", defaultCJKFontFile, ok, fn)
	}
	if fn, ok := ResolveWebFontFileName(defaultUIFontHash); !ok || fn != defaultUIFontFile {
		t.Fatalf("expected UI SHA-1 lookup -> %q, got ok=%v fn=%q", defaultUIFontFile, ok, fn)
	}
	if _, ok := ResolveWebFontFileName("../etc/passwd"); ok {
		t.Fatal("expected traversal fontID to be rejected")
	}

	// CollectSubtreeFontFamilies walks node, text style overrides, inherited text styles, and symbol masters.
	doc := &KiwiDoc{
		ByID: map[string]*KiwiNode{
			"1:1": {GUID: KiwiGUID{SessionID: 1, LocalID: 1}},
			"1:2": {
				GUID:     KiwiGUID{SessionID: 1, LocalID: 2},
				FontName: &KiwiFontName{Family: "HarmonyOS Sans SC"},
				TextData: &KiwiTextData{
					StyleOverrideTable: []KiwiTextStyleOverride{
						{FontName: &KiwiFontName{Family: "Outfit"}},
					},
				},
			},
			"1:3": {
				GUID:             KiwiGUID{SessionID: 1, LocalID: 3},
				InheritTextStyle: KiwiGUID{SessionID: 1, LocalID: 4},
			},
			"1:4": {
				GUID:     KiwiGUID{SessionID: 1, LocalID: 4},
				FontName: &KiwiFontName{Family: "Inter"},
			},
		},
		Children: map[string][]*KiwiNode{
			"1:1": {},
		},
	}
	doc.Children["1:1"] = []*KiwiNode{doc.ByID["1:2"], doc.ByID["1:3"]}

	fams := CollectSubtreeFontFamilies(doc, "1:1")
	if len(fams) < 3 {
		t.Fatalf("expected >=3 font families, got %v", fams)
	}
	rawJSON, shas := BuildWebFontCatalogSubset(fams)
	if len(rawJSON) == 0 || len(shas) == 0 {
		t.Fatalf("expected non-empty catalog subset for %v, got json=%dB shas=%d", fams, len(rawJSON), len(shas))
	}
	var parsed []map[string]any
	if err := json.Unmarshal(rawJSON, &parsed); err != nil {
		t.Fatalf("catalog subset is not valid JSON array: %v", err)
	}
	if len(parsed) != len(shas) {
		t.Fatalf("catalog subset count mismatch: json=%d shas=%d", len(parsed), len(shas))
	}
}

func TestReadPNGDimensionsFast(t *testing.T) {
	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 123, 45))
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	w, h, err := readPNGDimensionsFast(buf.Bytes())
	if err != nil || w != 123 || h != 45 {
		t.Fatalf("expected 123x45, got %dx%d err=%v", w, h, err)
	}
	// Truncated IEND must fail closed.
	if _, _, err := readPNGDimensionsFast(buf.Bytes()[:len(buf.Bytes())-4]); err == nil {
		t.Fatal("expected truncated PNG to fail fast check")
	}
	// Bad magic must fail closed.
	bad := append([]byte(nil), buf.Bytes()...)
	bad[0] = 0
	if _, _, err := readPNGDimensionsFast(bad); err == nil {
		t.Fatal("expected invalid PNG signature to fail fast check")
	}
}

func TestDocCacheSliceHitInvalidationAndTamper(t *testing.T) {
	home := t.TempDir()
	cfg := DefaultConfig()
	cfg.Paths.Home = home
	cache := OpenDocCache(cfg)

	rev1 := DocumentRevision{FileKey: "fkSlice", ObjectPoint: "op1", RevisionKey: "rev-1"}
	rev2 := DocumentRevision{FileKey: "fkSlice", ObjectPoint: "op2", RevisionKey: "rev-2"}

	srcPath := filepath.Join(home, "out", "slice-a.svg")
	if err := os.MkdirAll(filepath.Dir(srcPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srcPath, []byte("<svg viewBox=\"0 0 10 10\"></svg>"), 0o644); err != nil {
		t.Fatal(err)
	}
	sha, err := FileSHA256(srcPath)
	if err != nil {
		t.Fatal(err)
	}
	orig := SliceResult{
		LayerID:    "10:20",
		BoardID:    "10:1",
		Format:     "svg",
		Scale:      2,
		Out:        srcPath,
		SHA256:     sha,
		SourcePath: "native-gl:FusionCore(Apple M3)",
	}
	if err := cache.RecordSlice(rev1, orig); err != nil {
		t.Fatal(err)
	}
	entry, ok := cache.LookupSlice(rev1, "10:20", "svg", 2)
	if !ok || entry.Result.SHA256 != sha {
		t.Fatalf("expected slice cache hit, got ok=%v entry=%+v", ok, entry)
	}
	// Revision change must miss.
	if _, ok := cache.LookupSlice(rev2, "10:20", "svg", 2); ok {
		t.Fatal("expected slice cache miss on revision change")
	}
	// Materialize into a different path.
	dstPath := filepath.Join(home, "out", "copy.svg")
	mat, err := MaterializeCachedSlice(entry, dstPath)
	if err != nil || mat.Out != dstPath || !strings.HasPrefix(mat.SourcePath, "version-cache:") {
		t.Fatalf("unexpected materialized slice: %+v err=%v", mat, err)
	}
	if gotSHA, _ := FileSHA256(dstPath); gotSHA != sha {
		t.Fatalf("materialized digest mismatch: got=%q want=%q", gotSHA, sha)
	}
	// Tampering cached file must invalidate hit.
	if err := os.WriteFile(srcPath, []byte("<svg>tampered</svg>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := cache.LookupSlice(rev1, "10:20", "svg", 2); ok {
		t.Fatal("expected tampered slice file to fail SHA-256 verification")
	}
}

func TestCachedSliceChecksRequestedDimensionsAndExactScale(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Paths.Home = t.TempDir()
	cache := OpenDocCache(cfg)
	rev := DocumentRevision{FileKey: "doc", RevisionKey: "rev", ObjectPoint: "point"}
	path := filepath.Join(cfg.Paths.Home, "layer.png")
	var payload bytes.Buffer
	if err := png.Encode(&payload, image.NewRGBA(image.Rect(0, 0, 6, 8))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, payload.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	orig := SliceResult{LayerID: "1:2", Format: "png", Scale: 2, Out: path, SHA256: SHA256Bytes(payload.Bytes()), PNGValidated: true, Width: 6, Height: 8, LogicalWidth: 3, LogicalHeight: 4, LogicalSizeSource: "kiwi-node"}
	if err := cache.RecordSlice(rev, orig); err != nil {
		t.Fatal(err)
	}
	options := SliceOptions{LayerID: orig.LayerID, Format: orig.Format, Scale: orig.Scale}
	for _, layerSize := range []string{"", "3x4"} {
		options.LayerSize = layerSize
		entry, ok := cache.LookupSliceForOptions(rev, options)
		if !ok || !entry.Result.DimensionsValidated || entry.Result.ValidationStatus != SliceValidationPNGVerified {
			t.Fatalf("尺寸 %q 未命中已校验缓存：%+v", layerSize, entry)
		}
	}
	options.LayerSize = "4x3"
	if _, ok := cache.LookupSliceForOptions(rev, options); ok {
		t.Fatal("不应复用尺寸不匹配的 PNG")
	}
	options.Scale, options.LayerSize = 2.0001, ""
	if _, ok := cache.LookupSliceForOptions(rev, options); ok {
		t.Fatal("不应复用倍率不匹配的 PNG")
	}
}

func TestNativeRenderPoolConcurrentSingleflight(t *testing.T) {
	if runtime.GOOS != "darwin" || findNodeBinary() == "" {
		t.Skip("requires darwin + node")
	}
	home := t.TempDir()
	cfg := DefaultConfig()
	cfg.Paths.Home = home

	glDir := filepath.Join(home, "native-gl")
	wasmDir := filepath.Join(home, "cache", "wasm")
	_ = securefs.EnsurePrivateDir(glDir)
	_ = securefs.EnsurePrivateDir(wasmDir)
	_ = os.WriteFile(filepath.Join(glDir, "modao_gl.node"), []byte("stub"), 0o600)

	spawnLog := filepath.Join(home, "spawns.log")
	workerCode := `
import fs from "node:fs";
import readline from "node:readline";
fs.appendFileSync(` + "`" + spawnLog + "`" + `, "spawn\n");
process.stdout.write(JSON.stringify({event:"ready",renderer:"MockMetalSF"}) + "\n");
const rl = readline.createInterface({input: process.stdin});
rl.on("line", (line) => {
  const m = JSON.parse(line);
  if (m.cmd === "load_doc") {
    setTimeout(() => {
      process.stdout.write(JSON.stringify({id:m.id, ok:true, fileKey:m.fileKey, bootMs:40, ready:true}) + "\n");
    }, 40);
  } else if (m.cmd === "export") {
    fs.writeFileSync(m.outPath, Buffer.from("<svg></svg>"));
    process.stdout.write(JSON.stringify({id:m.id, ok:true, guid:m.guid, format:m.format, width:10, height:10, bytes:11, exportMs:2}) + "\n");
  } else if (m.cmd === "shutdown") {
    process.stdout.write(JSON.stringify({id:m.id, ok:true}) + "\n");
    process.exit(0);
  }
});
`
	if err := os.WriteFile(filepath.Join(glDir, "render_worker.mjs"), []byte(workerCode), 0o600); err != nil {
		t.Fatal(err)
	}
	jsPath := filepath.Join(wasmDir, "FusionCore.aaaa1111.js")
	wasmPath := filepath.Join(wasmDir, "FusionCore.aaaa1111.wasm")
	_ = securefs.WriteFileAtomic(jsPath, []byte("module.exports={};"), 0o600)
	_ = securefs.WriteFileAtomic(wasmPath, []byte("\x00asm"), 0o600)
	rawState, _ := json.Marshal(FusionCoreBundle{Hash: "aaaa1111", JSPath: jsPath, WASMPath: wasmPath, CheckedAt: time.Now()})
	_ = securefs.WriteFileAtomic(filepath.Join(wasmDir, "current.json"), rawState, 0o600)

	docPath := filepath.Join(home, "doc.pixkw")
	_ = os.WriteFile(docPath, []byte("mock-doc"), 0o600)

	t.Setenv("MODAO_NATIVE_GL_DIR", glDir)
	t.Setenv("MODAO_FUSIONCORE_DIR", "")

	pool, err := NewNativeRenderPool(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	const n = 4
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			out := filepath.Join(home, "sf-"+string(rune('a'+idx))+".svg")
			_, errs[idx] = pool.RenderLayer(context.Background(), nil, NativeRenderRequest{
				FileKey: "fkSF", DocPath: docPath, GUID: "1:1", Format: "svg", Scale: 1, OutPath: out, Offline: true,
			}, nil)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent RenderLayer[%d] failed: %v", i, err)
		}
	}
	rawSpawns, err := os.ReadFile(spawnLog)
	if err != nil {
		t.Fatal(err)
	}
	spawns := strings.Count(string(rawSpawns), "spawn")
	if spawns != 1 {
		t.Fatalf("expected singleflight to spawn exactly 1 worker, got %d", spawns)
	}
}
