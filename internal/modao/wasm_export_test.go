package modao

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/browser/cdp"
	"github.com/yuantongkang/modao-d2c/internal/imageops"
	"github.com/yuantongkang/modao-d2c/internal/session"
)

func TestCollectSubtreeImageHashes(t *testing.T) {
	h1 := "09b0576e59475336eeaf12b28229b1f98a1720cc"
	h2 := "111122223333444455556666777788889999aaaa"
	nRoot := &KiwiNode{GUID: KiwiGUID{SessionID: 10, LocalID: 1}, Type: "FRAME"}
	nRect := &KiwiNode{
		GUID: KiwiGUID{SessionID: 10, LocalID: 2}, Type: "RECTANGLE",
		FillPaints: []KiwiPaint{{Type: "IMAGE", Image: &KiwiImageRef{Hash: h1}}},
	}
	nInst := &KiwiNode{
		GUID: KiwiGUID{SessionID: 10, LocalID: 3}, Type: "INSTANCE",
		SymbolData: &KiwiSymbolData{
			SymbolID: KiwiGUID{SessionID: 20, LocalID: 1},
			SymbolOverrides: []*KiwiNode{{
				StrokePaints: []KiwiPaint{{Type: "IMAGE", Image: &KiwiImageRef{Hash: h2}}},
			}},
		},
	}
	nSym := &KiwiNode{
		GUID: KiwiGUID{SessionID: 20, LocalID: 1}, Type: "SYMBOL",
		FillPaints: []KiwiPaint{{Type: "IMAGE", Image: &KiwiImageRef{Hash: h1}}},
	}
	doc := &KiwiDoc{
		ByID: map[string]*KiwiNode{
			"10:1": nRoot,
			"10:2": nRect,
			"10:3": nInst,
			"20:1": nSym,
		},
		Children: map[string][]*KiwiNode{
			"10:1": {nRect, nInst},
		},
	}
	hashes := CollectSubtreeImageHashes(doc, "10:1")
	if len(hashes) != 2 || hashes[0] != h1 || hashes[1] != h2 {
		t.Fatalf("unexpected hashes: %v", hashes)
	}
}

func TestBuildAutoLayoutDSLParity(t *testing.T) {
	parent := &KiwiNode{
		GUID:                   KiwiGUID{SessionID: 2143, LocalID: 170},
		Type:                   "FRAME",
		StackMode:              "VERTICAL",
		StackPrimarySizing:     "RESIZE_TO_FIT",
		StackCounterSizing:     "FIXED",
		StackCounterAlignItems: "MIN",
		StackSpacing:           10,
	}
	child := &KiwiNode{
		GUID:                    KiwiGUID{SessionID: 2143, LocalID: 175},
		Type:                    "TEXT",
		StackChildCounterSizing: "RESIZE_TO_FIT",
	}
	pAL := buildAutoLayoutDSL(parent, nil)
	if pAL["autoLayoutDirection"] != 2 {
		t.Fatalf("expected autoLayoutDirection=2, got %v", pAL["autoLayoutDirection"])
	}
	if pAL["autoLayoutWidthResize"] != 0 || pAL["autoLayoutHeightResize"] != 1 {
		t.Fatalf("expected parent resize=(0,1), got (%v,%v)", pAL["autoLayoutWidthResize"], pAL["autoLayoutHeightResize"])
	}
	if pAL["autoLayoutCounterAlign"] != "flex-start" || pAL["autoLayoutItemHoriAlign"] != 0 || pAL["autoLayoutAlignType"] != "center" {
		t.Fatalf("unexpected parent align fields: %v", pAL)
	}
	cAL := buildAutoLayoutDSL(child, parent)
	if cAL["autoLayoutWidthResize"] != 2 || cAL["autoLayoutHeightResize"] != 0 {
		t.Fatalf("expected child resize=(2,0), got (%v,%v)", cAL["autoLayoutWidthResize"], cAL["autoLayoutHeightResize"])
	}
}

