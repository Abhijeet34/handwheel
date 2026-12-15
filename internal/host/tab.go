package host

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Abhijeet34/handwheel/internal/api"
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
	lens    chan struct{} // holds one while a picture is taken or a place is measured or clicked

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
	coming   string    // the loader of a navigation under way
	loaded   string    // the last loader whose load event fired
	frame    string    // main frame id
	status   int
	within   map[string]bool // the selectors that named something in a frame
	acted    time.Time       // when the last action ended
	source   string          // the address the page came from, whole
	robots   string          // the loader of a page that was a check for robots
	refs     map[string]node
	byNode   map[node]string
	frames   map[string]string    // out-of-process frame id -> CDP session
	subs     map[string]bool      // in-process child frames, to tell whose download began
	inflight map[string]time.Time // since when each request has been open
	stirred  time.Time            // when one last began or ended
	console  []string
	dropped  int // console lines no longer kept
	net      []*netReq
	netGone  int      // requests no longer kept
	badCert  string   // why a certificate was refused
	asking   string   // the last address the page itself was asked for, redirects followed
	notes    []string // dialogs, popups and downloads to report with the next result
	dialogOK bool     // the next confirm or prompt is accepted
	dialogIn string   // and answered with this
	emu      emulation
	dialog   *dialog              // open, and waiting for the person
	drags    chan json.RawMessage // what the drag now under way carries
	choosing *chooser             // the file chooser the last action opened
	mocks    []mock
	sheets   map[string]sheet // style sheets, while css asks about them
	checked  string           // the loader whose check for people has been named
	had      [2]int           // console lines and requests seen before the person took the wheel
	was      []string         // the lines of the last whole snapshot, for --changed
}

// chooser is a page's request for files.
type chooser struct {
	node node // the field that gets them, or none if the page used no field
	many bool
}

type netReq struct {
	id, sid, method, url, kind, err string
	status                          int
	start, end                      float64
	saved                           bool              // it became a download
	tls, kex                        string            // as the browser negotiated them
	sent, got                       map[string]string // headers
	theirs                          bool              // it was still arriving when the person took the wheel
	body                            string            // what a form or a script sent
	talk                            []string          // messages of a socket or a stream, ">" sent and "<" received
	lost, had                       int               // messages no longer kept, and how many there were when the person took the wheel
}

// said keeps a message of a socket. A page can exchange thousands a second.
func (q *netReq) said(way, words string) {
	const most = 200
	if q.talk = append(q.talk, way+" "+api.Clip(fields(words), 2000)); len(q.talk) > most {
		q.lost += len(q.talk) - most
		q.talk = q.talk[len(q.talk)-most:]
	}
}

const keep = 500 // console lines and requests kept per tab

// hasNews reports whether something is waiting to be told with the next result.
func (t *tab) hasNews() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.notes) > 0
}

func (t *tab) call(ctx context.Context, method string, params, out any) error {
	return t.b.Call(ctx, t.sid, method, params, out)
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
		{"Page.enable", nil}, {"Runtime.enable", nil}, {"Network.enable", nil}, {"Log.enable", nil},
		{"Page.setLifecycleEventsEnabled", map[string]any{"enabled": true}},
		// The same for everyone: not this machine's dark mode, and not its whereabouts.
		{"Emulation.setEmulatedMedia", media(emulation{})}, {"Emulation.setGeolocationOverride", nil},
		{"Security.enable", nil}, {"Security.setOverrideCertificateErrors", map[string]any{"override": true}},
		{"Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true}},
		{"Runtime.runIfWaitingForDebugger", nil},
	} {
		waits = append(waits, t.b.Send(sid, c.m, c.p))
	}
	for _, w := range waits {
		w(ctx, nil) //nolint:errcheck // see above
	}
}

