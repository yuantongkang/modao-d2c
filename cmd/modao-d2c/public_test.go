package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestPublicCLIRequiresShareAndSupportsDryRun(t *testing.T) {
	t.Setenv("MODAO_D2C_CONFIG", "")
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
