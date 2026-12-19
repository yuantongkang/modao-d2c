//go:build darwin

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
	return filepath.Join(home, "Library", "Application Support", "Google", "Chrome"), nil
}

func openSharedRead(path string) (*os.File, error) {
	return os.Open(path)
}

func chromeKeychainService(chromeDir string) string {
	lower := strings.ToLower(chromeDir)
	switch {
	case strings.Contains(lower, "microsoft edge"):
		return "Microsoft Edge Safe Storage"
	case strings.Contains(lower, "brave"):
		return "Brave Safe Storage"
	case strings.Contains(lower, "chromium"):
		return "Chromium Safe Storage"
	default:
		return "Chrome Safe Storage"
	}
}

func newPlatformChromeDecryptor(ctx context.Context, chromeDir string, stderr io.Writer) (chromeDecryptFn, string, error) {
	service := chromeKeychainService(chromeDir)
	if stderr != nil {
		_, _ = fmt.Fprintf(stderr, "正在通过 macOS 钥匙串授权接口读取 %s（如弹出系统授权窗口请点击允许）...\n", service)
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/security", "find-generic-password", "-s", service, "-w")
	var stdout, errOut bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &errOut
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(errOut.String())
		if detail != "" {
			return nil, "", fmt.Errorf("macOS 钥匙串授权失败（%s）：%s", service, detail)
		}
		return nil, "", fmt.Errorf("macOS 钥匙串授权失败（%s）：%w", service, err)
	}
	password := strings.TrimRight(stdout.String(), "\r\n")
	if password == "" {
		return nil, "", fmt.Errorf("macOS 钥匙串返回的 %s 密钥为空", service)
	}
	key, err := pbkdf2.Key(sha1.New, password, []byte("saltysalt"), 1003, 16)
	if err != nil {
		return nil, "", fmt.Errorf("派生 Chrome 解密密钥失败：%w", err)
	}
	decrypt := func(hostKey string, encrypted []byte, metaVersion int) (string, error) {
		if !bytes.HasPrefix(encrypted, []byte("v10")) {
			return "", fmt.Errorf("不支持的 macOS Cookie 加密前缀")
		}
		plain, err := decryptChromeAES128CBC(key, encrypted)
		if err != nil {
			return "", err
		}
		plain = stripChromiumV24DomainHash(hostKey, plain, metaVersion)
		return string(plain), nil
	}
	return decrypt, "macos-keychain", nil
}
