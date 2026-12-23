package modao

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestFindVisibleChildrenScope(t *testing.T) {
	doc := buildSyntheticKiwiDoc()
	section := doc.ByID["30:1"]
	for _, child := range []*KiwiNode{
		{GUID: KiwiGUID{SessionID: 30, LocalID: 4}, HasParent: true, ParentGUID: section.GUID, HasVisible: true, Visible: false},
		{GUID: KiwiGUID{SessionID: 30, LocalID: 5}, HasParent: true, ParentGUID: section.GUID, InternalOnly: true},
		{GUID: KiwiGUID{SessionID: 30, LocalID: 6}, HasParent: true, ParentGUID: KiwiGUID{SessionID: 30, LocalID: 2}, Type: "TEXT"},
	} {
		doc.Nodes = append(doc.Nodes, child)
	}
	doc = BuildKiwiDoc(doc.SchemaVersion, &KiwiMsg{Nodes: doc.Nodes})
	scope := KiwiScope{Find: true, Roots: []string{"30:1", "10:2"}}
	plain, _ := scope.selectNodes(doc)
	scope.Children = true
	selected, blobs := scope.selectNodes(doc)
	if plain[doc.ByID["30:2"]] || selected[doc.ByID["30:6"]] || selected[doc.ByID["10:3"]] || len(blobs) != 0 {
		t.Fatal("精确定位不应额外加载孙层、同级图层或素材")
	}
	var nodes []*KiwiNode
	for _, node := range doc.Nodes {
		if selected[node] {
			nodes = append(nodes, node)
		}
	}
	subset := BuildKiwiDoc(doc.SchemaVersion, &KiwiMsg{Nodes: nodes})
	want := []SectionChildBoard{
		{ID: "30:3", Name: "子画板2", Type: "FRAME", Width: 500, Height: 320},
		{ID: "30:2", Name: "子画板1", Type: "FRAME", Width: 400, Height: 300},
	}
	if got := subset.VisibleChildren("30:1"); !reflect.DeepEqual(got, want) {
		t.Fatalf("分区可见直属子项或顺序有误：%+v", got)
	}
	if got := subset.VisibleChildren("10:2"); got == nil || len(got) != 0 {
		t.Fatalf("叶节点应返回空数组：%+v", got)
	}
	_, err := KiwiToDSL(doc, "30:1")
	sectionErr, ok := err.(*SectionNodesError)
	if !ok || !reflect.DeepEqual(sectionErr.Children, want) || !strings.Contains(err.Error(), "boards --find 30:1 --children") {
		t.Fatalf("分区错误与精确定位结果不符：%v", err)
	}
}

func TestSubsetDependenciesAndSpec(t *testing.T) {
	doc := buildSyntheticKiwiDoc()
	scope := KiwiScope{Roots: []string{"10:1"}}
	nodes, blobs := scope.selectNodes(doc)
	var selected []*KiwiNode
	for _, node := range doc.Nodes {
		if nodes[node] {
			selected = append(selected, node)
		}
	}
	if !blobs[0] || nodes[doc.ByID["30:1"]] || len(selected) >= len(doc.Nodes) {
		t.Fatal("子树未正确筛选矢量资源或排除无关分区")
	}
	subset := BuildKiwiDoc(doc.SchemaVersion, &KiwiMsg{Nodes: selected, Blobs: doc.Blobs})
	full, err := KiwiToDSL(doc, "10:1")
	if err != nil {
		t.Fatal(err)
	}
	want, err := BuildDesignSpec(full.DSLBytes)
	if err != nil {
		t.Fatal(err)
	}
	result, got, err := KiwiToDesignSpec(subset, "10:1")
	if err != nil || !bytes.Equal(full.DSLBytes, result.DSLBytes) || !reflect.DeepEqual(got, want) {
		t.Fatalf("子树转换的 DSL 或规范与完整文档不一致：%v", err)
	}
}

func TestChildTextUsesInstanceOverridesInScopedSnapshot(t *testing.T) {
	doc := buildSyntheticKiwiDoc()
	doc.ByID["10:2"].HasVisible = true
	doc.ByID["10:2"].Visible = false
	scope := KiwiScope{Find: true, Children: true, ChildText: true, Roots: []string{"0:1"}}
	selected, _ := scope.selectNodes(doc)
	var nodes []*KiwiNode
	for _, node := range doc.Nodes {
		if selected[node] {
			nodes = append(nodes, node)
		}
	}
	subset := BuildKiwiDoc(doc.SchemaVersion, &KiwiMsg{Nodes: nodes})
	details := subset.ChildText("10:1")
	want := []NodeText{{ID: "20:2", Text: "立即提交"}}
	if details.GlobalLeft != 100 || details.GlobalTop != 50 || !reflect.DeepEqual(details.Texts, want) {
		t.Fatalf("子项坐标、隐藏过滤或实例覆盖错误：%+v", details)
	}
	if empty := subset.ChildText("10:3").Texts; empty == nil || len(empty) != 0 {
		t.Fatalf("图标的文字清单应为空数组：%+v", empty)
	}
}