// hold keeps pictures and places apart. While the browser takes a picture of a page whose
// screen is emulated, it measures places, and puts clicks, at another scale.
func (t *tab) hold(ctx context.Context) (release func(), err error) {
	select {
	case t.lens <- struct{}{}:
		return func() { <-t.lens }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// placed is a call that names or answers with a place on the page.
func (t *tab) placed(ctx context.Context, sid, method string, params, result any) error {
	release, err := t.hold(ctx)
	if err != nil {
		return err
	}
	defer release()
	return t.b.Call(ctx, sid, method, params, result)
}

// picture takes one of the page. The browser goes on with it when the caller has given up,
// so places are kept from it until it is done, or 5 seconds have shown that the page is stuck.
func (t *tab) picture(ctx context.Context, params map[string]any) ([]byte, error) {
	release, err := t.hold(ctx)
	if err != nil {
		return nil, err
	}
	type taken struct {
		data []byte
		err  error
	}
	got := make(chan taken, 1)
	limit := 5 * time.Second
	if by, ok := ctx.Deadline(); ok {
		limit = max(limit, time.Until(by))
	}
	go func() {
		defer release()
		c, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		var r struct{ Data []byte }
		err := t.call(c, "Page.captureScreenshot", params, &r)
		got <- taken{r.Data, err}
	}()
	select {
	case p := <-got:
		return p.data, p.err
	case <-ctx.Done():
		return nil, ctx.Err()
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
			URL, Method, PostData string
			Headers               map[string]string
		}
		Data          json.RawMessage
		Mode          string
		BackendNodeID int64
		Response      struct {
			URL             string
			Opcode          int
			PayloadData     string
			Status          int
			Headers         map[string]string
			SecurityDetails struct{ Protocol, KeyExchange, KeyExchangeGroup string }
		}
		RedirectResponse *struct{ Status int }
		Header           struct {
			StyleSheetID, SourceURL string
			StartLine               int
		}
		Entry                  struct{ Level, Text, URL string }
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
			t.loading, t.dom, t.coming = true, time.Time{}, p.LoaderID
			t.status = 0 // a page brought back whole is not asked for, and has none
		}
	case "Page.frameNavigated":
		if p.Frame.ParentID != "" || sid != t.sid {
			return
		}
		t.frame, t.loader, t.url, t.crashed = p.Frame.ID, p.Frame.LoaderID, bare(api.FirstOf(p.Frame.UnreachableURL, p.Frame.URL)), false
		// nextRef keeps counting: a ref from the last page must fail here, never
		// name a different element that happened to get the same number.
		t.source, t.within = p.Frame.URL, map[string]bool{}
		t.refs, t.byNode = map[string]node{}, map[node]string{}
		t.was, t.subs = nil, map[string]bool{}
		if len(t.console) > 0 {
			t.log("--- " + api.Clip(t.url, 200))
		}
		t.inflight, t.stirred = map[string]time.Time{}, time.Now()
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
		if p.FrameID != t.frame || t.coming != "" && p.LoaderID != t.coming {
			return // the page being left may finish while the next is on its way
		}
		if p.Name == "load" {
			t.loaded, t.loading = p.LoaderID, false
			go t.refreshTitle()
		}
		if p.Name == "DOMContentLoaded" {
			t.dom = time.Now()
		}
	case "Page.frameStoppedLoading":
		if p.FrameID == t.frame {
			t.loading, t.coming = false, ""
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
		d := &dialog{Kind: p.Type, Text: api.Clip(p.Message, 2000), Hint: api.Clip(p.DefaultPrompt, 300), Tab: t.id, t: t, sid: sid}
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
				parts = append(parts, api.FirstOf(a.Description, a.Type))
			}
		}
		t.log(p.Type + ": " + api.Clip(strings.Join(parts, " "), 2000))
	case "Log.entryAdded": // what the browser itself says: a request CORS refused, a policy broken
		if p.Entry.Level == "error" || p.Entry.Level == "warning" {
			t.log(p.Entry.Level + ": " + api.Clip(strings.TrimSpace(p.Entry.Text+" "+netURL(p.Entry.URL)), 2000))
		}
	case "Runtime.exceptionThrown":
		t.log("exception: " + api.Clip(api.FirstOf(p.ExceptionDetails.Exception.Description, p.ExceptionDetails.Text), 2000))
	case "Network.requestWillBeSent":
		if strings.HasPrefix(p.Request.URL, "data:") || strings.HasPrefix(p.Request.URL, "chrome") { // the browser's own, as its PDF viewer is
			return
		}
		t.stirred = time.Now()
		t.inflight[p.RequestID] = t.stirred
		if p.Type == "Document" && p.LoaderID == p.RequestID && sid == t.sid {
			t.asking = p.Request.URL
		}
		if p.Type == "Document" && t.checked != t.loader {
			if kind := peopleCheck(p.Request.URL); kind != "" {
				t.checked = t.loader
				t.tell("this page has a check for people (%s); handwheel does not answer one. Many clear by themselves: `handwheel wait` for what lies behind it, and if it stays, `handwheel ask` a person to do it", kind)
			}
		}
		if r := t.request(p.RequestID); r != nil && p.RedirectResponse != nil { // it goes on under the same number
			r.status, r.end = p.RedirectResponse.Status, p.Timestamp
		}
		t.requested(&netReq{id: p.RequestID, sid: sid, method: p.Request.Method, url: netURL(p.Request.URL), kind: p.Type, start: p.Timestamp, sent: p.Request.Headers, body: api.Clip(p.Request.PostData, 100_000)})
	case "Network.webSocketCreated":
		t.requested(&netReq{id: p.RequestID, sid: sid, method: "GET", url: netURL(p.URL), kind: "WebSocket"})
	case "Network.webSocketHandshakeResponseReceived":
		if r := t.request(p.RequestID); r != nil {
			r.status, r.got = p.Response.Status, p.Response.Headers
		}
	case "Network.webSocketFrameSent", "Network.webSocketFrameReceived":
		if r := t.request(p.RequestID); r != nil {
			words := p.Response.PayloadData
			if p.Response.Opcode != 1 {
				words = fmt.Sprintf("(binary, about %d bytes)", len(words)*3/4)
			}
			r.said(map[bool]string{true: ">", false: "<"}[method == "Network.webSocketFrameSent"], words)
		}
	case "Network.eventSourceMessageReceived":
		if r := t.request(p.RequestID); r != nil {
			var words string
			json.Unmarshal(p.Data, &words) //nolint:errcheck // always a string
			r.said("<", words)
		}
	case "Page.fileChooserOpened":
		t.choosing = &chooser{many: p.Mode == "selectMultiple"}
		if p.BackendNodeID != 0 {
			t.choosing.node = node{sid, p.BackendNodeID}
		}
	case "Network.responseReceived":
		if p.Type == "Document" && p.LoaderID == p.RequestID && sid == t.sid {
			t.status = p.Response.Status
			if botCheck(p.Response.URL, p.Response.Headers) {
				t.robots = p.LoaderID
			}
		}
		if r := t.request(p.RequestID); r != nil {
			r.status, r.kind, r.got = p.Response.Status, p.Type, p.Response.Headers
			r.tls, r.kex = p.Response.SecurityDetails.Protocol, api.FirstOf(p.Response.SecurityDetails.KeyExchangeGroup, p.Response.SecurityDetails.KeyExchange)
		}
	case "Network.loadingFinished", "Network.loadingFailed":
		delete(t.inflight, p.RequestID)
		t.stirred = time.Now()
		if r := t.request(p.RequestID); r != nil {
			r.end, r.err = p.Timestamp, p.ErrorText
		}
	case "CSS.styleSheetAdded":
		if len(t.sheets) < 10000 {
			t.sheets[p.Header.StyleSheetID] = sheet{p.Header.SourceURL, p.Header.StartLine}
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
		t.b.Send(sid, "Security.handleCertificateError", map[string]any{"eventId": p.EventID, "action": do})
	case "Input.dragIntercepted":
		select {
		case t.drags <- p.Data:
		default: // a page's drag nobody asked for
		}
	}
}

