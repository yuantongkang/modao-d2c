package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestCaptureShareFromEnvironment(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("MODAO_D2C_HOME", "")
	t.Setenv("MODAO_D2C_CONFIG", "")
	t.Setenv("MODAO_SHARE_URL", "https://modao.cc/design/share/example?node-id=7%3A8")
	app := newApp()
	var stdout, stderr bytes.Buffer
	app.Stdout, app.Stderr = &stdout, &stderr
	if code := app.Run([]string{"capture", "--dry-run"}); code != 0 || !strings.Contains(stdout.String(), `"7:8"`) {
		t.Fatalf("环境变量中的画板未生效：%d %s %s", code, stderr.String(), stdout.String())
	}
	if code := app.Run([]string{"capture", "--url", "https://modao.cc/design/share/other", "--dry-run"}); code != 2 {
		t.Fatal("显式链接不能沿用其他文档的画板 ID")
	}
}

func TestSliceShareTargets(t *testing.T) {
	for _, tc := range []struct{ board, layer, query, wantBoard, wantLayer string }{
		{"", "", "item-id=1:2", "1:2", "1:2"},
		{"1:2", "", "node-id=1%3A3", "1:2", "1:3"},
		{"1:2", "1:4", "item-id=1:3", "1:2", "1:4"},
		{"", "1:4", "item-id=1:2", "1:2", "1:4"},
		{"", "", "page-id=1:1", "", ""},
	} {
		got, err := resolveSliceTargetWithCLI(nil, tc.board, "", "120x80", tc.layer, "", "https://modao.cc/design/share/example?"+tc.query, nil, "", nil)
		if (err != nil) != (tc.wantBoard == "") || got.Board.ID != tc.wantBoard || got.LayerID != tc.wantLayer {
			t.Errorf("%+v：画板 %s，图层 %s，错误 %v", tc, got.Board.ID, got.LayerID, err)
		}
	}
}

func TestPublicCLIRequiresShareAndSupportsDryRun(t *testing.T) {
	t.Setenv("MODAO_D2C_CONFIG", "")
	t.Setenv("MODAO_D2C_HOME", "")
	t.Setenv("MODAO_SHARE_URL", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())

	app := newApp()
	var stdout, stderr bytes.Buffer
	app.Stdout, app.Stderr = &stdout, &stderr
	if code := app.Run([]string{"capture", "--board-id", "1:2", "--dry-run"}); code == 0 {
		t.Fatal("缺省分享稿应拒绝采集")
	}
	if code := app.Run([]string{"capture", "--url", "https://modao.cc/design/share/example?item-id=1:2", "--dry-run"}); code != 0 {
		t.Fatalf("本地参数检查失败，退出码 %d：%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"goOnly": true`) {
		t.Fatalf("采稿未默认选择纯 Go：%s", stdout.String())
	}
	if !strings.Contains(stdout.String(), `"size": "auto"`) {
		t.Fatalf("未保留自动尺寸：%s", stdout.String())
	}
}
