package modao

import "testing"

func TestEditorReadinessRequiresRowsWithoutLoadingOrErrors(t *testing.T) {
	ready := editorReadiness{ObjectRows: 1}
	if !ready.Ready() {
		t.Fatal("real layer rows without loading should be ready")
	}
	for _, state := range []editorReadiness{
		{ObjectRows: 0},
		{ObjectRows: 1, Loading: []string{"首次绘制"}},
		{ObjectRows: 1, LoginMarkers: []string{"扫码登录"}},
		{ObjectRows: 1, EngineError: true},
	} {
		if state.Ready() {
			t.Fatalf("incomplete readiness accepted: %+v", state)
		}
	}
}

func TestPageSelectionRequiresExactName(t *testing.T) {
	if !pageSelectionMatches([]string{" Hub "}, "Hub") {
		t.Fatal("exact selected page should match")
	}
	if pageSelectionMatches([]string{"Hub draft"}, "Hub") {
		t.Fatal("page selection must not accept a substring")
	}
	if pageSelectionMatches([]string{"Hub"}, "") {
		t.Fatal("empty page selection must not match")
	}
}

func TestSnippetIsBounded(t *testing.T) {
	if got := snippet("123456", 3); got != "123..." {
		t.Fatalf("unexpected snippet: %q", got)
	}
}

func TestRedactURLRemovesQueryAndDataPayload(t *testing.T) {
	if got := redactURL("https://modao.cc/share/example?token=secret#fragment"); got != "https://modao.cc/share/example" {
		t.Fatalf("unexpected redacted URL: %q", got)
	}
	if got := redactURL("data:image/svg+xml;base64,c2VjcmV0"); got != "data:<redacted>" {
		t.Fatalf("data URL payload was not redacted: %q", got)
	}
}

func TestRequestNamesBoardRejectsCompactOrUnboundIDs(t *testing.T) {
	if requestNamesBoard([]byte(`{"selection":{"frameId":"10261150"}}`), "1026:1150") {
		t.Fatal("compact frame id must not replace the exact node id")
	}
	if requestNamesBoard([]byte(`{"selection":{"frameId":"102611500"}}`), "1026:1150") {
		t.Fatal("frame id prefix binding accepted")
	}
	if requestNamesBoard([]byte(`{"selection":{"description":"10261150"}}`), "1026:1150") {
		t.Fatal("unbound description accepted as a frame id")
	}
}

func TestRequestNamesBoardRequiresSingleExactDSLRoot(t *testing.T) {
	for _, test := range []struct {
		name      string
		body      string
		multipart bool
		want      bool
	}{
		{"raw-exact", `{"pixTreeDslNodes":[{"guid":"1026:1150"}]}`, false, true},
		{"raw-ancestor", `{"pixTreeDslNodes":[{"guid":"1:2","parentGuid":"1026:1150"}]}`, false, false},
		{"raw-descendant", `{"pixTreeDslNodes":[{"guid":"1:2","childNode":[{"id":"1026:1150"}]}]}`, false, false},
		{"raw-compact", `{"pixTreeDslNodes":[{"guid":"10261150"}]}`, false, false},
		{"raw-multiple", `{"pixTreeDslNodes":[{"guid":"1026:1150"},{"guid":"1:2"}]}`, false, false},
		{"multipart-exact", `{"pixTreeDslNodes":[{"guid":"1026:1150"}]}`, true, true},
		{"multipart-other-root", `{"pixTreeDslNodes":[{"guid":"1026:11500"}]}`, true, false},
		{"multipart-compact", `{"pixTreeDslNodes":[{"guid":"10261150"}]}`, true, false},
		{"multipart-ancestor", `{"pixTreeDslNodes":[{"guid":"1:2","parentGuid":"1026:1150"}]}`, true, false},
		{"multipart-descendant", `{"pixTreeDslNodes":[{"guid":"1:2","childNode":[{"id":"1026:1150"}]}]}`, true, false},
		{"multipart-multiple", `{"pixTreeDslNodes":[{"guid":"1026:1150"},{"guid":"1:2"}]}`, true, false},
		{"multipart-invalid-json", `{"pixTreeDslNodes":`, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := []byte(test.body)
			if test.multipart {
				data = multipartDSL(t, test.body)
			}
			if got := requestNamesBoard(data, "1026:1150"); got != test.want {
				t.Fatalf("绑定结果=%t，期望=%t", got, test.want)
			}
		})
	}
}
