package update

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/securefs"
)

const (
	PackageName        = "@yuantongkang/modao-d2c"
	GoModuleCmd        = "github.com/yuantongkang/modao-d2c/cmd/modao-d2c"
	GitHubRepo         = "yuantongkang/modao-d2c"
	DefaultNPMRegistry = "https://registry.npmjs.org"
	DefaultGitHubAPI   = "https://api.github.com"
	CheckInterval      = 20 * time.Hour
	CacheFilename      = "version.json"
	maxMetaBytes       = 4 << 20
	maxArchiveBytes    = 128 << 20
)

type Method string

const (
	MethodAuto   Method = "auto"
	MethodNPM    Method = "npm"
	MethodPNPM   Method = "pnpm"
	MethodBun    Method = "bun"
	MethodGo     Method = "go"
	MethodGitHub Method = "github"
)

type Semver struct {
	Major uint64
	Minor uint64
	Patch uint64
}

type CacheInfo struct {
	LatestVersion    string    `json:"latestVersion"`
	LastCheckedAt    time.Time `json:"lastCheckedAt"`
	DismissedVersion string    `json:"dismissedVersion,omitempty"`
	Source           string    `json:"source,omitempty"`
}

type CheckOptions struct {
	CurrentVersion string
	HomeDir        string
	Method         Method
	RegistryURL    string
	GitHubAPIURL   string
	ExecutablePath string
	GOOS           string
	GOARCH         string
	HTTPClient     *http.Client
	Now            func() time.Time
	Getenv         func(string) string
	LookPath       func(string) (string, error)
}

type CheckResult struct {
	CurrentVersion   string   `json:"currentVersion"`
	LatestVersion    string   `json:"latestVersion"`
	UpdateAvailable  bool     `json:"updateAvailable"`
	Method           Method   `json:"method"`
	Source           string   `json:"source"`
	NPMReady         bool     `json:"npmReady"`
	Command          string   `json:"command,omitempty"`
	CommandArgs      []string `json:"commandArgs,omitempty"`
	ReleaseURL       string   `json:"releaseUrl,omitempty"`
	TarballURL       string   `json:"tarballUrl,omitempty"`
	TarballName      string   `json:"tarballName,omitempty"`
	ChecksumsURL     string   `json:"checksumsUrl,omitempty"`
	DismissedVersion string   `json:"dismissedVersion,omitempty"`
	CheckedAt        string   `json:"checkedAt"`
}

type CommandRunner func(ctx context.Context, name string, args []string) error

type ApplyOptions struct {
	CheckOptions
	TargetVersion string
	Force         bool
	DryRun        bool
	Runner        CommandRunner
	GOOS          string
	GOARCH        string
}

type ApplyResult struct {
	Updated        bool   `json:"updated"`
	AlreadyLatest  bool   `json:"alreadyLatest,omitempty"`
	DryRun         bool   `json:"dryRun,omitempty"`
	CurrentVersion string `json:"currentVersion"`
	TargetVersion  string `json:"targetVersion"`
	Method         Method `json:"method"`
	Source         string `json:"source,omitempty"`
	Command        string `json:"command,omitempty"`
	ReplacedPath   string `json:"replacedPath,omitempty"`
	SHA256         string `json:"sha256,omitempty"`
	ReleaseURL     string `json:"releaseUrl,omitempty"`
}

func ParseMethod(raw string) (Method, error) {
	switch Method(strings.ToLower(strings.TrimSpace(raw))) {
	case "", MethodAuto:
		return MethodAuto, nil
	case MethodNPM:
		return MethodNPM, nil
	case MethodPNPM:
		return MethodPNPM, nil
	case MethodBun:
		return MethodBun, nil
	case MethodGo:
		return MethodGo, nil
	case MethodGitHub:
		return MethodGitHub, nil
	default:
		return "", fmt.Errorf("不支持的更新方式 %q；可选值：auto、npm、pnpm、bun、go、github", raw)
	}
}

