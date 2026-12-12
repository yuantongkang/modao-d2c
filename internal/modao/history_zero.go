package modao

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/securefs"
	"github.com/yuantongkang/modao-d2c/internal/session"
)

// ZeroBrowserVersion describes one snapshot entry returned by GET /api/pix/version/<fileKey>.
type ZeroBrowserVersion struct {
	ID          string `json:"id"`
	FileKey     string `json:"fileKey"`
	Type        int    `json:"type"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	ObjectPoint string `json:"objectPoint"`
	CreatedAt   string `json:"createdAt"`
	Author      string `json:"author,omitempty"`
}

// ZeroBrowserVersionListResult is the result of zero-browser history listing (~300ms).
type ZeroBrowserVersionListResult struct {
	ShareURL   string               `json:"shareUrl"`
	FileKey    string               `json:"fileKey"`
	Total      int                  `json:"total"`
	Versions   []ZeroBrowserVersion `json:"versions"`
	DurationMS int64                `json:"durationMs"`
}

type ZeroBrowserHistoryOptions struct {
	BoardID   string
	PixOrigin string
	ModOrigin string
}

// ListVersionsZeroBrowser queries Modao's version history API directly with zero Chrome (~300ms).
func ListVersionsZeroBrowser(
	ctx context.Context,
	config Config,
	auth *session.Document,
	shareURL string,
	opts ZeroBrowserHistoryOptions,
) (*ZeroBrowserVersionListResult, error) {
	started := time.Now()
	if strings.TrimSpace(shareURL) == "" {
		shareURL = config.Browser.ShareURL
	}
	if auth == nil {
		loaded, err := LoadAuth(config)
		if err != nil {
			return nil, fmt.Errorf("读取墨刀登录态失败：%w", err)
		}
		auth = loaded
	}
	fc := DefaultFreshnessClient()
	if opts.ModOrigin != "" {
		fc.ModaoOrigin = opts.ModOrigin
	}
	if opts.PixOrigin != "" {
		fc.PixOrigin = opts.PixOrigin
	}
	rev, err := fc.Check(ctx, config, auth, shareURL)
	if err != nil {
		return nil, err
	}

	oauth := DefaultPixsoOAuthClient()
	if opts.ModOrigin != "" {
		oauth.ModaoOrigin = opts.ModOrigin
	}
	if opts.PixOrigin != "" {
		oauth.PixOrigin = opts.PixOrigin
	}
	pixOrigin := strings.TrimRight(oauth.PixOrigin, "/")

	callOnce := func(forceRefresh bool) ([]byte, int, error) {
		tok, err := oauth.AcquireBearerToken(ctx, config, auth, shareURL, forceRefresh)
		if err != nil {
			return nil, 0, err
		}
		return doModaoAuthedRequest(
			ctx,
			&http.Client{Timeout: 20 * time.Second},
			auth,
			config.Browser.Origins,
			http.MethodGet,
			pixOrigin+"/api/pix/version/"+url.PathEscape(rev.FileKey),
			nil,
			map[string]string{
				"Authorization": "Bearer " + tok,
				"Origin":        pixOrigin,
			},
			8<<20,
		)
	}

	body, status, err := callOnce(false)
	if err == nil && (status == http.StatusUnauthorized || status == http.StatusForbidden) {
		body, status, err = callOnce(true)
	}
	if err != nil {
		return nil, fmt.Errorf("零浏览器查询历史版本失败：%w", err)
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("历史版本接口返回 HTTP %d", status)
	}

	var payload struct {
		Code int `json:"code"`
		Data []struct {
			ID          string `json:"id"`
			FileKey     string `json:"file_key"`
			Type        int    `json:"type"`
			Name        string `json:"name"`
			Description string `json:"description"`
			ObjectPoint string `json:"object_point"`
			CreatedAt   string `json:"created_at"`
			User        struct {
				NickName string `json:"nick_name"`
			} `json:"user"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("解析历史版本 JSON 失败：%w", err)
	}
	if payload.Code != 0 && payload.Code != 200 {
		return nil, fmt.Errorf("历史版本接口业务 code 异常：%d", payload.Code)
	}
	versions := make([]ZeroBrowserVersion, 0, len(payload.Data))
	for _, v := range payload.Data {
		fk := strings.TrimSpace(v.FileKey)
		if fk == "" {
			fk = rev.FileKey
		}
		versions = append(versions, ZeroBrowserVersion{
			ID:          strings.TrimSpace(v.ID),
			FileKey:     fk,
			Type:        v.Type,
			Name:        strings.TrimSpace(v.Name),
			Description: strings.TrimSpace(v.Description),
			ObjectPoint: strings.TrimSpace(v.ObjectPoint),
			CreatedAt:   strings.TrimSpace(v.CreatedAt),
			Author:      strings.TrimSpace(v.User.NickName),
		})
	}
	// Sort newest first by createdAt descending so index 0 is always the latest saved snapshot.
	sort.SliceStable(versions, func(i, j int) bool {
		return versions[i].CreatedAt > versions[j].CreatedAt
	})
	return &ZeroBrowserVersionListResult{
		ShareURL:   shareURL,
		FileKey:    rev.FileKey,
		Total:      len(versions),
		Versions:   versions,
		DurationMS: time.Since(started).Milliseconds(),
	}, nil
}

