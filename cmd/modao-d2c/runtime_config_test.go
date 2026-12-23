package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestAuthPathEnvironmentIsolation(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("MODAO_D2C_HOME", "")
	t.Setenv("MODAO_D2C_CONFIG", "")
	check := func(want string, flags ...string) {
		t.Helper()
		app := newApp()
		var out, stderr bytes.Buffer
		app.Stdout, app.Stderr = &out, &stderr
		code := app.Run(append([]string{"auth", "path"}, flags...))
		if want == "" {
			if code == 0 {
				t.Fatal("配置错误时不应使用默认登录文件")
			}
			return
		}
		quoted, _ := json.Marshal(want)
		if code != 0 || !bytes.Contains(out.Bytes(), quoted) {
			t.Fatalf("期望 %s，得到 %d %s %s", want, code, out.String(), stderr.String())
		}
	}
	check(filepath.Join(home, ".modao-d2c-cli", "auth", "session.json"))
	t.Setenv("MODAO_D2C_HOME", root)
	check(filepath.Join(root, "auth", "session.json"))
	for _, name := range []string{"config", "env", "flag"} {
		if err := os.WriteFile(filepath.Join(root, name+".yaml"), []byte("paths: {session: '~/"+name+".json'}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check(filepath.Join(home, "config.json"))
	t.Setenv("MODAO_D2C_CONFIG", filepath.Join(root, "env.yaml"))
	check(filepath.Join(home, "env.json"))
	check(filepath.Join(home, "flag.json"), "--config", filepath.Join(root, "flag.yaml"))
	check("", "--config", filepath.Join(root, "missing.yaml"))
	t.Setenv("MODAO_D2C_CONFIG", "")
	t.Setenv("MODAO_D2C_HOME", "relative")
	check("")
}
