package modao

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/report"
	"github.com/yuantongkang/modao-d2c/internal/session"
	_ "modernc.org/sqlite"
)

const (
	chromeWebKitEpochDeltaSeconds = 11644473600
)

// ChromeImportOptions configures CLI-triggered credential import from default Chrome.
type ChromeImportOptions struct {
	Config         Config
	Profile        string
	ChromeDir      string
	ShareURL       string
	NoVerify       bool
	NoLocalStorage bool
	Stderr         io.Writer
}

// ChromeImportResult summarizes an auth import from Chrome without exposing secret values.
type ChromeImportResult struct {
	OK               bool              `json:"ok"`
	Browser          string            `json:"browser"`
	Profile          string            `json:"profile"`
	ProfileName      string            `json:"profileName,omitempty"`
	AuthMethod       string            `json:"authMethod"`
	Path             string            `json:"path"`
	Cookies          int               `json:"cookies"`
	LocalStorageKeys map[string]int    `json:"localStorageKeys,omitempty"`
	Verified         bool              `json:"verified"`
	Revision         *DocumentRevision `json:"revision,omitempty"`
	Warnings         []string          `json:"warnings,omitempty"`
}

type chromeDecryptFn func(hostKey string, encrypted []byte, metaVersion int) (string, error)

type chromeLocalState struct {
	Profile struct {
		LastUsed  string `json:"last_used"`
		InfoCache map[string]struct {
			Name string `json:"name"`
		} `json:"info_cache"`
	} `json:"profile"`
	OSCrypt struct {
		EncryptedKey         string `json:"encrypted_key"`
		AppBoundEncryptedKey string `json:"app_bound_encrypted_key"`
	} `json:"os_crypt"`
}

