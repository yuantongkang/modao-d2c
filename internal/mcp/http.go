package mcp

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	HeaderSessionID       = "MCP-Session-Id"
	HeaderProtocolVersion = "MCP-Protocol-Version"
	defaultMaxBodyBytes   = 4 << 20
	maxHTTPSessions       = 1024
)

type HTTPConfig struct {
	Path           string
	HealthPath     string
	BearerToken    string
	AllowedOrigins []string
	MaxBodyBytes   int64
}

type httpSession struct {
	id              string
	protocolVersion string
	createdAt       time.Time
	lastSeen        time.Time
}

type httpTransport struct {
	server         *Server
	path           string
	healthPath     string
	bearerToken    string
	allowedOrigins map[string]bool
	maxBodyBytes   int64

	mu       sync.RWMutex
	sessions map[string]*httpSession
}

func (s *Server) HTTPHandler(cfg HTTPConfig) http.Handler {
	s.ensureInit()
	path := strings.TrimSpace(cfg.Path)
	if path == "" {
		path = "/mcp"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	healthPath := strings.TrimSpace(cfg.HealthPath)
	if healthPath == "" {
		healthPath = "/health"
	}
	maxBody := cfg.MaxBodyBytes
	if maxBody <= 0 {
		maxBody = defaultMaxBodyBytes
	}
	allowed := make(map[string]bool, len(cfg.AllowedOrigins))
	for _, raw := range cfg.AllowedOrigins {
		if normalized, ok := normalizeOrigin(raw); ok {
			allowed[normalized] = true
		}
	}
	return &httpTransport{
		server:         s,
		path:           path,
		healthPath:     healthPath,
		bearerToken:    strings.TrimSpace(cfg.BearerToken),
		allowedOrigins: allowed,
		maxBodyBytes:   maxBody,
		sessions:       make(map[string]*httpSession),
	}
}

func (s *Server) ServeHTTP(ctx context.Context, addr string, cfg HTTPConfig) error {
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("MCP HTTP 监听失败：%w", err)
	}
	defer listener.Close()
	return s.ServeHTTPListener(ctx, listener, cfg)
}

