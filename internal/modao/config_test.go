package modao

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRuntimeConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("MODAO_D2C_CONFIG", "")
	root := filepath.Join(home, "隔离 环境")
	t.Setenv("MODAO_D2C_HOME", root)
	c, err := LoadConfig("")
	if err != nil || c.Paths.Home != root || c.Paths.Session != filepath.Join(root, "auth", "session.json") {
		t.Fatalf("环境目录未生效：%+v %v", c.Paths, err)
	}
	write := func(name, data string) string {
		t.Helper()
		path := filepath.Join(home, name)
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	t.Setenv("MODAO_D2C_CONFIG", write("env.yaml", "paths: {home: '~/service', session: '~/mount/login.json'}"))
	c, err = LoadConfig("")
	service := filepath.Join(home, "service")
	want := PathsConfig{service, filepath.Join(home, "mount", "login.json"), filepath.Join(root, "profiles"), filepath.Join(root, "out", "runs", "latest"), filepath.Join(root, "downloads")}
	if err != nil || c.Paths != want || nativeCacheHome(c) != service || DaemonStatePath(c) != filepath.Join(service, "daemon.json") || OpenDocCache(c).path != filepath.Join(service, "cache", "index.json") {
		t.Fatalf("配置未统一：%+v %v", c.Paths, err)
	}
	c, err = LoadConfig(write("flag.yaml", "paths: {downloads: '~'}"))
	if err != nil || c.Paths.Downloads != home || c.Paths.Home != root {
		t.Fatalf("显式配置未生效：%+v %v", c.Paths, err)
	}
	for _, data := range []string{"paths: {session: ' '}", "paths: {unknown: 1}"} {
		if _, err := LoadConfig(write("bad.yaml", data)); err == nil {
			t.Errorf("未拒绝 %q", data)
		}
	}
	t.Setenv("MODAO_D2C_HOME", "")
	c, err = LoadConfig(write("legacy.yaml", "paths: {home: '~/service'}\n---\npaths: {session: 'ignored'}"))
	if err != nil || c.Paths.Home != service || c.Paths.Session != filepath.Join(home, ".modao-d2c-cli", "auth", "session.json") {
		t.Fatalf("旧配置行为变化：%+v %v", c.Paths, err)
	}
}

func TestHeadlessRuntimeDirectory(t *testing.T) {
	for _, key := range []string{"HOME", "USERPROFILE", "MODAO_D2C_CONFIG", "MODAO_D2C_HOME"} {
		t.Setenv(key, "")
	}
	if c, err := LoadConfig(""); err != nil || c.Paths.Home != ".modao-d2c-cli" {
		t.Fatal("未保留旧环境的相对目录")
	}
	root := t.TempDir()
	t.Setenv("MODAO_D2C_HOME", root)
	if c, err := LoadConfig(""); err != nil || c.Paths.Home != root {
		t.Fatalf("无主目录时未使用指定路径：%+v %v", c.Paths, err)
	}
}