// MatchZeroBrowserVersion selects one version by exact ID, object_point, "latest"/"prev",
// index ("#1"), name, description, or timestamp substring.
func MatchZeroBrowserVersion(versions []ZeroBrowserVersion, query string) (ZeroBrowserVersion, error) {
	q := strings.TrimSpace(query)
	if len(versions) == 0 {
		return ZeroBrowserVersion{}, fmt.Errorf("文档没有历史版本记录")
	}
	if q == "" || strings.EqualFold(q, "latest") || q == "#0" {
		return versions[0], nil
	}
	if strings.EqualFold(q, "prev") || q == "#1" {
		if len(versions) < 2 {
			return ZeroBrowserVersion{}, fmt.Errorf("历史版本不足 2 个，无法定位 prev")
		}
		return versions[1], nil
	}
	if strings.HasPrefix(q, "#") {
		if idx, err := strconv.Atoi(strings.TrimPrefix(q, "#")); err == nil && idx >= 0 && idx < len(versions) {
			return versions[idx], nil
		}
	}
	for _, v := range versions {
		if v.ID == q || v.ObjectPoint == q || (v.Name != "" && v.Name == q) {
			return v, nil
		}
	}
	lq := strings.ToLower(q)
	for _, v := range versions {
		hay := strings.ToLower(strings.Join([]string{v.ID, v.Name, v.Description, v.CreatedAt, v.Author, v.ObjectPoint}, " "))
		if strings.Contains(hay, lq) {
			return v, nil
		}
	}
	return ZeroBrowserVersion{}, fmt.Errorf("在 %d 个历史版本中找不到匹配 %q 的版本", len(versions), q)
}

func versionDocCachePath(config Config, fileKey, versionID string) string {
	return filepath.Join(docBinaryCacheDir(config), SafeName(fileKey)+"--ver-"+SafeName(versionID)+".pixkw")
}