// ImportChromeAuth triggers the OS-sanctioned Chrome credential authorization
// (macOS Keychain / Windows DPAPI / Linux Secret Service), reads Modao cookies
// and LocalStorage from a safe read-only snapshot of the default Chrome profile,
// persists them to config.Paths.Session, and optionally verifies live access.
func ImportChromeAuth(ctx context.Context, opts ChromeImportOptions) (ChromeImportResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	chromeDir := strings.TrimSpace(opts.ChromeDir)
	if chromeDir == "" {
		var err error
		chromeDir, err = defaultChromeUserDataDir()
		if err != nil {
			return ChromeImportResult{}, err
		}
	}
	profileDir, profileID, profileName, err := resolveChromeProfile(chromeDir, opts.Profile)
	if err != nil {
		return ChromeImportResult{}, err
	}
	cookiesPath, err := locateChromeCookiesFile(profileDir)
	if err != nil {
		return ChromeImportResult{}, err
	}
	allowedHosts, normalizedOrigins, err := parseAllowedOrigins(opts.Config.Browser.Origins)
	if err != nil {
		return ChromeImportResult{}, err
	}

	decrypt, authMethod, err := newPlatformChromeDecryptor(ctx, chromeDir, opts.Stderr)
	if err != nil {
		return ChromeImportResult{}, err
	}

	snapshotDir, err := os.MkdirTemp("", "modao-chrome-auth-*")
	if err != nil {
		return ChromeImportResult{}, fmt.Errorf("创建临时目录失败：%w", err)
	}
	_ = os.Chmod(snapshotDir, 0o700)
	defer os.RemoveAll(snapshotDir)

	snapshotDB := filepath.Join(snapshotDir, "Cookies")
	if err := copyFileShared(cookiesPath, snapshotDB); err != nil {
		return ChromeImportResult{}, fmt.Errorf("读取 Chrome Cookies 文件失败：%w", err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		srcAux := cookiesPath + suffix
		if _, statErr := os.Stat(srcAux); statErr == nil {
			_ = copyFileShared(srcAux, snapshotDB+suffix)
		}
	}

	cookies, warnings, err := readChromeCookiesDB(ctx, snapshotDB, allowedHosts, decrypt)
	if err != nil {
		return ChromeImportResult{}, err
	}
	if len(cookies) == 0 {
		return ChromeImportResult{}, fmt.Errorf("在 Chrome 配置 %s 中未找到有效的墨刀（modao.cc）登录 Cookie，请先在 Chrome 登录墨刀或使用 modao-d2c auth login", profileID)
	}

	var lsByOrigin map[string]map[string]string
	lsCounts := map[string]int{}
	if !opts.NoLocalStorage {
		if extracted, lsErr := readChromeLocalStorage(profileDir, normalizedOrigins); lsErr == nil {
			lsByOrigin = extracted
			for origin, kv := range extracted {
				if len(kv) > 0 {
					lsCounts[origin] = len(kv)
				}
			}
		} else {
			warnings = append(warnings, fmt.Sprintf("读取 Chrome LocalStorage 跳过：%v", lsErr))
		}
	}

	originStates := make([]session.OriginState, 0, len(normalizedOrigins))
	for _, origin := range normalizedOrigins {
		state := session.OriginState{Origin: origin}
		if lsByOrigin != nil && len(lsByOrigin[origin]) > 0 {
			state.LocalStorage = lsByOrigin[origin]
		}
		originStates = append(originStates, state)
	}

	doc := session.Document{
		SavedAt: time.Now().UTC().Format(time.RFC3339),
		Cookies: cookies,
		Origins: originStates,
	}
	if err := doc.Validate(SessionPolicy(opts.Config)); err != nil {
		return ChromeImportResult{}, fmt.Errorf("导入的登录态校验失败：%w", err)
	}
	if err := report.WritePrivateJSON(opts.Config.Paths.Session, doc); err != nil {
		return ChromeImportResult{}, fmt.Errorf("写入登录态文件失败：%w", err)
	}

	result := ChromeImportResult{
		OK:               true,
		Browser:          "chrome",
		Profile:          profileID,
		ProfileName:      profileName,
		AuthMethod:       authMethod,
		Path:             opts.Config.Paths.Session,
		Cookies:          len(cookies),
		LocalStorageKeys: lsCounts,
		Warnings:         warnings,
	}

	if !opts.NoVerify {
		verifyURL := strings.TrimSpace(opts.ShareURL)
		if verifyURL == "" {
			verifyURL = strings.TrimSpace(opts.Config.Browser.ShareURL)
		}
		if verifyURL != "" {
			verifyCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			rev, vErr := CheckDocumentRevision(verifyCtx, opts.Config, &doc, verifyURL)
			if vErr != nil {
				result.Warnings = append(result.Warnings, fmt.Sprintf("登录态已保存，但在线验活失败：%v", vErr))
			} else {
				result.Verified = true
				result.Revision = &rev
			}
		}
	}
	return result, nil
}

func parseAllowedOrigins(rawOrigins []string) ([]string, []string, error) {
	seenOrigin := map[string]struct{}{}
	origins := make([]string, 0, len(rawOrigins)+len(DefaultOrigins))
	hosts := make([]string, 0, len(rawOrigins)+len(DefaultOrigins))
	seenHost := map[string]struct{}{}
	all := append([]string(nil), DefaultOrigins...)
	all = append(all, rawOrigins...)
	for _, raw := range all {
		parsed, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || parsed.Host == "" {
			return nil, nil, fmt.Errorf("origin 非法：%s", raw)
		}
		norm := parsed.Scheme + "://" + parsed.Host
		if _, ok := seenOrigin[norm]; !ok {
			seenOrigin[norm] = struct{}{}
			origins = append(origins, norm)
		}
		host := strings.ToLower(parsed.Hostname())
		if _, ok := seenHost[host]; !ok {
			seenHost[host] = struct{}{}
			hosts = append(hosts, host)
		}
	}
	sort.Strings(origins)
	sort.Strings(hosts)
	return hosts, origins, nil
}

func resolveChromeProfile(chromeDir, requestedProfile string) (profileDir, profileID, profileName string, err error) {
	state := readChromeLocalState(chromeDir)
	requested := strings.TrimSpace(requestedProfile)
	if requested == "" {
		if state != nil && strings.TrimSpace(state.Profile.LastUsed) != "" {
			requested = strings.TrimSpace(state.Profile.LastUsed)
		} else {
			requested = "Default"
		}
	}
	candidate := filepath.Join(chromeDir, requested)
	if info, statErr := os.Stat(candidate); statErr == nil && info.IsDir() {
		name := ""
		if state != nil {
			name = state.Profile.InfoCache[requested].Name
		}
		return candidate, requested, name, nil
	}
	// Allow matching by human-readable profile display name from Local State.
	if state != nil {
		for dirName, meta := range state.Profile.InfoCache {
			if strings.EqualFold(strings.TrimSpace(meta.Name), requested) {
				matched := filepath.Join(chromeDir, dirName)
				if info, statErr := os.Stat(matched); statErr == nil && info.IsDir() {
					return matched, dirName, meta.Name, nil
				}
			}
		}
	}
	return "", "", "", fmt.Errorf("未找到 Chrome 配置目录 %q（根目录：%s）", requested, chromeDir)
}

func readChromeLocalState(chromeDir string) *chromeLocalState {
	f, err := openSharedRead(filepath.Join(chromeDir, "Local State"))
	if err != nil {
		return nil
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 8<<20))
	if err != nil {
		return nil
	}
	var state chromeLocalState
	if json.Unmarshal(raw, &state) != nil {
		return nil
	}
	return &state
}

