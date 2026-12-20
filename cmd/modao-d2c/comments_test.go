package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPublicSkillExamples(t *testing.T) {
	doc, err := os.ReadFile("../../skill/modao-d2c/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(doc), "\n") {
		if !strings.HasPrefix(line, "modao-d2c ") || line == "modao-d2c version" {
			continue
		}
		app := newApp()
		var output bytes.Buffer
		app.Stderr = &output
		app.Stdout = &output
		args := strings.Fields(line)[1:]
		if code := app.Run(append(args, "--help")); code != 0 {
			t.Errorf("示例与命令不兼容：%s：%s", line, output.String())
		}
	}
}

func TestLoginURLFlag(t *testing.T) {
	for _, cmd := range []string{"login", "import-chrome"} {
		app := newApp()
		var output bytes.Buffer
		app.Stderr = &output
		if code := app.Run([]string{"auth", cmd, "--url", "https://modao.cc/design/share/test", "--help"}); code != 0 || !strings.Contains(output.String(), "-url") {
			t.Fatalf("%s 缺少 --url：%s", cmd, output.String())
		}
	}
}

func TestCommentsMissingSessionPreservesReport(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	out := filepath.Join(dir, "comments.md")
	if err := os.WriteFile(cfg, []byte("paths:\n  session: '"+filepath.Join(dir, "missing.json")+"'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, []byte("原报告"), 0600); err != nil {
		t.Fatal(err)
	}
	app := newApp()
	var stderr, stdout bytes.Buffer
	app.Stderr = &stderr
	app.Stdout = &stdout
	code := app.Run([]string{"comments", "--config", cfg, "--url", "https://modao.cc/design/share/test", "--out", out})
	if code != 3 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "数量未知") || !strings.Contains(stderr.String(), "paths.session") {
		t.Fatalf("%d %s", code, stderr.String())
	}
	if b, err := os.ReadFile(out); err != nil || string(b) != "原报告" {
		t.Fatal("失败时不应覆盖报告")
	}
}
