package modao

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/browser/cdp"
	"github.com/yuantongkang/modao-d2c/internal/session"
)

func multipartDSL(t *testing.T, body string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	if err := writer.SetBoundary("----WebKitFormBoundaryModaoTest"); err != nil {
		t.Fatal(err)
	}
	part, err := writer.CreateFormFile("file", "blob")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(part, body); err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteField("language", "react"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

type automationTestPage struct {
	mu             sync.Mutex
	events         chan cdp.Event
	subscribed     chan struct{}
	subscribeOnce  sync.Once
	postData       string
	postDataSeq    []string
	responseBody   string
	postDataCalls  int
	responseCalls  int
	networkBudget  int
	evaluate       func(context.Context, string) (json.RawMessage, error)
	evaluationCall int
}

func newAutomationTestPage() *automationTestPage {
	return &automationTestPage{
		events: make(chan cdp.Event, 16), subscribed: make(chan struct{}),
	}
}

func (p *automationTestPage) ID() string  { return "target-1" }
func (p *automationTestPage) URL() string { return "https://ps.modao.cc/app/design/test" }
func (p *automationTestPage) Events() <-chan cdp.Event {
	p.subscribeOnce.Do(func() { close(p.subscribed) })
	return p.events
}
func (p *automationTestPage) Call(_ context.Context, method string, params any, result any) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch method {
	case "Network.enable":
		if values, ok := params.(map[string]any); ok {
			p.networkBudget, _ = values["maxPostDataSize"].(int)
		}
		return nil
	case "Network.getRequestPostData":
		p.postDataCalls++
		postData := p.postData
		if len(p.postDataSeq) > 0 {
			index := p.postDataCalls - 1
			if index >= len(p.postDataSeq) {
				index = len(p.postDataSeq) - 1
			}
			postData = p.postDataSeq[index]
		}
		raw, _ := json.Marshal(map[string]any{"postData": postData})
		return json.Unmarshal(raw, result)
	case "Network.getResponseBody":
		p.responseCalls++
		raw, _ := json.Marshal(map[string]any{"body": p.responseBody, "base64Encoded": false})
		return json.Unmarshal(raw, result)
	default:
		return nil
	}
}

func TestD2CNetworkBudgetCoversOversizedMultipartDSL(t *testing.T) {
	page := newAutomationTestPage()
	if err := enableD2CNetwork(context.Background(), page); err != nil {
		t.Fatal(err)
	}
	request := multipartDSL(t, `{"padding":"`+strings.Repeat("a", 1400652)+`","pixTreeDslNodes":[{"guid":"1026:1150"}]}`)
	if len(request) <= 1<<20 || len(request) > page.networkBudget || page.networkBudget > 32<<20 {
		t.Fatalf("multipart evidence budget is not bounded and sufficient: bytes=%d budget=%d", len(request), page.networkBudget)
	}
	if !requestNamesBoard(request, "1026:1150") || requestNamesBoard(request, "1026:11500") {
		t.Fatal("large payload lost exact board binding")
	}
}
func (p *automationTestPage) Evaluate(ctx context.Context, expression string) (json.RawMessage, error) {
	p.evaluationCall++
	if p.evaluate == nil {
		return nil, errors.New("未配置表达式结果")
	}
	return p.evaluate(ctx, expression)
}
func (*automationTestPage) Navigate(context.Context, string) error { return nil }
func (*automationTestPage) Screenshot(context.Context, bool) ([]byte, error) {
	return nil, errors.New("测试未配置截图")
}
func (*automationTestPage) SetViewport(context.Context, cdp.Viewport) error { return nil }
func (*automationTestPage) InjectSession(context.Context, *session.Document) error {
	return nil
}
func (*automationTestPage) WaitFor(context.Context, string, time.Duration) error { return nil }
func (*automationTestPage) Close(context.Context) error                          { return nil }

func watchTestEvent(method, sessionID string, params any) cdp.Event {
	raw, _ := json.Marshal(params)
	return cdp.Event{Method: method, SessionID: sessionID, Params: raw}
}

func TestD2CWatcherFetchesRealPostDataAndKeepsEpochAndSessionBinding(t *testing.T) {
	page := newAutomationTestPage()
	page.postData = string(multipartDSL(t, `{"pixTreeDslNodes":[{"guid":"1026:1150"}]}`))
	page.responseBody = `{"code":0,"data":{"code":{"pages":[]}}}`
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	evidence := make(chan D2CResponseEvidence, 1)
	errors := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		(&Automation{}).watchD2C(ctx, page, "1026:1150", "epoch-1", evidence, errors, nil)
	}()
	<-page.subscribed
	request := func(id string, wallTime float64) cdp.Event {
		return watchTestEvent("Network.requestWillBeSent", "session-1", map[string]any{
			"requestId": id, "wallTime": wallTime,
			"request": map[string]any{"url": "https://ps.modao.cc/api/pix/d2c/dsl2code", "hasPostData": true},
		})
	}
	page.events <- request("old-request", 1)
	page.events <- request("new-request", float64(time.Now().UnixNano())/1e9+1)
	page.events <- watchTestEvent("Network.responseReceived", "other-session", map[string]any{
		"requestId": "new-request", "response": map[string]any{"status": 500},
	})
	page.events <- watchTestEvent("Network.responseReceived", "session-1", map[string]any{
		"requestId": "new-request", "response": map[string]any{
			"status": 200, "url": "https://ps.modao.cc/api/pix/d2c/dsl2code",
		},
	})
	page.events <- watchTestEvent("Network.loadingFinished", "session-1", map[string]any{"requestId": "new-request"})
	select {
	case result := <-evidence:
		if result.Binding.RequestID != "new-request" || result.Binding.BoardID != "1026:1150" ||
			result.Binding.CaptureEpoch != "epoch-1" || result.HTTPStatus != 200 {
			t.Fatalf("绑定证据错误：%+v", result)
		}
	case err := <-errors:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal("watcher 未在期限内返回")
	}
	<-finished
	if page.postDataCalls != 1 || page.responseCalls != 1 {
		t.Fatalf("旧 epoch 不应读取正文：post=%d response=%d", page.postDataCalls, page.responseCalls)
	}
}

