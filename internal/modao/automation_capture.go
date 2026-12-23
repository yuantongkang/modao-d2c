package modao

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/browser/cdp"
)

type D2CCapture struct {
	spec           *DesignSpec
	Package        D2CPackage
	Binding        Binding
	RequestID      string
	HTTPStatus     int
	URL            string
	ResponseBody   []byte
	RawDSL         []byte
	InferredWidth  int
	InferredHeight int
}

func (a *Automation) CaptureD2C(ctx context.Context, target Target, timeout time.Duration) (D2CCapture, error) {
	if timeout <= 0 {
		timeout = time.Duration(a.Config.Capture.TimeoutSeconds) * time.Second
	}
	if err := a.prepareTarget(ctx, target); err != nil {
		return D2CCapture{}, err
	}
	if err := enableD2CNetwork(ctx, a.Editor); err != nil {
		return D2CCapture{}, err
	}
	epoch := randomID()
	expected := Binding{
		TargetID: a.Editor.ID(), BoardID: target.ID, CaptureEpoch: epoch,
	}
	evidenceCh := make(chan D2CResponseEvidence, 1)
	errCh := make(chan error, 1)
	captureCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	diagnostics := &d2cWatchDiagnostics{}
	diagnostics.started = make(chan struct{})
	go a.watchD2C(captureCtx, a.Editor, target.ID, epoch, evidenceCh, errCh, diagnostics)
	select {
	case <-diagnostics.started:
	case <-ctx.Done():
		return D2CCapture{}, ctx.Err()
	}

	if err := a.selectTreeRow(ctx, target.ID, target.Name); err != nil {
		return D2CCapture{}, err
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return D2CCapture{}, ctx.Err()
		case <-timer.C:
			return D2CCapture{}, fmt.Errorf(
				"%w：%s 内没有收到绑定画板 %s 的成功 dsl2code 响应（%s；%s）",
				ErrEvidenceInsufficient, timeout, target.ID, diagnostics.Summary(),
				a.treeSelectionDiagnostic(ctx),
			)
		case watchErr := <-errCh:
			return D2CCapture{}, watchErr
		case evidence := <-evidenceCh:
			expected.RequestID = evidence.Binding.RequestID
			if expected.RequestID == "" {
				return D2CCapture{}, fmt.Errorf("%w：dsl2code 响应没有 requestId", ErrEvidenceInsufficient)
			}
			capture := D2CCapture{
				Binding: expected, RequestID: expected.RequestID,
				HTTPStatus: evidence.HTTPStatus, URL: evidence.URL, ResponseBody: evidence.Body,
				RawDSL:        evidence.RawDSL,
				InferredWidth: evidence.InferredWidth, InferredHeight: evidence.InferredHeight,
			}
			pkg, bindErr := BindD2CResponse(evidence, expected)
			if bindErr != nil {
				return capture, fmt.Errorf(
					"%w（requestId=%s boardId=%s %s）", bindErr, expected.RequestID, target.ID,
					responseSourceSummary(evidence.Body),
				)
			}
			capture.Package = pkg
			if capture.InferredWidth <= 0 || capture.InferredHeight <= 0 {
				cssW, cssH := extractCSSRootSize(pkg.CSS, target.ID)
				if capture.InferredWidth <= 0 && cssW > 0 {
					capture.InferredWidth = cssW
				}
				if capture.InferredHeight <= 0 && cssH > 0 {
					capture.InferredHeight = cssH
				}
			}
			return capture, nil
		}
	}
}

type d2cRequestState struct {
	requestID      string
	sessionID      string
	epoch          string
	boardID        string
	status         int
	url            string
	bound          bool
	inferredWidth  int
	inferredHeight int
	rawDSL         []byte
}

