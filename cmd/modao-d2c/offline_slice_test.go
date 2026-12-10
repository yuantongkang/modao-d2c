package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestOfflineReplayRejectsOtherRoutes(t *testing.T) {
	for _, extra := range [][]string{{"--format", "png"}, {"--offline"}, {"--offline", "--format", "png", "--browser"}, {"--offline", "--format", "png", "--headed"}} {
		app := newApp()
		stderr := &bytes.Buffer{}
		app.Stderr = stderr
		args := append([]string{"slice", "--reuse-offline"}, extra...)
		if code := app.Run(args); code != 2 || !strings.Contains(stderr.String(), "--reuse-offline 需要") {
			t.Fatalf("参数 %v 未被拒绝：%d %s", args, code, stderr.String())
		}
	}
}