func locateChromeCookiesFile(profileDir string) (string, error) {
	candidates := []string{
		filepath.Join(profileDir, "Network", "Cookies"),
		filepath.Join(profileDir, "Cookies"),
	}
	for _, p := range candidates {
		if info, err := os.Stat(p); err == nil && !info.IsDir() && info.Size() > 0 {
			return p, nil
		}
	}
	return "", fmt.Errorf("未在 Chrome 配置目录找到 Cookies 数据库：%s", profileDir)
}

func copyFileShared(src, dst string) error {
	in, err := openSharedRead(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	return errors.Join(copyErr, closeErr)
}

func readChromeCookiesDB(ctx context.Context, dbPath string, allowedHosts []string, decrypt chromeDecryptFn) ([]session.Cookie, []string, error) {
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, nil, fmt.Errorf("打开 Cookies SQLite 失败：%w", err)
	}
	defer db.Close()

	metaVersion := 0
	_ = db.QueryRowContext(ctx, `SELECT CAST(value AS INTEGER) FROM meta WHERE key = 'version'`).Scan(&metaVersion)

	allowedSet := make(map[string]struct{}, len(allowedHosts))
	for _, h := range allowedHosts {
		allowedSet[strings.ToLower(strings.TrimPrefix(strings.TrimSpace(h), "."))] = struct{}{}
	}

	rows, err := db.QueryContext(ctx, `
		SELECT host_key, name, value, encrypted_value, path, expires_utc, is_secure, is_httponly, samesite
		FROM cookies
		WHERE host_key LIKE '%modao.cc'
		ORDER BY host_key, name, path
	`)
	if err != nil {
		return nil, nil, fmt.Errorf("查询 Chrome Cookies 表失败：%w", err)
	}
	defer rows.Close()

	nowUnix := float64(time.Now().Unix())
	var cookies []session.Cookie
	var warnings []string
	var v20Blocked int
	var decryptErrs int

	for rows.Next() {
		var (
			hostKey    string
			name       string
			plainVal   string
			encVal     []byte
			path       string
			expiresUTC int64
			isSecure   int
			isHTTPOnly int
			sameSite   int
		)
		if err := rows.Scan(&hostKey, &name, &plainVal, &encVal, &path, &expiresUTC, &isSecure, &isHTTPOnly, &sameSite); err != nil {
			return nil, nil, fmt.Errorf("扫描 Cookie 记录失败：%w", err)
		}
		normHost := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(hostKey), "."))
		if _, ok := allowedSet[normHost]; !ok {
			continue
		}
		expires := chromeWebKitTimeToUnix(expiresUTC)
		if expires > 0 && expires < nowUnix {
			continue
		}
		val := plainVal
		if val == "" && len(encVal) > 0 {
			if bytes.HasPrefix(encVal, []byte("v20")) {
				v20Blocked++
				continue
			}
			dec, decErr := decrypt(hostKey, encVal, metaVersion)
			if decErr != nil {
				decryptErrs++
				continue
			}
			val = dec
		}
		if val == "" {
			continue
		}
		if strings.TrimSpace(path) == "" {
			path = "/"
		}
		cookies = append(cookies, session.Cookie{
			Name:     name,
			Value:    val,
			Domain:   hostKey,
			Path:     path,
			Expires:  expires,
			HTTPOnly: isHTTPOnly != 0,
			Secure:   isSecure != 0,
			SameSite: chromeSameSiteString(sameSite),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	if v20Blocked > 0 {
		msg := fmt.Sprintf("检测到 %d 条 Windows Chrome v20 App-Bound Encryption Cookie（受系统级提权服务保护，无法从外部进程直接解密）；若验证失败请运行 modao-d2c auth login", v20Blocked)
		if len(cookies) == 0 {
			return nil, nil, errors.New(msg)
		}
		warnings = append(warnings, msg)
	}
	if decryptErrs > 0 {
		warnings = append(warnings, fmt.Sprintf("有 %d 条 Cookie 解密失败并已跳过", decryptErrs))
	}
	return cookies, warnings, nil
}

func chromeWebKitTimeToUnix(micros int64) float64 {
	if micros <= 0 {
		return 0
	}
	unixSec := float64(micros)/1e6 - chromeWebKitEpochDeltaSeconds
	if unixSec <= 0 {
		return 0
	}
	return unixSec
}

func chromeSameSiteString(v int) string {
	switch v {
	case 0:
		return "None"
	case 1:
		return "Lax"
	case 2:
		return "Strict"
	default:
		return ""
	}
}

func stripChromiumV24DomainHash(hostKey string, plain []byte, metaVersion int) []byte {
	if metaVersion < 24 || len(plain) < sha256.Size {
		return plain
	}
	want := sha256.Sum256([]byte(hostKey))
	if bytes.Equal(plain[:sha256.Size], want[:]) {
		return plain[sha256.Size:]
	}
	// Fallback: Chromium v24 always prepends 32 bytes when hostKey matches canonical form.
	if trimmed := strings.TrimSpace(hostKey); trimmed != hostKey {
		alt := sha256.Sum256([]byte(trimmed))
		if bytes.Equal(plain[:sha256.Size], alt[:]) {
			return plain[sha256.Size:]
		}
	}
	return plain
}

func decryptChromeAES128CBC(key, encrypted []byte) ([]byte, error) {
	if len(encrypted) <= 3 {
		return nil, errors.New("加密数据长度不足")
	}
	ct := encrypted[3:]
	if len(ct) == 0 || len(ct)%aes.BlockSize != 0 {
		return nil, errors.New("AES-CBC 密文长度不是块大小的整数倍")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	iv := bytes.Repeat([]byte{' '}, aes.BlockSize)
	plain := make([]byte, len(ct))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(plain, ct)
	return pkcs7Unpad(plain, aes.BlockSize)
}

func decryptChromeAES256GCM(key, encrypted []byte) ([]byte, error) {
	if len(encrypted) < 3+12+16 {
		return nil, errors.New("AES-GCM 密文长度不足")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := encrypted[3 : 3+gcm.NonceSize()]
	ct := encrypted[3+gcm.NonceSize():]
	return gcm.Open(nil, nonce, ct, nil)
}

func pkcs7Unpad(data []byte, blockSize int) ([]byte, error) {
	if len(data) == 0 || len(data)%blockSize != 0 {
		return nil, errors.New("PKCS#7 填充长度无效")
	}
	pad := int(data[len(data)-1])
	if pad == 0 || pad > blockSize || pad > len(data) {
		return nil, errors.New("PKCS#7 填充字节无效")
	}
	for _, b := range data[len(data)-pad:] {
		if int(b) != pad {
			return nil, errors.New("PKCS#7 填充校验失败")
		}
	}
	return data[:len(data)-pad], nil
}