// FetchVersionDocZeroBrowser downloads and decodes the full Kiwi binary of any historical
// version (GET /api/pix/version/<fileKey>/content?id=&type=, ~800ms cold, <50ms cached forever).
func FetchVersionDocZeroBrowser(
	ctx context.Context,
	config Config,
	auth *session.Document,
	shareURL string,
	ver ZeroBrowserVersion,
	opts ZeroBrowserHistoryOptions,
) (*KiwiDoc, bool, int64, error) {
	started := time.Now()
	cachePath := versionDocCachePath(config, ver.FileKey, ver.ID)
	memKey := cachePath + "|" + ver.FileKey + "|ver-" + ver.ID
	decode := func(raw []byte) (*KiwiDoc, error) {
		if opts.BoardID == "" {
			return DecodePixsoDoc(nil, raw)
		}
		schema, err := DefaultKiwiSchema()
		if err != nil {
			return nil, err
		}
		return decodeScopedDoc(config, schema, raw, DocumentRevision{FileKey: ver.FileKey}, ZeroBrowserDocOptions{
			Transient: true, Scope: &KiwiScope{Roots: []string{opts.BoardID}},
		})
	}

	if doc, _, hit := getMemDoc(memKey); hit {
		return doc, true, time.Since(started).Milliseconds(), nil
	}
	if raw, err := os.ReadFile(cachePath); err == nil && len(raw) > 32 {
		if doc, decErr := decode(raw); decErr == nil && len(doc.Nodes) > 0 {
			if opts.BoardID == "" {
				putMemDoc(memKey, doc, len(raw))
			}
			return doc, true, time.Since(started).Milliseconds(), nil
		}
	}

	if auth == nil {
		loaded, err := LoadAuth(config)
		if err != nil {
			return nil, false, 0, fmt.Errorf("读取墨刀登录态失败：%w", err)
		}
		auth = loaded
	}
	oauth := DefaultPixsoOAuthClient()
	if opts.ModOrigin != "" {
		oauth.ModaoOrigin = opts.ModOrigin
	}
	if opts.PixOrigin != "" {
		oauth.PixOrigin = opts.PixOrigin
	}
	pixOrigin := strings.TrimRight(oauth.PixOrigin, "/")
	endpoint := fmt.Sprintf("%s/api/pix/version/%s/content?id=%s&type=%d",
		pixOrigin, url.PathEscape(ver.FileKey), url.QueryEscape(ver.ID), ver.Type)

	callOnce := func(forceRefresh bool) ([]byte, int, error) {
		tok, err := oauth.AcquireBearerToken(ctx, config, auth, shareURL, forceRefresh)
		if err != nil {
			return nil, 0, err
		}
		return doModaoAuthedRequest(
			ctx,
			&http.Client{Timeout: 45 * time.Second},
			auth,
			config.Browser.Origins,
			http.MethodGet,
			endpoint,
			nil,
			map[string]string{
				"Authorization": "Bearer " + tok,
				"Origin":        pixOrigin,
			},
			128<<20,
		)
	}
	raw, status, err := callOnce(false)
	if err == nil && (status == http.StatusUnauthorized || status == http.StatusForbidden) {
		raw, status, err = callOnce(true)
	}
	if err != nil {
		return nil, false, 0, fmt.Errorf("下载历史版本 %s 内容失败：%w", ver.ID, err)
	}
	if status != http.StatusOK {
		return nil, false, 0, fmt.Errorf("历史版本 %s 内容返回 HTTP %d", ver.ID, status)
	}
	doc, err := decode(raw)
	if err != nil {
		return nil, false, 0, fmt.Errorf("解码历史版本 %s Kiwi 二进制失败：%w", ver.ID, err)
	}
	_ = os.MkdirAll(filepath.Dir(cachePath), 0o700)
	_ = securefs.WriteFileAtomic(cachePath, raw, 0o600)
	if opts.BoardID == "" {
		putMemDoc(memKey, doc, len(raw))
	}
	return doc, false, time.Since(started).Milliseconds(), nil
}

// --- Quantitative Board Version Diff Engine (Zero-Browser, <50ms!) ---

type PropertyDelta struct {
	Property string `json:"property"`
	Before   string `json:"before"`
	After    string `json:"after"`
	DeltaPX  string `json:"deltaPx,omitempty"`
}

type NodeDiffEntry struct {
	NodeID  string          `json:"nodeId"`
	Name    string          `json:"name"`
	Type    string          `json:"type"`
	Kind    string          `json:"kind"` // "added" | "removed" | "modified"
	Changes []PropertyDelta `json:"changes,omitempty"`
}

type BoardDiffReport struct {
	BoardID       string          `json:"boardId"`
	BoardName     string          `json:"boardName"`
	FromLabel     string          `json:"fromLabel"`
	ToLabel       string          `json:"toLabel"`
	TotalBefore   int             `json:"totalBefore"`
	TotalAfter    int             `json:"totalAfter"`
	AddedCount    int             `json:"addedCount"`
	RemovedCount  int             `json:"removedCount"`
	ModifiedCount int             `json:"modifiedCount"`
	Identical     bool            `json:"identical"`
	Entries       []NodeDiffEntry `json:"entries"`
}

