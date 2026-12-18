package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func testMCPServer() *Server {
	return &Server{
		Info:         ServerInfo{Name: "modao-d2c", Version: "0.9.0"},
		Instructions: "使用 modao_boards 定位画板，再调用 modao_inspect 或 modao_slice。",
		Tools: []Tool{
			{
				Name:        "echo",
				Title:       "Echo",
				Description: "回显参数",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"value": map[string]any{"type": "string"},
					},
				},
				Annotations: &ToolAnnotations{ReadOnlyHint: BoolPtr(true)},
				Handler: func(_ context.Context, args map[string]any) (any, error) {
					return map[string]any{"echo": args["value"]}, nil
				},
			},
			{
				Name:        "preview",
				Description: "返回图片和文本",
				InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
				Handler: func(_ context.Context, _ map[string]any) (any, error) {
					return ToolResult{
						Content: []Content{
							TextContent(`{"ok":true}`),
							ImageContent("image/png", []byte{0x89, 'P', 'N', 'G'}),
						},
						StructuredContent: map[string]any{"ok": true},
					}, nil
				},
			},
			{
				Name:        "fail",
				Description: "返回工具错误",
				InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
				Handler: func(_ context.Context, _ map[string]any) (any, error) {
					return nil, fmt.Errorf("模拟业务错误")
				},
			},
		},
	}
}

func TestServeStdioFramingAndLifecycle(t *testing.T) {
	framedCall := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"echo","arguments":{"value":"hi"}}}`
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(framedCall), framedCall),
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"preview","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"fail","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"missing","arguments":{}}}`,
		`{bad json`,
	}, "\n") + "\n"

	var out bytes.Buffer
	server := testMCPServer()
	server.Stdin = strings.NewReader(input)
	server.Stdout = &out
	server.Stderr = io.Discard

	if err := server.ServeStdio(context.Background()); err != nil {
		t.Fatalf("ServeStdio 失败：%v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 7 {
		t.Fatalf("预期 7 条响应（通知无输出），实际 %d 条：\n%s", len(lines), out.String())
	}

	var initResp map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &initResp); err != nil {
		t.Fatal(err)
	}
	initResult := initResp["result"].(map[string]any)
	if initResult["protocolVersion"] != "2025-11-25" || initResult["instructions"] == "" {
		t.Fatalf("initialize 响应不符合预期：%v", initResp)
	}

	var listResp map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &listResp); err != nil {
		t.Fatal(err)
	}
	tools := listResp["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 3 {
		t.Fatalf("tools/list 数量不符：%d", len(tools))
	}

	var echoResp map[string]any
	if err := json.Unmarshal([]byte(lines[2]), &echoResp); err != nil {
		t.Fatal(err)
	}
	echoResult := echoResp["result"].(map[string]any)
	if echoResult["structuredContent"].(map[string]any)["echo"] != "hi" {
		t.Fatalf("Content-Length 请求结果有误：%v", echoResp)
	}

	var previewResp map[string]any
	if err := json.Unmarshal([]byte(lines[3]), &previewResp); err != nil {
		t.Fatal(err)
	}
	contents := previewResp["result"].(map[string]any)["content"].([]any)
	if len(contents) != 2 || contents[1].(map[string]any)["type"] != "image" {
		t.Fatalf("图片内容未正确返回：%v", previewResp)
	}

	var failResp map[string]any
	if err := json.Unmarshal([]byte(lines[4]), &failResp); err != nil {
		t.Fatal(err)
	}
	if isErr, _ := failResp["result"].(map[string]any)["isError"].(bool); !isErr {
		t.Fatalf("工具业务错误应设置 isError=true：%v", failResp)
	}

	var missingResp map[string]any
	if err := json.Unmarshal([]byte(lines[5]), &missingResp); err != nil {
		t.Fatal(err)
	}
	if missingResp["error"].(map[string]any)["code"].(float64) != -32601 {
		t.Fatalf("未知工具应返回 -32601：%v", missingResp)
	}

	var parseResp map[string]any
	if err := json.Unmarshal([]byte(lines[6]), &parseResp); err != nil {
		t.Fatal(err)
	}
	if parseResp["error"].(map[string]any)["code"].(float64) != -32700 {
		t.Fatalf("非法 JSON 应返回 -32700：%v", parseResp)
	}
}

func TestStdioLegacyProtocolOmitsStructuredContent(t *testing.T) {
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"echo","arguments":{"value":"old"}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	server := testMCPServer()
	server.Stdin = strings.NewReader(input)
	server.Stdout = &out
	server.Stderr = io.Discard
	if err := server.ServeStdio(context.Background()); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("预期 2 条响应，实际 %d", len(lines))
	}
	if strings.Contains(lines[1], "structuredContent") {
		t.Fatalf("2024-11-05 不应附带 structuredContent：%s", lines[1])
	}
}

