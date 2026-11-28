package modao

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var unsafeName = regexp.MustCompile(`[/\\:*?"<>|\s]+`)

func SafeName(value string) string {
	cleaned := strings.TrimSpace(unsafeName.ReplaceAllString(value, "_"))
	cleaned = strings.Trim(cleaned, "._")
	if cleaned == "" {
		cleaned = "board"
	}
	runes := []rune(cleaned)
	if len(runes) > 60 {
		cleaned = string(runes[:60])
	}
	return cleaned
}

func Timestamp(t time.Time) string {
	return t.UTC().Format("2006-01-02T15-04-05-000Z")
}

func NewRunDir(root string) (string, error) {
	if strings.TrimSpace(root) == "" {
		return "", fmt.Errorf("输出目录不能为空")
	}
	dir := filepath.Join(root, "pack-"+Timestamp(time.Now()))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return dir, nil
}

func SHA256Bytes(parts ...[]byte) string {
	hash := sha256.New()
	for index, part := range parts {
		if index > 0 {
			hash.Write([]byte{'\n'})
		}
		hash.Write(part)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func FileSHA256(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func NonEmptyFile(path string) (bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	return info.Mode().IsRegular() && info.Size() > 0, nil
}

func ResolveOutput(root, requested string) (string, error) {
	if strings.TrimSpace(requested) == "" {
		return root, nil
	}
	if filepath.IsAbs(requested) {
		return filepath.Clean(requested), nil
	}
	absoluteRoot, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	absolute, err := filepath.Abs(filepath.Join(root, requested))
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(absoluteRoot, absolute)
	if err != nil {
		return "", err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("输出路径逃出允许目录：%s", requested)
	}
	return absolute, nil
}

func WritePrivateOutputFile(path string, data []byte) error {
	return writeOutputFile(path, data, 0o600)
}

func WritePublicOutputFile(path string, data []byte) error {
	return writeOutputFile(path, data, 0o644)
}

func writeOutputFile(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	dirMode := os.FileMode(0o755)
	if mode == 0o600 {
		dirMode = 0o700
	}
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return err
	}
	temp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	defer os.Remove(tempName)
	if err := temp.Chmod(mode); err != nil {
		temp.Close()
		return err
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
	return os.Chmod(path, mode)
}