func TestDocCacheLookupEmptyPageMatchesRecordedPage(t *testing.T) {
	tmp := t.TempDir()
	cfg := DefaultConfig()
	cfg.Paths.Home = tmp
	cache := OpenDocCache(cfg)

	packDir := filepath.Join(tmp, "pack-1")
	target := Target{Name: "2143:147", ID: "2143:147", Size: "120x60", Page: "1.3 案例库+站点 （最新）"}
	d2cDir := filepath.Join(packDir, "d2c", target.DirName())
	designDir := filepath.Join(packDir, "design")
	if err := os.MkdirAll(d2cDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(designDir, 0o755); err != nil {
		t.Fatal(err)
	}
	capRes := D2CCapture{
		Package: D2CPackage{
			JSX: "export default function A(){return <div/>}", CSS: ".a{color:red}",
			Source: "dsl2code-response",
			Binding: Binding{TargetID: "zb-1", RequestID: "req-1", BoardID: target.ID, CaptureEpoch: "epoch-1"},
			JSXBytes: 42, CSSBytes: 14,
			JSXHash: SHA256Bytes([]byte("export default function A(){return <div/>}")),
			CSSHash: SHA256Bytes([]byte(".a{color:red}")),
			CombinedHash: SHA256Bytes([]byte("export default function A(){return <div/>}"), []byte(".a{color:red}")),
		},
		InferredWidth: 120, InferredHeight: 60,
	}
	if err := SaveCaptureDirectory(d2cDir, target, capRes); err != nil {
		t.Fatalf("SaveCaptureDirectory: %v", err)
	}
	img := image.NewNRGBA(image.Rect(0, 0, 120, 60))
	for y := 0; y < 60; y++ {
		for x := 0; x < 120; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 108, G: 108, B: 108, A: 255})
		}
	}
	pngPath := filepath.Join(designDir, target.PNGName())
	rawPath := strings.TrimSuffix(pngPath, ".png") + "-raw.png"
	if err := imageops.WritePNG(pngPath, img); err != nil {
		t.Fatal(err)
	}
	if err := imageops.WritePNG(rawPath, img); err != nil {
		t.Fatal(err)
	}

	rev := DocumentRevision{FileKey: "FileKeyABC", ObjectPoint: "42", RevisionKey: "FileKeyABC:42:100"}
	summary := PackSummary{Status: "ok", PackDir: packDir, Targets: []Target{target}}
	if err := cache.RecordPackTargets(rev, summary); err != nil {
		t.Fatalf("RecordPackTargets: %v", err)
	}

	// Lookup with omitted --page ("") MUST hit!
	lookupTarget := Target{Name: "2143:147", ID: "2143:147", Size: AutoSize, Page: ""}
	entry, ok := cache.LookupTarget(rev, "", lookupTarget, false)
	if !ok {
		t.Fatalf("expected cache hit when --page is omitted")
	}
	if entry.Page != target.Page || entry.Target.Size != "120x60" {
		t.Fatalf("unexpected cached entry: %+v", entry)
	}
	// Lookup with a DIFFERENT explicit page MUST miss!
	if _, ok := cache.LookupTarget(rev, "完全不同的页面", lookupTarget, false); ok {
		t.Fatalf("expected cache miss for mismatched explicit page")
	}
}

type stubMainWorldEditor struct {
	pngBytes []byte
	lastExpr string
}

