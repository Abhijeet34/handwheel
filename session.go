package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// session is one agent's browser: its own cookies, its own egress, its own tabs,
// its own log. Nothing in it is visible to another session.
type session struct {
	h        *host
	id, name string
	pol      *policy
	op       chan struct{} // holds one token: one verb at a time

	mu                 sync.Mutex
	b                  *browser
	ctxID              string
	eg                 *egress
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
	asks               atomic.Bool // a page may put its questions to the person
	logMu              sync.Mutex  // lines go out in the order of their numbers
	uploading          atomic.Bool
	sent               int64  // bytes uploaded, which stay on disk until the session ends
	toldURL, toldTitle string // what the last result named
	moving             signin // storage on its way to another browser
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

// diskQuota is what one session may keep on disk, downloads and uploads together.
const diskQuota = 1 << 30

// dialog is a confirm or the like that a page opened while the person drives. It
// is theirs to answer.
type dialog struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
	Hint string `json:"hint"` // what a prompt suggests
	Tab  string `json:"tab"`
	t    *tab
	sid  string
}

type download struct {
	guid, name, state string
	size              int64
}

func (s *session) record(kind, text, host string, ok bool, ms int64) {
	s.logMu.Lock()
	defer s.logMu.Unlock()
	s.mu.Lock()
	s.nLog++
	l := logLine{s.id, s.nLog, time.Now().UnixMilli(), kind, clip(text, 5000), ok, ms, host}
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
	var old signin
	if b != nil && b.alive() {
		var err error
		if old, _, err = s.carry(ctx); err != nil {
			return err
		}
	}
	nb, err := s.h.browser(ctx, headed)
	if err != nil {
		return &fail{code: exitHost, msg: err.Error()}
	}
	s.mu.Lock()
	if s.eg == nil {
		s.eg, err = newEgress(s.pol, s.onBlocked, func(hostport, why string) {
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
	if err := nb.call(ctx, "", "Target.createBrowserContext", map[string]any{"proxyServer": s.eg.url(), "proxyBypassList": "<-loopback>"}, &c); err != nil {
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
	// Downloads land in the session's own directory under a name the page does not choose.
	if err := nb.call(ctx, "", "Browser.setDownloadBehavior", map[string]any{
		"behavior": "allowAndName", "browserContextId": c.BrowserContextID, "downloadPath": s.dir, "eventsEnabled": true}, nil); err != nil {
		return err
	}
	if len(old.Cookies) > 0 {
		if err := nb.call(ctx, "", "Storage.setCookies", map[string]any{"cookies": old.Cookies, "browserContextId": c.BrowserContextID}, nil); err != nil {
			return err
		}
	}
	s.disconnect() // the old browser's tabs, or those of one that died
	s.mu.Lock()
	s.b, s.ctxID, s.headed, s.moving = nb, c.BrowserContextID, headed, signin{Storage: old.Storage}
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
	if err := b.call(ctx, "", "Target.disposeBrowserContext", map[string]any{"browserContextId": id}, nil); err != nil {
		s.h.logf("session %s: its context did not close: %v", s.name, err)
	}
}

func (s *session) onBlocked(hostport, why string) {
	s.mu.Lock()
	_, again := s.seen[hostport]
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
		return nil, errBrowserGone
	}
	var r struct{ TargetID string }
	p := map[string]any{"url": "about:blank", "browserContextId": id, "background": true}
	if first { // a desktop size: the default is small enough to get phone layouts
		p["newWindow"], p["width"], p["height"] = true, 1280, 800
	}
	if err := b.call(ctx, "", "Target.createTarget", p, &r); err != nil {
		return nil, err
	}
	for {
		s.mu.Lock()
		if s.ended {
			s.mu.Unlock()
			return nil, errBrowserGone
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
		case <-b.done:
			return nil, errBrowserGone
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
	}
	s.mu.Unlock()
	s.changed()
}

func (s *session) page() (*tab, error) {
	s.mu.Lock()
	t := s.active
	if t == nil || s.b == nil || !s.b.alive() {
		s.mu.Unlock()
		return nil, failf(exitHost, "no page is open; run `handwheel open <url>`")
	}
	hidden := s.shown != t
	s.shown = t
	s.mu.Unlock()
	if hidden {
		t.show()
	}
	return t, nil
}

// show makes this the tab its window displays. A tab behind another draws nothing:
// its animations stand still and the console has no picture of it.
func (t *tab) show() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	t.b.call(ctx, "", "Target.activateTarget", map[string]any{"targetId": t.id}, nil) //nolint:errcheck // a tab that just closed is found gone by its caller
}

func (s *session) download(method string, raw json.RawMessage) {
	var p struct {
		FrameID, GUID, SuggestedFilename, State, URL string
		TotalBytes, ReceivedBytes                    float64
	}
	if json.Unmarshal(raw, &p) != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if method == "Browser.downloadWillBegin" {
		mine := false
		for _, t := range s.tabs {
			t.mu.Lock()
			_, child := t.frames[p.FrameID]
			mine = mine || t.frame == p.FrameID || child || t.subs[p.FrameID]
			for _, q := range t.net {
				q.saved = q.saved || q.url == p.URL // the page gave it up to the download, which is no failure
			}
			t.mu.Unlock()
		}
		if mine {
			s.files = append(s.files, &download{guid: p.GUID, name: filepath.Base(p.SuggestedFilename), state: "inProgress"})
		}
		return
	}
	var all int64
	for _, d := range s.files {
		if d.guid == p.GUID {
			d.size = int64(p.ReceivedBytes)
		}
		all += d.size
	}
	if s.sent+all > diskQuota && p.State == "inProgress" && s.b != nil {
		b, id := s.b, s.ctxID
		go b.call(context.Background(), "", "Browser.cancelDownload", map[string]any{"guid": p.GUID, "browserContextId": id}, nil) //nolint:errcheck // it may have just ended
	}
	for i, d := range s.files {
		if d.guid == p.GUID && d.state != p.State && p.State != "inProgress" {
			d.state = p.State
			if p.State == "canceled" {
				d.size = 0
			}
			if s.active != nil {
				s.active.note("download %d %s: %q; `handwheel save %d <path>` keeps it", i+1, d.state, d.name, i+1)
			}
		}
	}
}

// take gives the wheel to the person and stops the agent's verb in flight.
func (s *session) take() {
	s.mu.Lock()
	if s.human || s.ended {
		s.mu.Unlock()
		return
	}
	clean := make(chan struct{})
	s.human, s.back, s.clean = true, make(chan struct{}), clean
	for _, t := range s.tabs {
		t.mu.Lock()
		t.had = [2]int{t.dropped + len(t.console), t.netGone + len(t.net)}
		t.mu.Unlock()
	}
	if s.stop != nil {
		s.stop()
	}
	s.mu.Unlock()
	go s.scrub(clean)
	s.record("human", "You took the wheel", "", true, 0)
	s.changed()
}

// scrub makes the session fit to type a password in. A script the agent ran could
// still be listening: in its page, in a window that page can reach, or in a worker.
// Which of them it touched cannot be known, so once it has run any, every old tab is
// closed, the browser is asked whether they are gone, and their pages open in new ones.
func (s *session) scrub(clean chan struct{}) {
	s.scrubbing.Lock() // a person may hand back and take again before the first is done
	defer s.scrubbing.Unlock()
	err := s.renew()
	s.mu.Lock()
	if err == nil && s.human && s.clean == clean {
		s.fit = clean
		s.asks.Store(true)
	}
	s.mu.Unlock()
	close(clean)    // only says that it is over; obey looks at fit
	if err != nil { // better no session than one that listens
		s.h.logf("session %s: its pages could not be made safe for the person: %v", s.name, err)
		s.h.end(s, "as its pages could not be made safe to type in")
	}
}

func (s *session) renew() error {
	for range 400 { // the command just stopped may still be on its way out
		s.mu.Lock()
		busy := s.busy && s.stop != nil
		s.mu.Unlock()
		if !busy {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	s.mu.Lock()
	ran, b, id, was := s.ran, s.b, s.ctxID, s.active
	none := len(ran) == 0 && !s.empty
	s.empty = false
	old := append([]*tab{}, s.tabs...)
	s.ran = nil
	s.mu.Unlock()
	if none || b == nil || !b.alive() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	first, err := s.newTab(ctx)
	if err == nil {
		err = s.only(ctx, b, id, first)
	}
	if err != nil {
		return err
	}
	if ran == nil {
		ran = map[string]bool{}
	}
	for _, t := range old {
		for _, o := range t.origin() {
			ran[o] = true
		}
	}
	for origin := range ran {
		if err := first.call(ctx, "Storage.clearDataForOrigin", map[string]any{"origin": origin, "storageTypes": "service_workers,cache_storage"}, nil); err != nil {
			return fmt.Errorf("the workers of %s: %w", origin, err)
		}
	}
	var wg sync.WaitGroup
	active := first
	for i, o := range old {
		t := first
		if i > 0 {
			if t, err = s.newTab(ctx); err != nil {
				s.record("note", fmt.Sprintf("%d of your pages did not open again", len(old)-i), "", false, 0)
				break
			}
		}
		if o == was {
			active = t
		}
		o.mu.Lock()
		to, emu, next := o.url, o.emu, o.nextRef
		o.mu.Unlock()
		t.mu.Lock()
		t.nextRef = next // an old ref must fail, not name something else
		t.mu.Unlock()
		wg.Go(func() {
			if err := t.reopen(to, emu); err != nil {
				s.h.logf("session %s: %s did not open again: %v", s.name, to, err)
				s.record("note", "This page did not open again in time: "+to, "", false, 0)
			}
		})
	}
	s.mu.Lock()
	s.active = active
	s.mu.Unlock()
	wg.Wait()
	s.record("note", "Every page was opened again in a new tab, because the agent had run scripts of its own here", "", true, 0)
	return nil
}

// only closes every page of the session but one, and returns when the browser itself
// lists no other.
func (s *session) only(ctx context.Context, b *browser, id string, keep *tab) error {
	for calm := 0; calm < 2; {
		s.mu.Lock()
		left := append([]*tab{}, s.tabs...)
		s.mu.Unlock()
		for _, t := range left {
			if t == keep {
				continue
			}
			for _, sid := range t.sessions() {
				// A page in an endless loop would not close, and one that was stopped can
				// start another, so it is told each time round. Its answer is not waited
				// for: the list of what is left decides.
				b.send(sid, "Runtime.terminateExecution", nil)
			}
		}
		var r struct {
			TargetInfos []targetInfo
		}
		if err := b.call(ctx, "", "Target.getTargets", nil, &r); err != nil {
			return err
		}
		calm++
		for _, x := range r.TargetInfos {
			if x.Type != "page" || x.BrowserContextID != id || x.TargetID == keep.id {
				continue
			}
			calm = 0
			if err := b.call(ctx, "", "Target.closeTarget", map[string]any{"targetId": x.TargetID}, nil); err != nil && ctx.Err() != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	s.mu.Lock()
	s.tabs = []*tab{keep}
	s.mu.Unlock()
	return nil
}

// reopen puts a page into a new tab, as far as its document's arrival.
func (t *tab) reopen(to string, emu emulation) error {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if emu != (emulation{}) {
		if err := t.emulate(ctx, emu); err != nil {
			return err
		}
	}
	if to == "" || to == "about:blank" {
		return nil
	}
	if err := t.call(ctx, "Page.navigate", map[string]any{"url": to}, nil); err != nil {
		return err
	}
	if err := t.until(ctx, func() bool { return t.url != "about:blank" }); err != nil {
		return err
	}
	// A quick page is worth its whole load: the field that takes the first key may come last.
	c, done := context.WithTimeout(ctx, 2*time.Second)
	defer done()
	if t.until(c, func() bool { return !t.loading }) == nil { // a slow one is shown as it is
		// A field gets its autofocus when the page is first drawn, and a hidden page is not.
		t.eval(c, "document.hidden || new Promise(r => requestAnimationFrame(() => requestAnimationFrame(() => r(true))))", nil) //nolint:errcheck // same
	}
	return nil
}

// origin is the site a tab shows, if it shows one.
func (t *tab) origin() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if u, err := url.Parse(t.url); err == nil && u.Host != "" {
		return []string{u.Scheme + "://" + u.Host}
	}
	return nil
}

// scripted remembers where the agent ran a script.
func (s *session) scripted(t *tab) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ran == nil {
		s.ran = map[string]bool{}
	}
	at := t.origin()
	if at == nil { // an empty page belongs to the one that opened it, whichever that was
		for _, x := range s.tabs {
			at = append(at, x.origin()...)
		}
	}
	for _, o := range at {
		s.ran[o] = true
	}
	s.empty = s.empty || len(at) == 0
}

func (d *dialog) answer(yes bool, text string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	d.t.b.call(ctx, d.sid, "Page.handleJavaScriptDialog", map[string]any{"accept": yes, "promptText": text}, nil) //nolint:errcheck // the page may have closed it first
}

func (s *session) handback() {
	s.mu.Lock()
	if !s.human || s.ended {
		s.mu.Unlock()
		return
	}
	s.human, s.ask, s.last = false, "", time.Now()
	for _, t := range s.tabs { // what happened while the person drove is theirs
		t.mu.Lock()
		t.drop()
		t.mu.Unlock()
	}
	s.turns++
	close(s.back)
	s.asks.Store(false)
	var left []*dialog
	for _, t := range s.tabs {
		t.mu.Lock()
		if t.dialog != nil {
			left = append(left, t.dialog)
		}
		t.mu.Unlock()
	}
	s.mu.Unlock()
	for _, d := range left {
		go d.answer(false, "")
	}
	s.record("human", "You handed it back", "", true, 0)
	s.changed()
}

// request asks the person to act and waits until they take the wheel and hand it back.
func (s *session) request(ctx context.Context, what string) error {
	s.mu.Lock()
	s.ask = what
	turns := s.turns
	s.mu.Unlock()
	if what != "" {
		s.record("note", "Asked you: "+what, "", true, 0)
	}
	s.changed()
	defer func() {
		s.mu.Lock()
		s.ask = ""
		s.mu.Unlock()
		s.changed()
	}()
	if what != "" {
		if err := s.h.summon(); err != nil {
			return failf(exitHost, "%v, so nobody can see the request", err)
		}
	}
	for {
		s.mu.Lock()
		human, back, ended, turned := s.human, s.back, s.ended, s.turns != turns
		s.mu.Unlock()
		if ended {
			return failf(exitHost, "the person ended this session")
		}
		if turned {
			return nil
		}
		if human {
			select {
			case <-back:
				continue
			case <-ctx.Done():
				return failf(exitHuman, "the person is still driving; run the same command to keep waiting")
			}
		}
		select {
		case <-ctx.Done():
			return failf(exitTimeout, "nobody answered; `handwheel console` shows the person this session")
		case <-time.After(100 * time.Millisecond):
		}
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
		eg.close()
	}
	if dir != "" {
		if err := os.RemoveAll(dir); err != nil {
			s.h.logf("session %s: its files were not removed: %v", s.name, err)
		}
	}
}

// saved reads a finished download for the client, which writes it with its own
// permissions: this host may write where a sandboxed agent may not.
func (s *session) saved(n int) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n < 1 || n > len(s.files) {
		return nil, failf(exitUsage, "there is no download %d; this session has %d", n, len(s.files))
	}
	d := s.files[n-1]
	if d.state != "completed" {
		return nil, failf(exitTimeout, "download %d is %s", n, d.state)
	}
	if d.size > 200<<20 {
		return nil, failf(exitUsage, "download %d is %d MB; the limit is 200", n, d.size>>20)
	}
	return os.ReadFile(filepath.Join(s.dir, d.guid))
}

var errTaken = errors.New("taken")

// asFail maps whatever a verb returned to the agent's contract.
func (s *session) asFail(err error, t *tab) *fail {
	var f *fail
	var js *jsError
	switch {
	case errors.As(err, &f):
		return f
	case errors.As(err, &js):
		return &fail{code: exitBug, msg: "the page's JavaScript threw"}
	case errors.Is(err, errBrowserGone):
		return &fail{code: exitHost, msg: "the browser exited; `handwheel open <url>` starts a new one, signed out"}
	case errors.Is(err, errTaken):
		return &fail{code: exitHuman, msg: "a person took the wheel; `handwheel ask` with no words waits until they hand it back"}
	case errors.Is(err, context.DeadlineExceeded):
		if t != nil && !t.answers() {
			return &fail{code: exitCrashed, msg: "the page does not answer: a script is holding it; `handwheel open <url>` or `handwheel end` gets out"}
		}
		return &fail{code: exitTimeout, msg: "that took longer than its time limit"}
	}
	return &fail{code: exitBug, msg: fmt.Sprint(err)}
}
