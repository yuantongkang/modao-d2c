package modao

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestLoadManifestJSONAndYAML(t *testing.T) {
	dir := t.TempDir()
	jsonPath := filepath.Join(dir, "pack.json")
	if err := os.WriteFile(jsonPath, []byte(`{
	  "viewport": "2880x1800",
	  "targets": [{"name":"技能","id":"1026:1150","size":"1440x900"}]
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest, err := LoadManifest(jsonPath)
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Targets[0].DirName() != "技能--1026_1150" {
		t.Fatalf("unexpected target name: %s", manifest.Targets[0].DirName())
	}

	yamlPath := filepath.Join(dir, "pack.yaml")
	if err := os.WriteFile(yamlPath, []byte(`
viewport: 2880x1800
expandPath:
  - " 1933:49430 "
  - "1943:25"
targets:
  - name: 首页 PC
    id: "652:859"
    size: 1440x1710
`), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest, err = LoadManifest(yamlPath)
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Targets[0].PNGName() != "首页_PC--652_859.png" {
		t.Fatalf("unexpected png name: %s", manifest.Targets[0].PNGName())
	}
	if !reflect.DeepEqual(manifest.ExpandPath, []string{"1933:49430", "1943:25"}) {
		t.Fatalf("unexpected expand path: %v", manifest.ExpandPath)
	}
}

func TestManifestFailClosed(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{name: "empty", body: `{"targets":[]}`, want: "非空"},
		{name: "bad-id", body: `{"targets":[{"name":"A","id":"1"}]}`, want: "必须形如"},
		{name: "bad-viewport", body: `{"viewport":"wide","targets":[{"name":"A","id":"1:2"}]}`, want: "viewport"},
		{name: "duplicate", body: `{"targets":[{"name":"A","id":"1:2"},{"name":"B","id":"1:2"}]}`, want: "重复"},
		{name: "unknown", body: `{"targets":[{"name":"A","id":"1:2"}],"what":true}`, want: "field what"},
		{name: "bad-expand-path", body: `{"expandPath":["wrong"],"targets":[{"name":"A","id":"1:2"}]}`, want: "expandPath[0]"},
		{name: "bad-target-expand-path", body: `{"targets":[{"name":"A","id":"1:2","expandPath":["wrong"]}]}`, want: "targets[0].expandPath[0]"},
		{name: "empty-target-expand-path", body: `{"targets":[{"name":"A","id":"1:2","expandPath":[" "]}]}`, want: "targets[0].expandPath[0]"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "manifest.yaml")
			if err := os.WriteFile(path, []byte(test.body), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := LoadManifest(path)
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(test.want)) {
				t.Fatalf("got %v, want substring %q", err, test.want)
			}
		})
	}
}

func TestTargetExpansionIDsOrderedAndDeduplicated(t *testing.T) {
	target := Target{
		ExpandPath: []string{" 1933:49430 ", "1943:25", "1933:49430", "1943:25"},
		ExpandID:   " 1943:25 ",
	}
	if got, want := target.ExpansionIDs(), []string{"1933:49430", "1943:25"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected expansion ids: got=%v want=%v", got, want)
	}

	target = Target{ExpandPath: []string{"1:2", "3:4"}, ExpandID: "5:6"}
	if got, want := target.ExpansionIDs(), []string{"1:2", "3:4", "5:6"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("legacy expand id must stay last: got=%v want=%v", got, want)
	}

	if got := (Target{}).ExpansionIDs(); got == nil || len(got) != 0 {
		t.Fatalf("empty target must return an empty slice: %#v", got)
	}
}

func TestTargetAutoSizeResolutionContract(t *testing.T) {
	auto := Target{Name: "弹窗", ID: "1:2", Size: AutoSize, Page: "页面", ExpandPath: []string{"2:3"}}
	if auto.KnownSize() != "" {
		t.Fatalf("auto 不应伪装成已知尺寸：%q", auto.KnownSize())
	}
	resolved, err := auto.ResolveInferredSize(600, 180)
	if err != nil || resolved.Size != "600x180" || auto.Size != AutoSize {
		t.Fatalf("auto 解析错误或污染原值：%+v，%v", resolved, err)
	}
	if !auto.AcceptsResolved(resolved) || !auto.AcceptsEvidence("弹窗", "1:2", "600x180") {
		t.Fatal("auto 应接受同请求的完整尺寸证据")
	}
	if auto.AcceptsResolved(Target{Name: "弹窗", ID: "1:2", Size: AutoSize, Page: "页面", ExpandPath: []string{"2:3"}}) {
		t.Fatal("auto 不应接受未解析尺寸作为完成证据")
	}
	if auto.AcceptsEvidence("弹窗", "9:9", "600x180") {
		t.Fatal("auto 不应接受错画板证据")
	}
	explicit := auto
	explicit.Size = "600x180"
	if !explicit.AcceptsEvidence("弹窗", "1:2", "600X180") {
		t.Fatal("显式尺寸应按数值而不是字面大小写匹配")
	}
	otherSize := resolved
	otherSize.Size = "601x180"
	if explicit.AcceptsResolved(otherSize) {
		t.Fatal("显式尺寸不应接受不同尺寸证据")
	}
	if _, err := auto.ResolveInferredSize(0, 180); err == nil || !strings.Contains(err.Error(), "显式指定") {
		t.Fatalf("不完整推断必须给出明确补救方式：%v", err)
	}
}

func TestManifestDefaultsMissingSizeToAuto(t *testing.T) {
	path := filepath.Join(t.TempDir(), "manifest.yaml")
	if err := os.WriteFile(path, []byte(`targets: [{name: A, id: "1:2"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest, err := LoadManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Targets[0].Size != AutoSize || manifest.Targets[0].KnownSize() != "" {
		t.Fatalf("缺省 size 应保持待解析状态：%+v", manifest.Targets[0])
	}
}

func TestManifestTrimsExpandPath(t *testing.T) {
	manifest := Manifest{
		ExpandPath: []string{" 1933:49430 ", "1943:25"},
		Targets: []Target{{
			Name: "skills主页-2", ID: "1943:3372", Size: "1440x1469",
			ExpandPath: []string{" 1933:49430 ", "1943:25"},
		}},
	}
	if err := manifest.Validate(); err != nil {
		t.Fatal(err)
	}
	want := []string{"1933:49430", "1943:25"}
	if !reflect.DeepEqual(manifest.ExpandPath, want) ||
		!reflect.DeepEqual(manifest.Targets[0].ExpandPath, want) {
		t.Fatalf("expand path was not trimmed: manifest=%v target=%v", manifest.ExpandPath, manifest.Targets[0].ExpandPath)
	}
}

func TestConfigRequiresExplicitShare(t *testing.T) {
	config := DefaultConfig()
	if err := config.Validate(); err != nil {
		t.Fatal(err)
	}
	if config.Browser.ShareURL != "" || config.validateShareURL() == nil {
		t.Fatal("缺省配置必须要求用户显式指定分享链接")
	}
}
