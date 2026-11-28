package modao

import (
	"strings"
	"testing"
)

func validResponse() []byte {
	return []byte(`{
	  "code": 0,
	  "msg": "code-0",
	  "data": {
	    "targetId": "target-1",
	    "requestId": "request-1",
	    "boardId": "1026:1150",
	    "captureEpoch": "epoch-1",
	    "taskId": "task-1",
	    "code": {
	      "pages": [
	        {"name": "Frame1026_1150.tsx", "code": "export const A = () => <div/>;\n"},
	        {"name": "Frame1026_1150.css", "code": ".frame { width: 10px; }\n"}
	      ],
	      "extraPages": []
	    }
	  }
	}`)
}

func TestBindD2CResponse(t *testing.T) {
	binding := Binding{TargetID: "target-1", RequestID: "request-1", BoardID: "1026:1150", CaptureEpoch: "epoch-1"}
	pkg, err := BindD2CResponse(D2CResponseEvidence{
		Binding: binding, HTTPStatus: 200, Body: validResponse(),
	}, binding)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(pkg.JSX, "<div") || !strings.Contains(pkg.CSS, "width") || pkg.TaskID != "task-1" {
		t.Fatalf("unexpected package: %+v", pkg)
	}
	if pkg.CombinedHash == "" || pkg.JSXHash == "" || pkg.CSSHash == "" {
		t.Fatal("package hashes must be present")
	}
}

func TestBindD2CResponseUsesExactGUIDAndCompanionCSS(t *testing.T) {
	binding := Binding{TargetID: "target-1", RequestID: "request-1", BoardID: "1026:1150", CaptureEpoch: "epoch-1"}
	body := []byte(`{
	  "code": 0,
	  "data": {
	    "taskId": "task-real-shape",
	    "code": {
	      "pages": [
	        {
	          "guid": "1026:1150",
	          "name": "Frame10261150",
	          "path": "src/views/Frame10261150.tsx",
	          "code": "export const Frame = () => <main/>;\n"
	        },
	        {
	          "name": "Icon",
	          "path": "src/components/Icon.tsx",
	          "code": "export const Icon = () => <svg/>;\n"
	        }
	      ],
	      "extraPages": [
	        {
	          "path": "src/styles/Frame10261150.css",
	          "code": ".frame { width: 1440px; }\n"
	        },
	        {
	          "path": "src/styles/Icon.css",
	          "code": ".icon { width: 24px; }\n"
	        }
	      ]
	    }
	  }
	}`)
	pkg, err := BindD2CResponse(D2CResponseEvidence{
		Binding: binding, HTTPStatus: 200, Body: body,
	}, binding)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(pkg.JSX, "<main") || !strings.Contains(pkg.CSS, "1440px") {
		t.Fatalf("目标 JSX/CSS 没有按真实响应结构绑定：jsx=%q css=%q", pkg.JSX, pkg.CSS)
	}
	if strings.Contains(pkg.CSS, ".icon") {
		t.Fatalf("误把其他图层 CSS 当目标 CSS：%q", pkg.CSS)
	}
}

func TestPickTargetSourcesRejectsUnownedCompanionCSS(t *testing.T) {
	pages := []map[string]any{
		{
			"guid": "1026:1150", "name": "Frame10261150",
			"path": "src/views/Frame10261150.tsx", "code": "export const Frame = () => <main/>;",
		},
		{"path": "src/styles/Other.css", "code": ".other { width: 1px; }"},
	}
	jsx, css := pickTargetSources(pages, "1026:1150")
	if jsx == "" || css != "" {
		t.Fatalf("没有同 basename 的 CSS 必须拒绝：jsx=%q css=%q", jsx, css)
	}
}

func TestPickTargetSourcesRejectsIdentityConflictDespiteMatchingFilename(t *testing.T) {
	for _, page := range []map[string]any{
		{"guid": "1026:9999", "name": "Frame1026_1150.tsx", "code": "<div/>"},
		{"guid": "1026:1150", "nodeId": "1026:9999", "path": "Frame1026_1150.tsx", "code": "<div/>"},
	} {
		jsx, css := pickTargetSources([]map[string]any{page}, "1026:1150")
		if jsx != "" || css != "" {
			t.Fatalf("conflicting identity accepted through matching filename: %#v", page)
		}
	}
}

func TestBindD2CRejectsMismatchAndIncomplete(t *testing.T) {
	expected := Binding{TargetID: "target-1", RequestID: "request-1", BoardID: "1026:1150", CaptureEpoch: "epoch-1"}
	cases := []struct {
		name     string
		evidence D2CResponseEvidence
	}{
		{
			name: "other-board",
			evidence: D2CResponseEvidence{
				Binding:    Binding{TargetID: "target-1", RequestID: "request-1", BoardID: "1026:9999", CaptureEpoch: "epoch-1"},
				HTTPStatus: 200, Body: validResponse(),
			},
		},
		{
			name: "other-request",
			evidence: D2CResponseEvidence{
				Binding:    Binding{TargetID: "target-1", RequestID: "request-2", BoardID: "1026:1150", CaptureEpoch: "epoch-1"},
				HTTPStatus: 200, Body: validResponse(),
			},
		},
		{
			name: "http-failure",
			evidence: D2CResponseEvidence{
				Binding: expected, HTTPStatus: 500, Body: validResponse(),
			},
		},
		{
			name: "missing-css",
			evidence: D2CResponseEvidence{
				Binding: expected, HTTPStatus: 200,
				Body: []byte(`{"code":0,"data":{"code":{"pages":[{"name":"Frame.tsx","code":"<div/>"}]}}}`),
			},
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if _, err := BindD2CResponse(test.evidence, expected); err == nil {
				t.Fatal("expected rejection")
			}
		})
	}
}

func TestBindingValidationRequiresAllEvidence(t *testing.T) {
	if err := (Binding{TargetID: "t", RequestID: "r", BoardID: "1:2"}).Validate(); err == nil {
		t.Fatal("missing capture epoch must fail")
	}
}

func TestRejectsUnidentifiedOrPrefixBoardSources(t *testing.T) {
	for _, name := range []string{"Frame.tsx", "Frame1026_11500.tsx"} {
		jsx, _ := pickTargetSources([]map[string]any{{"name": name, "code": "<div/>"}}, "1026:1150")
		if jsx != "" {
			t.Fatalf("wrong board accepted: %s", name)
		}
	}
	if requestNamesBoard([]byte(`{"nodeId":"1:2"}`), "1:20") {
		t.Fatal("prefix board accepted")
	}
	if requestNamesBoard([]byte(`{"description":"1:2"}`), "1:2") {
		t.Fatal("unbound text accepted")
	}
	if !requestNamesBoard([]byte(`{"selection":{"nodeId":"1:2"}}`), "1:2") {
		t.Fatal("exact node binding rejected")
	}
}