func ParseSemver(raw string) (Semver, bool) {
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.TrimPrefix(trimmed, "v")
	if trimmed == "" || strings.ContainsAny(trimmed, "-+") {
		return Semver{}, false
	}
	parts := strings.Split(trimmed, ".")
	if len(parts) != 3 {
		return Semver{}, false
	}
	major, err1 := strconv.ParseUint(parts[0], 10, 64)
	minor, err2 := strconv.ParseUint(parts[1], 10, 64)
	patch, err3 := strconv.ParseUint(parts[2], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil {
		return Semver{}, false
	}
	return Semver{Major: major, Minor: minor, Patch: patch}, true
}

func IsSourceBuild(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.EqualFold(trimmed, "dev") {
		return true
	}
	parsed, ok := ParseSemver(trimmed)
	return ok && parsed.Major == 0 && parsed.Minor == 0 && parsed.Patch == 0
}

func IsNewer(latest, current string) (bool, bool) {
	l, okL := ParseSemver(latest)
	c, okC := ParseSemver(current)
	if !okL || !okC {
		return false, false
	}
	if l.Major != c.Major {
		return l.Major > c.Major, true
	}
	if l.Minor != c.Minor {
		return l.Minor > c.Minor, true
	}
	return l.Patch > c.Patch, true
}

func DetectMethod(exePath string, getenv func(string) string, lookPath func(string) (string, error), currentVersion string) Method {
	if getenv == nil {
		getenv = os.Getenv
	}
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	switch {
	case getenv("MODAO_MANAGED_BY_PNPM") == "1":
		return MethodPNPM
	case getenv("MODAO_MANAGED_BY_BUN") == "1":
		return MethodBun
	case getenv("MODAO_MANAGED_BY_NPM") == "1":
		return MethodNPM
	}

	slashPath := filepath.ToSlash(strings.ToLower(strings.TrimSpace(exePath)))
	if strings.Contains(slashPath, "/node_modules/@yuantongkang/modao-d2c") || strings.Contains(slashPath, "/@yuantongkang+modao-d2c") {
		switch {
		case strings.Contains(slashPath, "/.pnpm/"):
			return MethodPNPM
		case strings.Contains(slashPath, "/.bun/"):
			return MethodBun
		default:
			return MethodNPM
		}
	}

	if isGoBinPath(exePath, getenv) {
		return MethodGo
	}

	if IsSourceBuild(currentVersion) {
		if _, err := lookPath("npm"); err == nil {
			return MethodNPM
		}
	}
	return MethodGitHub
}

func isGoBinPath(exePath string, getenv func(string) string) bool {
	if strings.TrimSpace(exePath) == "" {
		return false
	}
	dir := filepath.Clean(filepath.Dir(exePath))
	candidates := make([]string, 0, 3)
	if gobin := strings.TrimSpace(getenv("GOBIN")); gobin != "" {
		candidates = append(candidates, filepath.Clean(gobin))
	}
	if gopath := strings.TrimSpace(getenv("GOPATH")); gopath != "" {
		for _, root := range filepath.SplitList(gopath) {
			if strings.TrimSpace(root) != "" {
				candidates = append(candidates, filepath.Join(filepath.Clean(root), "bin"))
			}
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates, filepath.Join(home, "go", "bin"))
	}
	for _, candidate := range candidates {
		if samePath(dir, candidate) {
			return true
		}
	}
	return false
}

func samePath(left, right string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(filepath.Clean(left), filepath.Clean(right))
	}
	return filepath.Clean(left) == filepath.Clean(right)
}

func CommandFor(method Method, targetVersion, registry string) (string, []string) {
	tag := "latest"
	if parsed, ok := ParseSemver(targetVersion); ok {
		tag = fmt.Sprintf("%d.%d.%d", parsed.Major, parsed.Minor, parsed.Patch)
	}
	spec := PackageName + "@" + tag
	registry = strings.TrimSpace(registry)
	switch method {
	case MethodNPM:
		args := []string{"install", "-g", spec}
		if registry != "" {
			args = append(args, "--registry="+registry)
		}
		return "npm", args
	case MethodPNPM:
		args := []string{"add", "-g", spec}
		if registry != "" {
			args = append(args, "--registry="+registry)
		}
		return "pnpm", args
	case MethodBun:
		args := []string{"install", "-g", spec}
		if registry != "" {
			args = append(args, "--registry="+registry)
		}
		return "bun", args
	case MethodGo:
		goRef := "latest"
		if tag != "latest" {
			goRef = "v" + tag
		}
		return "go", []string{"install", GoModuleCmd + "@" + goRef}
	default:
		return "", nil
	}
}

