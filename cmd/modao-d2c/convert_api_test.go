package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testFigmaNodeJSON = `{
  "id": "1:1",
  "type": "FRAME",
  "name": "Status",
  "layoutMode": "HORIZONTAL",
  "itemSpacing": 8,
  "counterAxisAlignItems": "CENTER",
  "absoluteBoundingBox": { "x": 0, "y": 0, "width": 112, "height": 32 },
  "children": [
    {
      "id": "1:2",
      "type": "ELLIPSE",
      "name": "Dot",
      "absoluteBoundingBox": { "x": 0, "y": 10, "width": 12, "height": 12 },
      "fills": [{ "type": "SOLID", "color": { "r": 0, "g": 0.6, "b": 0.4, "a": 1 } }]
    },
    {
      "id": "1:3",
      "type": "TEXT",
      "name": "Label",
      "absoluteBoundingBox": { "x": 20, "y": 6, "width": 84, "height": 20 },
      "characters": "Available",
      "style": { "fontFamily": "Inter", "fontSize": 16, "fontWeight": 500 },
      "fills": [{ "type": "SOLID", "color": { "r": 0.1, "g": 0.1, "b": 0.1, "a": 1 } }]
    }
  ]
}`

func TestCLICapabilitiesTokensAndMultiTargetCodegen(t *testing.T) {
	app := newApp()
	var stdout, stderr bytes.Buffer
	app.Stdout, app.Stderr = &stdout, &stderr

	if code := app.Run([]string{"capabilities"}); code != 0 {
		t.Fatalf("capabilities failed: %d %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"react-tailwind"`) || !strings.Contains(stdout.String(), `"vue-tailwind"`) || !strings.Contains(stdout.String(), `"swiftui"`) {
		t.Fatalf("unexpected capabilities output: %s", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	app.Stdin = strings.NewReader(testFigmaNodeJSON)
	if code := app.Run([]string{"tokens", "--input", "-"}); code != 0 {
		t.Fatalf("tokens stdin failed: %d %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"colors"`) || !strings.Contains(stdout.String(), `"spacing"`) {
		t.Fatalf("unexpected tokens output: %s", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	app.Stdin = strings.NewReader(testFigmaNodeJSON)
	if code := app.Run([]string{"codegen", "--input", "-", "--target", "react-tailwind", "--json"}); code != 0 {
		t.Fatalf("codegen --json failed: %d %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `gap-2`) || !strings.Contains(stdout.String(), `"palette"`) {
		t.Fatalf("unexpected codegen --json output: %s", stdout.String())
	}

	// ZIP starter export
	dir := t.TempDir()
	inPath := filepath.Join(dir, "sample.json")
	if err := os.WriteFile(inPath, []byte(testFigmaNodeJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	zipPath := filepath.Join(dir, "starter.zip")
	stdout.Reset()
	stderr.Reset()
	if code := app.Run([]string{"codegen", "--input", inPath, "--project", "vite", "--zip", "--out", zipPath}); code != 0 {
		t.Fatalf("codegen --project --zip failed: %d %s", code, stderr.String())
	}
	if info, err := os.Stat(zipPath); err != nil || info.Size() == 0 {
		t.Fatalf("expected non-empty zip at %s: %v", zipPath, err)
	}
}

func TestConvertHTTPAPI(t *testing.T) {
	handler := newConvertHTTPHandler()

	// GET /api/v1/capabilities
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/capabilities", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"compose"`) {
		t.Fatalf("capabilities HTTP failed: %d %s", rec.Code, rec.Body.String())
	}

	// POST /api/v1/inspect
	body := `{"nodes":` + testFigmaNodeJSON + `}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/inspect", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"layers"`) {
		t.Fatalf("inspect HTTP failed: %d %s", rec.Code, rec.Body.String())
	}

	// POST /api/v1/convert
	convBody := `{"nodes":` + testFigmaNodeJSON + `,"target":"swiftui"}`
	req = httptest.NewRequest(http.MethodPost, "/api/v1/convert", strings.NewReader(convBody))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `HStack`) {
		t.Fatalf("convert HTTP failed: %d %s", rec.Code, rec.Body.String())
	}

	// Error status checks: 415, 405, 404, 400
	req = httptest.NewRequest(http.MethodPost, "/api/v1/convert", strings.NewReader(convBody))
	req.Header.Set("Content-Type", "text/plain")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/convert", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/unknown", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rec.Code)
	}
}

func TestMCPCodegenAndTokensTools(t *testing.T) {
	r := &mcpRuntime{}
	caps, err := r.handleCapabilities(t.Context(), map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	rawCaps, _ := json.Marshal(caps)
	if !strings.Contains(string(rawCaps), `"flutter"`) {
		t.Fatalf("unexpected caps: %s", rawCaps)
	}

	var nodeObj map[string]any
	if err := json.Unmarshal([]byte(testFigmaNodeJSON), &nodeObj); err != nil {
		t.Fatal(err)
	}
	toks, err := r.handleTokens(t.Context(), map[string]any{"nodes": nodeObj})
	if err != nil {
		t.Fatal(err)
	}
	rawToks, _ := json.Marshal(toks)
	if !strings.Contains(string(rawToks), `"#009966"`) {
		t.Fatalf("unexpected tokens: %s", rawToks)
	}

	res, err := r.handleCodegen(t.Context(), map[string]any{"nodes": nodeObj, "target": "flutter"})
	if err != nil {
		t.Fatal(err)
	}
	rawRes, _ := json.Marshal(res)
	if !strings.Contains(string(rawRes), `"Container(`) {
		t.Fatalf("unexpected codegen result: %s", rawRes)
	}
}