func TestD2CWatcherRejectsClosedEvidenceStream(t *testing.T) {
	page := newAutomationTestPage()
	close(page.events)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	evidence := make(chan D2CResponseEvidence, 1)
	errs := make(chan error, 1)
	(&Automation{}).watchD2C(ctx, page, "1026:1150", "epoch", evidence, errs, nil)
	select {
	case err := <-errs:
		if !errors.Is(err, ErrEvidenceInsufficient) {
			t.Fatalf("事件流关闭必须报告证据不足：%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("事件流关闭没有报告错误")
	}
}

func TestD2CWatcherRevalidatesPartialPostDataAfterLoadingFinished(t *testing.T) {
	page := newAutomationTestPage()
	page.postDataSeq = []string{
		string(multipartDSL(t, `{"pixTreeDslNodes":[{"guid":"1:2"}]}`)),
		string(multipartDSL(t, `{"pixTreeDslNodes":[{"guid":"1026:1150"}]}`)),
	}
	page.responseBody = `{"code":0,"data":{"code":{"pages":[]}}}`
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	evidence := make(chan D2CResponseEvidence, 1)
	errors := make(chan error, 1)
	diagnostics := &d2cWatchDiagnostics{}
	diagnostics.started = make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		(&Automation{}).watchD2C(ctx, page, "1026:1150", "epoch-1", evidence, errors, diagnostics)
	}()
	<-page.subscribed
	page.events <- watchTestEvent("Network.requestWillBeSent", "session-1", map[string]any{
		"requestId": "late-request", "wallTime": float64(time.Now().UnixNano())/1e9 + 1,
		"request": map[string]any{
			"url": "https://ps.modao.cc/api/pix/d2c/dsl2code", "hasPostData": true,
		},
	})
	page.events <- watchTestEvent("Network.responseReceived", "session-1", map[string]any{
		"requestId": "late-request", "response": map[string]any{
			"status": 200, "url": "https://ps.modao.cc/api/pix/d2c/dsl2code",
		},
	})
	page.events <- watchTestEvent("Network.loadingFinished", "session-1", map[string]any{
		"requestId": "late-request",
	})
	select {
	case result := <-evidence:
		if result.Binding.RequestID != "late-request" || result.Binding.BoardID != "1026:1150" {
			t.Fatalf("延迟绑定证据错误：%+v", result)
		}
	case err := <-errors:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal("watcher 未在期限内返回")
	}
	<-finished
	if page.postDataCalls < 2 {
		t.Fatalf("partial request body was not re-fetched: calls=%d", page.postDataCalls)
	}
	if summary := diagnostics.Summary(); !strings.Contains(summary, "late=") || !strings.Contains(summary, "true") {
		t.Fatalf("late binding diagnostics missing: %s", summary)
	}
}

func TestReadinessStopsOnInvalidLoginWithoutClicking(t *testing.T) {
	page := newAutomationTestPage()
	page.evaluate = func(context.Context, string) (json.RawMessage, error) {
		payload, _ := json.Marshal(editorReadiness{LoginMarkers: []string{"扫码登录"}})
		return json.Marshal(string(payload))
	}
	_, err := waitEditorDocumentReady(context.Background(), page, time.Second)
	if err == nil || page.evaluationCall != 1 {
		t.Fatalf("登录失效必须立即停止：err=%v evaluations=%d", err, page.evaluationCall)
	}
}

func TestRowCountReturnsDecodedCount(t *testing.T) {
	page := newAutomationTestPage()
	page.evaluate = func(context.Context, string) (json.RawMessage, error) { return json.RawMessage("43"), nil }
	count, err := (&Automation{Editor: page}).rowCount(context.Background())
	if err != nil || count != 43 {
		t.Fatalf("图层数没有正确解码：count=%d err=%v", count, err)
	}
}

func TestEditorURLRejectsOtherIframesAndWorkers(t *testing.T) {
	for _, value := range []string{
		"https://evil.example/frame?next=ps.modao.cc",
		"https://ps.modao.cc.evil.example/app/design/test",
		"https://ps.modao.cc/app/shared-wkr-for-lock.js",
	} {
		if isEditorURL(value) {
			t.Fatalf("错误目标被当成编辑器：%s", value)
		}
	}
	if !isEditorURL("https://ps.modao.cc/app/design/test?code=hidden") {
		t.Fatal("真实编辑器 URL 被拒绝")
	}
}
