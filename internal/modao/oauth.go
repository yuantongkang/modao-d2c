package modao

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/securefs"
	"github.com/yuantongkang/modao-d2c/internal/session"
)

// pixsoTokenRecord persists an OAuth2 Bearer token exchanged from modao.cc cookies
// strictly inside a 0600 private file, bound to the current session.json fingerprint.
// It is never serialized to stdout, reports, or logs.
type pixsoTokenRecord struct {
	SchemaVersion int    `json:"schemaVersion"`
	SessionSHA256 string `json:"sessionSha256"`
	AccessToken   string `json:"accessToken"`
	RefreshToken  string `json:"refreshToken,omitempty"`
	ExpiresAtUnix int64  `json:"expiresAtUnix,omitempty"`
	UpdatedAt     string `json:"updatedAt"`
}

// PixsoOAuthClient manages zero-browser OAuth2 Bearer tokens for ps.modao.cc APIs
// (/api/pix/d2c/dsl2code, /api/pix/version/*, /api/comment/Pixso/*).
type PixsoOAuthClient struct {
	HTTPClient  *http.Client
	ModaoOrigin string
	PixOrigin   string
}

func DefaultPixsoOAuthClient() *PixsoOAuthClient {
	return &PixsoOAuthClient{
		HTTPClient:  &http.Client{Timeout: 15 * time.Second},
		ModaoOrigin: "https://modao.cc",
		PixOrigin:   "https://ps.modao.cc",
	}
}

var (
	oauthMemMu    sync.Mutex
	oauthMemCache = map[string]pixsoTokenRecord{}
)

func pixsoTokenCachePath(config Config) string {
	home := strings.TrimSpace(config.Paths.Home)
	if home == "" {
		home = filepath.Dir(filepath.Dir(config.Paths.Session))
	}
	return filepath.Join(home, "auth", "pixso-token.json")
}

func sessionFingerprint(config Config, auth *session.Document) string {
	if p := strings.TrimSpace(config.Paths.Session); p != "" {
		if raw, err := os.ReadFile(p); err == nil && len(raw) > 0 {
			return SHA256Bytes(raw)
		}
	}
	if auth != nil {
		var parts []string
		for _, ck := range auth.Cookies {
			if ck.Name == "_imock_session" || ck.Name == "SERVERID" {
				parts = append(parts, ck.Domain+":"+ck.Name+"="+SHA256Bytes([]byte(ck.Value))[:16])
			}
		}
		if len(parts) > 0 {
			return SHA256Bytes([]byte(strings.Join(parts, "|")))
		}
	}
	return "ephemeral"
}

func parseJWTExp(token string) int64 {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return 0
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return 0
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return 0
	}
	return claims.Exp
}

func tokenFresh(rec pixsoTokenRecord, now time.Time) bool {
	if strings.TrimSpace(rec.AccessToken) == "" {
		return false
	}
	if rec.ExpiresAtUnix > 0 {
		return rec.ExpiresAtUnix > now.Unix()+90
	}
	if t, err := time.Parse(time.RFC3339Nano, rec.UpdatedAt); err == nil {
		return now.Sub(t) < 20*time.Minute
	}
	return false
}