func (a *Automation) watchD2C(
	ctx context.Context,
	page cdp.Page,
	boardID, epoch string,
	evidenceCh chan<- D2CResponseEvidence,
	errCh chan<- error,
	diagnostics *d2cWatchDiagnostics,
) {
	requests := map[string]*d2cRequestState{}
	startedAt := float64(time.Now().UnixNano()) / 1e9
	events := page.Events()
	if diagnostics != nil && diagnostics.started != nil {
		close(diagnostics.started)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case event, ok := <-events:
			if !ok {
				select {
				case errCh <- fmt.Errorf("%w：CDP 网络事件流已关闭", ErrEvidenceInsufficient):
				case <-ctx.Done():
				}
				return
			}
			switch event.Method {
			case "Network.requestWillBeSent":
				diagnostics.Observe(event.Method)
				var payload struct {
					RequestID string  `json:"requestId"`
					WallTime  float64 `json:"wallTime"`
					Request   struct {
						URL      string `json:"url"`
						PostData string `json:"postData"`
					} `json:"request"`
				}
				if json.Unmarshal(event.Params, &payload) != nil || payload.RequestID == "" {
					continue
				}
				parsed, err := url.Parse(payload.Request.URL)
				if err != nil || parsed.Scheme != "https" ||
					(parsed.Hostname() != "ps.modao.cc" && parsed.Hostname() != "modao.cc") ||
					parsed.Path != "/api/pix/d2c/dsl2code" {
					continue
				}
				fresh := payload.WallTime >= startedAt
				if !fresh {
					diagnostics.ObserveDSLRequest(
						event.SessionID, payload.RequestID, false, false, "stale", 0,
						"encoding=unknown keys=[] nodeIds=[] ids=[]",
					)
					continue
				}
				postData := payload.Request.PostData
				source := "event"
				if strings.TrimSpace(postData) == "" {
					var fetched struct {
						PostData string `json:"postData"`
					}
					fetchCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
					fetchErr := page.Call(fetchCtx, "Network.getRequestPostData", map[string]any{
						"requestId": payload.RequestID,
					}, &fetched)
					cancel()
					if fetchErr == nil {
						postData = fetched.PostData
						source = "command"
					} else {
						source = "command-error"
					}
				}
				insp := InspectDSLPayload([]byte(postData), boardID)
				if insp.IsSection {
					diagnostics.ObserveDSLRequest(
						event.SessionID, payload.RequestID, fresh, false, source, len(postData),
						summarizeD2CRequestShape([]byte(postData)),
					)
					select {
					case errCh <- &SectionNodesError{BoardID: boardID, Children: insp.SectionChildren}:
					case <-ctx.Done():
					}
					return
				}
				bound := insp.Bound
				inferredW, inferredH := insp.InferredWidth, insp.InferredHeight
				diagnostics.ObserveDSLRequest(
					event.SessionID, payload.RequestID, fresh, bound, source, len(postData),
					summarizeD2CRequestShape([]byte(postData)),
				)
				requests[payload.RequestID] = &d2cRequestState{
					requestID: payload.RequestID, sessionID: event.SessionID,
					epoch: epoch, boardID: boardID, url: payload.Request.URL, bound: bound,
					inferredWidth: inferredW, inferredHeight: inferredH,
					rawDSL: insp.FileJSON,
				}
			case "Network.responseReceived":
				diagnostics.Observe(event.Method)
				var payload struct {
					RequestID string `json:"requestId"`
					Response  struct {
						Status int    `json:"status"`
						URL    string `json:"url"`
					} `json:"response"`
				}
				if json.Unmarshal(event.Params, &payload) != nil {
					continue
				}
				if state := requests[payload.RequestID]; state != nil && state.sessionID == event.SessionID {
					state.status = payload.Response.Status
					state.url = payload.Response.URL
					diagnostics.ObserveDSLResponse(event.SessionID, payload.RequestID, payload.Response.Status)
				}
			case "Network.loadingFinished":
				diagnostics.Observe(event.Method)
				var payload struct {
					RequestID string `json:"requestId"`
				}
				if json.Unmarshal(event.Params, &payload) != nil {
					continue
				}
				state := requests[payload.RequestID]
				if state == nil || state.sessionID != event.SessionID {
					continue
				}
				if !state.bound {
					postData, source, bound := fetchD2CRequestPostData(ctx, page, state.requestID, state.boardID)
					insp := InspectDSLPayload([]byte(postData), state.boardID)
					diagnostics.ObserveLateBinding(
						event.SessionID, state.requestID, bound, source, len(postData),
						summarizeD2CRequestShape([]byte(postData)),
					)
					if insp.IsSection {
						select {
						case errCh <- &SectionNodesError{BoardID: state.boardID, Children: insp.SectionChildren}:
						case <-ctx.Done():
						}
						return
					}
					if !bound {
						continue
					}
					state.bound = true
					state.inferredWidth, state.inferredHeight = insp.InferredWidth, insp.InferredHeight
					state.rawDSL = insp.FileJSON
				}
				var bodyResult struct {
					Body          string `json:"body"`
					Base64Encoded bool   `json:"base64Encoded"`
				}
				if err := page.Call(ctx, "Network.getResponseBody", map[string]any{"requestId": state.requestID}, &bodyResult); err != nil {
					continue
				}
				body := []byte(bodyResult.Body)
				if bodyResult.Base64Encoded {
					decoded, err := base64.StdEncoding.DecodeString(bodyResult.Body)
					if err != nil {
						continue
					}
					body = decoded
				}
				select {
				case evidenceCh <- D2CResponseEvidence{
					Binding: Binding{
						TargetID: page.ID(), RequestID: state.requestID,
						BoardID: state.boardID, CaptureEpoch: state.epoch,
					},
					HTTPStatus: state.status, Body: body, URL: state.url,
					InferredWidth: state.inferredWidth, InferredHeight: state.inferredHeight,
					RawDSL: state.rawDSL,
				}:
				case <-ctx.Done():
				}
				return
			case "Network.loadingFailed":
				diagnostics.Observe(event.Method)
				var payload struct {
					RequestID string `json:"requestId"`
					ErrorText string `json:"errorText"`
				}
				if json.Unmarshal(event.Params, &payload) != nil {
					continue
				}
				state := requests[payload.RequestID]
				if state == nil || state.sessionID != event.SessionID {
					continue
				}
				if !state.bound {
					postData, source, bound := fetchD2CRequestPostData(ctx, page, state.requestID, state.boardID)
					diagnostics.ObserveLateBinding(
						event.SessionID, state.requestID, bound, source, len(postData),
						summarizeD2CRequestShape([]byte(postData)),
					)
					if !bound {
						continue
					}
					state.bound = true
				}
				diagnostics.ObserveDSLFailure(event.SessionID, payload.RequestID, payload.ErrorText)
				select {
				case errCh <- fmt.Errorf("dsl2code 请求失败：%s", sanitizeProbeText(payload.ErrorText)):
				case <-ctx.Done():
				}
				return
			}
		}
	}
}

