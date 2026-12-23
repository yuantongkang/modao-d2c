package main

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func TestWorkerStreamsAreIndependent(t *testing.T) {
	for i := range 16 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			app := newApp()
			var stdout, stderr bytes.Buffer
			app.Stdout, app.Stderr = &stdout, &stderr
			flag := fmt.Sprintf("--invalid-worker-%d", i)
			if code := app.Run([]string{"capture", flag}); code != 2 || stdout.Len() != 0 || !strings.HasSuffix(stderr.String(), "modao-d2c: 参数无效：flag provided but not defined: "+flag[1:]+"\n") {
				t.Fatalf("命令流或退出码不一致：%d %s %s", code, stdout.String(), stderr.String())
			}
		})
	}
}

func BenchmarkAppWorker(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		_ = newApp()
	}
}