func (s *stubMainWorldEditor) ID() string                                          { return "stub-editor" }
func (s *stubMainWorldEditor) URL() string                                         { return "https://ps.modao.cc/app/design/stub" }
func (s *stubMainWorldEditor) Call(context.Context, string, any, any) error        { return nil }
func (s *stubMainWorldEditor) Events() <-chan cdp.Event                            { return nil }
func (s *stubMainWorldEditor) Navigate(context.Context, string) error              { return nil }
func (s *stubMainWorldEditor) Screenshot(context.Context, bool) ([]byte, error)    { return nil, nil }
func (s *stubMainWorldEditor) SetViewport(context.Context, cdp.Viewport) error     { return nil }
func (s *stubMainWorldEditor) InjectSession(context.Context, *session.Document) error { return nil }
func (s *stubMainWorldEditor) WaitFor(context.Context, string, time.Duration) error { return nil }
func (s *stubMainWorldEditor) Close(context.Context) error                         { return nil }
func (s *stubMainWorldEditor) Evaluate(_ context.Context, expr string) (json.RawMessage, error) {
	stateJSON, _ := json.Marshal(map[string]any{
		"url": "https://ps.modao.cc/app/design/stub", "readyState": "complete",
		"objectRows": 5, "canvases": 1, "fontsStatus": "loaded",
		"loading": []string{}, "loginMarkers": []string{}, "engineError": false,
	})
	quoted, _ := json.Marshal(string(stateJSON))
	return quoted, nil
}
func (s *stubMainWorldEditor) EvaluateMainWorld(_ context.Context, expr string) (json.RawMessage, error) {
	s.lastExpr = expr
	payload, _ := json.Marshal(map[string]any{
		"ok": true, "modId": "817404", "bytes": len(s.pngBytes),
		"msFind": 1, "msPreload": 2, "msExport": 10,
		"b64": base64.StdEncoding.EncodeToString(s.pngBytes),
	})
	quoted, _ := json.Marshal(string(payload))
	return quoted, nil
}

func makeSolidPNGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 108, G: 108, B: 108, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCaptureScreenshotAndSliceWASMStub(t *testing.T) {
	tmp := t.TempDir()
	png1x := makeSolidPNGBytes(t, 200, 100)
	ed := &stubMainWorldEditor{pngBytes: png1x}
	auto := &Automation{Config: DefaultConfig(), Editor: ed}
	auto.Config.Paths.OutRoot = tmp
	h1 := "09b0576e59475336eeaf12b28229b1f98a1720cc"
	auto.SetBoardImageHashes("2143:147", []string{h1})

	outPath := filepath.Join(tmp, "design", "2143_147.png")
	rawPath, err := auto.CaptureScreenshot(context.Background(), Target{ID: "2143:147", Name: "2143:147", Size: "200x100"}, outPath)
	if err != nil {
		t.Fatalf("CaptureScreenshot WASM failed: %v", err)
	}
	if rawPath != filepath.Join(tmp, "design", "2143_147-raw.png") {
		t.Fatalf("unexpected rawPath: %s", rawPath)
	}
	if !strings.Contains(ed.lastExpr, h1) {
		t.Fatalf("expected image hash %s in WASM preload script", h1)
	}
	info, err := imageops.ValidatePNG(outPath, 200, 100)
	if err != nil || info.Width != 200 || info.Height != 100 {
		t.Fatalf("ValidatePNG failed: %+v %v", info, err)
	}

	// Test ExportSlice 2x PNG via WASM fast path!
	ed.pngBytes = makeSolidPNGBytes(t, 400, 200)
	sliceOut := filepath.Join(tmp, "slices", "layer_2x.png")
	sliceRes, err := auto.ExportSlice(context.Background(), SliceOptions{
		Board:   Target{ID: "2143:147", Name: "2143:147", Size: "200x100"},
		LayerID: "2143:147", Format: "png", Scale: 2, Out: sliceOut,
	})
	if err != nil {
		t.Fatalf("ExportSlice WASM failed: %v", err)
	}
	if sliceRes.Width != 400 || sliceRes.Height != 200 || !sliceRes.PNGValidated || !sliceRes.DimensionsValidated || sliceRes.SourcePath != "wasm:ExportInterface" {
		t.Fatalf("unexpected slice result: %+v", sliceRes)
	}
}