func (s *Server) ServeHTTPListener(ctx context.Context, listener net.Listener, cfg HTTPConfig) error {
	httpServer := &http.Server{
		Handler:           s.HTTPHandler(cfg),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    32 << 10,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	stop := context.AfterFunc(ctx, func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
	})
	defer stop()
	err := httpServer.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (t *httpTransport) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if t.healthPath != "" && t.healthPath != t.path && req.URL.Path == t.healthPath {
		if req.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !t.isOriginAllowed(req.Header.Get("Origin")) {
			writeHTTPErrorJSON(w, http.StatusForbidden, -32000, "Origin 不在允许列表")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":        true,
			"name":      t.server.Info.Name,
			"version":   t.server.Info.Version,
			"transport": "http",
			"endpoint":  t.path,
		})
		return
	}
	if req.URL.Path != t.path {
		http.NotFound(w, req)
		return
	}
	if !t.isOriginAllowed(req.Header.Get("Origin")) {
		writeHTTPErrorJSON(w, http.StatusForbidden, -32000, "Origin 不在允许列表")
		return
	}
	if !t.isAuthorized(req) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="modao-d2c-mcp"`)
		writeHTTPErrorJSON(w, http.StatusUnauthorized, -32001, "缺少或无效的 Bearer 鉴权令牌")
		return
	}
	if headerProto := strings.TrimSpace(req.Header.Get(HeaderProtocolVersion)); headerProto != "" && !IsSupportedProtocolVersion(headerProto) {
		writeHTTPErrorJSON(w, http.StatusBadRequest, -32600, "不支持的 MCP-Protocol-Version："+headerProto)
		return
	}

	switch req.Method {
	case http.MethodGet:
		if sessionID := strings.TrimSpace(req.Header.Get(HeaderSessionID)); sessionID != "" {
			if _, ok := t.lookupSession(sessionID); !ok {
				writeHTTPErrorJSON(w, http.StatusNotFound, -32002, "MCP 会话不存在或已结束")
				return
			}
		}
		w.Header().Set("Allow", "POST, DELETE")
		http.Error(w, "server does not provide unsolicited SSE streams on GET", http.StatusMethodNotAllowed)
	case http.MethodDelete:
		sessionID := strings.TrimSpace(req.Header.Get(HeaderSessionID))
		if sessionID == "" {
			writeHTTPErrorJSON(w, http.StatusBadRequest, -32600, "缺少 MCP-Session-Id 请求头")
			return
		}
		if !t.deleteSession(sessionID) {
			writeHTTPErrorJSON(w, http.StatusNotFound, -32002, "MCP 会话不存在或已结束")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case http.MethodPost:
		t.handlePost(w, req)
	default:
		w.Header().Set("Allow", "POST, DELETE")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (t *httpTransport) handlePost(w http.ResponseWriter, req *http.Request) {
	if contentType := strings.TrimSpace(req.Header.Get("Content-Type")); contentType != "" {
		mediaType := strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
		if mediaType != "application/json" {
			writeHTTPErrorJSON(w, http.StatusUnsupportedMediaType, -32600, "Content-Type 必须是 application/json")
			return
		}
	}
	limited := http.MaxBytesReader(w, req.Body, t.maxBodyBytes)
	body, err := io.ReadAll(limited)
	if err != nil {
		writeHTTPErrorJSON(w, http.StatusBadRequest, -32700, "读取请求体失败或超过大小限制")
		return
	}

	sessionID := strings.TrimSpace(req.Header.Get(HeaderSessionID))
	sessionProto := strings.TrimSpace(req.Header.Get(HeaderProtocolVersion))
	if sessionID != "" {
		session, ok := t.lookupSession(sessionID)
		if !ok {
			writeHTTPErrorJSON(w, http.StatusNotFound, -32002, "MCP 会话不存在或已结束")
			return
		}
		if sessionProto == "" {
			sessionProto = session.protocolVersion
		}
	}
	if sessionProto == "" {
		sessionProto = "2025-03-26"
	}

	reply, isInit, negotiated, err := t.server.handlePayload(req.Context(), body, sessionProto)
	if err != nil {
		writeHTTPErrorJSON(w, http.StatusInternalServerError, -32603, err.Error())
		return
	}
	if isInit {
		newID, genErr := t.createSession(negotiated)
		if genErr != nil {
			writeHTTPErrorJSON(w, http.StatusInternalServerError, -32603, "创建 MCP 会话失败")
			return
		}
		w.Header().Set(HeaderSessionID, newID)
		w.Header().Set(HeaderProtocolVersion, negotiated)
	} else if sessionID != "" {
		w.Header().Set(HeaderSessionID, sessionID)
	}
	if len(reply) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if prefersEventStreamOnly(req.Header.Get("Accept")) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", reply)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(reply)
	_, _ = w.Write([]byte("\n"))
}

func (t *httpTransport) isAuthorized(req *http.Request) bool {
	if t.bearerToken == "" {
		return true
	}
	expected := "Bearer " + t.bearerToken
	return subtle.ConstantTimeCompare([]byte(req.Header.Get("Authorization")), []byte(expected)) == 1
}

func (t *httpTransport) isOriginAllowed(rawOrigin string) bool {
	rawOrigin = strings.TrimSpace(rawOrigin)
	if rawOrigin == "" {
		return true
	}
	normalized, ok := normalizeOrigin(rawOrigin)
	if !ok {
		return false
	}
	if t.allowedOrigins[normalized] {
		return true
	}
	parsed, err := url.Parse(normalized)
	if err != nil {
		return false
	}
	return IsLoopbackHost(parsed.Hostname())
}

func IsLoopbackHost(host string) bool {
	host = strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func normalizeOrigin(raw string) (string, bool) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil {
		return "", false
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return "", false
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", false
	}
	return strings.ToLower(parsed.Scheme) + "://" + strings.ToLower(parsed.Host), true
}

func prefersEventStreamOnly(accept string) bool {
	accept = strings.ToLower(strings.TrimSpace(accept))
	if accept == "" || !strings.Contains(accept, "text/event-stream") {
		return false
	}
	if strings.Contains(accept, "application/json") || strings.Contains(accept, "*/*") {
		return false
	}
	return true
}

func (t *httpTransport) createSession(protocolVersion string) (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(raw[:])
	now := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.sessions) >= maxHTTPSessions {
		var oldestID string
		var oldestTime time.Time
		for sid, session := range t.sessions {
			if oldestID == "" || session.lastSeen.Before(oldestTime) {
				oldestID = sid
				oldestTime = session.lastSeen
			}
		}
		if oldestID != "" {
			delete(t.sessions, oldestID)
		}
	}
	t.sessions[id] = &httpSession{
		id:              id,
		protocolVersion: protocolVersion,
		createdAt:       now,
		lastSeen:        now,
	}
	return id, nil
}

func (t *httpTransport) lookupSession(id string) (*httpSession, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	session, ok := t.sessions[id]
	if !ok {
		return nil, false
	}
	session.lastSeen = time.Now()
	return session, true
}

func (t *httpTransport) deleteSession(id string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.sessions[id]; !ok {
		return false
	}
	delete(t.sessions, id)
	return true
}

func writeHTTPErrorJSON(w http.ResponseWriter, status, code int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(rpcResponse{
		JSONRPC: "2.0",
		Error:   &rpcError{Code: code, Message: message},
	})
}
