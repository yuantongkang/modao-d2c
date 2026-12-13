package modao

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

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
	paths, err := filepath.Glob(filepath.Join(docBinaryCacheDir(config), "subsets-v1", "*.bin"))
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
