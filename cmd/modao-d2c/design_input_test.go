package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestPrototypeCommands(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "screen.flpak")
	output := filepath.Join(dir, "screen.png")
	records := `I page	B@main
A page	{"T":")","B":")","N":"控制台"}
I canvas	page
A canvas	{"T":"*","N":"监视画面","wh":"7gFD7gFD"}
I shape	canvas
A shape	{"T":"M","wh":"7gFD7gFD","xy":"7g:e7g:e","fill":"h ) 5Z]5Tm5Z]5aL5Tm ((2o29Y 3_26ZV;"}`
	header := fmt.Sprintf(`[null,null,null,null,[%d]]`, len(records))
	data := binary.BigEndian.AppendUint32(nil, uint32(len(header)))
	if err := os.WriteFile(source, append(data, header+records...), 0600); err != nil {
		t.Fatal(err)
	}
	app := newApp()
	var stdout, stderr bytes.Buffer
	app.Stdout, app.Stderr = &stdout, &stderr
	if code := app.Run([]string{"boards", "--input", source, "--filter", "监视"}); code != 0 || !bytes.Contains(stdout.Bytes(), []byte("canvas")) {
		t.Fatalf("枚举失败 %s %s", stdout.String(), stderr.String())
	}
	stdout.Reset()
	if code := app.Run([]string{"slice", "--input", source, "--board-id", "canvas", "--scale", "2", "--out", output}); code != 0 {
		t.Fatal(stderr.String())
	}
	var response struct {
		Result struct {
			Width, Height int
			PNGValidated  bool
			Warnings      []string
		}
	}
	if err := json.Unmarshal(stdout.Bytes(), &response); err != nil || !response.Result.PNGValidated || response.Result.Width != 40 || response.Result.Height != 40 || len(response.Result.Warnings) == 0 {
		t.Fatalf("导出回执错误 %s", stdout.String())
	}
}
