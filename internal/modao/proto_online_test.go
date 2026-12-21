package modao

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yuantongkang/modao-d2c/internal/session"
)

func buildCompactSnapshotProtoArchive(t *testing.T) []byte {
	t.Helper()
	// Base86 counts: "("=0, ")"=1, "*"=2, "+"=3
	var chunk0 bytes.Buffer
	zw := gzip.NewWriter(&chunk0)
	_, _ = zw.Write([]byte(strings.Join([]string{
		"@@R )\t{}",
		"@@M *\t{}",
		"B@main )\t{\"T\":\")\",\"B\":\"*\"}",
		"folder1 )\t{\"T\":\")\",\"B\":\")\",\"N\":\"租客\",\"aF\":\"h\"}",
		"page1 )\t{\"T\":\")\",\"B\":\")\",\"N\":\"消息\",\"aF\":\"(\",\"dWH\":\"" + encodeProtoPair(428, 926) + "\"}",
		"canvas1 *\t{\"T\":\"*\",\"N\":\"消息-全部\",\"wh\":\"" + encodeProtoPair(428, 926) + "\",\"fill\":\"h ( wTRu7\"}",
		"rect1\t{\"T\":\"M\",\"N\":\"标题栏\",\"Z\":\"(\",\"xy\":\"" + encodeProtoPair(214, 44) + "\",\"wh\":\"" + encodeProtoPair(428, 88) + "\",\"o\":\"3_\",\"fill\":\"h ( #3366FF\"}",
		"txt1\t{\"T\":\"x\",\"N\":\"标题\",\"Z\":\")\",\"xy\":\"" + encodeProtoPair(214, 44) + "\",\"wh\":\"" + encodeProtoPair(80, 24) + "\",\"o\":\"3_\",\"b/#000000\":[\"\",\"消息\",[\"fontsize-18\"]]}",
		"B@trash )\t{\"T\":\")\",\"B\":\"+\"}",
		"trashPage )\t{\"T\":\")\",\"B\":\")\",\"N\":\"已删除\"}",
		"trashCanvas\t{\"T\":\"*\",\"N\":\"废稿\",\"wh\":\"" + encodeProtoPair(100, 100) + "\"}",
	}, "\n") + "\n"))
	_ = zw.Close()

	var chunk1 bytes.Buffer
	chunk1.WriteString(",@prefix\r")
	chunk1.WriteString("A canvas1\t{\"mc\":\"tpl1\"}\r")

	chunks := [][]byte{chunk0.Bytes(), chunk1.Bytes()}
	lengths := []int{len(chunks[0]), len(chunks[1])}
	header, err := json.Marshal([]any{nil, nil, nil, nil, lengths})
	if err != nil {
		t.Fatal(err)
	}
	raw := make([]byte, 4+len(header))
	binary.BigEndian.PutUint32(raw[:4], uint32(len(header)))
	copy(raw[4:], header)
	raw = append(raw, chunks[0]...)
	raw = append(raw, chunks[1]...)
	return raw
}

func TestProtoCompactSnapshotAndNestedFolderInspect(t *testing.T) {
	raw := buildCompactSnapshotProtoArchive(t)
	project, err := parsePrototypeArchive(raw)
	if err != nil {
		t.Fatalf("parsePrototypeArchive failed: %v", err)
	}
	if len(project.Pages) != 1 {
		t.Fatalf("expected 1 canvas under B@main (excluding B@trash), got %+v", project.Pages)
	}
	page := project.Pages[0]
	if page.ID != "canvas1" || page.Name != "消息-全部" || page.PageName != "消息" || page.PagePath != "租客/消息" || page.Width != 428 || page.Height != 926 {
		t.Fatalf("unexpected page metadata: %+v", page)
	}
	project.Title = "租房小程序"
	inspected, err := project.Inspect("canvas1")
	if err != nil {
		t.Fatalf("Inspect failed: %v", err)
	}
	if !inspected.ZeroBrowser || inspected.SourcePath != "proto2:flpak" || inspected.Title != "租房小程序" || inspected.PagePath != "租客/消息" {
		t.Fatalf("unexpected inspect header: %+v", inspected)
	}
	if inspected.Text != "消息" || len(inspected.Layers) != 2 {
		t.Fatalf("unexpected inspect layers/text: text=%q layers=%+v", inspected.Text, inspected.Layers)
	}
	if inspected.Layers[0].Type != "rect" || inspected.Layers[0].X != 0 || inspected.Layers[0].Y != 0 || inspected.Layers[0].Fill != "#3366FF" {
		t.Fatalf("unexpected first layer: %+v", inspected.Layers[0])
	}
	if inspected.Layers[1].Type != "text" || inspected.Layers[1].Text != "消息" {
		t.Fatalf("unexpected second layer: %+v", inspected.Layers[1])
	}
}

