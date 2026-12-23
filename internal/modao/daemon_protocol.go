package modao

// --- Daemon RPC Request/Response Types ---

type DaemonBoardsRequest struct {
	ShareURL   string   `json:"shareUrl"`
	Page       string   `json:"page,omitempty"`
	ExpandPath []string `json:"expandPath,omitempty"`
	ExpandID   string   `json:"expandId,omitempty"`
	Filter     string   `json:"filter,omitempty"`
	NoCache    bool     `json:"noCache,omitempty"`
	AllPages   bool     `json:"allPages,omitempty"`
	Offline    bool     `json:"offline,omitempty"`
	Browser    bool     `json:"browser,omitempty"`
}

type DaemonBoardsResponse struct {
	Total       int               `json:"total"`
	Filter      string            `json:"filter"`
	Page        string            `json:"page"`
	ExpandPath  []string          `json:"expandPath"`
	ExpandID    string            `json:"expandId"`
	Boards      []Board           `json:"boards"`
	Pages       []KiwiPageSummary `json:"pages,omitempty"`
	WarmTabHit  bool              `json:"warmTabHit"`
	CacheHit    bool              `json:"cacheHit"`
	ZeroBrowser bool              `json:"zeroBrowser,omitempty"`
	Revision    *DocumentRevision `json:"revision,omitempty"`
	DurationMS  int64             `json:"durationMs"`
}

type DaemonCaptureRequest struct {
	Manifest       Manifest `json:"manifest"`
	OutRoot        string   `json:"outRoot,omitempty"`
	PackDir        string   `json:"packDir,omitempty"`
	Resume         bool     `json:"resume,omitempty"`
	SkipScreens    bool     `json:"skipScreens,omitempty"`
	Viewport       string   `json:"viewport,omitempty"`
	TimeoutSeconds int      `json:"timeoutSeconds,omitempty"`
	NoCache        bool     `json:"noCache,omitempty"`
	ExpandSection  bool     `json:"expandSection,omitempty"`
	Language       string   `json:"language,omitempty"`
	Browser        bool     `json:"browser,omitempty"`
}

type DaemonCaptureResponse struct {
	Summary     PackSummary       `json:"summary"`
	WarmTabHit  bool              `json:"warmTabHit"`
	CacheHit    bool              `json:"cacheHit"`
	ZeroBrowser bool              `json:"zeroBrowser,omitempty"`
	Revision    *DocumentRevision `json:"revision,omitempty"`
	DurationMS  int64             `json:"durationMs"`
	Error       string            `json:"error,omitempty"`
}

type DaemonInspectRequest struct {
	ShareURL       string   `json:"shareUrl"`
	Page           string   `json:"page,omitempty"`
	BoardID        string   `json:"boardId"`
	Name           string   `json:"name,omitempty"`
	ExpandPath     []string `json:"expandPath,omitempty"`
	ExpandID       string   `json:"expandId,omitempty"`
	OutDir         string   `json:"outDir,omitempty"`
	TimeoutSeconds int      `json:"timeoutSeconds,omitempty"`
	NoCache        bool     `json:"noCache,omitempty"`
	WithCode       bool     `json:"withCode,omitempty"`
	Language       string   `json:"language,omitempty"`
	Offline        bool     `json:"offline,omitempty"`
	Browser        bool     `json:"browser,omitempty"`
}

type DaemonInspectResponse struct {
	BoardID     string            `json:"boardId"`
	Name        string            `json:"name"`
	Page        string            `json:"page,omitempty"`
	ExpandPath  []string          `json:"expandPath,omitempty"`
	OutDir      string            `json:"outDir,omitempty"`
	Spec        *DesignSpec       `json:"spec,omitempty"`
	JSXBytes    int               `json:"jsxBytes"`
	CSSBytes    int               `json:"cssBytes"`
	WarmTabHit  bool              `json:"warmTabHit"`
	CacheHit    bool              `json:"cacheHit"`
	ZeroBrowser bool              `json:"zeroBrowser,omitempty"`
	Revision    *DocumentRevision `json:"revision,omitempty"`
	DurationMS  int64             `json:"durationMs"`
	Error       string            `json:"error,omitempty"`
}

type DaemonSliceRequest struct {
	ShareURL string       `json:"shareUrl"`
	Options  SliceOptions `json:"options"`
	Browser  bool         `json:"browser,omitempty"`
	Offline  bool         `json:"offline,omitempty"`
	NoCache  bool         `json:"noCache,omitempty"`
}

type DaemonSliceResponse struct {
	Result      SliceResult `json:"result"`
	WarmTabHit  bool        `json:"warmTabHit"`
	CacheHit    bool        `json:"cacheHit,omitempty"`
	ZeroBrowser bool        `json:"zeroBrowser,omitempty"`
	DurationMS  int64       `json:"durationMs"`
	Error       string      `json:"error,omitempty"`
}

type DaemonHealthResponse struct {
	KiwiDSLVersion   int                   `json:"kiwiDslVersion,omitempty"`
	GoRenderer       string                `json:"goRenderer,omitempty"`
	GoGPU            *GoGPUInfo            `json:"goGPU,omitempty"`
	OK               bool                  `json:"ok"`
	Service          string                `json:"service"`
	PID              int                   `json:"pid"`
	ToolVersion      string                `json:"toolVersion"`
	UptimeSeconds    int64                 `json:"uptimeSeconds"`
	IdleRemainingSec int64                 `json:"idleRemainingSeconds"`
	MaxTabs          int                   `json:"maxTabs"`
	OpenTabs         []map[string]any      `json:"openTabs"`
	NativeRenderer   *NativeRendererStatus `json:"nativeRenderer,omitempty"`
	Requests         int64                 `json:"requests"`
	WarmTabHits      int64                 `json:"warmTabHits"`
	CacheHits        int64                 `json:"cacheHits"`
	Errors           int64                 `json:"errors"`
}
