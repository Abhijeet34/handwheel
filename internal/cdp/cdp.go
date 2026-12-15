// Package cdp speaks the Chrome DevTools Protocol over a browser's private pipe.
package cdp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
)

// Conn is one browser connection: NUL-separated JSON over the browser's private
// pipe, every page multiplexed on it by session id. No debugging port exists,
// so no other process and no web page can reach the browser's controls.
type Conn struct {
	w       io.Writer
	wmu     sync.Mutex
	mu      sync.Mutex
	id      int64
	pending map[int64]chan message
	onEvent func(session, method string, params json.RawMessage)
	events  *queue[message]
	behind  atomic.Int64 // bytes of events not yet handled
	Done    chan struct{}
}

type message struct {
	ID      int64           `json:"id,omitempty"`
	Session string          `json:"sessionId,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
	flush   chan struct{}   // not from the browser: a mark that the events before it are handled
}

// Error is the browser refusing a command.
type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Message }

// ErrGone is every answer once the browser has exited.
var ErrGone = errors.New("the browser exited")

// New speaks over a pipe. onEvent is called for one event at a time, in order.
func New(r io.Reader, w io.Writer, onEvent func(string, string, json.RawMessage)) *Conn {
	c := &Conn{w: w, pending: map[int64]chan message{}, onEvent: onEvent, Done: make(chan struct{})}
	// Events run in order on their own goroutine: a handler that sends a command
	// would otherwise wait for a reply only the reading loop can deliver.
	c.events = newQueue(func(m message) {
		if m.flush != nil {
			close(m.flush)
			return
		}
		c.onEvent(m.Session, m.Method, m.Params)
		c.behind.Add(-int64(len(m.Params)))
	})
	go c.read(r)
	return c
}

func (c *Conn) read(r io.Reader) {
	br := bufio.NewReaderSize(r, 1<<20)
	events := c.events
	for {
		raw, err := br.ReadBytes(0)
		if err != nil {
			break
		}
		var m message
		if json.Unmarshal(raw[:len(raw)-1], &m) != nil {
			continue
		}
		if m.Method != "" {
			// A page can write to its console faster than anyone can read it.
			if m.Method == "Runtime.consoleAPICalled" && c.behind.Load() > 64<<20 {
				continue
			}
			c.behind.Add(int64(len(m.Params)))
			events.put(m)
			continue
		}
		c.mu.Lock()
		ch := c.pending[m.ID]
		delete(c.pending, m.ID)
		c.mu.Unlock()
		if ch != nil {
			ch <- m
		}
	}
	events.close()
	close(c.Done)
}

// Call sends one command and decodes its result into out, which may be nil.
// Flush returns once every event the browser sent before now has been handled. A
// reply comes after the events sent before it, so one round trip carries them in.
func (c *Conn) Flush(ctx context.Context) error {
	if err := c.Call(ctx, "", "Browser.getVersion", nil, nil); err != nil {
		return err
	}
	done := make(chan struct{})
	c.events.put(message{flush: done})
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-c.Done:
		return ErrGone
	}
}

func (c *Conn) Call(ctx context.Context, session, method string, params, out any) error {
	if err := ctx.Err(); err != nil {
		return err // a command already stopped, perhaps by a person, must not act once more
	}
	return c.Send(session, method, params)(ctx, out)
}

// Send writes one command now and returns the wait for its reply, so several can
// be in order on the pipe before the first is answered.
func (c *Conn) Send(session, method string, params any) func(ctx context.Context, out any) error {
	ch := make(chan message, 1)
	c.mu.Lock()
	c.id++
	id := c.id
	c.pending[id] = ch
	c.mu.Unlock()
	if params == nil {
		params = struct{}{}
	}
	raw, err := json.Marshal(map[string]any{"id": id, "method": method, "params": params, "sessionId": session})
	if session == "" {
		raw, err = json.Marshal(map[string]any{"id": id, "method": method, "params": params})
	}
	if err == nil {
		c.wmu.Lock()
		_, err = c.w.Write(append(raw, 0))
		c.wmu.Unlock()
	}
	forget := func() { c.mu.Lock(); delete(c.pending, id); c.mu.Unlock() }
	return func(ctx context.Context, out any) error {
		if err != nil {
			forget()
			return ErrGone
		}
		select {
		case m := <-ch:
			if m.Error != nil {
				return fmt.Errorf("%s: %w", method, m.Error)
			}
			if out != nil {
				return json.Unmarshal(m.Result, out)
			}
			return nil
		case <-c.Done:
			forget()
			return ErrGone
		case <-ctx.Done():
			forget()
			return ctx.Err()
		}
	}
}

// queue runs f over items in order without ever blocking the producer.
type queue[T any] struct {
	mu     sync.Mutex
	cond   *sync.Cond
	items  []T
	closed bool
}

func newQueue[T any](f func(T)) *queue[T] {
	q := &queue[T]{}
	q.cond = sync.NewCond(&q.mu)
	go func() {
		for {
			q.mu.Lock()
			for len(q.items) == 0 && !q.closed {
				q.cond.Wait()
			}
			if len(q.items) == 0 {
				q.mu.Unlock()
				return
			}
			batch := q.items
			q.items = nil
			q.mu.Unlock()
			for _, it := range batch {
				f(it)
			}
		}
	}()
	return q
}

func (q *queue[T]) put(v T) {
	q.mu.Lock()
	q.items = append(q.items, v)
	q.mu.Unlock()
	q.cond.Signal()
}

func (q *queue[T]) close() { q.mu.Lock(); q.closed = true; q.mu.Unlock(); q.cond.Signal() }