func FormatCommand(name string, args []string) string {
	if name == "" {
		return ""
	}
	if len(args) == 0 {
		return name
	}
	return name + " " + strings.Join(args, " ")
}

func CacheFilePath(homeDir string) string {
	return filepath.Join(homeDir, CacheFilename)
}

func ReadCache(homeDir string) (CacheInfo, error) {
	if strings.TrimSpace(homeDir) == "" {
		return CacheInfo{}, os.ErrNotExist
	}
	raw, err := os.ReadFile(CacheFilePath(homeDir))
	if err != nil {
		return CacheInfo{}, err
	}
	var info CacheInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		return CacheInfo{}, err
	}
	return info, nil
}

func WriteCache(homeDir string, info CacheInfo) error {
	if strings.TrimSpace(homeDir) == "" {
		return nil
	}
	encoded, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	return securefs.WritePrivateFile(CacheFilePath(homeDir), encoded)
}

func DismissVersion(homeDir, version string, now time.Time) error {
	prev, _ := ReadCache(homeDir)
	if prev.LatestVersion == "" {
		prev.LatestVersion = strings.TrimPrefix(strings.TrimSpace(version), "v")
	}
	if prev.LastCheckedAt.IsZero() {
		prev.LastCheckedAt = now.UTC()
	}
	prev.DismissedVersion = strings.TrimPrefix(strings.TrimSpace(version), "v")
	return WriteCache(homeDir, prev)
}

func NeedsRefresh(info *CacheInfo, now time.Time) bool {
	if info == nil || info.LastCheckedAt.IsZero() {
		return true
	}
	return now.Sub(info.LastCheckedAt) >= CheckInterval
}

type npmPackument struct {
	DistTags map[string]string            `json:"dist-tags"`
	Versions map[string]npmVersionPayload `json:"versions"`
}

type npmVersionPayload struct {
	Dist *struct {
		Tarball   string `json:"tarball"`
		Integrity string `json:"integrity"`
		Shasum    string `json:"shasum"`
	} `json:"dist"`
}

type githubRelease struct {
	TagName string `json:"tag_name"`
	HTMLURL string `json:"html_url"`
	Assets  []struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
	} `json:"assets"`
}

func ensureNPMVersionReady(packument npmPackument, expected string) (string, error) {
	latest := strings.TrimSpace(packument.DistTags["latest"])
	if latest == "" {
		return "", errors.New("npm 包缺少 latest dist-tag")
	}
	if expected != "" && latest != expected {
		return "", fmt.Errorf("npm latest 仍为 %s，尚未同步到 %s", latest, expected)
	}
	if _, ok := ParseSemver(latest); !ok {
		return "", fmt.Errorf("npm latest 版本号无效：%s", latest)
	}
	entry, ok := packument.Versions[latest]
	if !ok || entry.Dist == nil {
		return "", fmt.Errorf("npm 版本 %s 缺少 dist 元数据", latest)
	}
	if strings.TrimSpace(entry.Dist.Tarball) == "" || strings.TrimSpace(entry.Dist.Integrity) == "" {
		return "", fmt.Errorf("npm 版本 %s 缺少 tarball 或 integrity 校验信息", latest)
	}
	return latest, nil
}

