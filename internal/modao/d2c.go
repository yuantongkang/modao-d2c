package modao

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/yuantongkang/modao-d2c/internal/version"
)

// Binding is the minimum evidence required before a dsl2code payload may be
// written as a capture. A response from another target, request, board, or
// capture epoch must never be reused.
type Binding struct {
	TargetID     string `json:"targetId"`
	RequestID    string `json:"requestId"`
	BoardID      string `json:"boardId"`
	CaptureEpoch string `json:"captureEpoch"`
}

func (b Binding) Validate() error {
	for name, value := range map[string]string{
		"targetId": b.TargetID, "requestId": b.RequestID,
		"boardId": b.BoardID, "captureEpoch": b.CaptureEpoch,
	} {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("D2C 绑定缺少 %s", name)
		}
	}
	if !targetIDPattern.MatchString(b.BoardID) {
		return fmt.Errorf("D2C boardId 必须形如 1026:1150：%s", b.BoardID)
	}
	return nil
}

type D2CPackage struct {
	JSX          string  `json:"-"`
	CSS          string  `json:"-"`
	Source       string  `json:"source"`
	TaskID       string  `json:"taskId"`
	Binding      Binding `json:"binding"`
	JSXBytes     int     `json:"jsxBytes"`
	CSSBytes     int     `json:"cssBytes"`
	JSXHash      string  `json:"jsxSha256"`
	CSSHash      string  `json:"cssSha256"`
	CombinedHash string  `json:"sha256"`
}

type D2CResponseEvidence struct {
	Binding        Binding
	HTTPStatus     int
	Body           []byte
	URL            string
	InferredWidth  int
	InferredHeight int
	RawDSL         []byte
}

func BindD2CResponse(evidence D2CResponseEvidence, expected Binding) (D2CPackage, error) {
	if err := expected.Validate(); err != nil {
		return D2CPackage{}, err
	}
	if err := evidence.Binding.Validate(); err != nil {
		return D2CPackage{}, err
	}
	if evidence.Binding != expected {
		return D2CPackage{}, fmt.Errorf(
			"D2C 响应绑定不匹配：target %q/%q request %q/%q board %q/%q epoch %q/%q",
			evidence.Binding.TargetID, expected.TargetID,
			evidence.Binding.RequestID, expected.RequestID,
			evidence.Binding.BoardID, expected.BoardID,
			evidence.Binding.CaptureEpoch, expected.CaptureEpoch,
		)
	}
	if evidence.HTTPStatus != 200 {
		return D2CPackage{}, fmt.Errorf("dsl2code HTTP 状态必须是 200，实际是 %d", evidence.HTTPStatus)
	}
	var root map[string]any
	if err := json.Unmarshal(evidence.Body, &root); err != nil {
		return D2CPackage{}, fmt.Errorf("dsl2code 响应不是合法 JSON：%w", err)
	}
	if responseBinding, ok := bindingFromPayload(root); ok {
		if responseBinding != expected {
			return D2CPackage{}, fmt.Errorf("dsl2code 响应内嵌绑定与请求不一致")
		}
	}
	if code, ok := numberValue(root["code"]); ok && code != 0 {
		return D2CPackage{}, fmt.Errorf("dsl2code 业务 code 非零：%v", root["code"])
	}
	data, ok := objectValue(root["data"])
	if !ok {
		return D2CPackage{}, fmt.Errorf("dsl2code 响应缺少 data")
	}
	codeObject, ok := objectValue(data["code"])
	if !ok {
		return D2CPackage{}, fmt.Errorf("dsl2code 响应缺少 data.code")
	}
	pages := append(objectSlice(codeObject["pages"]), objectSlice(codeObject["extraPages"])...)
	jsx, css := pickTargetSources(pages, expected.BoardID)
	if strings.TrimSpace(jsx) == "" {
		return D2CPackage{}, fmt.Errorf("dsl2code 响应没有目标画板 JSX")
	}
	if strings.TrimSpace(css) == "" {
		return D2CPackage{}, fmt.Errorf("dsl2code 响应没有目标画板 CSS")
	}
	if strings.Contains(css, `className="frame-`) {
		return D2CPackage{}, fmt.Errorf("dsl2code CSS 页签实际返回了 JSX，拒绝写入")
	}
	jsx = strings.ReplaceAll(jsx, "\r\n", "\n")
	css = strings.ReplaceAll(css, "\r\n", "\n")
	if !strings.HasSuffix(jsx, "\n") {
		jsx += "\n"
	}
	if !strings.HasSuffix(css, "\n") {
		css += "\n"
	}
	taskID, _ := stringValue(data["taskId"])
	pkg := D2CPackage{
		JSX: jsx, CSS: css, Source: "dsl2code-response", TaskID: taskID, Binding: expected,
		JSXBytes: len(jsx), CSSBytes: len(css),
		JSXHash: SHA256Bytes([]byte(jsx)), CSSHash: SHA256Bytes([]byte(css)),
		CombinedHash: SHA256Bytes([]byte(jsx), []byte(css)),
	}
	return pkg, nil
}