// AcquireBearerToken obtains a valid ps.modao.cc OAuth2 Bearer access_token without
// opening a browser:
//  1. In-memory / disk cache (0ms if JWT exp is still fresh and session fingerprint matches)
//  2. POST /api/user/user/refresh_token (~199ms if refresh_token is cached)
//  3. Full zero-browser cookie handshake: /entry/preview -> /go-401/oauth/authorize -> /api/user-3rd/login (~600-800ms)
func (c *PixsoOAuthClient) AcquireBearerToken(
	ctx context.Context,
	config Config,
	auth *session.Document,
	shareURL string,
	forceRefresh bool,
) (string, error) {
	if auth == nil {
		loaded, err := LoadAuth(config)
		if err != nil {
			return "", fmt.Errorf("读取墨刀登录态失败：%w", err)
		}
		auth = loaded
	}
	if err := auth.Validate(SessionPolicy(config)); err != nil {
		return "", err
	}
	fp := sessionFingerprint(config, auth)
	cachePath := pixsoTokenCachePath(config)
	now := time.Now()

	// 1. Check in-memory and on-disk 0600 token cache.
	var cached pixsoTokenRecord
	oauthMemMu.Lock()
	if rec, ok := oauthMemCache[cachePath]; ok && rec.SessionSHA256 == fp {
		cached = rec
	}
	oauthMemMu.Unlock()
	if cached.AccessToken == "" && cached.RefreshToken == "" {
		if raw, err := os.ReadFile(cachePath); err == nil {
			var rec pixsoTokenRecord
			if json.Unmarshal(raw, &rec) == nil && rec.SessionSHA256 == fp {
				cached = rec
			}
		}
	}
	if !forceRefresh && tokenFresh(cached, now) {
		return cached.AccessToken, nil
	}

	modaoOrigin := strings.TrimRight(c.ModaoOrigin, "/")
	if modaoOrigin == "" {
		modaoOrigin = "https://modao.cc"
	}
	pixOrigin := strings.TrimRight(c.PixOrigin, "/")
	if pixOrigin == "" {
		pixOrigin = "https://ps.modao.cc"
	}
	httpClient := c.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}

	saveRec := func(accessTok, refreshTok string) string {
		exp := parseJWTExp(accessTok)
		rec := pixsoTokenRecord{
			SchemaVersion: 1,
			SessionSHA256: fp,
			AccessToken:   accessTok,
			RefreshToken:  refreshTok,
			ExpiresAtUnix: exp,
			UpdatedAt:     time.Now().UTC().Format(time.RFC3339Nano),
		}
		oauthMemMu.Lock()
		oauthMemCache[cachePath] = rec
		oauthMemMu.Unlock()
		if encoded, err := json.Marshal(rec); err == nil {
			_ = os.MkdirAll(filepath.Dir(cachePath), 0o700)
			_ = securefs.WriteFileAtomic(cachePath, encoded, 0o600)
		}
		return accessTok
	}

	// 2. Try fast refresh_token path (~199ms).
	if strings.TrimSpace(cached.RefreshToken) != "" {
		body, status, err := doModaoAuthedRequest(
			ctx, httpClient, auth, config.Browser.Origins,
			http.MethodPost, pixOrigin+"/api/user/user/refresh_token",
			nil, map[string]string{
				"Authorization": "Bearer " + cached.RefreshToken,
				"Origin":        pixOrigin,
			}, 1<<20,
		)
		if err == nil && status == http.StatusOK {
			var resp struct {
				Code int `json:"code"`
				Data struct {
					AccessToken  string `json:"access_token"`
					RefreshToken string `json:"refresh_token"`
				} `json:"data"`
			}
			if json.Unmarshal(body, &resp) == nil && (resp.Code == 0 || resp.Code == 200) && strings.TrimSpace(resp.Data.AccessToken) != "" {
				nextRefresh := strings.TrimSpace(resp.Data.RefreshToken)
				if nextRefresh == "" {
					nextRefresh = cached.RefreshToken
				}
				return saveRec(strings.TrimSpace(resp.Data.AccessToken), nextRefresh), nil
			}
		}
	}

	// 3. Full zero-browser OAuth2 handshake using allowlisted modao.cc cookies.
	if strings.TrimSpace(shareURL) == "" {
		shareURL = config.Browser.ShareURL
	}
	shareID, err := ExtractShareID(shareURL)
	if err != nil {
		return "", err
	}
	// Step 3a: /api/design/web_v1/entry/preview/<shareID> -> org.cid
	prevBody, prevStatus, err := doModaoAuthedGET(
		ctx, httpClient, auth, config.Browser.Origins,
		modaoOrigin+"/api/design/web_v1/entry/preview/"+url.PathEscape(shareID), 2<<20,
	)
	if err != nil {
		return "", fmt.Errorf("零浏览器 OAuth preview 失败：%w", err)
	}
	if prevStatus == http.StatusUnauthorized || prevStatus == http.StatusForbidden {
		return "", fmt.Errorf("%w（preview HTTP %d）", ErrFastAuthRequired, prevStatus)
	}
	if prevStatus != http.StatusOK {
		return "", fmt.Errorf("零浏览器 OAuth preview 返回 HTTP %d", prevStatus)
	}
	var prev struct {
		Org struct {
			CID string `json:"cid"`
		} `json:"org"`
	}
	if err := json.Unmarshal(prevBody, &prev); err != nil {
		return "", fmt.Errorf("解析 entry/preview 失败：%w", err)
	}

	// Step 3b: /go-401/oauth/authorize -> short-lived code
	state := randomHex(8)
	qs := url.Values{}
	qs.Set("scope", "openid")
	qs.Set("state", state)
	qs.Set("redirect_uri", pixOrigin+"/user/login/oauth2")
	qs.Set("client_id", "pixso_design_online")
	qs.Set("need_redirect", "0")
	if strings.TrimSpace(prev.Org.CID) != "" {
		qs.Set("org_cid", strings.TrimSpace(prev.Org.CID))
	}
	authzBody, authzStatus, err := doModaoAuthedGET(
		ctx, httpClient, auth, config.Browser.Origins,
		modaoOrigin+"/go-401/oauth/authorize?"+qs.Encode(), 1<<20,
	)
	if err != nil {
		return "", fmt.Errorf("零浏览器 OAuth authorize 失败：%w", err)
	}
	if authzStatus == http.StatusUnauthorized || authzStatus == http.StatusForbidden {
		return "", fmt.Errorf("%w（oauth authorize HTTP %d）", ErrFastAuthRequired, authzStatus)
	}
	if authzStatus != http.StatusOK {
		return "", fmt.Errorf("零浏览器 OAuth authorize 返回 HTTP %d", authzStatus)
	}
	var authz struct {
		Code string `json:"code"`
		Data struct {
			Code string `json:"code"`
		} `json:"data"`
	}
	if err := json.Unmarshal(authzBody, &authz); err != nil {
		return "", fmt.Errorf("解析 oauth/authorize 响应失败：%w", err)
	}
	code := strings.TrimSpace(authz.Code)
	if code == "" {
		code = strings.TrimSpace(authz.Data.Code)
	}
	if code == "" {
		return "", fmt.Errorf("%w（oauth/authorize 未返回 code）", ErrFastAuthRequired)
	}

	// Step 3c: GET ps.modao.cc/api/user-3rd/login?code=<code> -> access_token + refresh_token
	loginURL := pixOrigin + "/api/user-3rd/login?" + url.Values{"code": {code}}.Encode()
	loginBody, loginStatus, err := doModaoAuthedRequest(
		ctx, httpClient, auth, config.Browser.Origins,
		http.MethodGet, loginURL, nil, map[string]string{"Origin": pixOrigin}, 1<<20,
	)
	if err != nil {
		return "", fmt.Errorf("零浏览器 user-3rd/login 失败：%w", err)
	}
	if loginStatus == http.StatusUnauthorized || loginStatus == http.StatusForbidden {
		return "", fmt.Errorf("%w（user-3rd/login HTTP %d）", ErrFastAuthRequired, loginStatus)
	}
	if loginStatus != http.StatusOK {
		return "", fmt.Errorf("零浏览器 user-3rd/login 返回 HTTP %d", loginStatus)
	}
	var loginResp struct {
		Code int `json:"code"`
		Data struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(loginBody, &loginResp); err != nil {
		return "", fmt.Errorf("解析 user-3rd/login 响应失败：%w", err)
	}
	if loginResp.Code != 0 && loginResp.Code != 200 {
		return "", fmt.Errorf("user-3rd/login 业务 code 异常：%d", loginResp.Code)
	}
	accessTok := strings.TrimSpace(loginResp.Data.AccessToken)
	if accessTok == "" {
		return "", errors.New("user-3rd/login 未返回有效 access_token")
	}
	return saveRec(accessTok, strings.TrimSpace(loginResp.Data.RefreshToken)), nil
}

