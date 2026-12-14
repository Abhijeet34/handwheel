package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

// cdp is one browser connection: NUL-separated JSON over the browser's private
// pipe, every page multiplexed on it by session id. No debugging port exists,
// so no other process and no web page can reach the browser's controls.
type cdp struct {
	w       io.Writer
	wmu     sync.Mutex
	mu      sync.Mutex
	id      int64
	pending map[int64]chan cdpMsg
	onEvent func(session, method string, params json.RawMessage)
	done    chan struct{}
}

type cdpMsg struct {
	ID      int64           `json:"id,omitempty"`
	Session string          `json:"sessionId,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *cdpError       `json:"error,omitempty"`
}

type cdpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *cdpError) Error() string { return e.Message }

var errBrowserGone = errors.New("the browser exited")

func newCDP(r io.Reader, w io.Writer, onEvent func(string, string, json.RawMessage)) *cdp {
	c := &cdp{w: w, pending: map[int64]chan cdpMsg{}, onEvent: onEvent, done: make(chan struct{})}
	go c.read(r)
	return c
}

func (c *cdp) read(r io.Reader) {
	br := bufio.NewReaderSize(r, 1<<20)
	// Events run in order on their own goroutine: a handler that sends a command
	// would otherwise wait for a reply only this loop can deliver.
	events := newQueue(func(m cdpMsg) { c.onEvent(m.Session, m.Method, m.Params) })
	for {
		raw, err := br.ReadBytes(0)
		if err != nil {
			break
		}
		var m cdpMsg
		if json.Unmarshal(raw[:len(raw)-1], &m) != nil {
			continue
		}
		if m.Method != "" {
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
	close(c.done)
}

// call sends one command and decodes its result into out, which may be nil.
func (c *cdp) call(ctx context.Context, session, method string, params, out any) error {
	if err := ctx.Err(); err != nil {
		return err // a command already stopped, perhaps by a person, must not act once more
	}
	return c.send(session, method, params)(ctx, out)
}

// send writes one command now and returns the wait for its reply, so several can
// be in order on the pipe before the first is answered.
func (c *cdp) send(session, method string, params any) func(ctx context.Context, out any) error {
	ch := make(chan cdpMsg, 1)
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
			return errBrowserGone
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
		case <-c.done:
			forget()
			return errBrowserGone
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
