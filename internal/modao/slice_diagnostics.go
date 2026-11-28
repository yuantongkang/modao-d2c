package modao

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/report"
)

func (a *Automation) recordSliceDownloadEvents(ctx context.Context, dir string) func() error {
	if dir == "" {
		return func() error { return nil }
	}
	_ = a.Editor.Call(ctx, "Runtime.enable", nil, nil)
	_ = a.Editor.Call(ctx, "Network.enable", nil, nil)
	stop, done := make(chan struct{}), make(chan struct{})
	events := make([]map[string]any, 0)
	subscription := a.Browser.Events()
	editorEvents := a.Editor.Events()
	start := time.Now()
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-stop:
				return
			case event, ok := <-editorEvents:
				if !ok {
					editorEvents = nil
					continue
				}
				if len(events) >= 500 {
					continue
				}
				var payload struct {
					RequestID string `json:"requestId"`
					ErrorText string `json:"errorText"`
					Response  struct {
						URL    string `json:"url"`
						Status int    `json:"status"`
					} `json:"response"`
					ExceptionDetails struct {
						Text      string `json:"text"`
						Exception struct {
							ClassName string `json:"className"`
						} `json:"exception"`
					} `json:"exceptionDetails"`
				}
				if json.Unmarshal(event.Params, &payload) != nil {
					continue
				}
				switch event.Method {
				case "Network.loadingFailed":
					events = append(events, map[string]any{"method": event.Method, "requestId": payload.RequestID, "error": sanitizeProbeText(payload.ErrorText)})
				case "Network.responseReceived":
					if payload.Response.Status >= 400 {
						events = append(events, map[string]any{"method": event.Method, "requestId": payload.RequestID, "url": redactURL(payload.Response.URL), "status": payload.Response.Status})
					}
				case "Runtime.exceptionThrown":
					events = append(events, map[string]any{
						"atMs":           time.Since(start).Milliseconds(),
						"method":         event.Method,
						"exceptionClass": payload.ExceptionDetails.Exception.ClassName,
						"text":           sanitizeProbeText(payload.ExceptionDetails.Text),
					})
				}
			case event, ok := <-subscription:
				if !ok {
					return
				}
				if event.Method != "Browser.downloadWillBegin" && event.Method != "Browser.downloadProgress" {
					continue
				}
				if len(events) >= 500 {
					continue
				}
				var payload struct {
					GUID          string  `json:"guid"`
					State         string  `json:"state"`
					ReceivedBytes float64 `json:"receivedBytes"`
					TotalBytes    float64 `json:"totalBytes"`
				}
				if json.Unmarshal(event.Params, &payload) == nil {
					events = append(events, map[string]any{
						"atMs": time.Since(start).Milliseconds(), "method": event.Method,
						"guid": payload.GUID, "state": payload.State,
						"receivedBytes": payload.ReceivedBytes, "totalBytes": payload.TotalBytes,
					})
				}
			}
		}
	}()
	return func() error {
		close(stop)
		<-done
		return report.WriteJSON(filepath.Join(dir, "download-events.json"), events)
	}
}

func (a *Automation) saveSliceDiagnostic(ctx context.Context, dir, stage string, button Point) error {
	if dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := a.Editor.Evaluate(ctx, `(() => {
	  const rect = node => {
	    const r = node.getBoundingClientRect();
	    return {x:r.x,y:r.y,width:r.width,height:r.height};
	  };
	  const visible = node => node.getBoundingClientRect().width > 0 && node.getBoundingClientRect().height > 0;
	  const safeText = node => (node.innerText || node.textContent || '').trim().slice(0,160).replace(/https?:\/\/\S+/g,'<url>');
	  const panel = [...document.querySelectorAll('.right-panel-wrapper,.right-panel')].find(visible);
	  return {
	    selected:[...document.querySelectorAll('.object-row__selected')].map(n=>n.id),
	    viewport:{width:innerWidth,height:innerHeight,dpr:devicePixelRatio},
	    panel:panel?{rect:rect(panel),controls:[...panel.querySelectorAll('button,[role="button"],input,select,[class*="button"],[class*="select"]')]
	      .filter(visible).map(n=>({tag:n.tagName,classes:n.className,text:safeText(n),rect:rect(n),disabled:!!n.disabled,
	        value:n.tagName==='INPUT'&&/^\d+(\.\d+)?x?$/i.test(n.value)?n.value:undefined}))}:null,
	    dialogs:[...document.querySelectorAll('[role="dialog"],[role="alert"],.el-message,.ant-message')].filter(visible).map(n=>({text:safeText(n),rect:rect(n)}))
	  };
	})()`)
	if err != nil {
		return err
	}
	var state any
	if err := json.Unmarshal(raw, &state); err != nil {
		return err
	}
	if err := report.WriteJSON(filepath.Join(dir, stage+".json"), map[string]any{"stage": stage, "button": button, "editor": state}); err != nil {
		return err
	}
	png, err := a.Page.Screenshot(ctx, false)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, stage+".png"), png, 0o600)
}
