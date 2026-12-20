package modao

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"
)

// Keep the source IDs and positions even for replies without a visible parent.
type DesignComment struct {
	ID       int64   `json:"id"`
	OrderID  *int64  `json:"order_id"`
	ParentID int64   `json:"parent_id"`
	Content  *string `json:"content"`
	Status   int     `json:"status"`
	Meta     struct {
		Page     string `json:"root"`
		Anchor   string `json:"anchor"`
		Position struct {
			X       *float64 `json:"x"`
			Y       *float64 `json:"y"`
			OffsetX *float64 `json:"offset_x"`
			OffsetY *float64 `json:"offset_y"`
		} `json:"position"`
	} `json:"client_meta"`
}

type CommentReport struct {
	RootCount int             `json:"rootCount"`
	Comments  []DesignComment `json:"comments"`
}

func FetchComments(ctx context.Context, cfg Config) (CommentReport, error) {
	link := cfg.Browser.ShareURL
	auth, err := LoadAuth(cfg)
	if err != nil {
		return CommentReport{}, err
	}
	rev, err := CheckDocumentRevision(ctx, cfg, auth, link)
	if err != nil {
		return CommentReport{}, err
	}
	client := DefaultPixsoOAuthClient()
	endpoint := client.PixOrigin + "/api/comment/Pixso/" + url.PathEscape(rev.FileKey) + "/comments"
	for _, refresh := range []bool{false, true} {
		token, err := client.AcquireBearerToken(ctx, cfg, auth, link, refresh)
		if err != nil {
			return CommentReport{}, err
		}
		headers := map[string]string{"Authorization": "Bearer " + token, "Origin": client.PixOrigin}
		body, status, err := doModaoAuthedRequest(ctx, client.HTTPClient, auth, cfg.Browser.Origins,
			http.MethodGet, endpoint, nil, headers, 8<<20)
		if err != nil {
			return CommentReport{}, err
		}
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			continue
		}
		if status != http.StatusOK {
			return CommentReport{}, fmt.Errorf("评论接口返回 HTTP %d", status)
		}
		return parseComments(body)
	}
	return CommentReport{}, fmt.Errorf("%w，请确认评论查看权限", ErrFastAuthRequired)
}

func parseComments(body []byte) (CommentReport, error) {
	var payload struct {
		Code *int `json:"code"`
		Data struct {
			Comments []DesignComment `json:"comments"`
			HasMore  bool            `json:"has_more"`
			Total    int             `json:"total"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return CommentReport{}, fmt.Errorf("评论响应格式异常：%w", err)
	}
	if payload.Code == nil {
		return CommentReport{}, fmt.Errorf("评论响应缺少业务状态码")
	}
	if *payload.Code != 0 && *payload.Code != 200 {
		return CommentReport{}, fmt.Errorf("评论接口业务错误：%d", *payload.Code)
	}
	data := payload.Data
	if data.Comments == nil || data.HasMore || data.Total > len(data.Comments) {
		return CommentReport{}, fmt.Errorf("评论列表缺失或不完整")
	}
	result := CommentReport{Comments: data.Comments}
	for _, c := range result.Comments {
		if c.ID == 0 || c.Content == nil {
			return CommentReport{}, fmt.Errorf("评论缺少 ID 或原文")
		}
		if c.ParentID == 0 {
			result.RootCount++
		}
	}
	return result, nil
}

func commentNumber[T int64 | float64](n *T) string {
	if n == nil {
		return "—"
	}
	return fmt.Sprint(*n)
}

func (r CommentReport) Markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# 墨刀评论\n\n主评论 %d 条，含回复共 %d 条。\n", r.RootCount, len(r.Comments))
	if len(r.Comments) == 0 {
		return b.String() + "\n接口明确返回空列表。\n"
	}
	b.WriteString("\n| 编号 | 评论 ID | 父 ID | 页面 ID | 节点 ID | 坐标 (x, y) | 偏移 (x, y) | 原文 |\n|---|---|---|---|---|---|---|---|\n")
	escape := strings.NewReplacer("|", "&#124;", "\r\n", "<br>", "\n", "<br>", "\r", "<br>", "[", "&#91;", "]", "&#93;", "`", "&#96;")
	cell := func(v string) string { return escape.Replace(html.EscapeString(v)) }
	for _, c := range r.Comments {
		p := c.Meta.Position
		anchor := c.Meta.Anchor
		if anchor == "" && c.ParentID == 0 {
			anchor = "未绑定节点"
		}
		fmt.Fprintf(&b, "| %s | %d | %d | %s | %s | (%s, %s) | (%s, %s) | %s |\n",
			commentNumber(c.OrderID), c.ID, c.ParentID, cell(c.Meta.Page), cell(anchor),
			commentNumber(p.X), commentNumber(p.Y), commentNumber(p.OffsetX), commentNumber(p.OffsetY), cell(*c.Content))
	}
	return b.String()
}