func fetchNPMVersion(ctx context.Context, client *http.Client, registryURL string) (string, string, error) {
	base := strings.TrimRight(strings.TrimSpace(registryURL), "/")
	if base == "" {
		base = DefaultNPMRegistry
	}
	endpoint := base + "/@yuantongkang%2fmodao-d2c"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "modao-d2c-updater")
	resp, err := client.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("npm 查询失败：HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxMetaBytes))
	if err != nil {
		return "", "", err
	}
	var packument npmPackument
	if err := json.Unmarshal(raw, &packument); err != nil {
		return "", "", fmt.Errorf("解析 npm 元数据失败：%w", err)
	}
	latest, err := ensureNPMVersionReady(packument, "")
	if err != nil {
		return "", "", err
	}
	tarball := packument.Versions[latest].Dist.Tarball
	return latest, tarball, nil
}

func fetchGitHubRelease(ctx context.Context, client *http.Client, apiBaseURL, targetVersion, goos, goarch string) (ver, releaseURL, tarballURL, tarballName, checksumsURL string, err error) {
	base := strings.TrimRight(strings.TrimSpace(apiBaseURL), "/")
	if base == "" {
		base = DefaultGitHubAPI
	}
	endpoint := base + "/repos/" + GitHubRepo + "/releases/latest"
	if parsed, ok := ParseSemver(targetVersion); ok {
		endpoint = fmt.Sprintf("%s/repos/%s/releases/tags/v%d.%d.%d", base, GitHubRepo, parsed.Major, parsed.Minor, parsed.Patch)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", "", "", "", "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "modao-d2c-updater")
	resp, err := client.Do(req)
	if err != nil {
		return "", "", "", "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", "", "", "", fmt.Errorf("GitHub Release 查询失败：HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxMetaBytes))
	if err != nil {
		return "", "", "", "", "", err
	}
	var release githubRelease
	if err := json.Unmarshal(raw, &release); err != nil {
		return "", "", "", "", "", fmt.Errorf("解析 GitHub Release 失败：%w", err)
	}
	ver = strings.TrimPrefix(strings.TrimSpace(release.TagName), "v")
	if _, ok := ParseSemver(ver); !ok {
		return "", "", "", "", "", fmt.Errorf("GitHub Release 标签格式无效：%q", release.TagName)
	}
	if targetVersion != "" && ver != targetVersion {
		return "", "", "", "", "", fmt.Errorf("GitHub 返回版本 v%s 与目标 v%s 不一致", ver, targetVersion)
	}
	target, _ := platformTarget(goos, goarch)
	platformTarball := ""
	if target != "" {
		platformTarball = fmt.Sprintf("yuantongkang-modao-d2c-%s-%s.tgz", target, ver)
	}
	legacyTarball := fmt.Sprintf("yuantongkang-modao-d2c-%s.tgz", ver)
	var legacyURL string
	for _, asset := range release.Assets {
		switch asset.Name {
		case platformTarball:
			if platformTarball != "" {
				tarballURL = asset.BrowserDownloadURL
				tarballName = asset.Name
			}
		case legacyTarball:
			legacyURL = asset.BrowserDownloadURL
		case "SHA256SUMS":
			checksumsURL = asset.BrowserDownloadURL
		}
	}
	if tarballURL == "" && legacyURL != "" {
		tarballURL = legacyURL
		tarballName = legacyTarball
	}
	return ver, release.HTMLURL, tarballURL, tarballName, checksumsURL, nil
}

func isPackageManagerMethod(method Method) bool {
	return method == MethodNPM || method == MethodPNPM || method == MethodBun
}

func CheckLatest(ctx context.Context, opts CheckOptions) (CheckResult, error) {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn().UTC()
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 12 * time.Second}
	}
	method := opts.Method
	if method == "" || method == MethodAuto {
		exePath := opts.ExecutablePath
		if exePath == "" {
			exePath, _ = os.Executable()
		}
		method = DetectMethod(exePath, opts.Getenv, opts.LookPath, opts.CurrentVersion)
	}

	var latest, source, releaseURL, tarballURL, tarballName, checksumsURL string
	npmReady := false
	var firstErr error
	goos, goarch := opts.GOOS, opts.GOARCH
	if goos == "" {
		goos = runtime.GOOS
	}
	if goarch == "" {
		goarch = runtime.GOARCH
	}

	if isPackageManagerMethod(method) {
		if ver, tb, err := fetchNPMVersion(ctx, client, opts.RegistryURL); err == nil {
			latest, tarballURL, source, npmReady = ver, tb, "npm", true
			releaseURL = "https://www.npmjs.com/package/" + PackageName
		} else {
			firstErr = err
			if ghVer, ghURL, ghTB, ghTBName, ghSums, ghErr := fetchGitHubRelease(ctx, client, opts.GitHubAPIURL, "", goos, goarch); ghErr == nil {
				latest, releaseURL, tarballURL, tarballName, checksumsURL, source = ghVer, ghURL, ghTB, ghTBName, ghSums, "github"
			} else {
				return CheckResult{}, fmt.Errorf("检查最新版本失败（npm：%v；GitHub：%v）", firstErr, ghErr)
			}
		}
	} else {
		if ghVer, ghURL, ghTB, ghTBName, ghSums, ghErr := fetchGitHubRelease(ctx, client, opts.GitHubAPIURL, "", goos, goarch); ghErr == nil {
			latest, releaseURL, tarballURL, tarballName, checksumsURL, source = ghVer, ghURL, ghTB, ghTBName, ghSums, "github"
		} else {
			firstErr = ghErr
			if ver, tb, err := fetchNPMVersion(ctx, client, opts.RegistryURL); err == nil {
				latest, tarballURL, source, npmReady = ver, tb, "npm", true
				releaseURL = "https://www.npmjs.com/package/" + PackageName
			} else {
				return CheckResult{}, fmt.Errorf("检查最新版本失败（GitHub：%v；npm：%v）", firstErr, err)
			}
		}
	}

	prev, _ := ReadCache(opts.HomeDir)
	_ = WriteCache(opts.HomeDir, CacheInfo{
		LatestVersion:    latest,
		LastCheckedAt:    now,
		DismissedVersion: prev.DismissedVersion,
		Source:           source,
	})

	newer, comparable := IsNewer(latest, opts.CurrentVersion)
	if !comparable && IsSourceBuild(opts.CurrentVersion) {
		newer = true
	}
	cmdName, cmdArgs := CommandFor(method, latest, opts.RegistryURL)
	return CheckResult{
		CurrentVersion:   opts.CurrentVersion,
		LatestVersion:    latest,
		UpdateAvailable:  newer,
		Method:           method,
		Source:           source,
		NPMReady:         npmReady,
		Command:          FormatCommand(cmdName, cmdArgs),
		CommandArgs:      cmdArgs,
		ReleaseURL:       releaseURL,
		TarballURL:       tarballURL,
		TarballName:      tarballName,
		ChecksumsURL:     checksumsURL,
		DismissedVersion: prev.DismissedVersion,
		CheckedAt:        now.Format(time.RFC3339),
	}, nil
}