func writeTestProtoConfig(t *testing.T, serverURL string) Config {
	t.Helper()
	dir := t.TempDir()
	sessionPath := filepath.Join(dir, "session.json")
	doc := &session.Document{
		Origin: "https://modao.cc",
		Origins: []session.OriginState{
			{Origin: "https://ps.modao.cc"},
		},
		Cookies: []session.Cookie{
			{Name: "modao_session", Value: "test-cookie-value", Domain: ".modao.cc", Path: "/"},
		},
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sessionPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.Paths.Home = dir
	cfg.Paths.Session = sessionPath
	return cfg
}

func TestFetchProtoEditorBoardsAndProjectZeroBrowser(t *testing.T) {
	archive := buildCompactSnapshotProtoArchive(t)
	var seenPaths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPaths = append(seenPaths, r.URL.Path)
		if !strings.Contains(r.Header.Get("Cookie"), "modao_session=test-cookie-value") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/upper/web_v1/basics/pb123":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"project_basic":{"cid":"pb123","name":"租房小程序"},"project_metas":[{"cid":"pm999","type":"proto2"}]}`))
		case "/flpak/ww-p2meta/pm999":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[
				["B@main","@@M",{"type":"rResBunch","bunch":"rbMain"}],
				["folder1","B@main",{"type":"rResBunch","bunch":"rbPage","name":"租客","asFolder":true}],
				["page1","folder1",{"type":"rResBunch","bunch":"rbPage","name":"消息","asFolder":false,"deviceW":428,"deviceH":926}],
				["canvas1","page1",{"type":"rResCanvas","name":"消息-全部","w":428,"h":926,"order":0}],
				["canvas2","page1",{"type":"rResCanvas","name":"消息-状态 2","order":1}],
				["B@trash","@@M",{"type":"rResBunch","bunch":"rbTrash"}],
				["trashPage","B@trash",{"type":"rResBunch","bunch":"rbPage","name":"回收站"}],
				["trashCanvas","trashPage",{"type":"rResCanvas","name":"废稿","w":100,"h":100}]
			]`))
		case "/flpak/w-pakget/pm999":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(archive)
		case "/api/upper/web_v1/basics/pb403":
			w.WriteHeader(http.StatusForbidden)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	origBase := protoEditorBaseURL
	origClient := protoEditorHTTPClient
	protoEditorBaseURL = server.URL
	protoEditorHTTPClient = server.Client()
	t.Cleanup(func() {
		protoEditorBaseURL = origBase
		protoEditorHTTPClient = origClient
	})

	cfg := writeTestProtoConfig(t, server.URL)
	link := "https://modao.cc/proto/design/pb123?type=combo_group&mt=should_not_be_used"

	inv, err := FetchProtoEditorBoardsZeroBrowser(context.Background(), cfg, link)
	if err != nil {
		t.Fatalf("FetchProtoEditorBoardsZeroBrowser failed: %v", err)
	}
	if inv.ProjectID != "pb123" || inv.ProjectName != "租房小程序" || inv.MetaCID != "pm999" {
		t.Fatalf("unexpected inventory meta: %+v", inv)
	}
	if len(inv.Pages) != 1 || inv.Pages[0].Path != "租客/消息" || inv.Pages[0].BoardCount != 2 {
		t.Fatalf("unexpected pages: %+v", inv.Pages)
	}
	if len(inv.Boards) != 2 || inv.Boards[0].ID != "canvas1" || inv.Boards[1].ID != "canvas2" || inv.Boards[1].Width != 428 || inv.Boards[1].Height != 926 {
		t.Fatalf("unexpected boards (including parent size fallback): %+v", inv.Boards)
	}

	project, err := LoadProtoEditorProject(context.Background(), cfg, link)
	if err != nil {
		t.Fatalf("LoadProtoEditorProject failed: %v", err)
	}
	if project.Title != "租房小程序" || len(project.Pages) != 1 {
		t.Fatalf("unexpected loaded project: title=%q pages=%+v", project.Title, project.Pages)
	}
	outPNG := filepath.Join(t.TempDir(), "proto.png")
	sliceRes, err := project.ExportPNG(context.Background(), SliceOptions{
		Board:  Target{ID: "canvas1"},
		Out:    outPNG,
		Format: "png",
		Scale:  1,
		GoOnly: true,
	})
	if err != nil {
		t.Fatalf("ExportPNG failed: %v", err)
	}
	if !sliceRes.PNGValidated || !sliceRes.DimensionsValidated || sliceRes.Width != 428 || sliceRes.Height != 926 {
		t.Fatalf("unexpected slice result: %+v", sliceRes)
	}

	if _, err := FetchProtoEditorBoardsZeroBrowser(context.Background(), cfg, "https://modao.cc/proto/design/pb403"); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("expected HTTP 403 error, got %v", err)
	}
	for _, p := range seenPaths {
		if strings.Contains(p, "should_not_be_used") {
			t.Fatalf("mt query leaked into API request: %s", p)
		}
	}
}
