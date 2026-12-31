package modao

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/yuantongkang/modao-d2c/internal/session"
)

func TestEmbeddedKiwiSchemaAndFileInitRoundTrip(t *testing.T) {
	schema, err := DefaultKiwiSchema()
	if err != nil {
		t.Fatalf("DefaultKiwiSchema failed: %v", err)
	}
	if len(schema.Defs) < 200 {
		t.Fatalf("expected >=200 Kiwi defs, got %d", len(schema.Defs))
	}
	for _, mustHave := range []string{"PixsoMsg", "PixsoNode", "Paint", "Color", "GUID", "Effect"} {
		if schema.ByName[mustHave] == nil {
			t.Fatalf("embedded schema missing required def %q", mustHave)
		}
	}

	raw, err := schema.EncodeFileInitSignal(`{"access":"LoadAll","schema_version":"v10.01"}`, 0, 0)
	if err != nil {
		t.Fatalf("EncodeFileInitSignal failed: %v", err)
	}
	msg, err := schema.DecodePixsoMsg(raw)
	if err != nil {
		t.Fatalf("DecodePixsoMsg round-trip failed: %v", err)
	}
	if msg.Type != "SIGNAL" || msg.SignalName != "FileInit" || !strings.Contains(msg.SignalPayload, "LoadAll") {
		t.Fatalf("unexpected decoded FileInit signal: %+v", msg)
	}
}

func TestUnwrapPixsoFrameV1V2V3AndZSTD(t *testing.T) {
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()

	plain := []byte("hello-modao-kiwi-payload-0123456789")
	compressed := enc.EncodeAll(plain, nil)

	// v1: pixso-kw\0\x01 + raw payload
	v1 := append([]byte("pixso-kw\x00\x01"), plain...)
	gotV1, err := UnwrapPixsoFrame(v1)
	if err != nil || !bytes.Equal(gotV1, plain) {
		t.Fatalf("v1 unwrap failed: err=%v got=%q", err, gotV1)
	}

	// v2: pixso-kw\0\x02 + byte(len("compress:zstd")) + "compress:zstd" + zstd
	var v2 bytes.Buffer
	v2.WriteString("pixso-kw\x00\x02")
	v2.WriteByte(byte(len("compress:zstd")))
	v2.WriteString("compress:zstd")
	v2.Write(compressed)
	gotV2, err := UnwrapPixsoFrame(v2.Bytes())
	if err != nil || !bytes.Equal(gotV2, plain) {
		t.Fatalf("v2 unwrap failed: err=%v got=%q", err, gotV2)
	}

	// v3: pixso-kw\0\x03 + byte(offset=16) + "ZSTD" + 1 padding byte + zstd
	var v3 bytes.Buffer
	v3.WriteString("pixso-kw\x00\x03")
	v3.WriteByte(16)
	v3.WriteString("ZSTD")
	v3.WriteByte(0)
	v3.Write(compressed)
	gotV3, err := UnwrapPixsoFrame(v3.Bytes())
	if err != nil || !bytes.Equal(gotV3, plain) {
		t.Fatalf("v3 unwrap failed: err=%v got=%q", err, gotV3)
	}

	// Truncated v3 frame must return error
	if _, err := UnwrapPixsoFrame([]byte("pixso-kw\x00\x03\x99ZSTD")); err == nil {
		t.Fatalf("expected error on out-of-bounds v3 offset")
	}
}