func TestLiveWASMExportProbe(t *testing.T) {
	if os.Getenv("MODAO_LIVE_WASM_PROBE") != "1" {
		t.Skip("set MODAO_LIVE_WASM_PROBE=1 to run live Chrome WASM export probe")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	shareURL := "https://modao.cc/design/share/ExampleShareId123456?item-id=2143:147"
	cfg, err := LoadConfig("")
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	cfg.Browser.ShareURL = shareURL

	// 1. Get image hashes from zero-browser Kiwi cache (<200ms)
	tDoc := time.Now()
	docRes, err := FetchDocumentZeroBrowser(ctx, cfg, nil, shareURL, ZeroBrowserDocOptions{Offline: true})
	if err != nil {
		docRes, err = FetchDocumentZeroBrowser(ctx, cfg, nil, shareURL, ZeroBrowserDocOptions{})
	}
	if err != nil {
		t.Fatalf("FetchDocumentZeroBrowser: %v", err)
	}
	hashes := CollectSubtreeImageHashes(docRes.Doc, "2143:147")
	t.Logf("KiwiDoc loaded in %dms (nodes=%d), image hashes for 2143:147 = %v",
		time.Since(tDoc).Milliseconds(), len(docRes.Doc.Nodes), hashes)

	// Pick a sub-layer inside 2143:147 AND a board on a different page!
	subLayerID := ""
	for _, n := range docRes.Doc.Children["2143:147"] {
		if n != nil && n.Size != nil && n.Size.X > 100 && n.Size.Y > 50 {
			subLayerID = n.ID()
			break
		}
	}
	otherPageBoardID := ""
	otherPageName := ""
	pages := ListPagesFromKiwiDoc(docRes.Doc)
	for _, p := range pages {
		if p.Name == "1.3 案例库+站点 （最新）" {
			continue
		}
		boards, _, _ := BoardsFromKiwiDoc(docRes.Doc, p.Name, nil, "", false)
		for _, b := range boards {
			if n := docRes.Doc.ByID[b.ID]; n != nil && n.Size != nil && n.Size.X >= 200 && n.Size.Y >= 100 && n.Size.X <= 2500 && n.Size.Y <= 2500 {
				otherPageBoardID = b.ID
				otherPageName = p.Name
				break
			}
		}
		if otherPageBoardID != "" {
			break
		}
	}
	t.Logf("Picked subLayerID=%s, otherPageBoardID=%s (page=%q)", subLayerID, otherPageBoardID, otherPageName)

	// 2. Open Chrome editor (NO SelectPage, NO EnsureD2CPlus, NO Shift+2, NO SetViewport!)
	tOpen := time.Now()
	auto, err := Open(ctx, cfg, nil, OpenOptions{Headless: true, Tag: "wasm-probe"})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer auto.Close()
	t.Logf("OpenAutomation cold boot: %dms", time.Since(tOpen).Milliseconds())

	outDir := filepath.Join(os.Getenv("HOME"), ".agents/skills/modao-d2c/runs/20261207-zero-browser/wasm-probe")
	_ = os.MkdirAll(outDir, 0o755)

	// Test A: 2143:147 at 1x PNG (expected 1886x543!)
	res1x, err := auto.ExportLayerWASM(ctx, "2143:147", WASMExportOptions{
		Format:      WASMExportPNG,
		Scale:       1,
		ImageHashes: hashes,
		ContentOnly: true,
	})
	if err != nil {
		t.Fatalf("ExportLayerWASM 1x failed: %v", err)
	}
	p1 := filepath.Join(outDir, "2143_147_1x.png")
	_ = os.WriteFile(p1, res1x.Bytes, 0o644)
	info1, valErr1 := imageops.ValidatePNG(p1, 1886, 543)
	t.Logf("1x PNG: bytes=%d dims=%dx%d valErr=%v modId=%s find=%dms preload=%dms export=%dms total=%dms",
		len(res1x.Bytes), info1.Width, info1.Height, valErr1, res1x.ModID, res1x.FindMS, res1x.PreloadMS, res1x.ExportMS, res1x.TotalMS)

	// Test B: 2143:147 at 1x PNG AGAIN (warm export!)
	resWarm, err := auto.ExportLayerWASM(ctx, "2143:147", WASMExportOptions{
		Format:      WASMExportPNG,
		Scale:       1,
		ImageHashes: hashes,
		ContentOnly: true,
	})
	if err != nil {
		t.Fatalf("ExportLayerWASM warm failed: %v", err)
	}
	t.Logf("Warm 1x PNG: bytes=%d find=%dms preload=%dms export=%dms total=%dms",
		len(resWarm.Bytes), resWarm.FindMS, resWarm.PreloadMS, resWarm.ExportMS, resWarm.TotalMS)

	// Test C: 2143:147 at 2x HD PNG (expected 3772x1086!)
	res2x, err := auto.ExportLayerWASM(ctx, "2143:147", WASMExportOptions{
		Format:      WASMExportPNG,
		Scale:       2,
		ImageHashes: hashes,
		ContentOnly: true,
	})
	if err != nil {
		t.Fatalf("ExportLayerWASM 2x failed: %v", err)
	}
	p2 := filepath.Join(outDir, "2143_147_2x.png")
	_ = os.WriteFile(p2, res2x.Bytes, 0o644)
	info2, valErr2 := imageops.ValidatePNG(p2, 3772, 1086)
	t.Logf("2x PNG: bytes=%d dims=%dx%d valErr=%v total=%dms",
		len(res2x.Bytes), info2.Width, info2.Height, valErr2, res2x.TotalMS)

	// Test D: sub-layer 2x PNG + SVG without any export preset!
	if subLayerID != "" {
		subHashes := CollectSubtreeImageHashes(docRes.Doc, subLayerID)
		resSub, err := auto.ExportLayerWASM(ctx, subLayerID, WASMExportOptions{
			Format:      WASMExportPNG,
			Scale:       2,
			ImageHashes: subHashes,
			ContentOnly: true,
		})
		if err != nil {
			t.Logf("Sub-layer PNG error: %v", err)
		} else {
			pSub := filepath.Join(outDir, fmt.Sprintf("sub_%s_2x.png", SafeName(subLayerID)))
			_ = os.WriteFile(pSub, resSub.Bytes, 0o644)
			img, _ := imageops.DecodePNGBytes(resSub.Bytes)
			t.Logf("Sub-layer %s 2x PNG: bytes=%d dims=%dx%d total=%dms",
				subLayerID, len(resSub.Bytes), img.Bounds().Dx(), img.Bounds().Dy(), resSub.TotalMS)
		}
		resSVG, err := auto.ExportLayerWASM(ctx, subLayerID, WASMExportOptions{
			Format:      WASMExportSVG,
			Scale:       1,
			ContentOnly: true,
		})
		if err != nil {
			t.Logf("Sub-layer SVG error: %v", err)
		} else {
			pSVG := filepath.Join(outDir, fmt.Sprintf("sub_%s.svg", SafeName(subLayerID)))
			_ = os.WriteFile(pSVG, resSVG.Bytes, 0o644)
			t.Logf("Sub-layer %s SVG: bytes=%d total=%dms", subLayerID, len(resSVG.Bytes), resSVG.TotalMS)
		}
	}

	// Test E: Cross-page board WITHOUT switching pages!
	if otherPageBoardID != "" {
		otherHashes := CollectSubtreeImageHashes(docRes.Doc, otherPageBoardID)
		resOther, err := auto.ExportLayerWASM(ctx, otherPageBoardID, WASMExportOptions{
			Format:      WASMExportPNG,
			Scale:       1,
			ImageHashes: otherHashes,
			ContentOnly: true,
		})
		if err != nil {
			t.Logf("Cross-page board %s (%q) error: %v", otherPageBoardID, otherPageName, err)
		} else {
			pOther := filepath.Join(outDir, fmt.Sprintf("other_%s.png", SafeName(otherPageBoardID)))
			_ = os.WriteFile(pOther, resOther.Bytes, 0o644)
			img, _ := imageops.DecodePNGBytes(resOther.Bytes)
			t.Logf("Cross-page board %s (%q): bytes=%d dims=%dx%d preload=%dms export=%dms total=%dms",
				otherPageBoardID, otherPageName, len(resOther.Bytes), img.Bounds().Dx(), img.Bounds().Dy(),
				resOther.PreloadMS, resOther.ExportMS, resOther.TotalMS)
		}
	}
}