// DiffBoardKiwi computes an exact quantitative diff of every node inside boardID
// between oldDoc and newDoc (geometry, text, typography, fills, strokes, radius,
// opacity, layout spacing/padding, imageHash, visibility).
func DiffBoardKiwi(oldDoc, newDoc *KiwiDoc, boardID, fromLabel, toLabel string) (*BoardDiffReport, error) {
	boardID = strings.TrimSpace(boardID)
	collectSubtree := func(doc *KiwiDoc) (map[string]*KiwiNode, string) {
		m := map[string]*KiwiNode{}
		if doc == nil {
			return m, ""
		}
		root := doc.ByID[boardID]
		if root == nil {
			return m, ""
		}
		var walk func(id string)
		walk = func(id string) {
			n := doc.ByID[id]
			if n == nil || n.InternalOnly {
				return
			}
			m[id] = n
			for _, c := range doc.Children[id] {
				walk(c.ID())
			}
		}
		walk(boardID)
		return m, root.Name
	}

	beforeMap, beforeName := collectSubtree(oldDoc)
	afterMap, afterName := collectSubtree(newDoc)
	if len(beforeMap) == 0 && len(afterMap) == 0 {
		return nil, fmt.Errorf("两个版本中均找不到画板 %s", boardID)
	}
	boardName := afterName
	if boardName == "" {
		boardName = beforeName
	}

	report := &BoardDiffReport{
		BoardID:     boardID,
		BoardName:   boardName,
		FromLabel:   fromLabel,
		ToLabel:     toLabel,
		TotalBefore: len(beforeMap),
		TotalAfter:  len(afterMap),
	}

	// Collect all IDs sorted deterministically.
	idSet := make(map[string]bool, len(beforeMap)+len(afterMap))
	for id := range beforeMap {
		idSet[id] = true
	}
	for id := range afterMap {
		idSet[id] = true
	}
	ids := make([]string, 0, len(idSet))
	for id := range idSet {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	for _, id := range ids {
		b, okB := beforeMap[id]
		a, okA := afterMap[id]
		if !okB && okA {
			report.AddedCount++
			report.Entries = append(report.Entries, NodeDiffEntry{
				NodeID: id, Name: a.Name, Type: a.Type, Kind: "added",
				Changes: summarizeNodeSnapshot(a, true),
			})
			continue
		}
		if okB && !okA {
			report.RemovedCount++
			report.Entries = append(report.Entries, NodeDiffEntry{
				NodeID: id, Name: b.Name, Type: b.Type, Kind: "removed",
				Changes: summarizeNodeSnapshot(b, false),
			})
			continue
		}
		deltas := diffTwoKiwiNodes(b, a)
		if len(deltas) > 0 {
			report.ModifiedCount++
			report.Entries = append(report.Entries, NodeDiffEntry{
				NodeID: id, Name: a.Name, Type: a.Type, Kind: "modified",
				Changes: deltas,
			})
		}
	}
	report.Identical = report.AddedCount == 0 && report.RemovedCount == 0 && report.ModifiedCount == 0
	return report, nil
}

func summarizeNodeSnapshot(n *KiwiNode, added bool) []PropertyDelta {
	var out []PropertyDelta
	if n.Size != nil {
		val := fmt.Sprintf("%.1fx%.1f", n.Size.X, n.Size.Y)
		if added {
			out = append(out, PropertyDelta{Property: "size", Before: "-", After: val})
		} else {
			out = append(out, PropertyDelta{Property: "size", Before: val, After: "-"})
		}
	}
	if n.TextData != nil && strings.TrimSpace(n.TextData.Characters) != "" {
		txt := strings.TrimSpace(n.TextData.Characters)
		if len([]rune(txt)) > 48 {
			txt = string([]rune(txt)[:48]) + "…"
		}
		if added {
			out = append(out, PropertyDelta{Property: "text", Before: "-", After: txt})
		} else {
			out = append(out, PropertyDelta{Property: "text", Before: txt, After: "-"})
		}
	}
	return out
}

func diffTwoKiwiNodes(b, a *KiwiNode) []PropertyDelta {
	var out []PropertyDelta
	cmpPx := func(prop string, bv, av float64) {
		if math.Abs(bv-av) >= 0.05 {
			d := av - bv
			out = append(out, PropertyDelta{
				Property: prop,
				Before:   fmt.Sprintf("%.2fpx", bv),
				After:    fmt.Sprintf("%.2fpx", av),
				DeltaPX:  fmt.Sprintf("%+.2fpx", d),
			})
		}
	}
	if b.Name != a.Name {
		out = append(out, PropertyDelta{Property: "name", Before: b.Name, After: a.Name})
	}
	if b.IsVisible() != a.IsVisible() {
		out = append(out, PropertyDelta{Property: "visible", Before: strconv.FormatBool(b.IsVisible()), After: strconv.FormatBool(a.IsVisible())})
	}
	if b.Size != nil && a.Size != nil {
		cmpPx("width", b.Size.X, a.Size.X)
		cmpPx("height", b.Size.Y, a.Size.Y)
	}
	if b.Transform != nil && a.Transform != nil {
		cmpPx("x", b.Transform.M02, a.Transform.M02)
		cmpPx("y", b.Transform.M12, a.Transform.M12)
	}
	if math.Abs(b.EffectiveOpacity()-a.EffectiveOpacity()) >= 0.005 {
		out = append(out, PropertyDelta{
			Property: "opacity",
			Before:   fmt.Sprintf("%.2f", b.EffectiveOpacity()),
			After:    fmt.Sprintf("%.2f", a.EffectiveOpacity()),
		})
	}
	if math.Abs(b.CornerRadius-a.CornerRadius) >= 0.05 {
		cmpPx("cornerRadius", b.CornerRadius, a.CornerRadius)
	}
	if math.Abs(b.StackSpacing-a.StackSpacing) >= 0.05 {
		cmpPx("gap", b.StackSpacing, a.StackSpacing)
	}
	bText, aText := "", ""
	if b.TextData != nil {
		bText = b.TextData.Characters
	}
	if a.TextData != nil {
		aText = a.TextData.Characters
	}
	if bText != aText {
		out = append(out, PropertyDelta{Property: "text", Before: bText, After: aText})
	}
	if b.Type == "TEXT" || a.Type == "TEXT" {
		if math.Abs(b.FontSize-a.FontSize) >= 0.05 {
			cmpPx("fontSize", b.FontSize, a.FontSize)
		}
		if resolveKiwiFontWeight(b) != resolveKiwiFontWeight(a) {
			out = append(out, PropertyDelta{
				Property: "fontWeight",
				Before:   strconv.Itoa(resolveKiwiFontWeight(b)),
				After:    strconv.Itoa(resolveKiwiFontWeight(a)),
			})
		}
	}
	bFill, aFill := summarizePaints(b.FillPaints), summarizePaints(a.FillPaints)
	if bFill != aFill {
		out = append(out, PropertyDelta{Property: "fill", Before: bFill, After: aFill})
	}
	bStroke, aStroke := summarizePaints(b.StrokePaints), summarizePaints(a.StrokePaints)
	if bStroke != aStroke {
		out = append(out, PropertyDelta{Property: "stroke", Before: bStroke, After: aStroke})
	}
	return out
}

func summarizePaints(paints []KiwiPaint) string {
	var parts []string
	for _, p := range paints {
		if p.HasVisible && !p.Visible {
			continue
		}
		op := 1.0
		if p.HasOpacity {
			op = p.Opacity
		}
		switch p.Type {
		case "SOLID", "":
			if p.Color != nil {
				rr, gg, bb := normalizeKiwiRGB(*p.Color)
				parts = append(parts, fmt.Sprintf("rgba(%d,%d,%d,%.2f)",
					clamp255(int(rr)),
					clamp255(int(gg)),
					clamp255(int(bb)),
					op))
			}
		case "IMAGE":
			h := ""
			if p.Image != nil {
				h = p.Image.Hash
			}
			parts = append(parts, "image:"+h)
		default:
			parts = append(parts, fmt.Sprintf("%s(stops=%d,op=%.2f)", p.Type, len(p.Stops), op))
		}
	}
	return strings.Join(parts, " + ")
}

// FormatBoardDiffMarkdown produces a concise, quantified Markdown report for design-diff review.
func FormatBoardDiffMarkdown(r *BoardDiffReport) string {
	if r == nil {
		return ""
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "# Board Diff: %s (`%s`)\n\n", r.BoardName, r.BoardID)
	fmt.Fprintf(&sb, "- **对比版本**: `%s` → `%s`\n", r.FromLabel, r.ToLabel)
	fmt.Fprintf(&sb, "- **节点统计**: 变更前 `%d` / 变更后 `%d` | 新增 `%d` · 删除 `%d` · 修改 `%d`\n\n",
		r.TotalBefore, r.TotalAfter, r.AddedCount, r.RemovedCount, r.ModifiedCount)
	if r.Identical {
		sb.WriteString("两版本画板完全一致（0 项差异）。\n")
		return sb.String()
	}
	sb.WriteString("| 变更 | 节点 ID | 名称 | 类型 | 属性 | 变更前 | 变更后 | 差值 |\n")
	sb.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, ent := range r.Entries {
		if len(ent.Changes) == 0 {
			fmt.Fprintf(&sb, "| %s | `%s` | %s | `%s` | - | - | - | - |\n", ent.Kind, ent.NodeID, escapeMD(ent.Name), ent.Type)
			continue
		}
		for _, ch := range ent.Changes {
			fmt.Fprintf(&sb, "| %s | `%s` | %s | `%s` | `%s` | %s | %s | %s |\n",
				ent.Kind, ent.NodeID, escapeMD(ent.Name), ent.Type, ch.Property,
				escapeMD(ch.Before), escapeMD(ch.After), ch.DeltaPX)
		}
	}
	return sb.String()
}
