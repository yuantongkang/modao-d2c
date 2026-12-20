package modao

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCommentsPreserveAnchorsAndReplies(t *testing.T) {
	r, err := parseComments([]byte(`{"code":200,"data":{"comments":[
 {"id":42,"order_id":53,"content":"原文|第一行\n第二行","client_meta":{"root":"1:2","anchor":"2:3","position":{"x":0,"y":-3.125}}},
 {"id":43,"parent_id":42,"content":"回复"},
 {"id":44,"content":"未定位"}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if r.RootCount != 2 || len(r.Comments) != 3 || *r.Comments[0].Content != "原文|第一行\n第二行" {
		t.Fatal("原文或数量错误")
	}
	md := r.Markdown()
	for _, want := range []string{"53 | 42 | 0 | 1:2 | 2:3 | (0, -3.125)", "原文&#124;第一行<br>第二行", "43 | 42", "回复", "未绑定节点", "(—, —)"} {
		if !strings.Contains(md, want) {
			t.Errorf("缺少 %q", want)
		}
	}
}

func TestCommentsRejectUnknownCounts(t *testing.T) {
	for _, input := range []string{`{}`, `{"code":403,"data":{"comments":[]}}`, `{"code":0,"data":{}}`, `{"code":0,"data":{"comments":null}}`, `{"code":0,"data":{"comments":[{}]}}`, `{"code":0,"data":{"comments":[],"has_more":true}}`, `{"code":0,"data":{"comments":[],"total":1}}`, `{"code":"MT_NOT_FOUND"}`} {
		if _, err := parseComments([]byte(input)); err == nil {
			t.Errorf("错误接受 %s", input)
		}
	}
	empty, err := parseComments([]byte(`{"code":0,"data":{"comments":[]}}`))
	if err != nil || !strings.Contains(empty.Markdown(), "空列表") {
		t.Fatalf("空列表误判：%v", err)
	}
}

func TestPreviewNotFoundGuidance(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"code":"MT_NOT_FOUND"}`) }))
	defer srv.Close()
	client := DefaultFreshnessClient()
	client.ModaoOrigin = srv.URL
	cfg := makeTestConfig(t)
	_, err := client.Check(context.Background(), cfg, makeTestAuth(t), cfg.Browser.ShareURL)
	if err == nil || !strings.Contains(err.Error(), "MT_NOT_FOUND") || !strings.Contains(err.Error(), "权限") {
		t.Fatalf("错误提示不完整：%v", err)
	}
}