// drop forgets what the page logged and loaded while the person drove. What came before
// is the agent's still. The caller holds the lock.
func (t *tab) drop() {
	t.console = t.console[:min(len(t.console), max(0, t.had[0]-t.dropped))]
	t.net = t.net[:min(len(t.net), max(0, t.had[1]-t.netGone))]
	for _, q := range t.net {
		q.talk = q.talk[:min(len(q.talk), max(0, q.had-q.lost))]
	}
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
		if q := t.net[i]; !t.inflight[q.id].IsZero() {
			out = append(out, strconv.Quote(api.Clip(q.url, 100)))
		}
	}
	if len(out) == 0 {
		return ": requests keep starting; wait for --text or a target instead"
	}
	return fmt.Sprintf(": %d still open, such as %s; wait for --text or a target instead", len(t.inflight), strings.Join(out, ", "))
}

// netURL is an address as the list of requests keeps it. A page can make one of megabytes.
func netURL(raw string) string { return api.Clip(bare(raw), 2000) }

// requested adds a request to the list, under t.mu.
func (t *tab) requested(q *netReq) {
	t.net = append(t.net, q)
	if len(t.net) > keep {
		t.netGone += len(t.net) - keep
		t.net = t.net[len(t.net)-keep:]
	}
}

func (t *tab) request(id string) *netReq {
	for i := len(t.net) - 1; i >= 0; i-- {
		if t.net[i].id == id {
			return t.net[i]
		}
	}
	return nil
}
