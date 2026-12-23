package daemonrpc

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestV1Transport(t *testing.T) {
	for path, route := range map[string]string{
		Health: "GET /v1/health", Boards: "POST /v1/boards", Capture: "POST /v1/capture",
		Inspect: "POST /v1/inspect", Slice: "POST /v1/slice", Shutdown: "POST /v1/shutdown",
	} {
		t.Run(path, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method+" "+r.URL.Path != route || r.Header.Get("Accept") != "application/json" {
					t.Error("请求契约变化")
				}
				if r.Method == http.MethodPost {
					var req map[string]string
					if Decode(r, &req) != nil || req["id"] != "1:2" || r.Header.Get("Content-Type") != "application/json" {
						t.Error("请求正文变化")
					}
				}
				Write(w, http.StatusOK, map[string]bool{"ok": true})
			}))
			defer s.Close()
			var body any
			if path != Health {
				body = map[string]string{"id": "1:2"}
			}
			var reply map[string]bool
			c := Client{BaseURL: s.URL, Client: s.Client()}
			if err := c.Call(t.Context(), path, body, &reply); err != nil || !reply["ok"] {
				t.Fatal(err)
			}
		})
	}
}
