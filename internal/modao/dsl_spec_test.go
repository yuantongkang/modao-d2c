package modao

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"mime/multipart"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/browser/cdp"
)

func buildMultipartDSL(t *testing.T, payload any) []byte {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, err := w.CreateFormFile("file", "dsl.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestInspectDSLPayloadDetectsSectionFastFail(t *testing.T) {
	multi := buildMultipartDSL(t, map[string]any{
		"pixTreeDslNodes": []any{
			map[string]any{"guid": "2143:182", "name": "首页", "type": "FRAME", "width": 375.0, "height": 812.0, "parentGuid": "2144:6"},
			map[string]any{"guid": "2143:200", "name": "详情", "type": "FRAME", "width": 375.0, "height": 900.0, "parentGuid": "2144:6"},
		},
	})
	insp := InspectDSLPayload(multi, "2144:6")
	if !insp.IsSection || insp.Bound {
		t.Fatalf("expected Section fast-fail, got %+v", insp)
	}
	if len(insp.SectionChildren) != 2 || insp.SectionChildren[0].ID != "2143:182" || insp.SectionChildren[1].Width != 375 {
		t.Fatalf("unexpected section children: %+v", insp.SectionChildren)
	}
	errMsg := (&SectionNodesError{BoardID: "2144:6", Children: insp.SectionChildren}).Error()
	if !strings.Contains(errMsg, "2143:182") || !strings.Contains(errMsg, "分区(Section)") {
		t.Fatalf("unexpected section error message: %s", errMsg)
	}

	singleSection := buildMultipartDSL(t, map[string]any{
		"pixTreeDslNodes": []any{
			map[string]any{
				"guid": "2144:6", "name": "第四轮走查", "type": "SECTION", "width": 2400.0, "height": 1200.0,
				"childNode": []any{
					map[string]any{"guid": "2143:182", "name": "首页", "type": "FRAME", "width": 375.0, "height": 812.0},
				},
			},
		},
	})
	insp2 := InspectDSLPayload(singleSection, "2144:6")
	if !insp2.IsSection || len(insp2.SectionChildren) != 1 || insp2.SectionChildren[0].ID != "2143:182" {
		t.Fatalf("expected single SECTION node fast-fail, got %+v", insp2)
	}
}

func TestBuildDesignSpecQuantizesTreeAndAssets(t *testing.T) {
	dslJSON := []byte(`{
		"pixTreeDslNodes": [{
			"guid": "2143:147",
			"name": "精选案例",
			"type": "FRAME",
			"globalLeft": 100,
			"globalTop": 200,
			"width": 751,
			"height": 314,
			"cornerRadius": 28,
			"fillPaints": [{"type": "SOLID", "color": {"r": 1, "g": 1, "b": 1, "a": 0.8}}],
			"autoLayout": {"stackMode": "HORIZONTAL", "stackSpacing": 10, "stackVerticalPadding": 32, "stackHorizontalPadding": 25},
			"childNode": [
				{
					"guid": "2143:148",
					"name": "标题",
					"type": "PARAGRAPH",
					"parentGuids": ["2143:147"],
					"globalLeft": 125,
					"globalTop": 232,
					"width": 300,
					"height": 28,
					"nodeText": "AI 赋能案例",
					"fontFamily": "PingFang SC",
					"fontSize": 20,
					"fontWeight": 600,
					"lineHeightNumber": 28,
					"lineHeightUnit": "PIXELS",
					"fillPaints": [{"type": "SOLID", "color": {"r": 0, "g": 0, "b": 0, "a": 0.85}}]
				},
				{
					"guid": "2143:149",
					"name": "封面",
					"type": "RECTANGLE",
					"parentGuids": ["2143:147"],
					"globalLeft": 450,
					"globalTop": 232,
					"width": 360,
					"height": 220,
					"rectangleTopLeftCornerRadius": 12,
					"rectangleTopRightCornerRadius": 10,
					"rectangleBottomRightCornerRadius": 10,
					"rectangleBottomLeftCornerRadius": 2,
					"fillPaints": [{"type": "IMAGE", "image": {"hash": "0034e7eb68e6a48940d242d8ff367cda25952cd4"}}]
				}
			]
		}]
	}`)

	spec, err := BuildDesignSpec(dslJSON)
	if err != nil {
		t.Fatal(err)
	}
	if spec.Board.ID != "2143:147" || spec.Board.Width != 751 || spec.Summary.TotalNodes != 3 {
		t.Fatalf("unexpected board/summary: %+v %+v", spec.Board, spec.Summary)
	}
	if len(spec.ImageAssets) != 1 || spec.ImageAssets[0].ImageHash != "0034e7eb68e6a48940d242d8ff367cda25952cd4" {
		t.Fatalf("expected 1 image asset, got %+v", spec.ImageAssets)
	}
	titleNode := spec.Tree.Children[0]
	if titleNode.X != 25 || titleNode.Y != 32 || titleNode.Text == nil || titleNode.Text.FontSize != 20 {
		t.Fatalf("unexpected title quantization: %+v", titleNode)
	}
	coverNode := spec.Tree.Children[1]
	if coverNode.Radius != "12px 10px 10px 2px" {
		t.Fatalf("expected 4-corner radius, got %q", coverNode.Radius)
	}
	md := FormatDesignSpecMarkdown(spec)
	if !strings.Contains(md, "2143:147") || !strings.Contains(md, "0034e7eb68e6a48940d242d8ff367cda25952cd4") || !strings.Contains(md, "pos=(25,32)") {
		t.Fatalf("markdown missing expected quantized facts:\n%s", md)
	}
}

func TestWatchD2CFailsFastOnSectionPayload(t *testing.T) {
	page := newAutomationTestPage()
	evidenceCh := make(chan D2CResponseEvidence, 1)
	errCh := make(chan error, 1)
	diag := &d2cWatchDiagnostics{started: make(chan struct{})}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	go (&Automation{}).watchD2C(ctx, page, "2144:6", "ep-1", evidenceCh, errCh, diag)
	<-diag.started

	postBody := buildMultipartDSL(t, map[string]any{
		"pixTreeDslNodes": []any{
			map[string]any{"guid": "2143:182", "name": "子板A", "type": "FRAME", "width": 375.0, "height": 812.0},
			map[string]any{"guid": "2143:183", "name": "子板B", "type": "FRAME", "width": 375.0, "height": 812.0},
		},
	})
	params, _ := json.Marshal(map[string]any{
		"requestId": "req-section-1",
		"wallTime":  float64(time.Now().Add(time.Second).UnixNano()) / 1e9,
		"request": map[string]any{
			"url":      "https://ps.modao.cc/api/pix/d2c/dsl2code",
			"postData": string(postBody),
		},
	})
	started := time.Now()
	page.events <- cdp.Event{Method: "Network.requestWillBeSent", SessionID: "s1", Params: params}

	select {
	case err := <-errCh:
		var secErr *SectionNodesError
		if !errors.As(err, &secErr) || len(secErr.Children) != 2 {
			t.Fatalf("expected SectionNodesError with 2 children, got %T: %v", err, err)
		}
		if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
			t.Fatalf("section fast-fail too slow: %s", elapsed)
		}
	case <-time.After(time.Second):
		t.Fatal("watchD2C did not fast-fail on Section payload")
	}
}

func TestSaveCaptureDirectoryPersistsDSLAndSpec(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "board")
	jsx := "<div className=\"a\" />\n"
	css := ".a { width: 100px; }\n"
	binding := Binding{TargetID: "t1", RequestID: "r1", BoardID: "10:20", CaptureEpoch: "ep1"}
	capture := D2CCapture{
		Package: D2CPackage{
			JSX: jsx, CSS: css, Source: "dsl2code-response", Binding: binding,
			CombinedHash: SHA256Bytes([]byte(jsx), []byte(css)),
		},
		RawDSL: []byte(`{"pixTreeDslNodes":[{"guid":"10:20","name":"Card","type":"FRAME","width":100,"height":50}]}`),
	}
	if err := SaveCaptureDirectory(dir, Target{ID: "10:20", Name: "Card"}, capture); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"raw.txt", "raw.css", "meta.json", "dsl.json", "design-spec.json", "design-spec.md"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.Size() == 0 {
			t.Fatalf("expected non-empty %s, err=%v", name, err)
		}
	}
}
