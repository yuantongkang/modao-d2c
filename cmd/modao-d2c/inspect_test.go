package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yuantongkang/modao-d2c/internal/cli"
	"github.com/yuantongkang/modao-d2c/internal/modao"
)

func TestWriteInspectResultSummary(t *testing.T) {
	var output bytes.Buffer
	dir := t.TempDir()
	resp := modao.DaemonInspectResponse{
		BoardID: "1:2", OutDir: dir, JSXBytes: 40, CSSBytes: 30,
		Spec: &modao.DesignSpec{
			Board: modao.SpecBoard{ID: "1:2"}, Summary: modao.SpecSummary{TotalNodes: 10},
			Tree: &modao.SpecNode{ID: "1:2"},
		},
	}
	for _, summary := range []bool{true, false} {
		output.Reset()
		if err := writeInspectResult(&cli.App{Stdout: &output}, resp, summary); err != nil {
			t.Fatal(err)
		}
		var receipt struct {
			Result struct {
				Spec      *modao.DesignSpec
				Board     modao.SpecBoard
				Summary   modao.SpecSummary
				SpecFiles map[string]string
			}
		}
		if err := json.Unmarshal(output.Bytes(), &receipt); err != nil {
			t.Fatal(err)
		}
		result := receipt.Result
		if summary {
			if result.Spec != nil || result.Board.ID != "1:2" || result.Summary.TotalNodes != 10 || result.SpecFiles["json"] != filepath.Join(dir, "design-spec.json") || result.SpecFiles["css"] != filepath.Join(dir, "raw.css") {
				t.Fatalf("精简回执不正确：%+v", result)
			}
		} else if result.Spec == nil || result.Spec.Tree == nil || result.Spec.Tree.ID != "1:2" {
			t.Fatalf("默认回执应保留图层树：%+v", result)
		}
	}
}

func TestWriteInspectResultSelectedLayers(t *testing.T) {
	var output bytes.Buffer
	root := &modao.SpecNode{ID: "10:1", Children: []*modao.SpecNode{
		{ID: "10:3", X: 112.01, Y: 48.01, W: 100, H: 40, Fills: []string{"#0062ff"}},
		{ID: "10:2", X: 4.01, Y: 48.01, W: 92, H: 40, Radius: "12px", Children: []*modao.SpecNode{
			{ID: "10:4", Text: &modao.SpecText{Text: "未选中的文案"}},
		}},
	}}
	response := modao.DaemonInspectResponse{
		BoardID: root.ID,
		Spec:    &modao.DesignSpec{Board: modao.SpecBoard{ID: root.ID}, Tree: root},
	}
	if err := writeInspectResult(&cli.App{Stdout: &output}, response, false, "10:2", "10:3"); err != nil {
		t.Fatal(err)
	}
	var receipt struct {
		Result struct {
			Board  modao.SpecBoard
			Spec   *modao.DesignSpec
			Layers []inspectLayer
		}
	}
	if err := json.Unmarshal(output.Bytes(), &receipt); err != nil {
		t.Fatal(err)
	}
	result := receipt.Result
	if result.Board.ID != root.ID || result.Spec != nil || len(result.Layers) != 2 {
		t.Fatalf("精选回执不正确：%+v", result)
	}
	first, second := result.Layers[0], result.Layers[1]
	if first.ID != "10:2" || first.W != 92 || first.Radius != "12px" || first.Children != nil || first.Relative != nil || first.Fills == nil || first.Strokes == nil {
		t.Fatalf("第一个图层应明确返回无填充、无描边，并省略子树：%+v", first)
	}
	expected := inspectLayerSpacing{LayerID: first.ID, LeftDelta: 108, HorizontalGap: 16, VerticalGap: -40}
	if second.ID != "10:3" || len(second.Fills) != 1 || second.Fills[0] != "#0062ff" || second.Relative == nil || *second.Relative != expected {
		t.Fatalf("应按参数顺序量距：%+v", second)
	}
	if strings.Contains(output.String(), "未选中的文案") || len(root.Children[1].Children) != 1 {
		t.Fatal("精选回执不应输出无关文案或修改原始图层树")
	}
}

func TestSelectInspectLayersRejectsUnknownAndAmbiguousIDs(t *testing.T) {
	root := &modao.SpecNode{ID: "1:1", Children: []*modao.SpecNode{{ID: "1:2"}, {ID: "1:2"}}}
	for id, expected := range map[string]string{"1:2": "有 2 个图层匹配", "1:3": "找不到图层"} {
		layers, err := selectInspectLayers(root, []string{root.ID, id})
		if layers != nil || err == nil || !strings.Contains(err.Error(), expected) {
			t.Fatalf("%s：得到 %v / %v，预期失败：%s", id, layers, err, expected)
		}
	}
}
