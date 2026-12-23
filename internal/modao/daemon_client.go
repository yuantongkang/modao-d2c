package modao

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/daemonrpc"
	"github.com/yuantongkang/modao-d2c/internal/securefs"
)

// --- Daemon HTTP Client ---

type DaemonClient struct {
	CurrentKiwiDSL bool
	GoRenderer     string
	BaseURL        string
	Token          string
	Client         *http.Client
}

// DiscoverDaemon checks the environment or runtime state, then probes health
// within 400ms. Returns nil if no live daemon is available.
func DiscoverDaemon(ctx context.Context, config Config) *DaemonClient {
	baseURL := strings.TrimSpace(os.Getenv("MODAO_DAEMON_URL"))
	if baseURL == "" {
		raw, err := os.ReadFile(DaemonStatePath(config))
		if err != nil {
			return nil
		}
		var state DaemonStateFile
		if json.Unmarshal(raw, &state) != nil || strings.TrimSpace(state.URL) == "" {
			return nil
		}
		baseURL = state.URL
	}
	baseURL = strings.TrimRight(baseURL, "/")
	token := strings.TrimSpace(os.Getenv("MODAO_DAEMON_TOKEN"))
	if token == "" {
		if raw, err := securefs.ReadPrivateFile(DaemonTokenPath(config), 4096); err == nil {
			token = strings.TrimSpace(string(raw))
		}
	}
	client := &DaemonClient{
		BaseURL: baseURL,
		Token:   token,
		Client:  &http.Client{Timeout: 10 * time.Minute},
	}
	pingCtx, cancel := context.WithTimeout(ctx, 400*time.Millisecond)
	defer cancel()
	health, err := client.Health(pingCtx)
	if err != nil {
		return nil
	}
	client.GoRenderer = health.GoRenderer
	client.CurrentKiwiDSL = health.KiwiDSLVersion == kiwiDSLVersion
	return client
}

func (c *DaemonClient) Health(ctx context.Context) (DaemonHealthResponse, error) {
	var resp DaemonHealthResponse
	err := c.transport().Call(ctx, daemonrpc.Health, nil, &resp)
	if err == nil && !resp.OK {
		return resp, fmt.Errorf("daemon health not ok")
	}
	return resp, err
}

func (c *DaemonClient) Boards(ctx context.Context, req DaemonBoardsRequest) (DaemonBoardsResponse, error) {
	var resp DaemonBoardsResponse
	err := c.transport().Call(ctx, daemonrpc.Boards, req, &resp)
	return resp, err
}

func (c *DaemonClient) Capture(ctx context.Context, req DaemonCaptureRequest) (DaemonCaptureResponse, error) {
	var resp DaemonCaptureResponse
	err := c.transport().Call(ctx, daemonrpc.Capture, req, &resp)
	return resp, err
}

func (c *DaemonClient) Inspect(ctx context.Context, req DaemonInspectRequest) (DaemonInspectResponse, error) {
	var resp DaemonInspectResponse
	err := c.transport().Call(ctx, daemonrpc.Inspect, req, &resp)
	return resp, err
}

func (c *DaemonClient) Slice(ctx context.Context, req DaemonSliceRequest) (DaemonSliceResponse, error) {
	var resp DaemonSliceResponse
	err := c.transport().Call(ctx, daemonrpc.Slice, req, &resp)
	return resp, err
}

func (c *DaemonClient) Shutdown(ctx context.Context) error {
	return c.transport().Call(ctx, daemonrpc.Shutdown, map[string]any{}, nil)
}

func (c *DaemonClient) transport() daemonrpc.Client {
	return daemonrpc.Client{BaseURL: c.BaseURL, Token: c.Token, Client: c.Client}
}