func TestExportFlatStrokeSVG(t *testing.T) {
	line := &KiwiNode{
		GUID: KiwiGUID{SessionID: 1, LocalID: 2}, Type: "VECTOR", Size: &KiwiVec2{X: 162},
		StrokeGeometry: []KiwiPathRef{{BlobIndex: 0}},
		StrokePaints: []KiwiPaint{{Type: "GRADIENT_LINEAR", Stops: []KiwiColorStop{
			{Position: 0, Color: KiwiColor{R: 1, A: 1}},
			{Position: 1, Color: KiwiColor{B: 1, A: 1}},
		}}},
	}
	doc := BuildKiwiDoc("test", &KiwiMsg{Nodes: []*KiwiNode{line}})
	// M 0 0 L 162 0
	doc.Blobs = [][]byte{encodeRectPathBlob(0, 0, 162, 1)[:18]}
	data, w, h, err := ExportNodeSVG(doc, line.ID())
	if err != nil || w != 162 || h != 1 || !strings.Contains(string(data), `viewBox="0.00 -0.50 162.00 1.00"`) ||
		!strings.Contains(string(data), `fill="none" stroke="url(#g1)" stroke-width="1.00"`) {
		t.Fatalf("水平渐变描边导出异常：%s %v", data, err)
	}
	line.Type, line.Size, line.StrokeGeometry, line.StrokeCap = "LINE", &KiwiVec2{Y: 10}, nil, "ROUND"
	data, w, h, err = ExportNodeSVG(doc, line.ID())
	if err != nil || w != 1 || h != 11 || !strings.Contains(string(data), `stroke-linecap="round"`) {
		t.Fatalf("竖直圆头描边导出异常：%s %v", data, err)
	}
}

func TestDecodePathBlobAllCommands(t *testing.T) {
	var buf bytes.Buffer
	writeF32 := func(v float32) {
		var b [4]byte
		binary.LittleEndian.PutUint32(b[:], math.Float32bits(v))
		buf.Write(b[:])
	}
	// M 0 0 L 10 0 Q 20 5 10 10 C 8 12 4 12 0 10 Z
	buf.WriteByte(1)
	writeF32(0)
	writeF32(0)
	buf.WriteByte(2)
	writeF32(10)
	writeF32(0)
	buf.WriteByte(3)
	writeF32(20)
	writeF32(5)
	writeF32(10)
	writeF32(10)
	buf.WriteByte(4)
	writeF32(8)
	writeF32(12)
	writeF32(4)
	writeF32(12)
	writeF32(0)
	writeF32(10)
	buf.WriteByte(0)

	d := DecodePathBlob(buf.Bytes())
	for _, want := range []string{"M 0.00 0.00", "L 10.00 0.00", "Q 20.00 5.00 10.00 10.00", "C 8.00 12.00 4.00 12.00 0.00 10.00", "Z"} {
		if !strings.Contains(d, want) {
			t.Fatalf("decoded path %q missing %q", d, want)
		}
	}
}

