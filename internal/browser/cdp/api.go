package cdp

import (
	"context"
	"encoding/json"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/session"
)

type Event struct {
	Method    string          `json:"method"`
	SessionID string          `json:"sessionId,omitempty"`
	Params    json.RawMessage `json:"params"`
}

type LaunchOptions struct {
	ChromePath        string
	UserDataDir       string
	Headless          bool
	Port              int
	Viewport          *Viewport
	WindowSize        *WindowSize
	Locale            string
	Timezone          string
	Extensions        []string
	DownloadDir       string
	DisableExtensions bool
	ExtraArgs         []string
	Session           *session.Document
	AllowedOrigins    []string
	AutoInject        bool
	// TolerateTargetFailures keeps the browser alive when a secondary target
	// (tab, iframe or worker) fails to initialize. Interactive viewers need it:
	// a short-lived target must never close the user's window.
	TolerateTargetFailures bool
}

type Viewport struct {
	Width             int     `json:"width"`
	Height            int     `json:"height"`
	DeviceScaleFactor float64 `json:"deviceScaleFactor,omitempty"`
	Mobile            bool    `json:"mobile,omitempty"`
}

type WindowSize struct {
	Width  int `json:"width"`
	Height int `json:"height"`
}

type TargetInfo struct {
	ID    string `json:"id"`
	Type  string `json:"type"`
	URL   string `json:"url"`
	Title string `json:"title"`
}

func (t *TargetInfo) UnmarshalJSON(raw []byte) error {
	type plain TargetInfo
	var wire struct {
		plain
		TargetID string `json:"targetId"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return err
	}
	*t = TargetInfo(wire.plain)
	if wire.TargetID != "" {
		t.ID = wire.TargetID
	}
	return nil
}

type Cookie struct {
	Name     string  `json:"name"`
	Value    string  `json:"value"`
	Domain   string  `json:"domain"`
	Path     string  `json:"path"`
	Expires  float64 `json:"expires,omitempty"`
	HTTPOnly bool    `json:"httpOnly,omitempty"`
	Secure   bool    `json:"secure,omitempty"`
	SameSite string  `json:"sameSite,omitempty"`
}

type Browser interface {
	Endpoint() string
	Call(context.Context, string, any, any) error
	NewPage(context.Context) (Page, error)
	Pages(context.Context) ([]TargetInfo, error)
	Events() <-chan Event
	Close() error
}

// FailureReporter exposes asynchronous initialization or event overflow errors
// on Browser and Page implementations.
// Events is a live, idempotent subscription; it does not replay earlier traffic.
// Once subscribed, queue overflow terminates the connection and all operations.
type FailureReporter interface {
	Err() error
}

// Attacher is an optional extension for callers that need to bind a
// cross-site iframe or worker target revealed by raw Target events.
type Attacher interface {
	Attach(context.Context, string) (Page, error)
}

type FreshAttacher interface {
	AttachFresh(context.Context, string) (Page, error)
}

// SessionCaller is an optional extension for advanced CDP flows such as a
// Modao editor iframe. Callers can type-assert a Page to this interface.
type SessionCaller interface {
	CallSession(context.Context, string, string, any, any) error
	Sessions() []TargetInfo
}

type ExtensionInfo struct {
	Path    string `json:"path"`
	Name    string `json:"name"`
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
	ID      string `json:"id,omitempty"`
}

type ExtensionInspector interface {
	Extensions() []ExtensionInfo
}

type TargetLister interface {
	Targets() []TargetInfo
}

type FrameAttacher interface {
	AttachFrame(context.Context, string) (Page, error)
}

type Page interface {
	ID() string
	URL() string
	Call(context.Context, string, any, any) error
	Events() <-chan Event
	Navigate(context.Context, string) error
	Evaluate(context.Context, string) (json.RawMessage, error)
	Screenshot(context.Context, bool) ([]byte, error)
	SetViewport(context.Context, Viewport) error
	InjectSession(context.Context, *session.Document) error
	WaitFor(context.Context, string, time.Duration) error
	Close(context.Context) error
}

type LaunchFunc func(context.Context, LaunchOptions) (Browser, error)

var Launch LaunchFunc = func(context.Context, LaunchOptions) (Browser, error) {
	return nil, &UnavailableError{}
}

type UnavailableError struct{}

func (*UnavailableError) Error() string {
	return "browser/cdp 尚未实现"
}
