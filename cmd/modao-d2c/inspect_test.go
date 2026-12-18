package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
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