func buildSyntheticKiwiDoc() *KiwiDoc {
	var pathBuf bytes.Buffer
	writeF := func(v float32) {
		var b [4]byte
		binary.LittleEndian.PutUint32(b[:], math.Float32bits(v))
		pathBuf.Write(b[:])
	}
	pathBuf.WriteByte(1)
	writeF(0)
	writeF(0)
	pathBuf.WriteByte(2)
	writeF(24)
	writeF(0)
	pathBuf.WriteByte(2)
	writeF(24)
	writeF(24)
	pathBuf.WriteByte(0)

	docNode := &KiwiNode{GUID: KiwiGUID{SessionID: 0, LocalID: 0}, Type: "DOCUMENT", Name: "Doc"}
	pageNode := &KiwiNode{
		GUID: KiwiGUID{SessionID: 0, LocalID: 1}, Type: "CANVAS", Name: "主页面",
		HasParent: true, ParentGUID: KiwiGUID{SessionID: 0, LocalID: 0}, ParentPosition: "!",
	}
	board := &KiwiNode{
		GUID: KiwiGUID{SessionID: 10, LocalID: 1}, Type: "FRAME", Name: "测试画板",
		HasParent: true, ParentGUID: KiwiGUID{SessionID: 0, LocalID: 1}, ParentPosition: "!",
		Size:      &KiwiVec2{X: 800, Y: 400},
		Transform: &KiwiMatrix{M00: 1, M11: 1, M02: 100, M12: 50},
		StackMode: "VERTICAL", StackSpacing: 16, StackPaddingTop: 24, StackPaddingLeft: 24,
		FillPaints: []KiwiPaint{{
			Type: "SOLID", HasVisible: true, Visible: true, HasOpacity: true, Opacity: 1,
			Color: &KiwiColor{R: 1, G: 1, B: 1, A: 1},
		}},
	}
	textNode := &KiwiNode{
		GUID: KiwiGUID{SessionID: 10, LocalID: 2}, Type: "TEXT", Name: "标题",
		HasParent: true, ParentGUID: KiwiGUID{SessionID: 10, LocalID: 1}, ParentPosition: "!",
		Size:      &KiwiVec2{X: 320, Y: 36},
		Transform: &KiwiMatrix{M00: 1, M11: 1, M02: 24, M12: 24},
		FontName:  &KiwiFontName{Family: "HarmonyOS Sans SC", Style: "Bold"},
		FontSize:  24,
		TextData:  &KiwiTextData{Characters: "零浏览器极速采集"},
		FillPaints: []KiwiPaint{{
			Type: "SOLID", HasVisible: true, Visible: true, HasOpacity: true, Opacity: 0.9,
			Color: &KiwiColor{R: 0, G: 0, B: 0, A: 1},
		}},
	}
	vecNode := &KiwiNode{
		GUID: KiwiGUID{SessionID: 10, LocalID: 3}, Type: "VECTOR", Name: "图标A",
		HasParent: true, ParentGUID: KiwiGUID{SessionID: 10, LocalID: 1}, ParentPosition: "\"",
		Size:         &KiwiVec2{X: 24, Y: 24},
		Transform:    &KiwiMatrix{M00: 1, M11: 1, M02: 24, M12: 76},
		FillGeometry: []KiwiPathRef{{WindingRule: "ODD", BlobIndex: 0}},
		FillPaints: []KiwiPaint{{
			Type: "GRADIENT_LINEAR", HasVisible: true, Visible: true, HasOpacity: true, Opacity: 1,
			Transform: &KiwiMatrix{M00: 1, M11: 1},
			Stops: []KiwiColorStop{
				{Position: 0, Color: KiwiColor{R: 1, G: 0.5, B: 0, A: 1}},
				{Position: 1, Color: KiwiColor{R: 0, G: 0.5, B: 1, A: 1}},
			},
		}},
		Effects: []KiwiEffect{{
			Type: "DROP_SHADOW", HasVisible: true, Visible: true, Radius: 8,
			Color: &KiwiColor{R: 0, G: 0, B: 0, A: 0.25}, Offset: &KiwiVec2{X: 0, Y: 4},
		}},
	}
	imgNode := &KiwiNode{
		GUID: KiwiGUID{SessionID: 10, LocalID: 4}, Type: "RECTANGLE", Name: "封面图",
		HasParent: true, ParentGUID: KiwiGUID{SessionID: 10, LocalID: 1}, ParentPosition: "#",
		Size:         &KiwiVec2{X: 200, Y: 120},
		Transform:    &KiwiMatrix{M00: 1, M11: 1, M02: 24, M12: 120},
		CornerRadius: 12,
		FillPaints: []KiwiPaint{{
			Type: "IMAGE", HasVisible: true, Visible: true, HasOpacity: true, Opacity: 1,
			Image:              &KiwiImageRef{Hash: "09b0576e59475336eeaf12b28229b1f98a1720cc", Name: "cover.png"},
			OriginalImageWidth: 1174, OriginalImageHeight: 660,
		}},
	}
	// Component SYMBOL + INSTANCE with text override
	symNode := &KiwiNode{
		GUID: KiwiGUID{SessionID: 20, LocalID: 1}, Type: "SYMBOL", Name: "按钮组件",
		HasParent: true, ParentGUID: KiwiGUID{SessionID: 0, LocalID: 1}, ParentPosition: "\"",
		Size:      &KiwiVec2{X: 120, Y: 40},
		Transform: &KiwiMatrix{M00: 1, M11: 1, M02: 1000, M12: 50},
	}
	symLabel := &KiwiNode{
		GUID: KiwiGUID{SessionID: 20, LocalID: 2}, Type: "TEXT", Name: "按钮文案",
		HasParent: true, ParentGUID: KiwiGUID{SessionID: 20, LocalID: 1}, ParentPosition: "!",
		Size:      &KiwiVec2{X: 80, Y: 20},
		Transform: &KiwiMatrix{M00: 1, M11: 1, M02: 20, M12: 10},
		FontSize:  14,
		TextData:  &KiwiTextData{Characters: "默认文案"},
	}
	instNode := &KiwiNode{
		GUID: KiwiGUID{SessionID: 10, LocalID: 5}, Type: "INSTANCE", Name: "提交按钮",
		HasParent: true, ParentGUID: KiwiGUID{SessionID: 10, LocalID: 1}, ParentPosition: "$",
		Size:      &KiwiVec2{X: 120, Y: 40},
		Transform: &KiwiMatrix{M00: 1, M11: 1, M02: 24, M12: 260},
		SymbolData: &KiwiSymbolData{
			SymbolID: KiwiGUID{SessionID: 20, LocalID: 1},
			SymbolOverrides: []*KiwiNode{{
				GUIDPath: []KiwiGUID{{SessionID: 20, LocalID: 2}},
				TextData: &KiwiTextData{Characters: "立即提交"},
			}},
		},
	}
	// Section container with 2 child frames
	secNode := &KiwiNode{
		GUID: KiwiGUID{SessionID: 30, LocalID: 1}, Type: "SECTION", Name: "第4轮走查",
		HasParent: true, ParentGUID: KiwiGUID{SessionID: 0, LocalID: 1}, ParentPosition: "#",
		Size:      &KiwiVec2{X: 2000, Y: 1000},
		Transform: &KiwiMatrix{M00: 1, M11: 1, M02: 0, M12: 600},
	}
	secChild1 := &KiwiNode{
		GUID: KiwiGUID{SessionID: 30, LocalID: 2}, Type: "FRAME", Name: "子画板1",
		HasParent: true, ParentGUID: KiwiGUID{SessionID: 30, LocalID: 1}, ParentPosition: "!",
		Size: &KiwiVec2{X: 400, Y: 300},
	}
	secChild2 := &KiwiNode{
		GUID: KiwiGUID{SessionID: 30, LocalID: 3}, Type: "FRAME", Name: "子画板2",
		HasParent: true, ParentGUID: KiwiGUID{SessionID: 30, LocalID: 1}, ParentPosition: "\"",
		Size: &KiwiVec2{X: 500, Y: 320},
	}

	return BuildKiwiDoc("v10.01", &KiwiMsg{
		Nodes: []*KiwiNode{docNode, pageNode, board, textNode, vecNode, imgNode, symNode, symLabel, instNode, secNode, secChild1, secChild2},
		Blobs: [][]byte{pathBuf.Bytes()},
	})
}

