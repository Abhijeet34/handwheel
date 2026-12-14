package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// node is an element as the browser names it: stable for the element's life,
// unique within the process that renders its frame.
type node struct {
	sid     string
	backend int64
}

type tab struct {
	id, sid string
	opener  string // the tab that opened it, if a page did
	s       *session
	b       *browser
	ready   chan struct{}

	mu       sync.Mutex
	url      string
	title    string
	crashed  bool
	gone     bool // closed
	loading  bool
	dom      time.Time // when the main document was whole, while the rest still loads
	navs     int       // main-frame navigations started, to tell whether an action caused one
	wants    int       // main-frame navigations asked for, which start a little later
	opens    int       // windows this page opened, for the same reason
	loader   string    // the current main document's loader
	loaded   string    // the last loader whose load event fired
	frame    string    // main frame id
	status   int
	nextRef  int
	refs     map[string]node
	byNode   map[node]string
	frames   map[string]string // out-of-process frame id -> CDP session
	subs     map[string]bool   // in-process child frames, to tell whose download began
	inflight map[string]bool
	quiet    time.Time // when inflight last became empty
	console  []string
	dropped  int // console lines no longer kept
	net      []*netReq
	netGone  int      // requests no longer kept
	badCert  string   // why a certificate was refused
	notes    []string // dialogs, popups and downloads to report with the next result
	dialogOK bool     // the next confirm or prompt is accepted
	dialogIn string   // and answered with this
	emu      emulation
	dialog   *dialog              // open, and waiting for the person
	drags    chan json.RawMessage // what the drag now under way carries
	mocks    []mock
	had      [2]int   // console lines and requests seen before the person took the wheel
	was      []string // the lines of the last whole snapshot, for --changed
}

type netReq struct {
	id, method, url, kind, err string
	status                     int
	start, end                 float64
	saved                      bool   // it became a download
	tls, kex                   string // as the browser negotiated them
}

const keep = 500 // console lines and requests kept per tab

func (t *tab) call(ctx context.Context, method string, params, out any) error {
	return t.b.call(ctx, t.sid, method, params, out)
}

