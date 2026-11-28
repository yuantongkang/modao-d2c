package securefs

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

var sensitiveNames = map[string]struct{}{
	".env":                   {},
	"credentials":            {},
	"credentials.json":       {},
	"id_rsa":                 {},
	"id_ed25519":             {},
	"service-token":          {},
	"session.json":           {},
	"extension-token":        {},
	"auth.json":              {},
	"cookies":                {},
	"login data":             {},
	"login data for account": {},
}

var sensitiveSuffixes = []string{
	".pem", ".key", ".p12", ".pfx", ".crt", ".cookie", ".cookies", ".session",
}

func IsSensitiveName(name string) bool {
	lower := strings.ToLower(filepath.Base(name))
	if _, ok := sensitiveNames[lower]; ok {
		return true
	}
	if strings.HasPrefix(lower, ".env.") || strings.HasPrefix(lower, ".env-") {
		return true
	}
	for _, suffix := range sensitiveSuffixes {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	return false
}

func EnsurePrivateDir(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0o700); err != nil {
			return err
		}
	}
	return nil
}

func CheckPrivateFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s 不是普通文件", path)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s 不允许是符号链接", path)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s 权限必须是 600，当前是 %o", path, info.Mode().Perm())
	}
	return nil
}

func ReadPrivateFile(path string, maxBytes int64) ([]byte, error) {
	if err := CheckPrivateFile(path); err != nil {
		return nil, err
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if maxBytes > 0 {
		reader := io.LimitReader(file, maxBytes+1)
		data, err := io.ReadAll(reader)
		if err != nil {
			return nil, err
		}
		if int64(len(data)) > maxBytes {
			return nil, fmt.Errorf("%s 超过 %d 字节限制", path, maxBytes)
		}
		return data, nil
	}
	return io.ReadAll(file)
}

func WriteFileAtomic(path string, data []byte, mode fs.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	defer os.Remove(tempName)
	if runtime.GOOS != "windows" {
		if err := temp.Chmod(mode); err != nil {
			temp.Close()
			return err
		}
	}
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempName, path); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		return os.Chmod(path, mode)
	}
	return nil
}

func WritePrivateFile(path string, data []byte) error {
	if err := EnsurePrivateDir(filepath.Dir(path)); err != nil {
		return err
	}
	return WriteFileAtomic(path, data, 0o600)
}

func ResolveWithin(root, relative string) (string, error) {
	if strings.TrimSpace(relative) == "" {
		return "", errors.New("路径不能为空")
	}
	if filepath.IsAbs(relative) {
		return "", fmt.Errorf("必须是相对路径：%s", relative)
	}
	cleanRoot, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	target, err := filepath.Abs(filepath.Join(cleanRoot, filepath.Clean(relative)))
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(cleanRoot, target)
	if err != nil {
		return "", err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("路径逃出允许目录：%s", relative)
	}
	probe := target
	for {
		if existing, err := filepath.EvalSymlinks(probe); err == nil {
			realRoot, rootErr := filepath.EvalSymlinks(cleanRoot)
			if rootErr != nil {
				return "", rootErr
			}
			realRel, relErr := filepath.Rel(realRoot, existing)
			if relErr != nil {
				return "", relErr
			}
			if realRel == ".." || strings.HasPrefix(realRel, ".."+string(filepath.Separator)) {
				return "", fmt.Errorf("符号链接逃出允许目录：%s", relative)
			}
			break
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			break
		}
		probe = parent
	}
	return target, nil
}

type HashEntry struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	Mode   string `json:"mode"`
	Link   string `json:"link,omitempty"`
}

func HashTree(root string, skip func(string, fs.FileInfo) bool) ([]HashEntry, error) {
	entries := make([]HashEntry, 0, 1024)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if skip != nil && skip(path, info) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		record := HashEntry{Path: filepath.ToSlash(rel), Size: info.Size(), Mode: info.Mode().String()}
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			record.Link = target
		} else if info.Mode().IsRegular() {
			file, err := os.Open(path)
			if err != nil {
				return err
			}
			hash := sha256.New()
			_, copyErr := io.Copy(hash, file)
			closeErr := file.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
			record.SHA256 = hex.EncodeToString(hash.Sum(nil))
		}
		entries = append(entries, record)
		return nil
	})
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	return entries, err
}
