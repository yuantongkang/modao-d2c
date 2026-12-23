package modao

import (
	"bytes"
	"context"
	"errors"
	"sync"
)

func jsonInt(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case int64:
		return int(x)
	default:
		return 0
	}
}

type cappedBuffer struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	limit int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.buf.Len() < c.limit {
		rem := c.limit - c.buf.Len()
		if len(p) > rem {
			_, _ = c.buf.Write(p[:rem])
		} else {
			_, _ = c.buf.Write(p)
		}
	}
	return len(p), nil
}

func (c *cappedBuffer) String() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

// isNativeRenderFallbackErr reports whether a native GPU render error is a host/capability
// issue where falling back to Chrome makes sense.
func isNativeRenderFallbackErr(err error) bool {
	return err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, ErrGoSlice)
}