// prepare turns on what one page or out-of-process frame must report, then lets
// it run. A paused popup answers nothing until it runs, so all of it is sent
// before any of it is awaited. An error means the target closed while attaching;
// the next command on it says so.
func (t *tab) prepare(ctx context.Context, sid string) {
	var waits []func(context.Context, any) error
	for _, c := range []struct {
		m string
		p any
	}{
		{"Page.enable", nil}, {"Runtime.enable", nil}, {"Network.enable", nil},
		{"Page.setLifecycleEventsEnabled", map[string]any{"enabled": true}},
		// The same for everyone: not this machine's dark mode, and not its whereabouts.
		{"Emulation.setEmulatedMedia", media("", "")}, {"Emulation.setGeolocationOverride", nil},
		{"Security.enable", nil}, {"Security.setOverrideCertificateErrors", map[string]any{"override": true}},
		{"Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true}},
		{"Runtime.runIfWaitingForDebugger", nil},
	} {
		waits = append(waits, t.b.send(sid, c.m, c.p))
	}
	for _, w := range waits {
		w(ctx, nil) //nolint:errcheck // see above
	}
}

func (t *tab) detached(sid string) {
	if sid == t.sid {
		t.mu.Lock()
		t.gone = true
		t.mu.Unlock()
		t.s.dropTab(t)
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for f, s := range t.frames {
		if s == sid {
			delete(t.frames, f)
		}
	}
}

func (t *tab) note(format string, a ...any) {
	t.mu.Lock()
	t.tell(format, a...)
	t.mu.Unlock()
}

// tell is note for a caller that holds the lock. A page can cause notes as fast as
// it likes, so only so many wait for the next result.
func (t *tab) tell(format string, a ...any) {
	const most = 20
	if len(t.notes) < most {
		t.notes = append(t.notes, fmt.Sprintf(format, a...))
	} else if len(t.notes) == most {
		t.notes = append(t.notes, "more happened than is listed here")
	}
}

func (t *tab) event(sid, method string, raw json.RawMessage) {
	if method == "Page.screencastFrame" { // here, not later: two pictures must not change places
		t.s.frame(t, raw)
		return
	}
	var p struct {
		Frame struct {
			ID, ParentID, URL, LoaderID, UnreachableURL string
		}
		FrameID, LoaderID, Name, URL, NavigationType string
		ResourceType, RequestURL, ErrorType, Reason  string
		Disposition                                  string
		EventID                                      int64
		RequestID, Type, ErrorText                   string
		Canceled                                     bool
		Timestamp                                    float64
		Request                                      struct {
			URL, Method string
			Headers     map[string]string
		}
		Data     json.RawMessage
		Response struct {
			URL             string
			Status          int
			Headers         map[string]string
			SecurityDetails struct{ Protocol, KeyExchange, KeyExchangeGroup string }
		}
		Message, DefaultPrompt string
		Args                   []struct {
			Type, Description string
			Value             any
		}
		ExceptionDetails struct {
			Text      string
			Exception struct{ Description string }
		}
	}
	json.Unmarshal(raw, &p) //nolint:errcheck // a field of another shape than expected leaves the rest usable
	t.mu.Lock()
	defer t.mu.Unlock()
	switch method {
	case "Page.frameRequestedNavigation":
		if p.FrameID == t.frame && sid == t.sid && p.Disposition == "currentTab" {
			t.wants++
		}
	case "Page.frameStartedNavigating":
		if p.FrameID == t.frame && sid == t.sid && p.NavigationType != "sameDocument" {
			t.navs++
			t.loading, t.dom = true, time.Time{}
		}
	case "Page.frameNavigated":
		if p.Frame.ParentID != "" || sid != t.sid {
			return
		}
		t.frame, t.loader, t.url, t.crashed = p.Frame.ID, p.Frame.LoaderID, bare(firstOf(p.Frame.UnreachableURL, p.Frame.URL)), false
		// nextRef keeps counting: a ref from the last page must fail here, never
		// name a different element that happened to get the same number.
		t.refs, t.byNode = map[string]node{}, map[node]string{}
		t.was, t.subs = nil, map[string]bool{}
		if len(t.console) > 0 {
			t.log("--- " + clip(t.url, 200))
		}
		t.inflight, t.quiet = map[string]bool{}, time.Now()
		if p.Type == "BackForwardCacheRestore" { // a page brought back whole loads nothing
			t.loading = false
		}
		go t.s.changed()
	case "Page.windowOpen":
		t.opens++
	case "Page.frameAttached":
		t.subs[p.FrameID] = true
	case "Page.frameDetached":
		if p.Reason != "swap" { // moved to another process, it is still there
			delete(t.subs, p.FrameID)
		}
	case "Page.navigatedWithinDocument":
		if p.FrameID == t.frame {
			t.url = bare(p.URL)
			go t.s.changed()
		}
	case "Page.lifecycleEvent":
		if p.FrameID == t.frame && p.Name == "load" {
			t.loaded, t.loading = p.LoaderID, false
			go t.refreshTitle()
		}
		if p.FrameID == t.frame && p.Name == "DOMContentLoaded" {
			t.dom = time.Now()
		}
	case "Page.frameStoppedLoading":
		if p.FrameID == t.frame {
			t.loading = false
		}
	case "Inspector.targetCrashed":
		if sid == t.sid {
			t.crashed, t.loading = true, false
			go t.s.changed()
		}
	case "Page.javascriptDialogClosed":
		if t.dialog != nil {
			t.dialog = nil
			go t.s.changed()
		}
	case "Page.javascriptDialogOpening":
		agreed, answer := t.dialogOK, t.dialogIn
		t.dialogOK, t.dialogIn = false, ""
		d := &dialog{Kind: p.Type, Text: clip(p.Message, 2000), Hint: clip(p.DefaultPrompt, 300), Tab: t.id, t: t, sid: sid}
		if t.s.asks.Load() && p.Type != "beforeunload" {
			t.dialog = d
			go t.s.changed()
			return
		}
		go t.asked(d, agreed, answer)
	case "Runtime.consoleAPICalled":
		parts := make([]string, 0, len(p.Args))
		for _, a := range p.Args {
			if a.Value != nil {
				parts = append(parts, fmt.Sprint(a.Value))
			} else {
				parts = append(parts, firstOf(a.Description, a.Type))
			}
		}
		t.log(p.Type + ": " + clip(strings.Join(parts, " "), 2000))
	case "Runtime.exceptionThrown":
		t.log("exception: " + clip(firstOf(p.ExceptionDetails.Exception.Description, p.ExceptionDetails.Text), 2000))
	case "Network.requestWillBeSent":
		if strings.HasPrefix(p.Request.URL, "data:") {
			return
		}
		t.inflight[p.RequestID] = true
		t.net = append(t.net, &netReq{id: p.RequestID, method: p.Request.Method, url: bare(p.Request.URL), kind: p.Type, start: p.Timestamp})
		if len(t.net) > keep {
			t.netGone += len(t.net) - keep
			t.net = t.net[len(t.net)-keep:]
		}
	case "Network.responseReceived":
		if p.Type == "Document" && p.LoaderID == p.RequestID && sid == t.sid {
			t.status = p.Response.Status
			if botCheck(p.Response.URL, p.Response.Headers) {
				t.tell("%s", "this is the site's check for robots, not the page you asked for; try `open <url> --headed`, or `handwheel ask` a person to pass it")
			}
		}
		if r := t.request(p.RequestID); r != nil {
			r.status, r.kind = p.Response.Status, p.Type
			r.tls, r.kex = p.Response.SecurityDetails.Protocol, firstOf(p.Response.SecurityDetails.KeyExchangeGroup, p.Response.SecurityDetails.KeyExchange)
		}
	case "Network.loadingFinished", "Network.loadingFailed":
		delete(t.inflight, p.RequestID)
		if len(t.inflight) == 0 {
			t.quiet = time.Now()
		}
		if r := t.request(p.RequestID); r != nil {
			r.end, r.err = p.Timestamp, p.ErrorText
		}
	case "Fetch.requestPaused":
		go t.answerMock(p.RequestID, p.Request.URL, p.ResourceType, p.FrameID, p.Request.Headers["Origin"])
	case "Security.certificateError":
		// Nobody can stand between this machine and itself, so its own certificates
		// need no authority. Any other site's error stands.
		u, err := url.Parse(p.RequestURL)
		do := map[bool]string{true: "continue", false: "cancel"}[err == nil && isOwn(u.Hostname())]
		if err != nil || !isOwn(u.Hostname()) {
			t.badCert = p.ErrorType
		}
		t.b.send(sid, "Security.handleCertificateError", map[string]any{"eventId": p.EventID, "action": do})
	case "Input.dragIntercepted":
		select {
		case t.drags <- p.Data:
		default: // a page's drag nobody asked for
		}
	}
}

// asked answers a page's dialog for the agent.
func (t *tab) asked(d *dialog, agreed bool, answer string) {
	if d.Kind == "alert" || d.Kind == "beforeunload" || agreed {
		t.note("%s dialog accepted: %q", d.Kind, clip(d.Text, 300))
		d.answer(true, answer)
		return
	}
	t.note("%s dialog dismissed: %q; run it again with --accept to agree", d.Kind, clip(d.Text, 300))
	d.answer(false, "")
}

// drop forgets what the page logged and loaded while the person drove. What came before
// is the agent's still. The caller holds the lock.
func (t *tab) drop() {
	t.console = t.console[:min(len(t.console), max(0, t.had[0]-t.dropped))]
	t.net = t.net[:min(len(t.net), max(0, t.had[1]-t.netGone))]
	t.notes = nil
}

func (t *tab) log(line string) {
	t.console = append(t.console, line)
	if len(t.console) > keep {
		t.console = t.console[1:]
		t.dropped++
	}
}

// waiting names what keeps the network busy.
func (t *tab) waiting() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []string
	for i := len(t.net) - 1; i >= 0 && len(out) < 3; i-- {
		if q := t.net[i]; t.inflight[q.id] {
			out = append(out, strconv.Quote(clip(q.url, 100)))
		}
	}
	if len(out) == 0 {
		return ": requests keep starting; wait for --text or a target instead"
	}
	return fmt.Sprintf(": %d still open, such as %s; wait for --text or a target instead", len(t.inflight), strings.Join(out, ", "))
}

func (t *tab) request(id string) *netReq {
	for i := len(t.net) - 1; i >= 0; i-- {
		if t.net[i].id == id {
			return t.net[i]
		}
	}
	return nil
}

func (t *tab) refreshTitle() {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var title string
	if t.eval(ctx, "document.title", &title) != nil {
		return
	}
	t.mu.Lock()
	was := t.title
	t.title = title
	t.mu.Unlock()
	if was != title {
		t.s.changed()
	}
}

// titleOutside is the title as the browser knows it, which a busy page cannot hold up.
func (t *tab) titleOutside() (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	var r struct{ TargetInfo targetInfo }
	if t.b.call(ctx, "", "Target.getTargetInfo", map[string]any{"targetId": t.id}, &r) != nil {
		return "", false
	}
	// A page without a title gets its address for one, which is not what it says of itself.
	return r.TargetInfo.Title, r.TargetInfo.Title != "" && !strings.HasSuffix(r.TargetInfo.URL, r.TargetInfo.Title)
}

// fail is an outcome the agent must act on, with its exit code.
type fail struct {
	many bool // a target matched more than one element
	code int
	msg  string
}

func (f *fail) Error() string { return f.msg }

const (
	exitBug     = 1 // anything unforeseen
	exitUsage   = 2
	exitHost    = 3 // no host, no browser, no page
	exitCrashed = 4 // the page crashed or does not answer
	exitTimeout = 5
	exitBlocked = 6 // the egress policy refused it
	exitHuman   = 7 // a person is driving
)

func failf(code int, format string, a ...any) error {
	return &fail{code: code, msg: fmt.Sprintf(format, a...)}
}

type jsError struct{ text string }

func (e *jsError) Error() string { return e.text }

type remote struct {
	Type, Subtype, ObjectID, Description string
	Value                                json.RawMessage
	UnserializableValue                  string
}

type evalReply struct {
	Result           remote
	ExceptionDetails *struct {
		Text      string
		Exception remote
	}
}

func (r *evalReply) err() error {
	if r.ExceptionDetails == nil {
		return nil
	}
	e := r.ExceptionDetails
	return &jsError{firstOf(e.Exception.Description, string(e.Exception.Value), e.Text)}
}

func (t *tab) eval(ctx context.Context, expr string, out any) error {
	var r evalReply
	err := t.call(ctx, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true, "awaitPromise": true}, &r)
	if err == nil {
		err = r.err()
	}
	if err != nil || out == nil || r.Result.Value == nil {
		return err
	}
	return json.Unmarshal(r.Result.Value, out)
}

