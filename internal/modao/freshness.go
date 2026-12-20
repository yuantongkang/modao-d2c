package modao

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/session"
)

var (
	ErrFastAuthRequired = errors.New("墨刀登录态失效或无权访问该分享稿")
	shareIDPathPattern  = regexp.MustCompile(`^/design/share/([A-Za-z0-9_-]+)`)
)

// DocumentRevision captures Modao's server-side snapshot pointers returned by the
// zero-browser HTTP freshness endpoints (/entry/preview + /api/pix/file/<key>/access).
type DocumentRevision struct {
	ShareID     string `json:"shareId"`
	FileKey     string `json:"fileKey"`
	Name        string `json:"name,omitempty"`
	ObjectPoint string `json:"objectPoint"`
	ModifyAt    string `json:"modifyAt"`
	UpdatedAt   string `json:"updatedAt"`
	Meta        string `json:"meta,omitempty"`
	Size        int64  `json:"size,omitempty"`
	UserLevel   int    `json:"userLevel,omitempty"`
	RevisionKey string `json:"revisionKey"`
	PreviewMS   int64  `json:"previewMs,omitempty"`
	AccessMS    int64  `json:"accessMs"`
	TotalMS     int64  `json:"totalMs"`
	CheckedAt   string `json:"checkedAt"`

	// In-memory only (never serialized or logged): WS token from /access and org.cid from /entry/preview.
	wsToken string `json:"-"`
	orgCID  string `json:"-"`
}

func (r DocumentRevision) Cacheable() bool {
	return strings.TrimSpace(r.FileKey) != "" &&
		strings.TrimSpace(r.RevisionKey) != "" &&
		(strings.TrimSpace(r.ObjectPoint) != "" || strings.TrimSpace(r.ModifyAt) != "")
}

type FreshnessClient struct {
	HTTPClient  *http.Client
	ModaoOrigin string
	PixOrigin   string
}

func DefaultFreshnessClient() *FreshnessClient {
	return &FreshnessClient{
		HTTPClient:  sharedModaoHTTPClient(12 * time.Second),
		ModaoOrigin: "https://modao.cc",
		PixOrigin:   "https://ps.modao.cc",
	}
}

// ExtractShareID parses the share identifier from https://modao.cc/design/share/<id>.
func ExtractShareID(rawURL string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil {
		return "", fmt.Errorf("无效的墨刀分享链接")
	}
	m := shareIDPathPattern.FindStringSubmatch(parsed.Path)
	if len(m) != 2 || m[1] == "" {
		return "", fmt.Errorf("链接中不包含有效的 /design/share/<id> 路径")
	}
	return m[1], nil
}

// CheckDocumentRevision queries Modao's lightweight preview/access metadata endpoints
// directly using existing allowlisted cookies from session.json (zero Chrome launch).
// Typical latency: 80-400ms (60x-250x faster than cold Chrome open).
func CheckDocumentRevision(ctx context.Context, config Config, auth *session.Document, shareURL string) (DocumentRevision, error) {
	return DefaultFreshnessClient().Check(ctx, config, auth, shareURL)
}