func bindingFromPayload(root map[string]any) (Binding, bool) {
	sources := []map[string]any{root}
	if data, ok := objectValue(root["data"]); ok {
		sources = append(sources, data)
	}
	for _, source := range sources {
		binding := Binding{
			TargetID:     fieldString(source, "targetId", "targetID", "target_id"),
			RequestID:    fieldString(source, "requestId", "requestID", "request_id"),
			BoardID:      fieldString(source, "boardId", "boardID", "board_id"),
			CaptureEpoch: fieldString(source, "captureEpoch", "capture_epoch"),
		}
		if binding != (Binding{}) {
			return binding, true
		}
	}
	return Binding{}, false
}

func pickTargetSources(pages []map[string]any, boardID string) (string, string) {
	identityPattern := regexp.MustCompile(`(^|[^0-9])` + strings.ReplaceAll(regexp.QuoteMeta(boardID), ":", "[:_]") + `([^0-9]|$)`)
	matchesBoard := func(page map[string]any) bool {
		hasIdentity := false
		for _, key := range []string{"guid", "id", "frameId", "frame_id", "nodeId", "node_id"} {
			if value := fieldString(page, key); value != "" {
				hasIdentity = true
				if value != boardID {
					return false
				}
			}
		}
		if hasIdentity {
			return true
		}
		identity := strings.ToLower(strings.Join([]string{
			fieldString(page, "name"),
			fieldString(page, "fileName", "file_name"),
			fieldString(page, "path"),
		}, " "))
		return identityPattern.MatchString(identity)
	}
	sourceName := func(page map[string]any) string {
		return fieldString(page, "path", "fileName", "file_name", "name")
	}
	conflictsWithBoard := func(page map[string]any) bool {
		for _, key := range []string{"guid", "id", "frameId", "frame_id", "nodeId", "node_id"} {
			if value := fieldString(page, key); value != "" && value != boardID {
				return true
			}
		}
		return false
	}

	var jsxPages, directCSSPages []map[string]any
	for _, page := range pages {
		if !matchesBoard(page) {
			continue
		}
		switch strings.ToLower(path.Ext(sourceName(page))) {
		case ".tsx", ".jsx":
			jsxPages = append(jsxPages, page)
		case ".css":
			directCSSPages = append(directCSSPages, page)
		}
	}
	if len(jsxPages) != 1 {
		return "", ""
	}
	jsxPage := jsxPages[0]
	jsx, _ := stringValue(jsxPage["code"])
	cssPages := directCSSPages
	if len(cssPages) == 0 {
		wantedBase := strings.TrimSuffix(path.Base(sourceName(jsxPage)), path.Ext(sourceName(jsxPage)))
		for _, page := range pages {
			name := sourceName(page)
			if !strings.EqualFold(path.Ext(name), ".css") || conflictsWithBoard(page) {
				continue
			}
			if strings.TrimSuffix(path.Base(name), path.Ext(name)) == wantedBase {
				cssPages = append(cssPages, page)
			}
		}
	}
	if len(cssPages) != 1 {
		return jsx, ""
	}
	css, _ := stringValue(cssPages[0]["code"])
	return jsx, css
}

func objectValue(value any) (map[string]any, bool) {
	object, ok := value.(map[string]any)
	return object, ok
}