// on runs a JavaScript function with the element as `this`.
func (t *tab) on(ctx context.Context, n node, fn string, out any, args ...any) error {
	var obj struct{ Object remote }
	if err := t.b.call(ctx, n.sid, "DOM.resolveNode", map[string]any{"backendNodeId": n.backend, "objectGroup": "hw"}, &obj); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errGone
	}
	defer t.b.call(ctx, n.sid, "Runtime.releaseObject", map[string]any{"objectId": obj.Object.ObjectID}, nil) //nolint:errcheck // freed with the page otherwise
	list := make([]map[string]any, 0, len(args))
	for _, a := range args {
		list = append(list, map[string]any{"value": a})
	}
	var r evalReply
	err := t.b.call(ctx, n.sid, "Runtime.callFunctionOn", map[string]any{
		"functionDeclaration": fn, "objectId": obj.Object.ObjectID, "arguments": list, "returnByValue": true, "awaitPromise": true}, &r)
	if err == nil {
		err = r.err()
	}
	if err != nil || out == nil || r.Result.Value == nil {
		return err
	}
	return json.Unmarshal(r.Result.Value, out)
}

// errPartial is a page that opened and is usable, but whose load has not ended.
var errPartial = errors.New("some of the page is still loading; `handwheel wait` for what you need")

