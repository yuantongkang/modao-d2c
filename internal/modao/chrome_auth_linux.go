//go:build !darwin && !windows

package modao

import (
	"bytes"
	"context"
	"crypto/pbkdf2"
	"crypto/sha1"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func defaultChromeUserDataDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	for _, rel := range []string{".config/google-chrome", ".config/chromium"} {
		dir := filepath.Join(home, rel)
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			return dir, nil
		}
	}
	return filepath.Join(home, ".config", "google-chrome"), nil
}

func openSharedRead(path string) (*os.File, error) {
	return os.Open(path)
}

func newPlatformChromeDecryptor(ctx context.Context, _ string, stderr io.Writer) (chromeDecryptFn, string, error) {
	v10Key, err := pbkdf2.Key(sha1.New, "peanuts", []byte("saltysalt"), 1, 16)
	if err != nil {
		return nil, "", err
	}
	var v11Key []byte
	authMethod := "linux-peanuts"
	if secretTool, lookErr := exec.LookPath("secret-tool"); lookErr == nil {
		if stderr != nil {
			_, _ = fmt.Fprintln(stderr, "正在通过 Linux Secret Service 请求 Chrome Safe Storage 授权...")
		}
		cmd := exec.CommandContext(ctx, secretTool, "lookup", "application", "chrome")
		var out bytes.Buffer
		cmd.Stdout = &out
		if cmd.Run() == nil {
			if pass := strings.TrimRight(out.String(), "\r\n"); pass != "" {
				if k, kErr := pbkdf2.Key(sha1.New, pass, []byte("saltysalt"), 1, 16); kErr == nil {
					v11Key = k
					authMethod = "linux-secret-service"
				}
			}
		}
	}
	decrypt := func(hostKey string, encrypted []byte, metaVersion int) (string, error) {
		var key []byte
		switch {
		case bytes.HasPrefix(encrypted, []byte("v11")):
			if len(v11Key) == 0 {
				return "", fmt.Errorf("Cookie 使用 v11 加密但无法从 Linux Secret Service 读取 Chrome Safe Storage")
			}
			key = v11Key
		case bytes.HasPrefix(encrypted, []byte("v10")):
			key = v10Key
		default:
			return "", fmt.Errorf("不支持的 Linux Cookie 加密前缀")
		}
		plain, err := decryptChromeAES128CBC(key, encrypted)
		if err != nil {
			return "", err
		}
		plain = stripChromiumV24DomainHash(hostKey, plain, metaVersion)
		return string(plain), nil
	}
	return decrypt, authMethod, nil
}
