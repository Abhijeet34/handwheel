package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Abhijeet34/handwheel/internal/api"
	"github.com/Abhijeet34/handwheel/internal/cdp"
	"github.com/Abhijeet34/handwheel/internal/egress"
	"github.com/Abhijeet34/handwheel/internal/signin"
)

// session is one agent's browser: its own cookies, its own egress, its own tabs,
// its own log. Nothing in it is visible to another session.
type session struct {
	secret   map[int]bool // which words of the last fill went into a password field; under mu
	clipped  [2]string    // what the agent copied, as text and as HTML; under mu
	h        *host
	id, name string
	pol      *egress.Policy
	op       chan struct{} // holds one token: one verb at a time

	mu                 sync.Mutex
	b                  *browser
	ctxID              string
	eg                 *egress.Proxy
	headed             bool
	tabs               []*tab
	active             *tab
	human              bool
	stop               context.CancelFunc // ends the verb in flight when a person takes the wheel
	ask                string
	back               chan struct{} // closed when the person hands it back
	making             bool          // a tab being made by `open`, not by a page
	turns              int           // times they have: a quick turn must not be missed
	busy               bool
	last               time.Time
	log                []logLine
	nLog               int
	files              []*download
	comments           []string  // what the person said about the page, for the next result
	script             []string  // the commands that worked, to repeat with run
	asked, took        time.Time // when the agent began to wait, and the person to drive
	pressed            *press    // the person's mouse button that is down, until it is let up
	askBy              time.Time // when the agent stops waiting; zero with no limit
	thumb              []byte    // the last small still of its page, for the console
	thumbAt            time.Time
	refused            map[string]bool // downloads not taken, by their id
	dir                string
	seen               map[string]string // blocked hosts already logged, and why
	dead               map[string]string // hosts the proxy could not reach, and why
	watch              map[chan []byte]bool
	ended              bool
	clean              chan struct{}   // closed once the pages are fit for the person to type in
	shown              *tab            // the tab its window displays
	ran                map[string]bool // origins the agent ran its own script in
	empty              bool            // it ran one in a page with no address, and no other was open
	fit                chan struct{}   // the clean channel of a take whose pages are proven safe to type in
	scrubbing          sync.Mutex
	nextRef            atomic.Int64 // one count for every tab, so a ref of one never names an element of another
	asks               atomic.Bool  // a page may put its questions to the person
	logMu              sync.Mutex   // lines go out in the order of their numbers
	uploading          atomic.Bool
	sent               int64        // bytes uploaded, which stay on disk until the session ends
	toldURL, toldTitle string       // what the last result named
	moving             signin.State // storage on its way to another browser
}

type logLine struct {
	Session string `json:"session"`
	N       int    `json:"n"`
	T       int64  `json:"t"`
	Kind    string `json:"kind"`
	Text    string `json:"text"`
	OK      bool   `json:"ok"`
	MS      int64  `json:"ms"`
	Host    string `json:"host,omitempty"`
}

func (s *session) record(kind, text, host string, ok bool, ms int64) {
	s.logMu.Lock()
	defer s.logMu.Unlock()
	s.mu.Lock()
	s.nLog++
	l := logLine{s.id, s.nLog, time.Now().UnixMilli(), kind, api.Clip(text, 5000), ok, ms, host}
	s.log = append(s.log, l)
	if len(s.log) > 300 {
		s.log = s.log[1:]
	}
	s.mu.Unlock()
	s.h.publish("log", l)
}

func (s *session) changed() { s.h.publishState() }