var errGone = errors.New("the element is no longer on the page")

// answers tells a page that is slow from one that is stuck.
func (t *tab) answers() bool {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	return t.eval(ctx, "1", nil) == nil
}

// navigate loads url and waits for its load event.
func (t *tab) navigate(ctx context.Context, to string) error {
	t.mu.Lock()
	t.status, t.badCert = 0, ""
	t.mu.Unlock()
	var r struct{ FrameID, LoaderID, ErrorText string }
	if err := t.call(ctx, "Page.navigate", map[string]any{"url": to}, &r); err != nil {
		// Until it is stopped, an unanswered navigation also holds the page it would replace.
		c, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		t.call(c, "Page.stopLoading", nil, nil) //nolint:errcheck // a page that is truly stuck is found out next
		return err
	}
	t.mu.Lock()
	t.frame = r.FrameID
	t.mu.Unlock()
	if r.ErrorText != "" {
		if r.ErrorText == "net::ERR_INVALID_AUTH_CREDENTIALS" {
			return failf(exitHost, "%s asks for a name and password: `handwheel open https://name:password@host/`; no result or log repeats them", bare(to))
		}
		t.mu.Lock()
		bad := t.badCert
		t.mu.Unlock()
		if bad != "" {
			return failf(exitHost, "%s did not load: its certificate is not valid (%s)", bare(to), strings.TrimPrefix(bad, "net::"))
		}
		if r.ErrorText == "net::ERR_ABORTED" {
			t.note("the page did not change: that address began a download or sent nothing")
			return nil
		}
		return failf(exitHost, "%s did not load: %s", bare(to), strings.TrimPrefix(r.ErrorText, "net::"))
	}
	if r.LoaderID == "" {
		return nil // within the same document
	}
	err := t.until(ctx, func() bool { return t.loaded == r.LoaderID || (t.loader == r.LoaderID && t.usable()) })
	t.mu.Lock()
	arrived, loading := t.loader == r.LoaderID, t.loading
	t.mu.Unlock()
	if arrived && (err == nil && loading || errors.Is(err, context.DeadlineExceeded) && t.answers()) {
		return errPartial
	}
	return err
}

