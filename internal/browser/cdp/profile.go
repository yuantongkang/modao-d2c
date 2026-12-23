package cdp

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/yuantongkang/modao-d2c/internal/runtimepaths"
	"github.com/yuantongkang/modao-d2c/internal/securefs"
)

func canonicalPath(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(absolute)
	if os.IsNotExist(err) {
		parent := filepath.Dir(absolute)
		if parent == absolute {
			return "", err
		}
		realParent, parentErr := canonicalPath(parent)
		if parentErr != nil {
			return "", parentErr
		}
		return filepath.Join(realParent, filepath.Base(absolute)), nil
	}
	return real, err
}

func withinPath(root, path string) bool {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		root, path = strings.ToLower(root), strings.ToLower(path)
	}
	relative, err := filepath.Rel(root, path)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func validateProfile(path string) (string, error) {
	home, err := canonicalPath(homeDir())
	if err != nil || home == "" {
		return "", fmt.Errorf("无法确认用户主目录，拒绝启动 Chrome")
	}
	real, err := canonicalPath(path)
	if err != nil {
		return "", err
	}
	if real == home || !withinPath(home, real) {
		return "", fmt.Errorf("Chrome 独立 profile 必须位于用户主目录内")
	}
	daily := []string{
		filepath.Join(home, "Library", "Application Support", "Google", "Chrome"),
		filepath.Join(home, "Library", "Application Support", "Google", "Chrome Canary"),
		filepath.Join(home, "Library", "Application Support", "Google", "Chrome Beta"),
		filepath.Join(home, "Library", "Application Support", "Google", "Chrome Dev"),
		filepath.Join(home, "Library", "Application Support", "Chromium"),
		filepath.Join(home, "AppData", "Local", "Google", "Chrome", "User Data"),
	}
	configHome := os.Getenv("XDG_CONFIG_HOME")
	if configHome == "" {
		configHome = filepath.Join(home, ".config")
	}
	for _, name := range []string{"google-chrome", "google-chrome-beta", "google-chrome-unstable", "chromium"} {
		daily = append(daily, filepath.Join(configHome, name))
	}
	if local := os.Getenv("LOCALAPPDATA"); local != "" {
		daily = append(daily, filepath.Join(local, "Google", "Chrome", "User Data"))
	}
	for _, path := range daily {
		root, err := canonicalPath(path)
		if err == nil && (withinPath(root, real) || withinPath(real, root)) {
			return "", fmt.Errorf("禁止使用日常 Chrome profile 或其父目录")
		}
	}
	return real, nil
}

func prepareProfile(requested string) (dir string, temporary bool, lock *os.File, err error) {
	if strings.TrimSpace(requested) == "" {
		home, homeErr := runtimepaths.Home()
		if homeErr != nil {
			return "", false, nil, homeErr
		}
		root, rootErr := validateProfile(filepath.Join(home, "profiles"))
		if rootErr != nil {
			return "", false, nil, rootErr
		}
		if err := securefs.EnsurePrivateDir(root); err != nil {
			return "", false, nil, err
		}
		dir, err = os.MkdirTemp(root, "cdp-*")
		temporary = true
	} else {
		dir, err = validateProfile(requested)
	}
	if err != nil {
		return "", false, nil, err
	}
	defer func() {
		if err != nil && temporary {
			_ = os.RemoveAll(dir)
		}
	}()
	if ProfileInUse(dir) {
		return dir, temporary, nil, fmt.Errorf("Chrome profile 正在被另一个实例使用")
	}
	if err = securefs.EnsurePrivateDir(dir); err != nil {
		return dir, temporary, nil, err
	}
	lock, err = lockProfile(filepath.Join(dir, ".cdp.lock"))
	if err != nil {
		return dir, temporary, nil, fmt.Errorf("Chrome 独立 profile 无法独占：%w", err)
	}
	return dir, temporary, lock, nil
}
