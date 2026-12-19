package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func TestSliceChecksOnlyDeclaredTargetPNGBudgetBeforeLoadingConfig(t *testing.T) {
	missingConfig := filepath.Join(t.TempDir(), "missing.yaml")
	for _, tt := range []struct {
		name       string
		args       []string
		overBudget bool
	}{
		{"整板", []string{"--size", "6891x11515"}, true},
		{"显式子图层", []string{"--size", "80x80", "--layer-id", "1:2", "--layer-size", "6891x11515"}, true},
		{"子图层尺寸未知", []string{"--size", "6891x11515", "--layer-id", "1:2"}, false},
		{"URL 指向子图层", []string{"--size", "6891x11515", "--url", "https://modao.cc/design/share/test?item-id=1%3A2"}, false},
		{"小图层", []string{"--size", "6891x11515", "--layer-id", "1:2", "--layer-size", "80x80"}, false},
		{"未声明尺寸", []string{"--scale", "100"}, false},
		{"推荐倍率", []string{"--size", "6891x11515", "--scale", "0.7"}, false},
		{"SVG", []string{"--size", "6891x11515", "--format", "svg"}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			app := newApp()
			var stderr, stdout bytes.Buffer
			app.Stdout, app.Stderr = &stdout, &stderr
			code := app.Run(append([]string{"slice", "--config", missingConfig, "--board-id", "1:1", "--format", "png"}, tt.args...))
			message := stderr.String()
			if code == 0 || stdout.Len() != 0 {
				t.Fatalf("应在渲染前退出：%d，%s", code, message)
			}
			if tt.overBudget {
				if code != 2 || !strings.Contains(message, "--scale 0.7") || !strings.Contains(message, "41943040") {
					t.Fatalf("缺少像素上限和可用倍率：%s", message)
				}
			} else if !strings.Contains(message, missingConfig) {
				t.Fatalf("该请求应通过尺寸预检：%s", message)
			}
		})
	}
}

func TestSliceBoardLinkWithoutExplicitID(t *testing.T) {
	app := newApp()
	var stderr bytes.Buffer
	app.Stderr = &stderr
	code := app.Run([]string{"slice", "--url", "https://modao.cc/design/share/example?node-id=1%3A2", "--format", "png", "--size", "6891x11515"})
	if code != 2 || !strings.Contains(stderr.String(), "--scale 0.7") {
		t.Fatalf("画板链接应进入整板尺寸检查：%d %s", code, stderr.String())
	}
}
