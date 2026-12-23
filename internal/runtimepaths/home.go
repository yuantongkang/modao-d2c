// Package runtimepaths locates private application data without depending on the CLI or browser.
package runtimepaths

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func Home() (string, error) {
	if root := strings.TrimSpace(os.Getenv("MODAO_D2C_HOME")); root != "" {
		if !filepath.IsAbs(root) {
			return "", fmt.Errorf("MODAO_D2C_HOME 必须是绝对路径")
		}
		return filepath.Clean(root), nil
	}
	// Keep the original relative fallback for legacy processes without HOME.
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".modao-d2c-cli"), nil
}
