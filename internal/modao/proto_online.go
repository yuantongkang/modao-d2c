package modao

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/session"
)

var (
	protoEditorBaseURL    = "https://modao.cc"
	protoEditorHTTPClient *http.Client
)

// ProtoProjectMeta describes the resolved proto2 archive identity for a
// /proto/design/<id> editor URL.
type ProtoProjectMeta struct {
	ProjectID   string `json:"projectId"`
	ProjectName string `json:"projectName,omitempty"`
	MetaCID     string `json:"metaCid"`
	Type        string `json:"type,omitempty"`
}

// ProtoPageSummary describes one prototype page in ww-p2meta.
type ProtoPageSummary struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Path       string `json:"path,omitempty"`
	BoardCount int    `json:"boardCount"`
}

// ProtoEditorBoardsResult is the zero-browser page and canvas inventory for a
// /proto/design/<id> project.
type ProtoEditorBoardsResult struct {
	ProjectID   string             `json:"projectId"`
	ProjectName string             `json:"projectName,omitempty"`
	MetaCID     string             `json:"metaCid"`
	Pages       []ProtoPageSummary `json:"pages"`
	Boards      []PrototypePage    `json:"boards"`
}

// ProtoEditorProjectID extracts the project CID from a /proto/design/<id> URL,
// ignoring query parameters such as mt (community template).
func ProtoEditorProjectID(link string) (string, error) {
	if !IsProtoEditor(link) {
		return "", fmt.Errorf("墨刀原型编辑链接无效")
	}
	u, err := url.Parse(link)
	if err != nil {
		return "", fmt.Errorf("墨刀原型编辑链接无效：%w", err)
	}
	trimmed := strings.Trim(u.Path, "/")
	parts := strings.Split(trimmed, "/")
	if len(parts) != 3 || parts[0] != "proto" || parts[1] != "design" || parts[2] == "" {
		return "", fmt.Errorf("墨刀原型编辑链接缺少项目标识")
	}
	return parts[2], nil
}

func protoAuthClient() *http.Client {
	if protoEditorHTTPClient != nil {
		return protoEditorHTTPClient
	}
	return sharedModaoHTTPClient(30 * time.Second)
}

func loadProtoEditorAuth(config Config) (*session.Document, error) {
	auth, err := LoadAuth(config)
	if err != nil {
		return nil, fmt.Errorf("读取墨刀登录态失败：%w", err)
	}
	if err := auth.Validate(SessionPolicy(config)); err != nil {
		return nil, err
	}
	return auth, nil
}

func protoAllowedOrigins(config Config) []string {
	origins := append([]string(nil), config.Browser.Origins...)
	if base := strings.TrimRight(protoEditorBaseURL, "/"); base != "" {
		origins = append(origins, base)
	}
	return origins
}