func objectSlice(value any) []map[string]any {
	values, ok := value.([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(values))
	for _, value := range values {
		if object, ok := objectValue(value); ok {
			out = append(out, object)
		}
	}
	return out
}

func numberValue(value any) (float64, bool) {
	number, ok := value.(float64)
	return number, ok
}

func stringValue(value any) (string, bool) {
	text, ok := value.(string)
	return text, ok
}

func fieldString(object map[string]any, names ...string) string {
	for _, name := range names {
		if value, ok := stringValue(object[name]); ok {
			return value
		}
	}
	return ""
}

// kiwiDSLVersion identifies the conversion rules used for zero-browser D2C.
// Legacy exports did not record a version and could borrow a different face's weight.
const kiwiDSLVersion = 1
const kiwiDSLTargetID = "zero-browser"

type CaptureMeta struct {
	SchemaVersion  int    `json:"schemaVersion"`
	KiwiDSLVersion int    `json:"kiwiDslVersion,omitempty"`
	ToolVersion    string `json:"toolVersion"`
	MetricVersion  int    `json:"metricVersion"`
	Name           string `json:"name"`
	ID             string `json:"id"`
	CapturedAt     string `json:"capturedAt"`
	JSXLines       int    `json:"jsxLines"`
	CSSLines       int    `json:"cssLines"`
	ExportSource   string `json:"exportSource"`
	SHA256         string `json:"sha256"`
	TargetID       string `json:"targetId"`
	RequestID      string `json:"requestId"`
	BoardID        string `json:"boardId"`
	CaptureEpoch   string `json:"captureEpoch"`
	TaskID         string `json:"taskId,omitempty"`
}

func NewCaptureMeta(target Target, pkg D2CPackage, capturedAt string) CaptureMeta {
	meta := CaptureMeta{
		SchemaVersion: version.SchemaVersion,
		ToolVersion:   version.Version,
		MetricVersion: version.MetricVersion,
		Name:          target.Name,
		ID:            target.ID,
		CapturedAt:    capturedAt,
		JSXLines:      countLines(pkg.JSX),
		CSSLines:      countLines(pkg.CSS),
		ExportSource:  pkg.Source,
		SHA256:        pkg.CombinedHash,
		TargetID:      pkg.Binding.TargetID,
		RequestID:     pkg.Binding.RequestID,
		BoardID:       pkg.Binding.BoardID,
		CaptureEpoch:  pkg.Binding.CaptureEpoch,
		TaskID:        pkg.TaskID,
	}
	if meta.TargetID == kiwiDSLTargetID {
		meta.KiwiDSLVersion = kiwiDSLVersion
	}
	return meta
}

func countLines(value string) int {
	if value == "" {
		return 0
	}
	return strings.Count(value, "\n")
}

type PackResult struct {
	SchemaVersion int    `json:"schemaVersion"`
	ToolVersion   string `json:"toolVersion"`
	MetricVersion int    `json:"metricVersion"`
	Name          string `json:"name"`
	ID            string `json:"id"`
	Size          string `json:"size"`
	Out           string `json:"out,omitempty"`
	Raw           string `json:"raw,omitempty"`
	SHA256        string `json:"sha256,omitempty"`
	OK            bool   `json:"ok"`
	Skipped       bool   `json:"skipped,omitempty"`
	Error         string `json:"error,omitempty"`
	Duration      int64  `json:"durationMs,omitempty"`
}

type PackSummary struct {
	SchemaVersion int               `json:"schemaVersion"`
	ToolVersion   string            `json:"toolVersion"`
	MetricVersion int               `json:"metricVersion"`
	Manifest      string            `json:"manifest"`
	PackDir       string            `json:"packDir"`
	StartedAt     string            `json:"startedAt"`
	CompletedAt   string            `json:"completedAt,omitempty"`
	Status        string            `json:"status"`
	Mode          string            `json:"mode"`
	DurationMS    int64             `json:"durationMs"`
	Targets       []Target          `json:"targets"`
	Scan          ScanSummary       `json:"scan"`
	Screenshots   ScreenshotSummary `json:"screenshots"`
	Error         string            `json:"error,omitempty"`
	PreviousRun   any               `json:"previousRun,omitempty"`
}

type ScanSummary struct {
	Workers []ScanWorker `json:"workers"`
}

type ScanWorker struct {
	Targets []Target       `json:"targets"`
	Command string         `json:"command"`
	Output  string         `json:"output"`
	Result  *ProcessResult `json:"result"`
}

type ScreenshotSummary struct {
	Command string         `json:"command"`
	Output  string         `json:"output,omitempty"`
	Result  *ProcessResult `json:"result"`
}

type ProcessResult struct {
	Status     int    `json:"status"`
	Signal     any    `json:"signal"`
	DurationMS int64  `json:"durationMs"`
	Skipped    bool   `json:"skipped,omitempty"`
	Reason     string `json:"reason,omitempty"`
}