func Apply(ctx context.Context, opts ApplyOptions) (ApplyResult, error) {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	method := opts.Method
	if method == "" || method == MethodAuto {
		exePath := opts.ExecutablePath
		if exePath == "" {
			exePath, _ = os.Executable()
		}
		method = DetectMethod(exePath, opts.Getenv, opts.LookPath, opts.CurrentVersion)
	}

	goos := opts.GOOS
	if goos == "" {
		goos = opts.CheckOptions.GOOS
	}
	if goos == "" {
		goos = runtime.GOOS
	}
	goarch := opts.GOARCH
	if goarch == "" {
		goarch = opts.CheckOptions.GOARCH
	}
	if goarch == "" {
		goarch = runtime.GOARCH
	}

	targetVersion := strings.TrimPrefix(strings.TrimSpace(opts.TargetVersion), "v")
	var source, releaseURL, tarballURL, tarballName, checksumsURL string
	if targetVersion != "" {
		if _, ok := ParseSemver(targetVersion); !ok {
			return ApplyResult{}, fmt.Errorf("目标版本号无效：%q", opts.TargetVersion)
		}
		if method == MethodGitHub {
			ver, ghURL, ghTB, ghTBName, ghSums, err := fetchGitHubRelease(ctx, client, opts.GitHubAPIURL, targetVersion, goos, goarch)
			if err != nil {
				return ApplyResult{}, err
			}
			targetVersion, releaseURL, tarballURL, tarballName, checksumsURL, source = ver, ghURL, ghTB, ghTBName, ghSums, "github"
		} else if isPackageManagerMethod(method) {
			source = "npm"
			releaseURL = "https://www.npmjs.com/package/" + PackageName
		} else {
			source = "github"
		}
	} else {
		checked, err := CheckLatest(ctx, CheckOptions{
			CurrentVersion: opts.CurrentVersion,
			HomeDir:        opts.HomeDir,
			Method:         method,
			RegistryURL:    opts.RegistryURL,
			GitHubAPIURL:   opts.GitHubAPIURL,
			ExecutablePath: opts.ExecutablePath,
			GOOS:           goos,
			GOARCH:         goarch,
			HTTPClient:     client,
			Now:            nowFn,
			Getenv:         opts.Getenv,
			LookPath:       opts.LookPath,
		})
		if err != nil {
			return ApplyResult{}, err
		}
		if isPackageManagerMethod(method) && !checked.NPMReady {
			return ApplyResult{}, fmt.Errorf("GitHub 已发布 v%s，但 npm 尚未同步就绪；请稍后重试或改用 --method github", checked.LatestVersion)
		}
		targetVersion = checked.LatestVersion
		source = checked.Source
		releaseURL = checked.ReleaseURL
		tarballURL = checked.TarballURL
		tarballName = checked.TarballName
		checksumsURL = checked.ChecksumsURL
		if !opts.Force && !checked.UpdateAvailable {
			return ApplyResult{
				Updated:        false,
				AlreadyLatest:  true,
				DryRun:         opts.DryRun,
				CurrentVersion: opts.CurrentVersion,
				TargetVersion:  targetVersion,
				Method:         method,
				Source:         source,
				ReleaseURL:     releaseURL,
			}, nil
		}
	}

	if !opts.Force {
		if newer, comparable := IsNewer(targetVersion, opts.CurrentVersion); comparable && !newer && strings.TrimPrefix(strings.TrimSpace(opts.CurrentVersion), "v") == targetVersion {
			return ApplyResult{
				Updated:        false,
				AlreadyLatest:  true,
				DryRun:         opts.DryRun,
				CurrentVersion: opts.CurrentVersion,
				TargetVersion:  targetVersion,
				Method:         method,
				Source:         source,
				ReleaseURL:     releaseURL,
			}, nil
		}
	}

	if isPackageManagerMethod(method) || method == MethodGo {
		cmdName, cmdArgs := CommandFor(method, targetVersion, opts.RegistryURL)
		formatted := FormatCommand(cmdName, cmdArgs)
		if opts.DryRun {
			return ApplyResult{
				Updated:        false,
				DryRun:         true,
				CurrentVersion: opts.CurrentVersion,
				TargetVersion:  targetVersion,
				Method:         method,
				Source:         source,
				Command:        formatted,
				ReleaseURL:     releaseURL,
			}, nil
		}
		runner := opts.Runner
		if runner == nil {
			runner = defaultCommandRunner
		}
		if err := runner(ctx, cmdName, cmdArgs); err != nil {
			return ApplyResult{}, fmt.Errorf("执行更新命令 %q 失败：%w", formatted, err)
		}
		_ = WriteCache(opts.HomeDir, CacheInfo{
			LatestVersion: targetVersion,
			LastCheckedAt: nowFn().UTC(),
			Source:        source,
		})
		return ApplyResult{
			Updated:        true,
			CurrentVersion: opts.CurrentVersion,
			TargetVersion:  targetVersion,
			Method:         method,
			Source:         source,
			Command:        formatted,
			ReleaseURL:     releaseURL,
		}, nil
	}

	exePath := opts.ExecutablePath
	if exePath == "" {
		var err error
		exePath, err = os.Executable()
		if err != nil {
			return ApplyResult{}, fmt.Errorf("无法定位当前可执行文件：%w", err)
		}
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}
	// latest 可能暂时不可用或附件尚未同步。npm 主包只提供版本线索，
	// GitHub 安装仍须由同版本标签提供平台包和校验文件。
	if opts.TargetVersion == "" && (tarballURL == "" || checksumsURL == "") {
		var err error
		_, releaseURL, tarballURL, tarballName, checksumsURL, err = fetchGitHubRelease(ctx, client, opts.GitHubAPIURL, targetVersion, goos, goarch)
		if err != nil {
			return ApplyResult{}, fmt.Errorf("查询 GitHub v%s 安装附件失败（版本来源 %s）：%w", targetVersion, source, err)
		}
	}
	if tarballURL == "" || checksumsURL == "" {
		return ApplyResult{}, fmt.Errorf("GitHub Release v%s 缺少安装包或 SHA256SUMS 附件", targetVersion)
	}
	if opts.DryRun {
		return ApplyResult{
			Updated:        false,
			DryRun:         true,
			CurrentVersion: opts.CurrentVersion,
			TargetVersion:  targetVersion,
			Method:         MethodGitHub,
			Source:         "github",
			ReplacedPath:   exePath,
			ReleaseURL:     releaseURL,
		}, nil
	}
	sum, err := downloadAndReplaceBinary(ctx, client, tarballURL, tarballName, checksumsURL, targetVersion, exePath, goos, goarch)
	if err != nil {
		return ApplyResult{}, err
	}
	_ = WriteCache(opts.HomeDir, CacheInfo{
		LatestVersion: targetVersion,
		LastCheckedAt: nowFn().UTC(),
		Source:        "github",
	})
	return ApplyResult{
		Updated:        true,
		CurrentVersion: opts.CurrentVersion,
		TargetVersion:  targetVersion,
		Method:         MethodGitHub,
		Source:         "github",
		ReplacedPath:   exePath,
		SHA256:         sum,
		ReleaseURL:     releaseURL,
	}, nil
}