func fetchD2CRequestPostData(ctx context.Context, page cdp.Page, requestID, boardID string) (string, string, bool) {
	source := "command"
	var postData string
	for attempt := 0; attempt < 5; attempt++ {
		fetchCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		var fetched struct {
			PostData string `json:"postData"`
		}
		err := page.Call(fetchCtx, "Network.getRequestPostData", map[string]any{
			"requestId": requestID,
		}, &fetched)
		cancel()
		if err == nil {
			postData = fetched.PostData
			if strings.TrimSpace(postData) != "" && requestNamesBoard([]byte(postData), boardID) {
				return postData, source, true
			}
		} else {
			source = "command-error"
		}
		if attempt < 4 {
			select {
			case <-ctx.Done():
				return postData, source, false
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	return postData, source, false
}

func responseSourceSummary(body []byte) string {
	var root map[string]any
	if json.Unmarshal(body, &root) != nil {
		return "响应不是 JSON"
	}
	data, _ := objectValue(root["data"])
	code, _ := objectValue(data["code"])
	pages := append(objectSlice(code["pages"]), objectSlice(code["extraPages"])...)
	identities := make([]string, 0, len(pages))
	for _, page := range pages {
		if len(identities) >= 8 {
			break
		}
		fields := []string{}
		for _, key := range []string{"id", "frameId", "nodeId", "name", "fileName", "path"} {
			if value, ok := stringValue(page[key]); ok && value != "" {
				if strings.Contains(value, "://") {
					value = redactURL(value)
				}
				fields = append(fields, key+"="+snippet(value, 100))
			}
		}
		if source, ok := stringValue(page["code"]); ok {
			fields = append(fields, fmt.Sprintf("codeBytes=%d", len(source)))
		}
		identities = append(identities, strings.Join(fields, ","))
	}
	return fmt.Sprintf("sourceFiles=%v", identities)
}