func TestKiwiToDSLSectionSVGAndDiff(t *testing.T) {
	doc := buildSyntheticKiwiDoc()

	// 1. Pages & O(1) LocateNode & Boards
	pages := ListPagesFromKiwiDoc(doc)
	if len(pages) != 1 || pages[0].Name != "主页面" {
		t.Fatalf("unexpected pages: %+v", pages)
	}
	loc, err := LocateNodeInKiwiDoc(doc, "10:4")
	if err != nil {
		t.Fatal(err)
	}
	if loc.PageName != "主页面" || len(loc.ExpandPath) != 1 || loc.ExpandPath[0] != "10:1" || loc.GlobalLeft != 124 || loc.GlobalTop != 170 {
		t.Fatalf("unexpected LocateNodeInKiwiDoc result: %+v", loc)
	}
	boards, resolvedPage, err := BoardsFromKiwiDoc(doc, "主页面", []string{"30:1"}, "", false)
	if err != nil || resolvedPage != "主页面" || len(boards) < 5 {
		t.Fatalf("BoardsFromKiwiDoc failed: page=%q len=%d err=%v", resolvedPage, len(boards), err)
	}

	// 2. KiwiToDSL -> DesignSpec parity
	dslRes, err := KiwiToDSL(doc, "10:1")
	if err != nil {
		t.Fatalf("KiwiToDSL failed: %v", err)
	}
	if dslRes.Width != 800 || dslRes.Height != 400 || dslRes.PageName != "主页面" {
		t.Fatalf("unexpected dslRes metadata: %+v", dslRes)
	}
	spec, err := BuildDesignSpec(dslRes.DSLBytes)
	if err != nil {
		t.Fatalf("BuildDesignSpec failed: %v", err)
	}
	if spec.Board.ID != "10:1" || len(spec.ImageAssets) != 1 || spec.ImageAssets[0].ImageHash != "09b0576e59475336eeaf12b28229b1f98a1720cc" {
		t.Fatalf("unexpected DesignSpec: %+v", spec)
	}
	md := FormatDesignSpecMarkdown(spec)
	if !strings.Contains(md, "零浏览器极速采集") || !strings.Contains(md, "立即提交") {
		t.Fatalf("expected text and resolved INSTANCE override in DesignSpec MD:\n%s", md)
	}
	// Check RGB normalization in DSL JSON (white 1.0 -> 255, orange stop 0.5 -> 128)
	if !strings.Contains(string(dslRes.DSLBytes), `"r":255`) || !strings.Contains(string(dslRes.DSLBytes), `"g":128`) {
		t.Fatalf("expected normalized 0..255 RGB values in DSL JSON: %s", string(dslRes.DSLBytes))
	}

	// 3. SECTION fast-fail
	_, secErr := KiwiToDSL(doc, "30:1")
	var se *SectionNodesError
	if !errors.As(secErr, &se) || len(se.Children) != 2 {
		t.Fatalf("expected SectionNodesError with 2 children, got: %v", secErr)
	}

	// 4. Lossless SVG export
	svgBytes, w, h, err := ExportNodeSVG(doc, "10:3")
	if err != nil {
		t.Fatalf("ExportNodeSVG failed: %v", err)
	}
	svgStr := string(svgBytes)
	if w != 24 || h != 24 || !strings.Contains(svgStr, "<linearGradient") || !strings.Contains(svgStr, "#FF8000") || !strings.Contains(svgStr, "M 0.00 0.00 L 24.00 0.00 L 24.00 24.00 Z") {
		t.Fatalf("unexpected SVG output:\n%s", svgStr)
	}
	svgOut := filepath.Join(t.TempDir(), "svgs")
	exported, err := ExportBoardVectorSVGs(doc, "10:1", svgOut)
	if err != nil || len(exported) == 0 {
		t.Fatalf("ExportBoardVectorSVGs failed: len=%d err=%v", len(exported), err)
	}
	if _, statErr := os.Stat(exported[0].Path); statErr != nil {
		t.Fatalf("exported SVG file missing: %v", statErr)
	}

	// 5. Quantitative Diff Engine
	doc2 := buildSyntheticKiwiDoc()
	doc2.ByID["10:2"].TextData.Characters = "零浏览器 100x 升级版"
	doc2.ByID["10:2"].FontSize = 28
	doc2.ByID["10:4"].CornerRadius = 20
	doc2.ByID["10:1"].StackSpacing = 24
	diffRep, err := DiffBoardKiwi(doc, doc2, "10:1", "v1", "v2")
	if err != nil {
		t.Fatalf("DiffBoardKiwi failed: %v", err)
	}
	if diffRep.Identical || diffRep.ModifiedCount != 3 {
		t.Fatalf("expected 3 modified nodes, got %+v", diffRep)
	}
	diffMD := FormatBoardDiffMarkdown(diffRep)
	if !strings.Contains(diffMD, "零浏览器 100x 升级版") || !strings.Contains(diffMD, "+4.00px") || !strings.Contains(diffMD, "+8.00px") {
		t.Fatalf("unexpected diff markdown:\n%s", diffMD)
	}
}

