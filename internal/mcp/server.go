package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
)

const DefaultProtocolVersion = "2025-11-25"

var SupportedProtocolVersions = []string{
	"2025-11-25",
	"2025-06-18",
	"2025-03-26",
	"2024-11-05",
}

type ToolAnnotations struct {
	Title           string `json:"title,omitempty"`
	ReadOnlyHint    *bool  `json:"readOnlyHint,omitempty"`
	DestructiveHint *bool  `json:"destructiveHint,omitempty"`
	IdempotentHint  *bool  `json:"idempotentHint,omitempty"`
	OpenWorldHint   *bool  `json:"openWorldHint,omitempty"`
}

type Tool struct {
	Name        string           `json:"name"`
	Title       string           `json:"title,omitempty"`
	Description string           `json:"description"`
	InputSchema map[string]any   `json:"inputSchema"`
	Annotations *ToolAnnotations `json:"annotations,omitempty"`
	Handler     Handler          `json:"-"`
}

type Handler func(context.Context, map[string]any) (any, error)

type ServerInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type Server struct {
	Info            ServerInfo
	Instructions    string
	ProtocolVersion string
	Tools           []Tool
	Stdin           io.Reader
	Stdout          io.Writer
	Stderr          io.Writer

	initOnce sync.Once
	callSem  chan struct{}
	writeMu  sync.Mutex
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type ToolResult struct {
	Content           []Content `json:"content"`
	StructuredContent any       `json:"structuredContent,omitempty"`
	IsError           bool      `json:"isError,omitempty"`
}

type Content struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MIMEType string `json:"mimeType,omitempty"`
}

func BoolPtr(value bool) *bool {
	return &value
}

func TextContent(value string) Content {
	return Content{Type: "text", Text: value}
}

func ImageContent(mimeType string, raw []byte) Content {
	return Content{
		Type:     "image",
		Data:     base64.StdEncoding.EncodeToString(raw),
		MIMEType: mimeType,
	}
}

func TextResult(value string) ToolResult {
	return ToolResult{Content: []Content{TextContent(value)}}
}

func ErrorResult(value string) ToolResult {
	return ToolResult{Content: []Content{TextContent(value)}, IsError: true}
}

func IsSupportedProtocolVersion(version string) bool {
	return slices.Contains(SupportedProtocolVersions, strings.TrimSpace(version))
}

func (s *Server) ensureInit() {
	s.initOnce.Do(func() {
		s.callSem = make(chan struct{}, 1)
	})
}

func (s *Server) defaultProtocolVersion() string {
	if IsSupportedProtocolVersion(s.ProtocolVersion) {
		return strings.TrimSpace(s.ProtocolVersion)
	}
	return DefaultProtocolVersion
}

func (s *Server) negotiateProtocolVersion(requested string) string {
	requested = strings.TrimSpace(requested)
	if IsSupportedProtocolVersion(requested) {
		return requested
	}
	return s.defaultProtocolVersion()
}

func (s *Server) Serve(ctx context.Context) error {
	return s.ServeStdio(ctx)
}

func (s *Server) ServeStdio(ctx context.Context) error {
	if s.Stdin == nil || s.Stdout == nil {
		return fmt.Errorf("MCP stdin/stdout 不能为空")
	}
	s.ensureInit()
	reader := bufio.NewReaderSize(s.Stdin, 1<<20)
	negotiated := s.defaultProtocolVersion()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		raw, err := readStdioMessage(reader)
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		if len(bytes.TrimSpace(raw)) == 0 {
			continue
		}
		replyBytes, _, proto, handleErr := s.handlePayload(ctx, raw, negotiated)
		if proto != "" {
			negotiated = proto
		}
		if handleErr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return handleErr
		}
		if len(replyBytes) == 0 {
			continue
		}
		if err := s.writeRaw(replyBytes); err != nil {
			return err
		}
	}
}

