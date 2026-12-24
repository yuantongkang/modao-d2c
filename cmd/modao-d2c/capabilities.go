package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/cli"
	"github.com/yuantongkang/modao-d2c/internal/modao"
)

func runCapabilities(_ context.Context, app *cli.App, args []string) error {
	set := cli.NewFlagSet("modao-d2c capabilities", app.Stderr)
	if err := set.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if err := cli.RejectArgs(set); err != nil {
		return err
	}
	return cli.WriteJSON(app.Stdout, modao.Capabilities())
}

func runTokens(ctx context.Context, app *cli.App, args []string) error {
	set := cli.NewFlagSet("modao-d2c tokens", app.Stderr)
	input := set.String("input", "", "本地 design-spec.json / dsl.json / Figma REST JSON 路径、'-'（stdin）或 Figma 链接")
	if err := set.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	src := strings.TrimSpace(*input)
	if src == "" && set.NArg() == 1 {
		src = strings.TrimSpace(set.Arg(0))
	} else if err := cli.RejectArgs(set); err != nil {
		return err
	}
	if src == "" {
		return cli.Exit(2, "需要指定 --input <file.json | - | figma-url>")
	}
	data, err := readCodegenInputBytes(ctx, app, src)
	if err != nil {
		return err
	}
	tokens, err := modao.ExtractDesignTokens(data)
	if err != nil {
		return err
	}
	return cli.WriteJSON(app.Stdout, tokens)
}

// runServe starts a loopback HTTP conversion API aligned with 外部设计工具's
// /api/v1/capabilities, /api/v1/inspect, and /api/v1/convert endpoints.
func runServe(ctx context.Context, app *cli.App, args []string) error {
	set := cli.NewFlagSet("modao-d2c serve", app.Stderr)
	port := set.Int("port", 8787, "本机回环监听端口（默认 8787）")
	bind := set.String("bind", "", "可选监听地址，默认 127.0.0.1:<port>")
	if err := set.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if err := cli.RejectArgs(set); err != nil {
		return err
	}
	addr := strings.TrimSpace(*bind)
	if addr == "" {
		addr = fmt.Sprintf("127.0.0.1:%d", *port)
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("监听 %s 失败：%w", addr, err)
	}
	defer listener.Close()
	fmt.Fprintf(app.Stderr, "Listening on http://%s/api/v1\n", listener.Addr())

	srv := &http.Server{
		Handler:           newConvertHTTPHandler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       time.Minute,
		MaxHeaderBytes:    32 << 10,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	stop := context.AfterFunc(ctx, func() { _ = srv.Close() })
	defer stop()
	err = srv.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func newConvertHTTPHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		writeJSON := func(status int, body any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(body)
		}
		switch req.URL.Path {
		case "/api/v1/capabilities":
			if req.Method != http.MethodGet {
				writeJSON(http.StatusMethodNotAllowed, map[string]any{"error": "Use GET"})
				return
			}
			writeJSON(http.StatusOK, modao.Capabilities())
			return
		case "/api/v1/inspect", "/api/v1/convert":
			if req.Method != http.MethodPost {
				writeJSON(http.StatusMethodNotAllowed, map[string]any{"error": "Use POST"})
				return
			}
			ct := strings.TrimSpace(strings.Split(req.Header.Get("Content-Type"), ";")[0])
			if ct != "application/json" {
				writeJSON(http.StatusUnsupportedMediaType, map[string]any{"error": "Send application/json"})
				return
			}
			raw, err := io.ReadAll(io.LimitReader(req.Body, modao.MaxHTTPConvertBytes+1))
			if err != nil {
				writeJSON(http.StatusBadRequest, map[string]any{"error": "Failed to read request body"})
				return
			}
			if len(raw) > modao.MaxHTTPConvertBytes {
				writeJSON(http.StatusRequestEntityTooLarge, map[string]any{"error": "Maximum 2 MiB"})
				return
			}
			var payload struct {
				Nodes             json.RawMessage `json:"nodes"`
				Target            string          `json:"target,omitempty"`
				Responsive        bool            `json:"responsive,omitempty"`
				TailwindV4        *bool           `json:"useTailwind4,omitempty"`
				TailwindPrefix    string          `json:"customTailwindPrefix,omitempty"`
				TailwindSpacing   string          `json:"tailwindSpacing,omitempty"`
				RoundValues       bool            `json:"roundTailwindValues,omitempty"`
				RoundColors       bool            `json:"roundTailwindColors,omitempty"`
				EmbedVectors      bool            `json:"embedVectors,omitempty"`
				ShowLayerNames    bool            `json:"showLayerNames,omitempty"`
				UseColorVariables bool            `json:"useColorVariables,omitempty"`
			}
			if err := json.Unmarshal(raw, &payload); err != nil || len(payload.Nodes) == 0 {
				writeJSON(http.StatusBadRequest, map[string]any{"error": "Supply nodes and a supported target", "targets": modao.CodegenTargets})
				return
			}
			if req.URL.Path == "/api/v1/inspect" {
				res, err := modao.InspectDesignInput(payload.Nodes)
				if err != nil {
					writeJSON(http.StatusBadRequest, map[string]any{"error": err.Error()})
					return
				}
				writeJSON(http.StatusOK, res)
				return
			}
			if payload.Target != "" {
				if _, err := modao.NormalizeCodegenTarget(payload.Target); err != nil {
					writeJSON(http.StatusBadRequest, map[string]any{"error": err.Error(), "targets": modao.CodegenTargets})
					return
				}
			}
			res, err := modao.ConvertDesign(req.Context(), payload.Nodes, modao.CodegenOptions{
				Target:              payload.Target,
				Responsive:          payload.Responsive,
				TailwindV4:          payload.TailwindV4,
				TailwindPrefix:      payload.TailwindPrefix,
				TailwindSpacing:     payload.TailwindSpacing,
				RoundTailwindValues: payload.RoundValues,
				RoundTailwindColors: payload.RoundColors,
				EmbedVectors:        payload.EmbedVectors,
				ShowLayerNames:      payload.ShowLayerNames,
				UseColorVariables:   payload.UseColorVariables,
			})
			if err != nil {
				writeJSON(http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(http.StatusOK, res)
			return
		default:
			writeJSON(http.StatusNotFound, map[string]any{"error": "Unknown route"})
		}
	})
}