func TestStreamableHTTPTransportLifecycleAndSecurity(t *testing.T) {
	server := testMCPServer()
	handler := server.HTTPHandler(HTTPConfig{
		Path:           "/mcp",
		BearerToken:    "secret-token",
		AllowedOrigins: []string{"https://console.example.com"},
	})
	ts := httptest.NewServer(handler)
	defer ts.Close()

	doReq := func(method, path, body string, headers map[string]string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// 1. Health endpoint
	resp := doReq(http.MethodGet, "/health", "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/health 状态码错误：%d", resp.StatusCode)
	}
	resp.Body.Close()

	// 2. Origin check rejects untrusted foreign origin with 403
	resp = doReq(http.MethodPost, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"ping"}`, map[string]string{
		"Authorization": "Bearer secret-token",
		"Origin":        "https://evil.example.net",
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("非法 Origin 应返回 403，得到 %d", resp.StatusCode)
	}
	resp.Body.Close()

	// 3. Missing/wrong Bearer token returns 401
	resp = doReq(http.MethodPost, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"ping"}`, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("缺少鉴权令牌应返回 401，得到 %d", resp.StatusCode)
	}
	resp.Body.Close()

	// 4. Unsupported MCP-Protocol-Version returns 400
	resp = doReq(http.MethodPost, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"ping"}`, map[string]string{
		"Authorization":       "Bearer secret-token",
		HeaderProtocolVersion: "1999-01-01",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("不支持的协议版本应返回 400，得到 %d", resp.StatusCode)
	}
	resp.Body.Close()

	// 5. Initialize issues MCP-Session-Id and allows loopback + explicit Origin
	resp = doReq(http.MethodPost, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`, map[string]string{
		"Authorization": "Bearer secret-token",
		"Origin":        "https://console.example.com",
		"Accept":        "application/json, text/event-stream",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("initialize 应返回 200，得到 %d", resp.StatusCode)
	}
	sessionID := resp.Header.Get(HeaderSessionID)
	if sessionID == "" {
		t.Fatal("initialize 未返回 MCP-Session-Id")
	}
	resp.Body.Close()

	// 6. Notification returns 202 Accepted with empty body
	resp = doReq(http.MethodPost, "/mcp", `{"jsonrpc":"2.0","method":"notifications/initialized"}`, map[string]string{
		"Authorization":       "Bearer secret-token",
		"Origin":              "http://localhost:3000",
		HeaderSessionID:       sessionID,
		HeaderProtocolVersion: "2025-11-25",
	})
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("通知应返回 202，得到 %d", resp.StatusCode)
	}
	resp.Body.Close()

	// 7. GET /mcp returns 405 Method Not Allowed
	resp = doReq(http.MethodGet, "/mcp", "", map[string]string{
		"Authorization": "Bearer secret-token",
		HeaderSessionID: sessionID,
		"Accept":        "text/event-stream",
	})
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET /mcp 应返回 405，得到 %d", resp.StatusCode)
	}
	resp.Body.Close()

	// 8. SSE-only Accept wraps JSON-RPC reply as SSE event
	resp = doReq(http.MethodPost, "/mcp", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"echo","arguments":{"value":"sse"}}}`, map[string]string{
		"Authorization":       "Bearer secret-token",
		HeaderSessionID:       sessionID,
		HeaderProtocolVersion: "2025-11-25",
		"Accept":              "text/event-stream",
	})
	sseBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") || !strings.Contains(string(sseBody), "data: ") {
		t.Fatalf("SSE 响应异常：status=%d ct=%q body=%s", resp.StatusCode, resp.Header.Get("Content-Type"), sseBody)
	}

	// 9. Concurrent tool calls succeed under -race
	var wg sync.WaitGroup
	for idx := range 6 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			payload := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"echo","arguments":{"value":"v%d"}}}`, 10+i, i)
			r := doReq(http.MethodPost, "/mcp", payload, map[string]string{
				"Authorization":       "Bearer secret-token",
				HeaderSessionID:       sessionID,
				HeaderProtocolVersion: "2025-11-25",
			})
			defer r.Body.Close()
			if r.StatusCode != http.StatusOK {
				t.Errorf("并发请求 %d 状态码异常：%d", i, r.StatusCode)
			}
		}(idx)
	}
	wg.Wait()

	// 10. DELETE terminates session; subsequent use returns 404
	resp = doReq(http.MethodDelete, "/mcp", "", map[string]string{
		"Authorization": "Bearer secret-token",
		HeaderSessionID: sessionID,
	})
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE 会话应返回 204，得到 %d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = doReq(http.MethodPost, "/mcp", `{"jsonrpc":"2.0","id":99,"method":"ping"}`, map[string]string{
		"Authorization": "Bearer secret-token",
		HeaderSessionID: sessionID,
	})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("已关闭会话应返回 404，得到 %d", resp.StatusCode)
	}
	resp.Body.Close()
}