func defaultCommandRunner(ctx context.Context, name string, args []string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func platformTarget(goos, goarch string) (string, error) {
	var platform string
	switch goos {
	case "darwin":
		platform = "darwin"
	case "linux":
		platform = "linux"
	case "windows":
		platform = "win32"
	default:
		return "", fmt.Errorf("暂不支持 %s/%s 的独立二进制自动更新", goos, goarch)
	}
	var arch string
	switch goarch {
	case "arm64":
		arch = "arm64"
	case "amd64":
		arch = "x64"
	default:
		return "", fmt.Errorf("暂不支持 %s/%s 的独立二进制自动更新", goos, goarch)
	}
	target := platform + "-" + arch
	if target == "win32-arm64" {
		return "", fmt.Errorf("暂不支持 %s/%s 的独立二进制自动更新", goos, goarch)
	}
	return target, nil
}

func distBinaryEntries(goos, goarch string) ([]string, error) {
	target, err := platformTarget(goos, goarch)
	if err != nil {
		return nil, err
	}
	name := "modao-d2c"
	if goos == "windows" {
		name = "modao-d2c.exe"
	}
	return []string{
		"package/bin/" + name,
		"package/dist/" + target + "/" + name,
	}, nil
}

func downloadBytes(ctx context.Context, client *http.Client, rawURL string, limit int64) ([]byte, error) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
		return nil, fmt.Errorf("下载地址无效：%s", rawURL)
	}
	if parsed.Scheme == "http" {
		host := strings.Trim(strings.ToLower(parsed.Hostname()), "[]")
		if host != "localhost" && host != "127.0.0.1" && host != "::1" {
			return nil, fmt.Errorf("拒绝通过明文 HTTP 下载更新包：%s", rawURL)
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "modao-d2c-updater")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("下载失败：HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("下载文件超过大小上限")
	}
	return data, nil
}

