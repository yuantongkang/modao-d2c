package modao

import (
	"fmt"
	"sync"
)

type d2cWatchDiagnostics struct {
	mu                 sync.Mutex
	started            chan struct{}
	events             map[string]int
	dslRequests        int
	freshRequests      int
	boundRequests      int
	boundRequestIDs    []string
	responses          []string
	failures           []string
	requestSessionIDs  []string
	responseSessionIDs []string
	lateBindings       []string
	requestShapes      []string
}

func (d *d2cWatchDiagnostics) Observe(method string) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.events == nil {
		d.events = map[string]int{}
	}
	d.events[method]++
}

func (d *d2cWatchDiagnostics) ObserveDSLRequest(
	sessionID, requestID string,
	fresh, bound bool,
	source string,
	postDataBytes int,
	shape string,
) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.dslRequests++
	if fresh {
		d.freshRequests++
	}
	if bound {
		d.boundRequests++
		d.boundRequestIDs = appendLimited(d.boundRequestIDs, requestID, 4)
	}
	d.requestSessionIDs = appendLimited(
		d.requestSessionIDs,
		fmt.Sprintf("%s:%s:%s:%d", sessionID, requestID, source, postDataBytes),
		4,
	)
	d.requestShapes = appendLimited(d.requestShapes, shape, 4)
}

func (d *d2cWatchDiagnostics) ObserveDSLResponse(sessionID, requestID string, status int) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.responses = appendLimited(d.responses, fmt.Sprintf("%s:%s:%d", sessionID, requestID, status), 4)
	d.responseSessionIDs = appendLimited(d.responseSessionIDs, sessionID, 4)
}

func (d *d2cWatchDiagnostics) ObserveDSLFailure(sessionID, requestID, errorText string) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.failures = appendLimited(d.failures, fmt.Sprintf("%s:%s:%s", sessionID, requestID, snippet(errorText, 120)), 4)
}

func (d *d2cWatchDiagnostics) ObserveLateBinding(
	sessionID, requestID string,
	bound bool,
	source string,
	postDataBytes int,
	shape string,
) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.lateBindings = appendLimited(
		d.lateBindings,
		fmt.Sprintf("%s:%s:%t:%s:%d:%s", sessionID, requestID, bound, source, postDataBytes, shape),
		4,
	)
}

func (d *d2cWatchDiagnostics) Summary() string {
	if d == nil {
		return "无诊断"
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return fmt.Sprintf(
		"events=%v dslRequests=%d fresh=%d boardBound=%d boundIDs=%v requests=%v requestShapes=%v responses=%v responseSessions=%v late=%v failures=%v",
		d.events, d.dslRequests, d.freshRequests, d.boundRequests, d.boundRequestIDs,
		d.requestSessionIDs, d.requestShapes, d.responses, d.responseSessionIDs, d.lateBindings, d.failures,
	)
}
