package modao

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestResponsiveToolbar(t *testing.T) {
	spec, err := BuildDesignSpec([]byte(`{"pixTreeDslNodes":[{
 "guid":"bar","width":200,"height":40,"autoLayout":{"stackMode":"HORIZONTAL","autoLayoutPrimaryAlign":"space-between","autoLayoutCounterAlign":"center","autoLayoutPaddingLeft":10,"autoLayoutPaddingRight":10},
 "childNode":[
 {"guid":"badge","globalLeft":184,"globalTop":1,"width":12,"height":12,"horizontalConstraint":"MAX","autoLayout":{"autoLayoutItemAbsolutePos":true}},
 {"guid":"right","globalLeft":170,"globalTop":10,"width":20,"height":20},
 {"guid":"left","globalLeft":10,"globalTop":10,"width":60,"height":20}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	var saved DesignSpec
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	for _, responsive := range []bool{false, true} {
		g, err := GenerateWebCode(t.Context(), &saved, "", nil, responsive)
		if err != nil {
			t.Fatal(err)
		}
		css := string(g.Files["styles.css"])
		if len(g.Warnings) > 0 || strings.Count(css, "position: absolute;") != 1 || !strings.Contains(css, "justify-content: space-between;") || !strings.Contains(css, "isolation: isolate;\n}") || !strings.Contains(css, "z-index: 3;") {
			t.Fatal(css, g.Warnings)
		}
		if strings.Contains(css, "right: 4px;") != responsive || strings.Contains(css, "inline-size: 100%;") != responsive || strings.Contains(css, "left: 184px;") == responsive {
			t.Fatal(css)
		}
	}
}

func TestResponsiveConstraints(t *testing.T) {
	for _, tc := range []struct{ mode, want string }{{"STRETCH", "right: 50px;"}, {"CENTER", "left: calc(50% - 30px);"}, {"SCALE", "inline-size: 30.000000%;"}, {"MIN", "left: 20px;"}} {
		root := &SpecNode{ID: "frame", W: 100, H: 100, Children: []*SpecNode{{ID: "item", X: 20, W: 30, H: 30, HorizontalConstraint: tc.mode}}}
		g, err := GenerateWebCode(t.Context(), &DesignSpec{SchemaVersion: 1, Tree: root}, "", nil, true)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(g.Files["styles.css"], []byte(tc.want)) {
			t.Fatal(tc.mode, string(g.Files["styles.css"]))
		}
	}
}

func TestKiwiFlexFillAndOverlay(t *testing.T) {
	p := &KiwiNode{Type: "FRAME", StackMode: "VERTICAL", StackPrimaryAlignItems: "CENTER", AutoLayoutReverseDraw: true}
	child := &KiwiNode{StackChildCounterSizing: "RESIZE_TO_FIT"}
	l := extractAutoLayout(buildAutoLayoutDSL(p, nil))
	item := extractAutoLayout(buildAutoLayoutDSL(child, p))
	if !l.ReverseDraw || !item.FillWidth {
		t.Fatal(l, item)
	}
	root := &SpecNode{ID: "box", W: 100, H: 100, Layout: l, Children: []*SpecNode{{ID: "item", Layout: item, Y: 40, W: 100, H: 20}}}
	g, err := GenerateWebCode(t.Context(), &DesignSpec{SchemaVersion: 1, Tree: root}, "", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	css := string(g.Files["styles.css"])
	if !strings.Contains(css, "align-self: stretch;") || !strings.Contains(css, "justify-content: center;") {
		t.Fatal(css)
	}
	l.Primary = "center;}@import url(a)"
	if _, dir, _ := webFlow(root); dir != "" {
		t.Fatal("不应使用未知对齐方式")
	}
}

func TestWebCodeGeometry(t *testing.T) {
	a := &SpecNode{ID: "a", X: 55, Y: 22, W: 20, H: 10, Fills: []string{"#102030"}}
	b := &SpecNode{ID: "b", X: 55, Y: 35.5, W: 20, H: 10, Fills: a.Fills}
	root := &SpecNode{ID: "root", X: 50, Y: 20, W: 30, H: 40, Children: []*SpecNode{b, a}, Layout: &SpecAutoLayout{Mode: "VERTICAL", Gap: 3.5, PaddingTop: 2}}
	spec := &DesignSpec{SchemaVersion: 1, Tree: root}
	generate := func() *CodeBundle {
		t.Helper()
		g, err := GenerateWebCode(t.Context(), spec, "", nil, false)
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
		if _, err := GenerateWebCode(t.Context(), spec, id, nil, false); err == nil {
			t.Fatal(id)
		}
	}
	root.Children = append(root.Children, nil)
	if _, err := GenerateWebCode(t.Context(), spec, "", nil, false); err == nil {
		t.Fatal("应拒绝空节点")
	}
}