func lookupExpectedSHA256(checksums []byte, filename string) (string, error) {
	scanner := bufio.NewScanner(strings.NewReader(string(checksums)))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			continue
		}
		candidate := strings.TrimPrefix(fields[1], "*")
		if candidate == filename || filepath.Base(candidate) == filename {
			sum := strings.ToLower(fields[0])
			if len(sum) != 64 {
				return "", fmt.Errorf("SHA256SUMS 中 %s 的校验值格式无效", filename)
			}
			return sum, nil
		}
	}
	return "", fmt.Errorf("SHA256SUMS 中缺少 %s 的校验记录", filename)
}

func extractTarballEntry(tgz []byte, entryPath string) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(tgz))
	if err != nil {
		return nil, fmt.Errorf("解压安装包失败：%w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("读取安装包目录失败：%w", err)
		}
		if filepath.ToSlash(strings.TrimPrefix(header.Name, "./")) == entryPath && header.Typeflag == tar.TypeReg {
			data, readErr := io.ReadAll(io.LimitReader(tr, maxArchiveBytes))
			if readErr != nil {
				return nil, readErr
			}
			if len(data) == 0 {
				return nil, fmt.Errorf("安装包中的可执行文件为空")
			}
			return data, nil
		}
	}
	return nil, fmt.Errorf("安装包中未找到 %s", entryPath)
}

