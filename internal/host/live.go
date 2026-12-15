package host

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"time"
)

// serveFrames streams the active tab while somebody looks, and only then.
func (h *host) serveFrames(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	s := h.sessions[r.URL.Query().Get("session")]
	h.mu.Unlock()
	if s == nil {
		http.Error(w, "no such session", http.StatusNotFound)
		return
	}
	ch := make(chan []byte, 1)
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
	s.watch[ch] = true
	s.mu.Unlock()
	done := make(chan struct{})
	go s.cast(done)
	stream(w, r, nil, ch, 15*time.Second, []byte(": still here\n\n"))
	close(done)
	s.mu.Lock()
	delete(s.watch, ch)
	s.mu.Unlock()
}

// cast keeps the screencast on whichever tab is active until done.
func (s *session) cast(done chan struct{}) {
	var on *tab
	stop := func() {
		s.mu.Lock()
		last := len(s.watch) == 0
		s.mu.Unlock()
		if on != nil && last {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			on.call(ctx, "Page.stopScreencast", nil, nil) //nolint:errcheck // the tab may be gone, which also stops it
		}
	}
	for {
		s.mu.Lock()
		t := s.active
		s.mu.Unlock()
		if t != on {
			if on != nil {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				on.call(ctx, "Page.stopScreencast", nil, nil) //nolint:errcheck // same
				cancel()
			}
			if on = t; t != nil {
				s.page() //nolint:errcheck // for its effect: the tab must be in view to be drawn
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				if err := t.call(ctx, "Page.startScreencast", map[string]any{"format": "jpeg", "quality": 70, "maxWidth": 1600, "maxHeight": 1600}, nil); err != nil {
					on = nil
				}
				cancel()
			}
		}
		select {
		case <-done:
			time.Sleep(50 * time.Millisecond) // a reload of the console rejoins before the cast stops
			stop()
			return
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func (s *session) frame(t *tab, raw json.RawMessage) {
	var p struct {
		Data      string
		SessionID int
		Metadata  struct{ DeviceWidth, DeviceHeight float64 }
	}
	if json.Unmarshal(raw, &p) != nil {
		return
	}
	s.mu.Lock()
	if s.active == t {
		// The live picture is also the session's still while someone watches it.
		if pic, err := base64.StdEncoding.DecodeString(p.Data); err == nil && time.Since(s.thumbAt) > 2*time.Second {
			s.thumb, s.thumbAt = pic, time.Now()
		}
		msg := sse("frame", map[string]any{"jpg": p.Data, "w": p.Metadata.DeviceWidth, "h": p.Metadata.DeviceHeight})
		for ch := range s.watch {
			select {
			case <-ch: // a slow viewer misses the older picture, never the last one
			default:
			}
			ch <- msg // there is room: nobody else sends, and s.mu is held
		}
	}
	s.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		t.call(ctx, "Page.screencastFrameAck", map[string]any{"sessionId": p.SessionID}, nil) //nolint:errcheck // the cast may have stopped
	}()
}

// serveThumb is a small still of a session's page, for the list of sessions: what each
// one shows is seen, not read. One picture a session every two seconds at most.
func (h *host) serveThumb(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	s := h.sessions[r.URL.Query().Get("session")]
	h.mu.Unlock()
	if s == nil {
		http.Error(w, "no such session", http.StatusNotFound)
		return
	}
	s.mu.Lock()
	t, pic, fresh := s.active, s.thumb, time.Since(s.thumbAt) < 2*time.Second || len(s.watch) > 0
	s.mu.Unlock()
	if t != nil && !fresh {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		var shot struct{ Data []byte }
		release, err := t.hold(ctx)
		// No clip and no scale: either makes the browser resize the page for the shot,
		// which the page would see and the live picture would carry. The console scales it.
		if err == nil {
			err = t.call(ctx, "Page.captureScreenshot", map[string]any{"format": "jpeg", "quality": 40, "optimizeForSpeed": true}, &shot)
			release()
		}
		cancel()
		if err == nil {
			pic = shot.Data
			s.mu.Lock()
			s.thumb, s.thumbAt = pic, time.Now()
			s.mu.Unlock()
		}
	}
	if pic == nil {
		w.WriteHeader(http.StatusNoContent) // a stuck or empty page has no picture yet
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(pic) //nolint:errcheck // a console that left needs no picture
}