func readStdioMessage(reader *bufio.Reader) ([]byte, error) {
	for {
		line, err := reader.ReadString('\n')
		if err != nil && len(line) == 0 {
			return nil, err
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			if err != nil {
				return nil, err
			}
			continue
		}
		lower := strings.ToLower(trimmed)
		if strings.HasPrefix(lower, "content-length:") {
			length, parseErr := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(lower, "content-length:")))
			if parseErr != nil || length < 0 || length > 16<<20 {
				return nil, fmt.Errorf("Content-Length 无效")
			}
			for {
				header, headerErr := reader.ReadString('\n')
				if headerErr != nil {
					return nil, headerErr
				}
				if strings.TrimSpace(header) == "" {
					break
				}
			}
			body := make([]byte, length)
			if _, readErr := io.ReadFull(reader, body); readErr != nil {
				return nil, readErr
			}
			return body, nil
		}
		return []byte(trimmed), nil
	}
}

func (s *Server) handlePayload(ctx context.Context, raw []byte, sessionProtocol string) (reply []byte, isInit bool, negotiatedProtocol string, err error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, false, "", nil
	}
	if trimmed[0] == '[' {
		var batch []json.RawMessage
		if unmarshalErr := json.Unmarshal(trimmed, &batch); unmarshalErr != nil {
			encoded, _ := json.Marshal(rpcResponse{
				JSONRPC: "2.0",
				Error:   &rpcError{Code: -32700, Message: "JSON 解析失败"},
			})
			return encoded, false, "", nil
		}
		if len(batch) == 0 {
			encoded, _ := json.Marshal(rpcResponse{
				JSONRPC: "2.0",
				Error:   &rpcError{Code: -32600, Message: "批量请求不能为空"},
			})
			return encoded, false, "", nil
		}
		responses := make([]rpcResponse, 0, len(batch))
		for _, item := range batch {
			var message rpcRequest
			if unmarshalErr := json.Unmarshal(item, &message); unmarshalErr != nil {
				responses = append(responses, rpcResponse{
					JSONRPC: "2.0",
					Error:   &rpcError{Code: -32700, Message: "JSON 解析失败"},
				})
				continue
			}
			resp, initCall, proto, callErr := s.handleMessage(ctx, message, sessionProtocol)
			if callErr != nil {
				return nil, false, "", callErr
			}
			if initCall {
				isInit = true
				negotiatedProtocol = proto
				sessionProtocol = proto
			}
			if resp != nil {
				responses = append(responses, *resp)
			}
		}
		if len(responses) == 0 {
			return nil, isInit, negotiatedProtocol, nil
		}
		encoded, marshalErr := json.Marshal(responses)
		if marshalErr != nil {
			return nil, false, "", marshalErr
		}
		return encoded, isInit, negotiatedProtocol, nil
	}

	var message rpcRequest
	if unmarshalErr := json.Unmarshal(trimmed, &message); unmarshalErr != nil {
		encoded, _ := json.Marshal(rpcResponse{
			JSONRPC: "2.0",
			Error:   &rpcError{Code: -32700, Message: "JSON 解析失败"},
		})
		return encoded, false, "", nil
	}
	resp, initCall, proto, callErr := s.handleMessage(ctx, message, sessionProtocol)
	if callErr != nil {
		return nil, false, "", callErr
	}
	if resp == nil {
		return nil, initCall, proto, nil
	}
	encoded, marshalErr := json.Marshal(resp)
	if marshalErr != nil {
		return nil, false, "", marshalErr
	}
	return encoded, initCall, proto, nil
}

