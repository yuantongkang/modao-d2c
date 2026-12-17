package main

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/yuantongkang/modao-d2c/internal/modao"
)

func TestBoardsReuseLookupWithoutReorderingResults(t *testing.T) {
	ids := []string{"2:1", "1:1", "2:1"}
	scope := boardLookupScope(ids, true)
	if !scope.Find || !scope.Children || !slices.Equal(scope.Roots, []string{"1:1", "2:1"}) {
		t.Fatalf("缓存范围应按节点集合归一化：%+v", scope)
	}
	doc := modao.BuildKiwiDoc("test", &modao.KiwiMsg{Nodes: []*modao.KiwiNode{
		{GUID: modao.KiwiGUID{SessionID: 2, LocalID: 1}, Type: "SECTION"},
		{GUID: modao.KiwiGUID{SessionID: 1, LocalID: 1}, Type: "FRAME", HasParent: true, ParentGUID: modao.KiwiGUID{SessionID: 2, LocalID: 1}},
	}})
	nodes, err := locateBoards(t.Context(), doc, ids, true, true)
	if err != nil || len(nodes) != 3 || nodes[0].ID != "2:1" || nodes[1].ID != "1:1" || nodes[2] != nodes[0] {
		t.Fatalf("未按原顺序复用重复节点：%+v，%v", nodes, err)
	}
	if nodes[0].Children == nil || len(*nodes[0].Children) != 1 || (*nodes[0].Children)[0].ID != "1:1" {
		t.Fatal("父节点缺少直属子项")
	}
	if partial, err := locateBoards(t.Context(), doc, []string{"2:1", "9:9"}, true, false); err == nil || partial != nil {
		t.Fatal("节点缺失时应整批失败")
	}
}

func TestBoardsRejectsInvalidFindBeforeLoadingConfig(t *testing.T) {
	t.Setenv("MODAO_D2C_CONFIG", "missing.yaml")
	for _, args := range [][]string{
		{"--find", " "},
		{"--find", "1:2,,1:3"},
		{"--children"},
		{"--find", "1:2", "--text"},
		{"--find", "1:2", "--children", "--filter", "首页"},
		{"--find", "1:2", "--children", "--browser"},
	} {
		app := newApp()
		var stdout, stderr bytes.Buffer
		app.Stdout, app.Stderr = &stdout, &stderr
		code := app.Run(append([]string{"boards"}, args...))
		if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "--") {
			t.Fatalf("参数 %v 应在读取配置前失败，退出码 %d，错误 %s", args, code, stderr.String())
		}
	}
}

func TestLocatedBoardOptionalChildren(t *testing.T) {
	node := &modao.KiwiNodeLocation{ID: "1:2", ChildCount: 3}
	board := locatedBoard{KiwiNodeLocation: node}
	before, err := json.Marshal(node)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := json.Marshal(board); err != nil || !bytes.Equal(got, before) {
		t.Fatalf("默认定位结果被改变：%s，%v", got, err)
	}
	board.Children = &[]modao.SectionChildBoard{}
	if got, err := json.Marshal(board); err != nil || !bytes.Contains(got, []byte(`"children":[]`)) {
		t.Fatalf("无可见子项时应返回空数组：%s，%v", got, err)
	}
}