func downloadAndReplaceBinary(ctx context.Context, client *http.Client, tarballURL, tarballName, checksumsURL, targetVersion, exePath, goos, goarch string) (string, error) {
	entries, err := distBinaryEntries(goos, goarch)
	if err != nil {
		return "", err
	}
	sumsRaw, err := downloadBytes(ctx, client, checksumsURL, maxMetaBytes)
	if err != nil {
		return "", fmt.Errorf("下载 SHA256SUMS 失败：%w", err)
	}
	archiveName := strings.TrimSpace(tarballName)
	if archiveName == "" {
		archiveName = fmt.Sprintf("yuantongkang-modao-d2c-%s.tgz", targetVersion)
	}
	expectedSum, err := lookupExpectedSHA256(sumsRaw, archiveName)
	if err != nil {
		return "", err
	}
	tgzRaw, err := downloadBytes(ctx, client, tarballURL, maxArchiveBytes)
	if err != nil {
		return "", fmt.Errorf("下载安装包失败：%w", err)
	}
	actualDigest := sha256.Sum256(tgzRaw)
	actualSum := hex.EncodeToString(actualDigest[:])
	if actualSum != expectedSum {
		return "", fmt.Errorf("安装包 SHA-256 校验不匹配（预期 %s，实际 %s）", expectedSum, actualSum)
	}
	var binaryBytes []byte
	var extractErr error
	for _, entryPath := range entries {
		binaryBytes, extractErr = extractTarballEntry(tgzRaw, entryPath)
		if extractErr == nil {
			break
		}
	}
	if extractErr != nil {
		return "", extractErr
	}
	if err := replaceExecutable(exePath, binaryBytes, goos); err != nil {
		return "", err
	}
	return actualSum, nil
}

func replaceExecutable(exePath string, binaryBytes []byte, goos string) error {
	dir := filepath.Dir(exePath)
	tmp, err := os.CreateTemp(dir, ".modao-d2c-update-*")
	if err != nil {
		return fmt.Errorf("无法在 %s 创建临时文件（请检查目录写权限）：%w", dir, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(binaryBytes); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o755); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if goos == "windows" {
		backup := exePath + ".old"
		_ = os.Remove(backup)
		if err := os.Rename(exePath, backup); err != nil {
			return fmt.Errorf("替换 Windows 可执行文件失败：%w", err)
		}
		if err := os.Rename(tmpPath, exePath); err != nil {
			_ = os.Rename(backup, exePath)
			return fmt.Errorf("写入新版本可执行文件失败：%w", err)
		}
		cleanup = false
		return nil
	}
	if err := os.Rename(tmpPath, exePath); err != nil {
		return fmt.Errorf("替换可执行文件失败：%w", err)
	}
	cleanup = false
	return nil
}