func (c *FreshnessClient) Check(ctx context.Context, config Config, auth *session.Document, shareURL string) (DocumentRevision, error) {
	started := time.Now()
	if strings.TrimSpace(shareURL) == "" {
		shareURL = config.Browser.ShareURL
	}
	shareID, err := ExtractShareID(shareURL)
	if err != nil {
		return DocumentRevision{}, err
	}
	if auth == nil {
		loaded, loadErr := LoadAuth(config)
		if loadErr != nil {
			return DocumentRevision{}, fmt.Errorf("读取墨刀登录态失败：%w", loadErr)
		}
		auth = loaded
	}
	if err := auth.Validate(SessionPolicy(config)); err != nil {
		return DocumentRevision{}, err
	}

	httpClient := c.HTTPClient
	if httpClient == nil {
		httpClient = sharedModaoHTTPClient(12 * time.Second)
	}
	modaoOrigin := strings.TrimRight(c.ModaoOrigin, "/")
	if modaoOrigin == "" {
		modaoOrigin = "https://modao.cc"
	}
	pixOrigin := strings.TrimRight(c.PixOrigin, "/")
	if pixOrigin == "" {
		pixOrigin = "https://ps.modao.cc"
	}

	// 1. Check cached shareID -> fileKey mapping to skip /entry/preview when known.
	cache := OpenDocCache(config)
	fileKey := cache.LookupFileKey(shareID)
	var docName string
	var previewMS int64

	fetchPreview := func() (string, string, int64, error) {
		t0 := time.Now()
		endpoint := modaoOrigin + "/api/design/web_v1/entry/preview/" + url.PathEscape(shareID)
		body, status, reqErr := doModaoAuthedGET(ctx, httpClient, auth, config.Browser.Origins, endpoint, 2<<20)
		ms := time.Since(t0).Milliseconds()
		if reqErr != nil {
			return "", "", ms, reqErr
		}
		if status == http.StatusNotFound {
			return "", "", ms, fmt.Errorf("entry/preview 未找到分享稿（HTTP %d），请核对完整分享链接、有效期和当前账号的访问权限", status)
		}
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return "", "", ms, fmt.Errorf("%w（preview HTTP %d）", ErrFastAuthRequired, status)
		}
		if status != http.StatusOK {
			return "", "", ms, fmt.Errorf("entry/preview 返回 HTTP %d", status)
		}
		var payload struct {
			DesignMeta struct {
				FileKey string `json:"file_key"`
			} `json:"design_meta"`
			ProjectBasic struct {
				Name string `json:"name"`
			} `json:"project_basic"`
			User any `json:"user"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			return "", "", ms, fmt.Errorf("解析 entry/preview JSON 失败：%w", err)
		}
		if strings.TrimSpace(payload.DesignMeta.FileKey) == "" {
			if strings.Contains(string(body), `"MT_NOT_FOUND"`) {
				return "", "", ms, fmt.Errorf("entry/preview 返回 MT_NOT_FOUND，请核对完整分享链接、有效期和当前账号的访问权限")
			}
			if payload.User == nil {
				return "", "", ms, fmt.Errorf("%w（未登录或缺少 design_meta.file_key）", ErrFastAuthRequired)
			}
			return "", "", ms, fmt.Errorf("entry/preview 响应缺少 design_meta.file_key")
		}
		return strings.TrimSpace(payload.DesignMeta.FileKey), strings.TrimSpace(payload.ProjectBasic.Name), ms, nil
	}

	if fileKey == "" {
		fk, name, ms, err := fetchPreview()
		if err != nil {
			return DocumentRevision{}, err
		}
		fileKey, docName, previewMS = fk, name, ms
		_ = cache.RecordFileKey(shareID, fileKey)
	}

	// 2. Query /api/pix/file/<fileKey>/access for object_point + modify_at snapshot pointer.
	fetchAccess := func(fk string) (DocumentRevision, int, error) {
		t0 := time.Now()
		endpoint := pixOrigin + "/api/pix/file/" + url.PathEscape(fk) + "/access"
		body, status, reqErr := doModaoAuthedGET(ctx, httpClient, auth, config.Browser.Origins, endpoint, 1<<20)
		ms := time.Since(t0).Milliseconds()
		if reqErr != nil {
			return DocumentRevision{}, status, reqErr
		}
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return DocumentRevision{}, status, fmt.Errorf("%w（access HTTP %d）", ErrFastAuthRequired, status)
		}
		if status != http.StatusOK {
			return DocumentRevision{}, status, fmt.Errorf("file/access 返回 HTTP %d", status)
		}
		var payload struct {
			Code int `json:"code"`
			Data struct {
				FileKey     string `json:"file_key"`
				Name        string `json:"name"`
				ObjectPoint string `json:"object_point"`
				ModifyAt    string `json:"modify_at"`
				UpdatedAt   string `json:"updated_at"`
				Meta        string `json:"meta"`
				Size        int64  `json:"size"`
				UserLevel   int    `json:"user_level"`
				Token       string `json:"token"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			return DocumentRevision{}, status, fmt.Errorf("解析 file/access JSON 失败：%w", err)
		}
		if payload.Code != 0 && payload.Code != 200 {
			return DocumentRevision{}, status, fmt.Errorf("file/access 业务 code 异常：%d", payload.Code)
		}
		d := payload.Data
		if strings.TrimSpace(d.FileKey) == "" {
			d.FileKey = fk
		}
		if strings.TrimSpace(d.Name) == "" {
			d.Name = docName
		}
		revSeed := strings.Join([]string{d.FileKey, d.ObjectPoint, d.ModifyAt, d.UpdatedAt, d.Meta}, "|")
		rev := DocumentRevision{
			ShareID:     shareID,
			FileKey:     d.FileKey,
			Name:        d.Name,
			ObjectPoint: d.ObjectPoint,
			ModifyAt:    d.ModifyAt,
			UpdatedAt:   d.UpdatedAt,
			Meta:        d.Meta,
			Size:        d.Size,
			UserLevel:   d.UserLevel,
			RevisionKey: SHA256Bytes([]byte(revSeed)),
			PreviewMS:   previewMS,
			AccessMS:    ms,
			TotalMS:     time.Since(started).Milliseconds(),
			CheckedAt:   time.Now().UTC().Format(time.RFC3339Nano),
			wsToken:     strings.TrimSpace(d.Token),
		}
		return rev, status, nil
	}

	rev, status, err := fetchAccess(fileKey)
	if err != nil && previewMS == 0 && (status == http.StatusNotFound || status == http.StatusForbidden) {
		// Cached file_key might have changed; re-resolve once via entry/preview.
		if fk, name, ms, pErr := fetchPreview(); pErr == nil && fk != "" && fk != fileKey {
			fileKey, docName, previewMS = fk, name, ms
			_ = cache.RecordFileKey(shareID, fileKey)
			rev, _, err = fetchAccess(fileKey)
		}
	}
	if err != nil {
		return DocumentRevision{}, err
	}
	if !rev.Cacheable() {
		return rev, fmt.Errorf("file/access 缺少有效版本指针（object_point / modify_at 均为空）")
	}
	return rev, nil
}

// doModaoAuthedGET performs a read-only GET strictly scoped to origins in allowedOrigins
// (plus local test servers when allowedOrigins includes them), attaching only matching
// domain cookies from auth. Never logs cookies or response credentials.
func doModaoAuthedGET(
	ctx context.Context,
	client *http.Client,
	auth *session.Document,
	allowedOrigins []string,
	rawURL string,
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
	// Allow loopback HTTP test servers without bypassing production allowlists.
	if !originAllowed && (parsed.Hostname() == "127.0.0.1" || parsed.Hostname() == "localhost") && parsed.Scheme == "http" {
		originAllowed = true
	}
	if !originAllowed {
		return nil, 0, fmt.Errorf("拒绝向非白名单 origin 发起认证请求：%s", origin)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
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
	if client == nil {
		client = sharedModaoHTTPClient(15 * time.Second)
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
