package cdp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/yuantongkang/modao-d2c/internal/securefs"
)

type extensionManifest struct {
	ManifestVersion int      `json:"manifest_version"`
	Name            string   `json:"name"`
	Version         string   `json:"version"`
	Permissions     []string `json:"permissions"`
	HostPermissions []string `json:"host_permissions"`
}

func validateExtension(path string) (ExtensionInfo, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return ExtensionInfo{}, err
	}
	real, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return ExtensionInfo{}, err
	}
	if filepath.Base(real) != "react-scan-toggle" {
		return ExtensionInfo{}, fmt.Errorf("扩展未在显式允许列表：%s", filepath.Base(real))
	}
	manifestPath := filepath.Join(real, "manifest.json")
	info, err := os.Lstat(manifestPath)
	if err != nil {
		return ExtensionInfo{}, fmt.Errorf("扩展缺少 manifest.json：%w", err)
	}
	if !info.Mode().IsRegular() {
		return ExtensionInfo{}, fmt.Errorf("扩展 manifest.json 不是普通文件")
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return ExtensionInfo{}, err
	}
	if len(raw) > 256*1024 {
		return ExtensionInfo{}, fmt.Errorf("扩展 manifest.json 过大")
	}
	var manifest extensionManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return ExtensionInfo{}, fmt.Errorf("扩展 manifest.json 无效：%w", err)
	}
	if manifest.ManifestVersion != 3 {
		return ExtensionInfo{}, fmt.Errorf("只允许 Manifest V3 扩展")
	}
	if strings.TrimSpace(manifest.Name) == "" || strings.TrimSpace(manifest.Version) == "" {
		return ExtensionInfo{}, fmt.Errorf("扩展 name/version 不能为空")
	}
	allowedPermissions := map[string]bool{"activeTab": true, "scripting": true}
	for _, permission := range manifest.Permissions {
		if !allowedPermissions[permission] {
			return ExtensionInfo{}, fmt.Errorf("扩展权限不在 allowlist：%s", permission)
		}
	}
	if len(manifest.HostPermissions) > 0 {
		return ExtensionInfo{}, fmt.Errorf("扩展不允许 host_permissions")
	}
	entries, err := securefs.HashTree(real, nil)
	if err != nil {
		return ExtensionInfo{}, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	hash := sha256.New()
	for _, entry := range entries {
		if strings.TrimSpace(entry.Link) != "" {
			return ExtensionInfo{}, fmt.Errorf("扩展目录不允许符号链接：%s", entry.Path)
		}
		fmt.Fprintf(hash, "%s\x00%s\x00%d\n", entry.Path, entry.SHA256, entry.Size)
	}
	return ExtensionInfo{
		Path: real, Name: manifest.Name, Version: manifest.Version,
		SHA256: hex.EncodeToString(hash.Sum(nil)),
	}, nil
}

func ValidateExtension(path string) (ExtensionInfo, error) {
	return validateExtension(path)
}

func (b *browser) loadExtensions(ctx context.Context) error {
	loaded := make([]ExtensionInfo, 0, len(b.options.Extensions))
	for _, path := range b.options.Extensions {
		info, err := validateExtension(path)
		if err != nil {
			return err
		}
		var response struct {
			ID string `json:"id"`
		}
		if err := b.Call(ctx, "Extensions.loadUnpacked", map[string]any{"path": info.Path}, &response); err != nil {
			return fmt.Errorf("加载扩展 %s 失败：%w", info.Name, err)
		}
		info.ID = response.ID
		loaded = append(loaded, info)
	}
	b.mu.Lock()
	b.extensions = loaded
	b.mu.Unlock()
	return nil
}
