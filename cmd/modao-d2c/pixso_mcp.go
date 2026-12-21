package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/yuantongkang/modao-d2c/internal/version"
)

type pixsoResponse struct {
	IsError    bool                                          `json:"isError"`
	Structured json.RawMessage                               `json:"structuredContent"`
	Content    []struct{ Type, Text, MimeType, Data string } `json:"content"`
}

func callPixso(ctx context.Context, token, op string, t pixsoTarget) (pixsoResponse, error) {
	var result pixsoResponse
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	session, protocol := "", "2025-03-26"
	request := func(id int, method string, params any, dest any) error {
		msg := map[string]any{"jsonrpc": "2.0", "method": method, "params": params}
		if id != 0 {
			msg["id"] = id
		}
		body, err := json.Marshal(msg)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, "POST", "https://pixso.cn/mcp", bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("token", token)
		if session != "" {
			req.Header.Set("Mcp-Session-Id", session)
		}
		if method != "initialize" {
			req.Header.Set("MCP-Protocol-Version", protocol)
		}
		resp, err := client.Do(req)
		if err != nil {
			return fmt.Errorf("Pixso MCP 请求失败：%w", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode == 401 || resp.StatusCode == 403 {
			return fmt.Errorf("Pixso 拒绝访问，请核对 PIXSO_TOKEN 和文件权限")
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("Pixso MCP 返回 HTTP %d", resp.StatusCode)
		}
		if id == 0 {
			return nil
		}
		if method == "initialize" {
			session = resp.Header.Get("Mcp-Session-Id")
		}
		return readPixsoRPC(resp.Body, strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream"), id, dest)
	}
	var init struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if err := request(1, "initialize", map[string]any{"protocolVersion": protocol, "capabilities": map[string]any{}, "clientInfo": map[string]string{"name": toolName, "version": version.Version}}, &init); err != nil {
		return result, err
	}
	if init.ProtocolVersion == "" {
		return result, fmt.Errorf("Pixso MCP 初始化缺少协议版本")
	}
	protocol = init.ProtocolVersion
	if err := request(0, "notifications/initialized", map[string]any{}, nil); err != nil {
		return result, err
	}
	tool := map[string]string{"boards": "get_metadata", "inspect": "get_node_dsl", "slice": "get_screenshot"}[op]
	args := map[string]any{"file_key": t.File}
	if op == "boards" {
		args["nodeId"] = t.Node
	} else {
		args["guid"] = t.Node
	}
	if op == "slice" {
		args["maxDimension"] = 2048
	}
	if err := request(2, "tools/call", map[string]any{"name": tool, "arguments": args}, &result); err != nil {
		return result, err
	}
	if result.IsError {
		return result, fmt.Errorf("Pixso %s 未成功，请检查文件权限和图层 ID", tool)
	}
	return result, nil
}

// Ignore progress notifications and stop at the matching reply, even if SSE stays open.
func readPixsoRPC(body io.Reader, sse bool, id int, dest any) error {
	const limit = 32 << 20
	reader := io.LimitReader(body, limit+1)
	decode := func(data []byte) (bool, error) {
		var response struct {
			ID     int                 `json:"id"`
			Result json.RawMessage     `json:"result"`
			Error  *struct{ Code int } `json:"error"`
		}
		if len(data) > limit || json.Unmarshal(data, &response) != nil {
			return false, fmt.Errorf("Pixso MCP 响应无效或超出上限")
		}
		if response.ID != id {
			return false, nil
		}
		if response.Error != nil {
			return false, fmt.Errorf("Pixso MCP 调用失败，错误码 %d", response.Error.Code)
		}
		if len(response.Result) == 0 || string(response.Result) == "null" || json.Unmarshal(response.Result, dest) != nil {
			return false, fmt.Errorf("Pixso MCP 返回结果无效")
		}
		return true, nil
	}
	if !sse {
		data, err := io.ReadAll(reader)
		if err != nil {
			return err
		}
		if ok, err := decode(data); ok || err != nil {
			return err
		}
	} else {
		scan := bufio.NewScanner(reader)
		scan.Buffer(nil, limit)
		var event bytes.Buffer
		for scan.Scan() {
			line := scan.Text()
			if strings.HasPrefix(line, "data:") {
				event.WriteString(strings.TrimPrefix(line, "data:"))
				event.WriteByte('\n')
			}
			if line == "" && event.Len() > 0 {
				if ok, err := decode(event.Bytes()); ok || err != nil {
					return err
				}
				event.Reset()
			}
		}
		if err := scan.Err(); err != nil {
			return err
		}
	}
	return fmt.Errorf("Pixso MCP 缺少与本次请求绑定的响应")
}
