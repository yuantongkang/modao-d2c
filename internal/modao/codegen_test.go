package modao

import (
	"bytes"
	"strings"
	"testing"
)

func TestWebCodeGeometry(t *testing.T) {
	a := &SpecNode{ID: "a", X: 55, Y: 22, W: 20, H: 10, Fills: []string{"#102030"}}
	b := &SpecNode{ID: "b", X: 55, Y: 35.5, W: 20, H: 10, Fills: a.Fills}
	root := &SpecNode{ID: "root", X: 50, Y: 20, W: 30, H: 40, Children: []*SpecNode{b, a}, Layout: &SpecAutoLayout{Mode: "VERTICAL", Gap: 3.5, PaddingTop: 2}}
	spec := &DesignSpec{SchemaVersion: 1, Tree: root}
	generate := func() *CodeBundle {
		t.Helper()
		g, err := GenerateWebCode(t.Context(), spec, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	g := generate()
	css := string(g.Files["styles.css"])
	if !strings.Contains(css, "flex-direction: column") || !strings.Contains(css, "align-items: center") || strings.Count(css, "var(--color-1)") != 2 || g.Tokens != 3 {
		t.Fatal(css)
	}
	if root.Children[0] != b {
		t.Fatal("不应修改规范树")
	}
	for file, data := range generate().Files {
		if !bytes.Equal(g.Files[file], data) {
			t.Fatal(file)
		}
	}
	b.Y = 29.5
	fallback := generate()
	css = string(fallback.Files["styles.css"])
	if len(fallback.Warnings) != 1 || !strings.Contains(css, "top: 9.5px") || !strings.Contains(css, "left: 5px") || strings.Contains(css, "display: flex") {
		t.Fatal(css)
	}
	b.ID = a.ID
	for _, id := range []string{"missing", "a"} {
		if _, err := GenerateWebCode(t.Context(), spec, id, nil); err == nil {
			t.Fatal(id)
		}
	}
	root.Children = append(root.Children, nil)
	if _, err := GenerateWebCode(t.Context(), spec, "", nil); err == nil {
		t.Fatal("应拒绝空节点")
	}
}
