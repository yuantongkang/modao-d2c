package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"testing"

	"github.com/yuantongkang/modao-d2c/internal/imageops"
)

func TestImageCLI(t *testing.T) {
	dir := t.TempDir()
	src, out := filepath.Join(dir, "src.png"), filepath.Join(dir, "out.png")
	img := image.NewNRGBA(image.Rect(0, 0, 3, 2))
	app := newApp()
	var stdout, stderr bytes.Buffer
	app.Stdout, app.Stderr = &stdout, &stderr
	run := func(code int, args ...string) {
		t.Helper()
		stdout.Reset()
		stderr.Reset()
		if got := app.Run(append([]string{"image"}, args...)); got != code {
			t.Fatalf("%v 退出码 %d：%s", args, got, stderr.String())
		}
	}
	run(0, "--help")
	if err := imageops.WritePNGFile(src, img); err != nil {
		t.Fatal(err)
	}
	run(0, "inspect", "--in", src)
	if !bytes.Contains(stdout.Bytes(), []byte(`"inkBounds": null`)) {
		t.Fatal(stdout.String())
	}
	c := color.NRGBA{123, 5, 8, 1}
	img.SetNRGBA(1, 1, c)
	if err := imageops.WritePNGFile(src, img); err != nil {
		t.Fatal(err)
	}
	run(0, "inspect", "--src", src)
	var result struct {
		VisiblePixels int
		InkBounds     map[string]int
		Alpha8SHA256  string
	}
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.VisiblePixels != 1 || result.Alpha8SHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte{0, 0, 0, 0, 1, 0})) {
		t.Fatal(stdout.String())
	}
	for _, key := range []string{"x", "y", "width", "height"} {
		if result.InkBounds[key] != 1 {
			t.Fatal(stdout.String())
		}
	}
	run(0, "crop", "--in", src, "--roi", "1,1,2,1", "--out", out)
	snap, err := imageops.ReadPNGSnapshot(out)
	if err != nil || snap.Info.Width != 2 || snap.Info.Height != 1 || snap.Image.At(0, 0) != c || !bytes.Contains(stdout.Bytes(), []byte(snap.SHA256)) {
		t.Fatalf("裁剪结果异常：%v %s", err, stdout.String())
	}
	run(2, "crop", "--src", src, "--roi", "1,1,3,1", "--out", out)
	run(2, "crop", "--src", src, "--roi", "0,0,1,1", "--out", src)
	run(2, "inspect", "--src", src, "--in", out)
	if data, err := os.ReadFile(out); err != nil || !bytes.Equal(data, snap.Bytes) {
		t.Fatal("失败后目标文件已变化")
	}
}
