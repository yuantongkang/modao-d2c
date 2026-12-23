package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yuantongkang/modao-d2c/internal/modao"
)

func TestOfflineCodegen(t *testing.T) {
	dir := t.TempDir()
	_, err := modao.SaveDesignSpecDirectory(dir, []byte(`{"pixTreeDslNodes":[{"guid":"board","width":300,"height":100,"childNode":[{"guid":"search","globalLeft":60,"globalTop":10,"width":200,"height":40,"autoLayout":{"stackMode":"HORIZONTAL","autoLayoutItemSpacing":8,"autoLayoutPaddingLeft":12,"autoLayoutPaddingTop":8},"childNode":[{"guid":"label","type":"TEXT","nodeText":"<script>&","fontSize":14,"fontFamily":"x;}@import url(a)","globalLeft":104,"globalTop":18,"width":80,"height":24},{"guid":"icon","type":"VECTOR","globalLeft":72,"globalTop":18,"width":24,"height":24}]},{"guid":"other","name":"不应出现"}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	app := newApp()
	var log bytes.Buffer
	app.Stdout = &log
	app.Stderr = &log
	out := filepath.Join(dir, "out")
	args := []string{"codegen", "--input", filepath.Join(dir, "design-spec.json"), "--out", out, "--layer-id", "search"}
	if app.Run(args) != 0 {
		t.Fatal(log.String())
	}
	read := func(name string) string {
		b, e := os.ReadFile(filepath.Join(out, name))
		if e != nil {
			t.Fatal(e)
		}
		return string(b)
	}
	page, css, tokens := read("index.html"), read("styles.css"), read("tokens.json")
	if !strings.Contains(css, "display: flex") || !strings.Contains(css, "gap: var(--space-") || !strings.Contains(tokens, "8px") || !strings.Contains(tokens, "search") || strings.Contains(css, "@import") {
		t.Fatal(css, tokens)
	}
	if strings.Contains(page, "不应出现") || !strings.Contains(page, "&lt;script&gt;&amp;") || !strings.Contains(page, `"icon"`) || strings.Index(page, `"icon"`) > strings.Index(page, `"label"`) || !strings.Contains(log.String(), "icon") {
		t.Fatal(page, log.String())
	}
	if app.Run(args) == 0 || read("index.html") != page {
		t.Fatal("不应覆盖已有目录")
	}
	if !strings.Contains(read("Design.vue"), "v-pre") || !strings.Contains(read("Design.jsx"), `\u003cscript\u003e`) {
		t.Fatal("模板未转义")
	}
	out = filepath.Join(dir, "with-assets")
	args[4] = out
	if app.Run(append(args, "--asset", "icon="+args[2])) == 0 {
		t.Fatal("应拒绝非 PNG 文件")
	}
	if app.Run(append(args, "--asset", "icon=../../assets/modao-d2c-icon.png")) != 0 || !strings.Contains(read("styles.css"), "layer-2.png") || !strings.HasPrefix(read("layer-2.png"), "\x89PNG") {
		t.Fatal(log.String())
	}
}

func TestInspectLayerIdsValidation(t *testing.T) {
	r := &mcpRuntime{}
	for _, args := range []map[string]any{{"layerIds": []any{}}, {"layerIds": []any{"a", " "}}, {"layerIds": []any{"a"}, "includeTree": true}, {"layerIds": 123}} {
		if _, err := r.handleInspect(t.Context(), args); err == nil || !strings.Contains(err.Error(), "layerIds") {
			t.Fatal(args, err)
		}
	}
}