// usable says a page is worth acting on, under t.mu: it has loaded, or its document
// has been whole for a while and only slow pictures and adverts are missing. Those
// held the load event of a news page for 21 seconds, and an agent needs none of them.
func (t *tab) usable() bool {
	return !t.loading || (!t.dom.IsZero() && time.Since(t.dom) > 1500*time.Millisecond)
}

// bare is an address without the name and password it may carry.
func bare(raw string) string {
	if !strings.Contains(raw, "@") {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return raw
	}
	u.User = nil
	return u.String()
}

// botCheck recognises a page served in place of the one asked for.
func botCheck(at string, headers map[string]string) bool {
	for k, v := range headers {
		if strings.EqualFold(k, "cf-mitigated") && v == "challenge" {
			return true
		}
	}
	return strings.HasPrefix(at, "https://www.google.com/sorry/")
}

// until polls a condition over the tab's event state, under its lock.
func (t *tab) until(ctx context.Context, ok func() bool) error {
	for {
		t.mu.Lock()
		done, crashed := ok(), t.crashed
		t.mu.Unlock()
		switch {
		case crashed:
			return failf(exitCrashed, "the page crashed; `handwheel open <url>` starts it again")
		case done:
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.b.done:
			return errBrowserGone
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// finish waits for a page an action led to, and says so when some of it is missing.
func (t *tab) finish(ctx context.Context, ok func() bool) {
	err := t.until(ctx, ok)
	t.mu.Lock()
	loading := t.loading
	t.mu.Unlock()
	if err != nil || loading {
		t.note("%s", errPartial)
	}
}

// settle gives an action's consequences a moment: if it started a navigation or
// opened a window, that page's load is part of the action. One it has asked for is
// given 3 seconds to start, as a slow machine may take that long to send a form.
func (t *tab) settle(ctx context.Context, navs, opens, wants, ticks int) {
	for i := 0; i < ticks; i++ {
		time.Sleep(10 * time.Millisecond)
		t.mu.Lock()
		moved, opened := t.navs != navs, t.opens != opens
		if t.wants != wants && ctx.Err() == nil {
			ticks = 300
		}
		t.mu.Unlock()
		if opened {
			for i := 0; i < 200 && ctx.Err() == nil; i++ {
				if n, err := t.s.page(); err == nil && n != t {
					c, cancel := context.WithTimeout(ctx, 10*time.Second)
					defer cancel()
					n.finish(c, func() bool { return n.loader != "" && n.usable() })
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
			return
		}
		if moved {
			c, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			t.finish(c, t.usable)
			return
		}
	}
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + fmt.Sprintf("... (%d more bytes)", len(s)-n)
}

func firstOf(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}