func resolveProtoProjectMeta(ctx context.Context, config Config, auth *session.Document, link string) (ProtoProjectMeta, error) {
	projectID, err := ProtoEditorProjectID(link)
	if err != nil {
		return ProtoProjectMeta{}, err
	}
	endpoint := strings.TrimRight(protoEditorBaseURL, "/") + "/api/upper/web_v1/basics/" + url.PathEscape(projectID)
	body, status, err := doModaoAuthedRequest(
		ctx, protoAuthClient(), auth, protoAllowedOrigins(config),
		http.MethodGet, endpoint, nil, nil, 4<<20,
	)
	if err != nil {
		return ProtoProjectMeta{}, fmt.Errorf("读取原型项目元数据失败：%w", err)
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return ProtoProjectMeta{}, fmt.Errorf("墨刀拒绝访问原型项目 %s（HTTP %d），请核对登录态和项目权限", projectID, status)
	}
	if status == http.StatusNotFound {
		return ProtoProjectMeta{}, fmt.Errorf("未找到原型项目 %s（HTTP 404），请确认链接有效且当前账号有访问权限", projectID)
	}
	if status != http.StatusOK {
		return ProtoProjectMeta{}, fmt.Errorf("读取原型项目元数据返回 HTTP %d", status)
	}
	var payload struct {
		ProjectBasic struct {
			CID  string `json:"cid"`
			Name string `json:"name"`
		} `json:"project_basic"`
		ProjectMetas []struct {
			CID  string `json:"cid"`
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"project_metas"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return ProtoProjectMeta{}, fmt.Errorf("解析原型项目元数据失败：%w", err)
	}
	var chosenCID, chosenType string
	for _, meta := range payload.ProjectMetas {
		if meta.CID == "" {
			continue
		}
		if meta.Type == "proto2" {
			chosenCID, chosenType = meta.CID, meta.Type
			break
		}
		if chosenCID == "" {
			chosenCID, chosenType = meta.CID, meta.Type
		}
	}
	if chosenCID == "" {
		return ProtoProjectMeta{}, fmt.Errorf("原型项目 %s 元数据缺少 proto2 标识", projectID)
	}
	return ProtoProjectMeta{
		ProjectID:   projectID,
		ProjectName: strings.TrimSpace(payload.ProjectBasic.Name),
		MetaCID:     chosenCID,
		Type:        chosenType,
	}, nil
}

// FetchProtoEditorBoardsZeroBrowser enumerates all pages and canvases of a
// /proto/design/<id> project directly via Modao's authenticated ww-p2meta API
// without launching Chrome.
func FetchProtoEditorBoardsZeroBrowser(ctx context.Context, config Config, link string) (ProtoEditorBoardsResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	auth, err := loadProtoEditorAuth(config)
	if err != nil {
		return ProtoEditorBoardsResult{}, err
	}
	meta, err := resolveProtoProjectMeta(ctx, config, auth, link)
	if err != nil {
		return ProtoEditorBoardsResult{}, err
	}
	endpoint := strings.TrimRight(protoEditorBaseURL, "/") + "/flpak/ww-p2meta/" + url.PathEscape(meta.MetaCID)
	body, status, err := doModaoAuthedRequest(
		ctx, protoAuthClient(), auth, protoAllowedOrigins(config),
		http.MethodGet, endpoint, nil, nil, 32<<20,
	)
	if err != nil {
		return ProtoEditorBoardsResult{}, fmt.Errorf("读取原型目录失败：%w", err)
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return ProtoEditorBoardsResult{}, fmt.Errorf("墨刀拒绝访问原型目录（HTTP %d），请核对登录态和项目权限", status)
	}
	if status != http.StatusOK {
		return ProtoEditorBoardsResult{}, fmt.Errorf("读取原型目录返回 HTTP %d", status)
	}
	pages, boards, err := parseProtoMetaEntries(body)
	if err != nil {
		return ProtoEditorBoardsResult{}, err
	}
	return ProtoEditorBoardsResult{
		ProjectID:   meta.ProjectID,
		ProjectName: meta.ProjectName,
		MetaCID:     meta.MetaCID,
		Pages:       pages,
		Boards:      boards,
	}, nil
}

// LoadProtoEditorProject downloads and parses the full flpak archive for a
// /proto/design/<id> project without launching Chrome.
func LoadProtoEditorProject(ctx context.Context, config Config, link string) (*Prototype, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	auth, err := loadProtoEditorAuth(config)
	if err != nil {
		return nil, err
	}
	meta, err := resolveProtoProjectMeta(ctx, config, auth, link)
	if err != nil {
		return nil, err
	}
	endpoint := strings.TrimRight(protoEditorBaseURL, "/") + "/flpak/w-pakget/" + url.PathEscape(meta.MetaCID)
	raw, status, err := doModaoAuthedRequest(
		ctx, protoAuthClient(), auth, protoAllowedOrigins(config),
		http.MethodGet, endpoint, nil, nil, maxPrototypeArchiveBytes,
	)
	if err != nil {
		return nil, fmt.Errorf("下载原型数据包失败：%w", err)
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return nil, fmt.Errorf("墨刀拒绝下载原型数据包（HTTP %d），请核对登录态和项目权限", status)
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("下载原型数据包返回 HTTP %d", status)
	}
	project, err := parsePrototypeArchive(raw)
	if err != nil {
		return nil, err
	}
	project.Source = link
	project.Title = meta.ProjectName
	project.baseURL = strings.TrimRight(protoEditorBaseURL, "/")
	allowed := protoAllowedOrigins(config)
	project.fetchImage = func(reqCtx context.Context, assetURL string) ([]byte, error) {
		u, parseErr := url.Parse(assetURL)
		if parseErr == nil && strings.EqualFold(u.Hostname(), "modao.cc") {
			data, code, reqErr := doModaoAuthedRequest(
				reqCtx, protoAuthClient(), auth, allowed,
				http.MethodGet, assetURL, nil, nil, maxPrototypeImageBytes,
			)
			if reqErr == nil && code == http.StatusOK {
				return data, nil
			}
		}
		return fetchPrototypeImage(reqCtx, assetURL)
	}
	return project, nil
}

type protoMetaAttrs struct {
	Type     string  `json:"type"`
	Bunch    string  `json:"bunch"`
	Name     string  `json:"name"`
	AsFolder bool    `json:"asFolder"`
	W        float64 `json:"w"`
	H        float64 `json:"h"`
	DeviceW  float64 `json:"deviceW"`
	DeviceH  float64 `json:"deviceH"`
	ZIndex   float64 `json:"zIndex"`
	Order    float64 `json:"order"`
}

func parseProtoMetaEntries(raw []byte) ([]ProtoPageSummary, []PrototypePage, error) {
	var tuples [][]json.RawMessage
	if err := json.Unmarshal(raw, &tuples); err != nil {
		return nil, nil, fmt.Errorf("解析原型目录 JSON 失败：%w", err)
	}
	parents := make(map[string]string, len(tuples))
	attrsByID := make(map[string]protoMetaAttrs, len(tuples))
	for _, tuple := range tuples {
		if len(tuple) < 3 {
			continue
		}
		var id, parent string
		if json.Unmarshal(tuple[0], &id) != nil || json.Unmarshal(tuple[1], &parent) != nil || id == "" {
			continue
		}
		var attrs protoMetaAttrs
		if json.Unmarshal(tuple[2], &attrs) != nil {
			continue
		}
		parents[id] = parent
		attrsByID[id] = attrs
	}
	underMain := func(id string) bool {
		cur := parents[id]
		for depth := 0; cur != "" && depth < maxPrototypeDepth; depth++ {
			if cur == "B@main" {
				return true
			}
			if cur == "B@trash" {
				return false
			}
			cur = parents[cur]
		}
		return false
	}
	pagePathOf := func(pageID string) string {
		var segments []string
		cur := pageID
		for depth := 0; cur != "" && cur != "B@main" && depth < maxPrototypeDepth; depth++ {
			if name := strings.TrimSpace(attrsByID[cur].Name); name != "" {
				segments = append(segments, name)
			}
			cur = parents[cur]
		}
		for i, j := 0, len(segments)-1; i < j; i, j = i+1, j-1 {
			segments[i], segments[j] = segments[j], segments[i]
		}
		return strings.Join(segments, "/")
	}
	type boardEntry struct {
		board  PrototypePage
		order  float64
		zIndex float64
	}
	var entries []boardEntry
	boardCounts := make(map[string]int)
	for id, attrs := range attrsByID {
		if attrs.Type != "rResCanvas" || !underMain(id) {
			continue
		}
		parentID := parents[id]
		owner, ok := attrsByID[parentID]
		if !ok || owner.Bunch != "rbPage" {
			continue
		}
		w, h := int(math.Round(attrs.W)), int(math.Round(attrs.H))
		if w <= 0 || h <= 0 {
			w, h = int(math.Round(owner.W)), int(math.Round(owner.H))
		}
		if w <= 0 || h <= 0 {
			w, h = int(math.Round(owner.DeviceW)), int(math.Round(owner.DeviceH))
		}
		if w <= 0 || h <= 0 {
			continue
		}
		name := strings.TrimSpace(attrs.Name)
		if name == "" {
			name = id
		}
		pageName := strings.TrimSpace(owner.Name)
		pagePath := pagePathOf(parentID)
		boardCounts[parentID]++
		entries = append(entries, boardEntry{
			board: PrototypePage{
				ID:       id,
				Name:     name,
				Width:    w,
				Height:   h,
				PageID:   parentID,
				PageName: pageName,
				PagePath: pagePath,
			},
			order:  attrs.Order,
			zIndex: attrs.ZIndex,
		})
	}
	if len(entries) == 0 {
		return nil, nil, errors.New("原型目录中没有可渲染的 rResCanvas")
	}
	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.board.PagePath != b.board.PagePath {
			return a.board.PagePath < b.board.PagePath
		}
		if a.board.PageID != b.board.PageID {
			return a.board.PageID < b.board.PageID
		}
		if a.order != b.order {
			return a.order < b.order
		}
		if a.zIndex != b.zIndex {
			return a.zIndex < b.zIndex
		}
		return a.board.ID < b.board.ID
	})
	boards := make([]PrototypePage, len(entries))
	for i, item := range entries {
		boards[i] = item.board
	}
	var pages []ProtoPageSummary
	for id, attrs := range attrsByID {
		if attrs.Bunch != "rbPage" || attrs.AsFolder || !underMain(id) {
			continue
		}
		if boardCounts[id] == 0 {
			continue
		}
		pages = append(pages, ProtoPageSummary{
			ID:         id,
			Name:       strings.TrimSpace(attrs.Name),
			Path:       pagePathOf(id),
			BoardCount: boardCounts[id],
		})
	}
	sort.Slice(pages, func(i, j int) bool {
		if pages[i].Path != pages[j].Path {
			return pages[i].Path < pages[j].Path
		}
		return pages[i].ID < pages[j].ID
	})
	return pages, boards, nil
}