// AcquirePixsoBearerToken is a convenience helper using DefaultPixsoOAuthClient.
func AcquirePixsoBearerToken(ctx context.Context, config Config, auth *session.Document, shareURL string, forceRefresh bool) (string, error) {
	return DefaultPixsoOAuthClient().AcquireBearerToken(ctx, config, auth, shareURL, forceRefresh)
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// doModaoAuthedRequest executes an allowlisted HTTP request with optional cookies,
// custom headers, and body, stripping Cookie/Authorization on cross-host redirects.
func doModaoAuthedRequest(
	ctx context.Context,
	client *http.Client,
	auth *session.Document,
	allowedOrigins []string,
	method string,
	rawURL string,
	reqBody []byte,
	extraHeaders map[string]string,
	maxBytes int64,
) ([]byte, int, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Host == "" {
		return nil, 0, fmt.Errorf("请求 URL 非法")
	}
	origin := parsed.Scheme + "://" + parsed.Host
	originAllowed := false
	for _, allowed := range allowedOrigins {
		if strings.EqualFold(strings.TrimRight(allowed, "/"), origin) {
			originAllowed = true
			break
		}
	}
	if !originAllowed && (parsed.Hostname() == "127.0.0.1" || parsed.Hostname() == "localhost") && parsed.Scheme == "http" {
		originAllowed = true
	}
	if !originAllowed {
		return nil, 0, fmt.Errorf("拒绝向非白名单 origin 发起认证请求：%s", origin)
	}
	var bodyReader io.Reader
	if len(reqBody) > 0 {
		bodyReader = bytes.NewReader(reqBody)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, bodyReader)
	if err != nil {
		return nil, 0, err
	}
	host := strings.ToLower(parsed.Hostname())
	var cookieParts []string
	if auth != nil {
		for _, ck := range auth.Cookies {
			dom := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ck.Domain)), ".")
			if dom == "" {
				continue
			}
			if host == dom || strings.HasSuffix(host, "."+dom) || host == "127.0.0.1" || host == "localhost" {
				cookieParts = append(cookieParts, ck.Name+"="+ck.Value)
			}
		}
	}
	if len(cookieParts) > 0 {
		req.Header.Set("Cookie", strings.Join(cookieParts, "; "))
	}
	req.Header.Set("Accept", "application/json, */*")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/140.0.0.0 Safari/537.36")
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	reqClient := *client
	if reqClient.CheckRedirect == nil {
		origHost := strings.ToLower(parsed.Hostname())
		reqClient.CheckRedirect = func(nextReq *http.Request, via []*http.Request) error {
			if len(via) >= 6 {
				return fmt.Errorf("重定向次数过多")
			}
			if !strings.EqualFold(nextReq.URL.Hostname(), origHost) {
				nextReq.Header.Del("Cookie")
				nextReq.Header.Del("Authorization")
			}
			return nil
		}
	}
	resp, err := reqClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if int64(len(body)) > maxBytes {
		return nil, resp.StatusCode, fmt.Errorf("响应体超过上限 %d 字节", maxBytes)
	}
	return body, resp.StatusCode, nil
}