func TestZeroBrowserHTTPProtocolsAndSecurity(t *testing.T) {
	var d2cCalls atomic.Int32
	var refreshCalls atomic.Int32
	var gotLang, gotType, gotDetach string

	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/design/web_v1/entry/preview/share123":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"org":           map[string]any{"cid": "org-99"},
				"design_meta":   map[string]any{"file_key": "fk_test_001"},
				"project_basic": map[string]any{"name": "测试项目"},
				"user":          map[string]any{"id": 1},
			})
		case r.URL.Path == "/go-401/oauth/authorize":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "oauth-code-xyz"})
		case r.URL.Path == "/api/user-3rd/login":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"access_token":  "tok-initial-secret",
					"refresh_token": "ref-secret-001",
				},
			})
		case r.URL.Path == "/api/user/user/refresh_token":
			refreshCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"access_token": "tok-refreshed-secret"},
			})
		case r.URL.Path == "/api/pix/file/fk_test_001/access":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"object_point": "123456",
					"modify_at":    "2026-12-07T18:00:00Z",
					"token":        "ws-jwt-never-serialize",
				},
			})
		case r.URL.Path == "/api/pix/d2c/dsl2code":
			n := d2cCalls.Add(1)
			if n == 1 && r.Header.Get("Authorization") == "Bearer tok-initial-secret" {
				// Simulate expired token -> verify automatic refresh + retry!
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if err := r.ParseMultipartForm(4 << 20); err == nil {
				gotLang = r.FormValue("language")
				gotType = r.FormValue("type")
				gotDetach = r.FormValue("is_detach_instance")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"taskId": "task-zb-1",
					"code": map[string]any{
						"pages": []map[string]any{
							{"guid": "10:1", "path": "index.jsx", "code": "export default function Demo(){ return <div/>; }"},
							{"guid": "10:1", "path": "index.css", "code": ".demo { color: #fff; }"},
						},
					},
				},
			})
		case r.URL.Path == "/api/pix/version/fk_test_001":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": []map[string]any{
					{"id": "v100", "file_key": "fk_test_001", "type": 1, "name": "首版发布", "object_point": "100", "created_at": "2026-12-01T10:00:00+08:00", "user": map[string]any{"nick_name": "设计师A"}},
					{"id": "v200", "file_key": "fk_test_001", "type": 2, "name": "终稿走查", "object_point": "200", "created_at": "2026-12-07T10:00:00+08:00", "user": map[string]any{"nick_name": "设计师B"}},
				},
			})
		case r.URL.Path == "/api/comment/Pixso/fk_test_001/comments":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"comments": []map[string]any{
						{
							"id": 1, "order_id": 1, "author": 101, "parent_id": 0, "status": 0,
							"content": "按钮圆角改成 12px", "create_at": "2026-12-07T11:00:00+08:00",
							"client_meta": map[string]any{"root": "0:1", "anchor": "10:1", "position": map[string]any{"x": 100, "y": 200}},
						},
						{
							"id": 2, "order_id": 1, "author": 102, "parent_id": 1, "status": 0,
							"content": "已修改", "create_at": "2026-12-07T11:05:00+08:00",
						},
					},
					"user_info": []map[string]any{
						{"user_id": 101, "nick_name": "产品经理"},
						{"user_id": 102, "nick_name": "设计师B"},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	home := t.TempDir()
	cfg := DefaultConfig()
	cfg.Paths.Home = home
	cfg.Paths.Session = filepath.Join(home, "auth", "session.json")
	cfg.Browser.Origins = []string{srv.URL, "https://modao.cc", "https://ps.modao.cc"}
	cfg.Browser.ShareURL = "https://modao.cc/design/share/share123"
	if err := os.MkdirAll(filepath.Dir(cfg.Paths.Session), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.Paths.Session, []byte(`{"cookies":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	auth := &session.Document{
		Origins: []session.OriginState{
			{Origin: "https://modao.cc"},
			{Origin: "https://ps.modao.cc"},
		},
		Cookies: []session.Cookie{{Name: "sid", Value: "test-cookie", Domain: ".modao.cc", Path: "/"}},
	}

	// 1. DocumentRevision must NEVER serialize wsToken into JSON!
	fc := &FreshnessClient{ModaoOrigin: srv.URL, PixOrigin: srv.URL, HTTPClient: srv.Client()}
	rev, err := fc.Check(context.Background(), cfg, auth, cfg.Browser.ShareURL)
	if err != nil {
		t.Fatalf("FreshnessClient.Check failed: %v", err)
	}
	revJSON, _ := json.Marshal(rev)
	if strings.Contains(string(revJSON), "ws-jwt-never-serialize") {
		t.Fatalf("SECURITY VIOLATION: wsToken leaked in DocumentRevision JSON: %s", string(revJSON))
	}
	if rev.wsToken != "ws-jwt-never-serialize" {
		t.Fatalf("expected in-memory wsToken to be populated")
	}

	// 2. CallDSL2CodeZeroBrowser: exercises OAuth acquire + 401 refresh retry + multipart fields + BindD2CResponse
	doc := buildSyntheticKiwiDoc()
	dslRes, err := KiwiToDSL(doc, "10:1")
	if err != nil {
		t.Fatal(err)
	}
	capRes, err := CallDSL2CodeZeroBrowser(context.Background(), cfg, auth, cfg.Browser.ShareURL, "10:1", dslRes, ZeroBrowserD2COptions{
		Language: "react", ModOrigin: srv.URL, PixOrigin: srv.URL,
	})
	if err != nil {
		t.Fatalf("CallDSL2CodeZeroBrowser failed: %v", err)
	}
	if refreshCalls.Load() < 1 || d2cCalls.Load() != 2 {
		t.Fatalf("expected 401 refresh retry (refresh=%d d2c=%d)", refreshCalls.Load(), d2cCalls.Load())
	}
	if gotLang != "react" || gotType != "json" || gotDetach != "false" {
		t.Fatalf("unexpected multipart fields: lang=%q type=%q detach=%q", gotLang, gotType, gotDetach)
	}
	if capRes.Package.Source != "dsl2code-response" || capRes.Package.JSXBytes == 0 || capRes.Package.CSSBytes == 0 {
		t.Fatalf("unexpected D2C package: %+v", capRes.Package)
	}
	// Verify token cache file permissions are 0600
	tokPath := pixsoTokenCachePath(cfg)
	if info, statErr := os.Stat(tokPath); statErr != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatalf("expected private token cache at %s, got err=%v", tokPath, statErr)
	}

	// 3. Zero-browser version listing & matching
	vList, err := ListVersionsZeroBrowser(context.Background(), cfg, auth, cfg.Browser.ShareURL, ZeroBrowserHistoryOptions{
		ModOrigin: srv.URL, PixOrigin: srv.URL,
	})
	if err != nil || vList.Total != 2 || vList.Versions[0].ID != "v200" {
		t.Fatalf("ListVersionsZeroBrowser failed: res=%+v err=%v", vList, err)
	}
	prevVer, err := MatchZeroBrowserVersion(vList.Versions, "prev")
	if err != nil || prevVer.ID != "v100" {
		t.Fatalf("MatchZeroBrowserVersion(prev) failed: %+v %v", prevVer, err)
	}
}