func TestScopedDecodeIntegrityAndBypass(t *testing.T) {
	config := offlineTestConfig(t)
	schema, err := DefaultKiwiSchema()
	if err != nil {
		t.Fatal(err)
	}
	field := func(def *kiwiTypeDef, name string) uint32 {
		for _, entry := range def.Fields {
			if entry.Name == name {
				return entry.Value
			}
		}
		t.Fatalf("类型 %s 缺少 %s", def.Name, name)
		return 0
	}
	message := func(name string) []byte {
		buf := NewKiwiByteBuffer(nil)
		buf.WriteVarUint(field(schema.ByName["PixsoMsg"], "pixsoNodes"))
		buf.WriteVarUint(2)
		for _, localID := range []uint32{1, 2} {
			buf.WriteVarUint(field(schema.tPixsoNode, "guid"))
			buf.WriteVarUint(1)
			buf.WriteVarUint(localID)
			buf.WriteVarUint(field(schema.tPixsoNode, "name"))
			buf.WriteString(name)
			buf.WriteVarUint(0)
		}
		buf.WriteVarUint(0)
		return buf.Bytes()
	}
	opts := ZeroBrowserDocOptions{Scope: &KiwiScope{Find: true, Roots: []string{"1:1"}}, Transient: true}
	check := func(name string, size int) {
		t.Helper()
		doc, err := decodeScopedDoc(config, schema, message(name), DocumentRevision{FileKey: "demo"}, opts)
		if err != nil || len(doc.Nodes) != size || doc.ByID["1:1"] == nil || doc.ByID["1:1"].Name != name {
			t.Fatalf("文档 %s 预期 %d 个节点，得到 %v，错误 %v", name, size, doc, err)
		}
	}
	check("原稿", 2)
	check("原稿", 1)
	paths, err := filepath.Glob(filepath.Join(docBinaryCacheDir(config), "subsets-v2", "*.bin"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("缓存文件数量错误：%v %v", paths, err)
	}
	if err := os.WriteFile(paths[0], bytes.Repeat([]byte{1}, 64), 0o600); err != nil {
		t.Fatal(err)
	}
	check("原稿", 2)
	check("原稿", 1)
	check("新稿", 2)
	check("新稿", 1)
	opts.NoCache = true
	check("新稿", 2)
	opts.NoCache, opts.Transient = false, false
	check("新稿", 2)
	index := new(sliceDecodeIndex)
	scope := &KiwiScope{Roots: []string{"1:1"}}
	for _, name := range []string{"原稿", "新稿"} {
		raw := message(name)
		digest := SHA256Bytes(raw)
		for _, size := range []int{2, 1, 1} {
			doc, err := index.decode(schema, raw, digest, scope)
			if err != nil || len(doc.Nodes) != size || doc.ByID["1:1"].Name != name {
				t.Fatalf("索引解码错误：%s，预期 %d 个节点，错误 %v", name, size, err)
			}
			doc.ByID["1:1"].Name = "脏数据"
		}
	}
}

func TestKiwiScopeRetainsDerivedSymbolDataBlobs(t *testing.T) {
	master := &KiwiNode{GUID: KiwiGUID{SessionID: 1, LocalID: 1}, Type: "SYMBOL", Size: &KiwiVec2{X: 32, Y: 32}}
	inst := &KiwiNode{
		GUID:       KiwiGUID{SessionID: 2, LocalID: 1},
		Type:       "INSTANCE",
		Size:       &KiwiVec2{X: 14, Y: 14},
		SymbolData: &KiwiSymbolData{SymbolID: master.GUID},
		DerivedSymbolData: []*KiwiNode{{
			GUIDPath:       []KiwiGUID{{SessionID: 1, LocalID: 2}},
			FillGeometry:   []KiwiPathRef{{BlobIndex: 1, WindingRule: "ODD"}},
			StrokeGeometry: []KiwiPathRef{{BlobIndex: 2, WindingRule: "ODD"}},
		}},
	}
	doc := BuildKiwiDoc("test", &KiwiMsg{
		Nodes: []*KiwiNode{master, inst},
		Blobs: [][]byte{{0}, {1, 2, 3}, {4, 5, 6}},
	})
	_, blobs := (KiwiScope{Roots: []string{inst.ID()}}).selectNodes(doc)
	if !blobs[1] || !blobs[2] || blobs[0] {
		t.Fatalf("子集提取未保留 derivedSymbolData 引用的路径 blob：%v", blobs)
	}
}

func TestSaveSVGRepairsSameLengthChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vector.svg")
	want := []byte("<svg>1</svg>")
	if err := SaveSVG(path, want); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := SaveSVG(path, want); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) {
		t.Fatal("内容相同的 SVG 被重复写入")
	}
	if err := os.WriteFile(path, []byte("<svg>2</svg>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SaveSVG(path, want); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("同长度的 SVG 变更未修复：%v", err)
	}
}