func isNotificationID(id json.RawMessage) bool {
	trimmed := bytes.TrimSpace(id)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

func supportsStructuredContent(protocolVersion string) bool {
	return protocolVersion == "2025-11-25" || protocolVersion == "2025-06-18"
}

func (s *Server) handleMessage(ctx context.Context, message rpcRequest, sessionProtocol string) (*rpcResponse, bool, string, error) {
	id := message.ID
	notification := isNotificationID(id)
	if message.JSONRPC != "" && message.JSONRPC != "2.0" {
		if notification {
			return nil, false, "", nil
		}
		return &rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32600, Message: "jsonrpc 必须是 2.0"}}, false, "", nil
	}
	if strings.TrimSpace(message.Method) == "" {
		if notification {
			return nil, false, "", nil
		}
		return &rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32600, Message: "缺少 method"}}, false, "", nil
	}
	switch message.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if len(bytes.TrimSpace(message.Params)) > 0 {
			_ = json.Unmarshal(message.Params, &params)
		}
		negotiated := s.negotiateProtocolVersion(params.ProtocolVersion)
		result := map[string]any{
			"protocolVersion": negotiated,
			"capabilities": map[string]any{
				"tools": map[string]any{"listChanged": false},
			},
			"serverInfo": s.Info,
		}
		if strings.TrimSpace(s.Instructions) != "" {
			result["instructions"] = s.Instructions
		}
		if notification {
			return nil, true, negotiated, nil
		}
		return &rpcResponse{JSONRPC: "2.0", ID: id, Result: result}, true, negotiated, nil
	case "notifications/initialized", "initialized", "notifications/cancelled":
		return nil, false, "", nil
	case "ping":
		if notification {
			return nil, false, "", nil
		}
		return &rpcResponse{JSONRPC: "2.0", ID: id, Result: map[string]any{}}, false, "", nil
	case "tools/list":
		if notification {
			return nil, false, "", nil
		}
		tools := make([]map[string]any, 0, len(s.Tools))
		for _, tool := range s.Tools {
			if strings.TrimSpace(tool.Name) == "" || tool.Handler == nil {
				return nil, false, "", fmt.Errorf("MCP 工具定义不完整：%q", tool.Name)
			}
			schema := tool.InputSchema
			if schema == nil {
				schema = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			entry := map[string]any{
				"name":        tool.Name,
				"description": tool.Description,
				"inputSchema": schema,
			}
			if strings.TrimSpace(tool.Title) != "" {
				entry["title"] = tool.Title
			}
			if tool.Annotations != nil {
				entry["annotations"] = tool.Annotations
			}
			tools = append(tools, entry)
		}
		return &rpcResponse{JSONRPC: "2.0", ID: id, Result: map[string]any{"tools": tools}}, false, "", nil
	case "tools/call":
		var params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(message.Params, &params); err != nil || strings.TrimSpace(params.Name) == "" {
			if notification {
				return nil, false, "", nil
			}
			return &rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "tools/call 参数无效"}}, false, "", nil
		}
		var selected *Tool
		for index := range s.Tools {
			if s.Tools[index].Name == params.Name {
				selected = &s.Tools[index]
				break
			}
		}
		if selected == nil {
			if notification {
				return nil, false, "", nil
			}
			return &rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32601, Message: "未知工具：" + params.Name}}, false, "", nil
		}
		if params.Arguments == nil {
			params.Arguments = map[string]any{}
		}
		s.ensureInit()
		select {
		case s.callSem <- struct{}{}:
		case <-ctx.Done():
			if notification {
				return nil, false, "", nil
			}
			return &rpcResponse{JSONRPC: "2.0", ID: id, Result: ErrorResult("请求已取消或超时")}, false, "", nil
		}
		result, err := selected.Handler(ctx, params.Arguments)
		<-s.callSem
		if notification {
			return nil, false, "", nil
		}
		if err != nil {
			return &rpcResponse{JSONRPC: "2.0", ID: id, Result: ErrorResult(err.Error())}, false, "", nil
		}
		if toolResult, ok := result.(ToolResult); ok {
			if !supportsStructuredContent(sessionProtocol) {
				toolResult.StructuredContent = nil
			}
			return &rpcResponse{JSONRPC: "2.0", ID: id, Result: toolResult}, false, "", nil
		}
		encoded, marshalErr := json.MarshalIndent(result, "", "  ")
		if marshalErr != nil {
			return &rpcResponse{JSONRPC: "2.0", ID: id, Result: ErrorResult("工具结果无法序列化")}, false, "", nil
		}
		toolResult := TextResult(string(encoded))
		if supportsStructuredContent(sessionProtocol) {
			var obj map[string]any
			if json.Unmarshal(encoded, &obj) == nil && obj != nil {
				toolResult.StructuredContent = obj
			}
		}
		return &rpcResponse{JSONRPC: "2.0", ID: id, Result: toolResult}, false, "", nil
	default:
		if notification {
			return nil, false, "", nil
		}
		return &rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32601, Message: "未知方法：" + message.Method}}, false, "", nil
	}
}

func (s *Server) writeRaw(data []byte) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := fmt.Fprintf(s.Stdout, "%s\n", data)
	return err
}
