package cdp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

var (
	ErrEventOverflow    = errors.New("CDP 事件队列溢出，连接已终止")
	errConnectionClosed = errors.New("Chrome CDP 连接已关闭")
)

type wireRequest struct {
	ID        int64  `json:"id"`
	Method    string `json:"method"`
	Params    any    `json:"params,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
}

type wireResponse struct {
	ID        int64           `json:"id"`
	SessionID string          `json:"sessionId,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *wireError      `json:"error,omitempty"`
}

type wireError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *wireError) Error() string {
	// Error data can echo expressions, storage values, or request bodies.
	return fmt.Sprintf("CDP %d: %s", e.Code, redactURLs(e.Message))
}

type connection struct {
	ws *websocket.Conn

	writeGate chan struct{}
	mu        sync.Mutex
	nextID    int64
	pending   map[int64]chan wireResponse
	events    chan Event
	done      chan struct{}
	readDone  chan struct{}
	once      sync.Once
	err       error
}

func dial(ctx context.Context, address string) (*connection, error) {
	dialer := websocket.Dialer{
		HandshakeTimeout: 10 * time.Second,
		ReadBufferSize:   64 * 1024, WriteBufferSize: 64 * 1024,
	}
	ws, response, err := dialer.DialContext(ctx, address, nil)
	if response != nil && response.Body != nil {
		response.Body.Close()
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("连接 Chrome CDP 失败")
	}
	ws.SetReadLimit(64 * 1024 * 1024)
	c := &connection{
		ws: ws, writeGate: make(chan struct{}, 1),
		pending: make(map[int64]chan wireResponse), events: make(chan Event, 4096),
		done: make(chan struct{}), readDone: make(chan struct{}),
	}
	go c.readLoop()
	return c, nil
}

func (c *connection) readLoop() {
	defer close(c.readDone)
	defer close(c.events)
	defer c.fail(errConnectionClosed)
	for {
		_, raw, err := c.ws.ReadMessage()
		if err != nil {
			return
		}
		var envelope struct {
			ID        int64           `json:"id"`
			Method    string          `json:"method"`
			SessionID string          `json:"sessionId,omitempty"`
			Params    json.RawMessage `json:"params,omitempty"`
			Result    json.RawMessage `json:"result,omitempty"`
			Error     *wireError      `json:"error,omitempty"`
		}
		if json.Unmarshal(raw, &envelope) != nil {
			c.fail(errors.New("Chrome CDP 消息格式无效"))
			return
		}
		if envelope.ID != 0 {
			c.mu.Lock()
			ch := c.pending[envelope.ID]
			delete(c.pending, envelope.ID)
			c.mu.Unlock()
			if ch != nil {
				ch <- wireResponse{ID: envelope.ID, SessionID: envelope.SessionID, Result: envelope.Result, Error: envelope.Error}
			}
			continue
		}
		if envelope.Method == "" {
			continue
		}
		event := Event{Method: envelope.Method, SessionID: envelope.SessionID, Params: envelope.Params}
		select {
		case <-c.done:
			return
		case c.events <- event:
		default:
			c.fail(ErrEventOverflow)
			return
		}
	}
}

func (c *connection) call(ctx context.Context, sessionID, method string, params, result any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	if c.err != nil {
		err := c.err
		c.mu.Unlock()
		return err
	}
	c.nextID++
	id := c.nextID
	ch := make(chan wireResponse, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	defer c.removePending(id)
	raw, err := json.Marshal(wireRequest{ID: id, Method: method, Params: params, SessionID: sessionID})
	if err != nil {
		return fmt.Errorf("CDP 命令参数无法编码：%s", method)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		return c.failure()
	case c.writeGate <- struct{}{}:
	}
	deadline := time.Now().Add(10 * time.Second)
	if end, ok := ctx.Deadline(); ok && end.Before(deadline) {
		deadline = end
	}
	_ = c.ws.SetWriteDeadline(deadline)
	var interruptMu sync.Mutex
	writing := true
	stop := context.AfterFunc(ctx, func() {
		interruptMu.Lock()
		defer interruptMu.Unlock()
		if writing {
			_ = c.ws.UnderlyingConn().SetWriteDeadline(time.Now())
		}
	})
	err = c.ws.WriteMessage(websocket.TextMessage, raw)
	interruptMu.Lock()
	writing = false
	interruptMu.Unlock()
	stop()
	<-c.writeGate
	if err != nil {
		c.fail(fmt.Errorf("发送 CDP 命令失败：%s", method))
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return c.failure()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		return c.failure()
	case response := <-ch:
		if response.Error != nil {
			return fmt.Errorf("%s: %w", method, response.Error)
		}
		if result != nil && len(response.Result) > 0 {
			if json.Unmarshal(response.Result, result) != nil {
				return fmt.Errorf("解析 CDP 响应失败：%s", method)
			}
		}
		return nil
	}
}

func (c *connection) removePending(id int64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

func (c *connection) failure() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *connection) fail(err error) {
	if err == nil {
		err = errConnectionClosed
	}
	c.once.Do(func() {
		c.mu.Lock()
		c.err = err
		clear(c.pending)
		close(c.done)
		c.mu.Unlock()
		_ = c.ws.Close()
	})
}

func (c *connection) close() { c.fail(errConnectionClosed) }