// connect gives the session a context in the headless or the headed browser,
// carrying its cookies over when it moves between them.
func (s *session) connect(ctx context.Context, headed bool) error {
	s.mu.Lock()
	b, have := s.b, s.headed
	s.mu.Unlock()
	if b != nil && b.alive() && have == headed {
		return nil
	}
	var old signin.State
	if b != nil && b.alive() {
		var err error
		if old, _, err = s.carry(ctx); err != nil {
			return err
		}
	}
	nb, err := s.h.browser(ctx, headed)
	if err != nil {
		return &api.Fail{Code: api.ExitHost, Msg: err.Error()}
	}
	s.mu.Lock()
	if s.eg == nil {
		s.eg, err = egress.New(s.pol, s.onBlocked, func(hostport, why string) {
			s.mu.Lock()
			if len(s.dead) < 1000 {
				s.dead[hostport] = why
			}
			s.mu.Unlock()
		})
	}
	if err == nil && s.dir == "" {
		s.dir, err = os.MkdirTemp(runDir(), "files-")
	}
	s.mu.Unlock()
	if err != nil {
		return err
	}
	var c struct{ BrowserContextID string }
	if err := nb.Call(ctx, "", "Target.createBrowserContext", map[string]any{"proxyServer": s.eg.URL(), "proxyBypassList": "<-loopback>"}, &c); err != nil {
		return err
	}
	nb.mu.Lock()
	nb.byCtx[c.BrowserContextID] = s
	nb.mu.Unlock()
	// All of it or none: a session must not run with downloads going where the browser
	// likes, nor lose its sign-ins to a move that failed.
	ready := false
	defer func() {
		if !ready {
			s.forget(nb, c.BrowserContextID)
		}
	}()
	// A page that asks for a camera, a place or leave to notify waits for an answer nobody
	// sees the question of. In a window a person does; here it is told no at once.
	if !headed {
		if err := nb.Call(ctx, "", "Browser.grantPermissions", map[string]any{"permissions": granted(false), "browserContextId": c.BrowserContextID}, nil); err != nil {
			return err
		}
	}
	// Downloads land in the session's own directory under a name the page does not choose.
	if err := nb.Call(ctx, "", "Browser.setDownloadBehavior", map[string]any{
		"behavior": "allowAndName", "browserContextId": c.BrowserContextID, "downloadPath": s.dir, "eventsEnabled": true}, nil); err != nil {
		return err
	}
	if len(old.Cookies) > 0 {
		if err := nb.Call(ctx, "", "Storage.setCookies", map[string]any{"cookies": old.Cookies, "browserContextId": c.BrowserContextID}, nil); err != nil {
			return err
		}
	}
	s.disconnect() // the old browser's tabs, or those of one that died
	s.mu.Lock()
	s.b, s.ctxID, s.headed, s.moving = nb, c.BrowserContextID, headed, signin.State{Storage: old.Storage}
	s.mu.Unlock()
	ready = true
	return nil
}

func (s *session) disconnect() {
	s.mu.Lock()
	b, id := s.b, s.ctxID
	s.b, s.ctxID, s.tabs, s.active = nil, "", nil, nil
	s.mu.Unlock()
	if b != nil {
		s.forget(b, id)
	}
}

func (s *session) forget(b *browser, id string) {
	if !b.alive() {
		return
	}
	b.mu.Lock()
	delete(b.byCtx, id)
	b.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := b.Call(ctx, "", "Target.disposeBrowserContext", map[string]any{"browserContextId": id}, nil); err != nil {
		s.h.logf("session %s: its context did not close: %v", s.name, err)
	}
}

func (s *session) onBlocked(hostport, why string) {
	s.mu.Lock()
	was, again := s.seen[hostport]
	again = again && was == why // another reason is another decision for the person
	many := len(s.seen) >= 1000 // a page can invent names without end
	if !many {
		s.seen[hostport] = why
	}
	t := s.active
	s.mu.Unlock()
	if again || many {
		return
	}
	s.record("blocked", hostport+": "+why, hostport, false, 0)
	if t != nil {
		t.note("blocked %q: %s", hostport, why)
	}
}

func (s *session) newTab(ctx context.Context) (*tab, error) {
	s.mu.Lock()
	b, id, first := s.b, s.ctxID, len(s.tabs) == 0
	s.making = true
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.making = false; s.mu.Unlock() }()
	if b == nil {
		return nil, cdp.ErrGone
	}
	var r struct{ TargetID string }
	p := map[string]any{"url": "about:blank", "browserContextId": id, "background": true}
	if first { // a desktop size: the default is small enough to get phone layouts
		p["newWindow"], p["width"], p["height"] = true, 1280, 800
	}
	if err := b.Call(ctx, "", "Target.createTarget", p, &r); err != nil {
		return nil, err
	}
	for {
		s.mu.Lock()
		if s.ended {
			s.mu.Unlock()
			return nil, cdp.ErrGone
		}
		var t *tab
		for _, x := range s.tabs {
			if x.id == r.TargetID {
				t = x
				s.active = x
			}
		}
		s.mu.Unlock()
		if t != nil {
			select {
			case <-t.ready:
				return t, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-b.Done:
			return nil, cdp.ErrGone
		case <-time.After(2 * time.Millisecond):
		}
	}
}

func (s *session) addTab(t *tab) {
	s.mu.Lock()
	t.mu.Lock()
	gone := t.gone
	t.mu.Unlock()
	if gone { // closed before it was listed
		s.mu.Unlock()
		return
	}
	s.tabs = append(s.tabs, t)
	// Only the page in use may bring its window forward. One opened by a tab in the
	// background would otherwise receive what the agent types next.
	from := s.active
	popup := !s.making && from != nil
	front := popup && t.opener == from.id
	if front || from == nil {
		s.active = t
	}
	n, back := len(s.tabs), slices.Index(s.tabs, from)+1
	s.mu.Unlock()
	if popup && !front {
		from.note("a page in the background opened tab %d", n)
	}
	if front {
		t.note("opened in a new tab (%d); `handwheel tab %d` goes back", n, back)
	}
	s.changed()
}

