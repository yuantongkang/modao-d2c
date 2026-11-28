package cdp

import "sync"

// Events is an idempotent live subscription, not a replay log. Unused streams
// must not accumulate the other stream's traffic. Once subscribed, overflow is
// fatal rather than losing Network evidence or leaving a Fetch request paused.
type eventStream struct {
	mu          sync.Mutex
	ch          chan Event
	active      bool
	closed      bool
	retainFetch bool
}

func newEventStream(capacity int, retainFetch bool) *eventStream {
	return &eventStream{ch: make(chan Event, capacity), retainFetch: retainFetch}
}

func (s *eventStream) events() <-chan Event {
	s.mu.Lock()
	s.active = true
	s.mu.Unlock()
	return s.ch
}

func (s *eventStream) push(event Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	// Fetch may be enabled immediately before the consumer subscribes.
	critical := s.retainFetch && (event.Method == "Fetch.requestPaused" || event.Method == "Fetch.authRequired")
	if !s.active && !critical {
		return nil
	}
	select {
	case s.ch <- event:
		return nil
	default:
		return ErrEventOverflow
	}
}

func (s *eventStream) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		close(s.ch)
	}
}