func (s *session) dropTab(t *tab) {
	back := 0
	s.mu.Lock()
	for i, x := range s.tabs {
		if x == t {
			s.tabs = append(s.tabs[:i:i], s.tabs[i+1:]...)
			break
		}
	}
	if s.active == t {
		s.active = nil
		if n := len(s.tabs); n > 0 {
			s.active = s.tabs[n-1]
		}
		for i, x := range s.tabs {
			if x.id == t.opener { // a window that closes leads back to the page that opened it
				s.active, back = x, i+1
			}
		}
	}
	to := s.active
	s.mu.Unlock()
	if back > 0 {
		to.note("the window it opened has closed; this is tab %d again", back)
	}
	s.changed()
}

func (s *session) page() (*tab, error) {
	s.mu.Lock()
	t := s.active
	if t == nil || s.b == nil || !s.b.alive() {
		s.mu.Unlock()
		return nil, api.Failf(api.ExitHost, "no page is open; run `handwheel open <url>`")
	}
	was := s.shown
	s.shown = t
	s.mu.Unlock()
	if was != t {
		t.show(was)
	}
	return t, nil
}

// show makes this the tab its window displays. A tab behind another draws nothing:
// its animations stand still and the console has no picture of it. was is the tab shown
// until now, or nil.
func (t *tab) show(was *tab) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	t.b.Call(ctx, "", "Target.activateTarget", map[string]any{"targetId": t.id}, nil) //nolint:errcheck // a tab that just closed is found gone by its caller
	if was != nil {
		was.call(ctx, "Emulation.setFocusEmulationEnabled", map[string]any{"enabled": false}, nil) //nolint:errcheck // it may have closed
	}
	// From about the third headless window on, the browser goes on treating the tab it has
	// just activated as hidden. Only this was found to make it draw.
	// A page too busy to say is taken to be hidden: the browser hears this without it.
	asked, done := context.WithTimeout(ctx, 500*time.Millisecond)
	defer done()
	hidden := true
	if err := t.eval(asked, "document.visibilityState === 'hidden'", &hidden); err != nil || hidden {
		t.call(ctx, "Emulation.setFocusEmulationEnabled", map[string]any{"enabled": true}, nil) //nolint:errcheck // a command still runs on a tab that stays hidden
	}
}

func (s *session) close() {
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
	s.ended = true
	if s.human {
		close(s.back)
	}
	if s.stop != nil {
		s.stop()
	}
	for ch := range s.watch {
		close(ch)
		delete(s.watch, ch)
	}
	s.mu.Unlock()
	// The verb in flight, now cancelled, may still be making what is removed below.
	s.op <- struct{}{}
	defer func() { <-s.op }()
	s.disconnect()
	s.mu.Lock()
	eg, dir := s.eg, s.dir
	s.mu.Unlock()
	if eg != nil {
		eg.Close()
	}
	if dir != "" {
		if err := os.RemoveAll(dir); err != nil {
			s.h.logf("session %s: its files were not removed: %v", s.name, err)
		}
	}
}

var errTaken = errors.New("taken")

// asFail maps whatever a verb returned to the agent's contract.
func (s *session) asFail(err error, t *tab) *api.Fail {
	var f *api.Fail
	var js *jsError
	switch {
	case errors.As(err, &f):
		return f
	case errors.As(err, &js):
		return &api.Fail{Code: api.ExitBug, Msg: "the page's JavaScript threw"}
	case errors.Is(err, cdp.ErrGone):
		return &api.Fail{Code: api.ExitHost, Msg: "the browser exited; `handwheel open <url>` starts a new one, signed out"}
	case errors.Is(err, errTaken):
		return &api.Fail{Code: api.ExitHuman, Msg: "a person took the wheel; `handwheel ask` with no words waits until they hand it back"}
	case errors.Is(err, context.DeadlineExceeded):
		if t != nil && !t.answers() {
			return &api.Fail{Code: api.ExitCrashed, Msg: "the page does not answer: a script is holding it; `handwheel open <url>` or `handwheel end` gets out"}
		}
		return &api.Fail{Code: api.ExitTimeout, Msg: "that took longer than its time limit"}
	}
	return &api.Fail{Code: api.ExitBug, Msg: fmt.Sprint(err)}
}
