package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Abhijeet34/handwheel/internal/api"
	"github.com/Abhijeet34/handwheel/internal/cdp"
	"github.com/Abhijeet34/handwheel/internal/egress"
	"github.com/Abhijeet34/handwheel/internal/signin"
)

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
	if t.b.Call(ctx, "", "Target.getTargetInfo", map[string]any{"targetId": t.id}, &r) != nil {
		return "", false
	}
	// A page without a title gets its address for one, which is not what it says of itself.
	return r.TargetInfo.Title, r.TargetInfo.Title != "" && !strings.HasSuffix(r.TargetInfo.URL, r.TargetInfo.Title)
}

// noneOwn has a test, which has no second machine, meet a bad certificate on this one.
var noneOwn atomic.Bool

// isOwn is a name that always means this machine.
func isOwn(h string) bool { return !noneOwn.Load() && egress.OwnName(h) }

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
	return &jsError{api.FirstOf(e.Exception.Description, string(e.Exception.Value), e.Text)}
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
	if err := t.b.Call(ctx, n.sid, "DOM.resolveNode", map[string]any{"backendNodeId": n.backend, "objectGroup": "hw"}, &obj); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, cdp.ErrGone) {
			return err
		}
		return errGone
	}
	defer t.b.Send(n.sid, "Runtime.releaseObject", map[string]any{"objectId": obj.Object.ObjectID}) // nothing here needs its answer
	list := make([]map[string]any, 0, len(args))
	for _, a := range args {
		list = append(list, map[string]any{"value": a})
	}
	var r evalReply
	err := t.b.Call(ctx, n.sid, "Runtime.callFunctionOn", map[string]any{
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

var errClosed = api.Failf(api.ExitHost, "the page closed itself; `handwheel tabs` lists what is open")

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
	t.status, t.badCert, t.asking = 0, "", ""
	left := t.loader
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
			return api.Failf(api.ExitHost, "%s asks for a name and password: `handwheel open https://name:password@host/`; no result or log repeats them", bare(to))
		}
		t.mu.Lock()
		bad := t.badCert
		t.mu.Unlock()
		if bad != "" {
			return api.Failf(api.ExitHost, "%s did not load: its certificate is not valid (%s)", bare(to), strings.TrimPrefix(bad, "net::"))
		}
		if r.ErrorText == "net::ERR_ABORTED" {
			t.note("the page did not change: that address began a download or sent nothing")
			return nil
		}
		return api.Failf(api.ExitHost, "%s did not load: %s", bare(to), strings.TrimPrefix(r.ErrorText, "net::"))
	}
	if r.LoaderID == "" {
		return nil // within the same document
	}
	// The page may move on by itself before it has loaded: any page after the one left will do.
	err := t.until(ctx, func() bool { return t.loaded == r.LoaderID || t.loader != left && t.usable() })
	t.mu.Lock()
	arrived, loading := t.loader != left, t.loading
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

// checking says whether the page is a check for robots in place of the one asked for.
func (t *tab) checking() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.robots != "" && t.robots == t.loader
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
		if strings.EqualFold(k, "cf-mitigated") && v == "challenge" || strings.EqualFold(k, "x-amzn-waf-action") {
			return true
		}
	}
	return strings.HasPrefix(at, "https://www.google.com/sorry/")
}

// peopleCheck names the puzzle a frame holds, if it is one a visitor sees.
func peopleCheck(at string) string {
	u, err := url.Parse(at)
	if err != nil {
		return ""
	}
	host := u.Hostname()
	switch {
	case (host == "www.google.com" || host == "www.recaptcha.net") && strings.HasPrefix(u.Path, "/recaptcha/") && strings.HasSuffix(u.Path, "/anchor") && u.Query().Get("size") != "invisible":
		return "reCAPTCHA"
	case host == "hcaptcha.com" || strings.HasSuffix(host, ".hcaptcha.com"):
		return "hCaptcha"
	case host == "challenges.cloudflare.com":
		return "Cloudflare Turnstile"
	}
	return ""
}

// until polls a condition over the tab's event state, under its lock.
func (t *tab) until(ctx context.Context, ok func() bool) error {
	for {
		t.mu.Lock()
		done, crashed, gone := ok(), t.crashed, t.gone
		t.mu.Unlock()
		switch {
		case crashed:
			return api.Failf(api.ExitCrashed, "the page crashed; `handwheel open <url>` starts it again")
		case done:
			return nil
		case gone:
			return errClosed
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.b.Done:
			return cdp.ErrGone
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
	if (err != nil || loading) && !errors.Is(err, errClosed) {
		t.note("%s", errPartial)
	}
}

// settle gives an action's consequences a moment: if it started a navigation or
// opened a window, that page's load is part of the action. One it has asked for is
// given 3 seconds to start, as a slow machine may take that long to send a form.
func (t *tab) settle(ctx context.Context, navs, opens, wants int) {
	// One turn of the page first: what its script has put off until after itself, such as
	// sending a form, has then begun, however slow the machine. A page says that it wants to
	// navigate or open a window on the same wire as this answer and before it, so a page
	// that has said nothing by now is not waited for.
	c, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	t.eval(c, "new Promise(r => setTimeout(r))", nil) //nolint:errcheck // a page that has moved on, or is busy, has no turn to give
	cancel()
	for began := time.Now(); ; time.Sleep(5 * time.Millisecond) {
		t.mu.Lock()
		moved, opened, wanted := t.navs != navs, t.opens != opens, t.wants != wants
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
		if !wanted || ctx.Err() != nil || time.Since(began) > 3*time.Second {
			return
		}
	}
}

// address accepts what a person would type. A file: page is refused: this host
// can read files a sandboxed agent cannot, and the page would hand them over.
func address(raw string) (string, error) {
	low := strings.ToLower(strings.TrimSpace(raw))
	if low == "about:blank" {
		return low, nil
	}
	if !strings.Contains(low, "://") {
		host, _, _ := strings.Cut(low, "/")
		name, _, err := net.SplitHostPort(host)
		if err != nil {
			name = host
		}
		if strings.Contains(host, ":") && err != nil || strings.HasPrefix(low, "javascript:") || strings.HasPrefix(low, "data:") || strings.HasPrefix(low, "file:") {
			return "", api.Failf(api.ExitUsage, "only http and https pages open; got %s", shown(raw))
		}
		scheme := "https://"
		if name == "localhost" || egress.IsLoopback(name) {
			scheme = "http://"
		}
		raw = scheme + strings.TrimSpace(raw)
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		hint := ""
		if strings.HasPrefix(low, "file:") {
			hint = "; serve the folder, for instance with `python3 -m http.server --bind 127.0.0.1`"
		}
		return "", api.Failf(api.ExitUsage, "only http and https pages open; got %s%s", shown(raw), hint)
	}
	return u.String(), nil
}

// shown is an address as an error may repeat it.
func shown(raw string) string {
	if strings.Contains(raw, "@") {
		return "one with a name or password that cannot be read; write % and the like as %25"
	}
	return api.Clip(raw, 100)
}

func doOpen(ctx context.Context, s *session, o api.Options, _ *api.Call, r *api.Reply) error {
	to, err := address(o.Pos[0])
	if err != nil {
		return err
	}
	s.mu.Lock()
	headed, fresh := s.headed, s.b == nil || !s.b.alive()
	s.mu.Unlock()
	if o.Has("headed") {
		headed = true
	} else if o.Has("headless") {
		headed = false
	}
	// All of it is checked before any of it is applied: a limit cannot be taken back.
	var ports []int
	if v := o.Flag["local"]; v != "" {
		for _, ps := range strings.Split(v, ",") {
			p, err := strconv.Atoi(strings.TrimSpace(ps))
			if err != nil || p < 1 || p > 65535 {
				return api.Failf(api.ExitUsage, "--local takes port numbers such as 8000,9000; got %s", v)
			}
			ports = append(ports, p)
		}
	}
	var deny []string
	if v, ok := o.Flag["deny"]; ok {
		if deny, err = egress.DenyList(strings.Split(v, ",")); err != nil {
			return err
		}
		if u, _ := url.Parse(to); slices.ContainsFunc(deny, func(d string) bool { return egress.MatchHost(d, egress.CleanHost(u.Hostname())) }) {
			return api.Failf(api.ExitUsage, "--deny %s keeps out %s, the page to open", v, u.Hostname())
		}
	}
	if a, ok := o.Flag["allow"]; ok {
		u, _ := url.Parse(to) // address() has parsed it once
		if to != "about:blank" && !slices.ContainsFunc(strings.Split(a, ","), func(p string) bool {
			return egress.MatchHost(egress.CleanHost(strings.TrimSpace(p)), egress.CleanHost(u.Hostname()))
		}) {
			return api.Failf(api.ExitUsage, "--allow %s leaves out %s, the page to open; nothing was limited", a, u.Hostname())
		}
		if err := s.pol.Restrict(strings.Split(a, ",")); err != nil {
			return err
		}
		s.h.remember(s)
		s.mu.Lock()
		eg := s.eg
		s.mu.Unlock()
		if eg != nil {
			eg.HangUp() // a connection made before the limit must pass it too
		}
	}
	if u, err := url.Parse(to); err == nil && isOwn(u.Hostname()) {
		_, ps, _ := net.SplitHostPort(hostOf(to))
		if p, err := strconv.Atoi(ps); err == nil {
			s.pol.UseLocal(p)
		}
	}
	for _, p := range ports {
		s.pol.UseLocal(p)
	}
	if deny != nil {
		if err := s.pol.Deny(deny); err != nil {
			return err
		}
		s.mu.Lock()
		eg := s.eg
		s.mu.Unlock()
		if eg != nil {
			eg.HangUp() // a connection made before must pass it too
		}
	}
	if err := s.connect(ctx, headed); err != nil {
		return err
	}
	t, err := s.page()
	if err != nil || o.Has("new") || fresh {
		if t, err = s.newTab(ctx); err != nil {
			return err
		}
	}
	t.mu.Lock()
	lost := t.crashed
	t.mu.Unlock()
	if _, open := s.pol.Patterns(); fresh && open {
		t.note("this session may reach any public host; `--allow host,*.host` on open limits it, for good")
	}
	if !lost && !t.answers() {
		// A looping script holds the page's process, and with it any new page of the
		// same site. This stops the script; only if that fails is the tab replaced.
		c, done := context.WithTimeout(ctx, 2*time.Second)
		t.call(c, "Runtime.terminateExecution", nil, nil) //nolint:errcheck // answers() is the test of it
		done()
		lost = !t.answers()
	}
	if lost {
		t.s.closeTab(t)
		if t, err = s.newTab(ctx); err != nil {
			return err
		}
	}
	s.mu.Lock()
	moving := s.moving
	s.moving = signin.State{}
	s.mu.Unlock()
	settled, err := t.lend(ctx, moving)
	defer settled()
	if err != nil {
		return err
	}
	if o.Has("signed-in") {
		settled, err := t.signIn(ctx, api.SiteOf(to))
		defer settled()
		if err != nil {
			return err
		}
	} else if fresh && signin.For(api.SiteOf(to)) != "" {
		t.note("a person keeps a sign-in for %s; `handwheel open %s --signed-in` uses it", api.SiteOf(to), api.SiteOf(to))
	}
	s.mu.Lock()
	delete(s.seen, hostOf(to)) // asked for by name, so say again that it is blocked
	delete(s.dead, hostOf(to))
	s.mu.Unlock()
	err = t.navigate(ctx, to)
	t.mu.Lock()
	accepted := t.status == http.StatusAccepted && t.robots != t.loader
	t.mu.Unlock()
	if accepted { // "accepted", and a page with a script and no words: the real one comes later
		var blank bool
		if t.apart(ctx, "!!document.scripts.length && !document.body?.innerText.trim()", &blank) == nil && blank {
			t.mu.Lock()
			if t.status == http.StatusAccepted {
				t.robots = t.loader
			}
			t.mu.Unlock()
		}
	}
	if t.checking() && ctx.Err() == nil { // most let a real browser through by themselves
		c, cancel := context.WithTimeout(ctx, 6*time.Second)
		if t.until(c, func() bool { return t.robots != t.loader && t.usable() }) == nil {
			err = nil
		}
		cancel()
	}
	if t.checking() {
		t.note("%s", "this is the site's check for robots, not the page you asked for; `handwheel wait` for what lies behind it, try `open <url> --headed`, or `handwheel ask` a person to pass it")
	}
	t.mu.Lock()
	r.Text = ""
	if t.status != 0 && t.status != 200 {
		r.Text = fmt.Sprintf("HTTP %d", t.status)
	}
	status, at, asking := t.status, t.url, t.asking
	t.mu.Unlock()
	if status == http.StatusForbidden || status == http.StatusBadGateway || (err != nil && strings.Contains(err.Error(), "ERR_TUNNEL_CONNECTION_FAILED")) {
		for _, u := range []string{hostOf(to), hostOf(asking), hostOf(at)} {
			s.mu.Lock()
			blocked, why := s.seen[u], s.dead[u]
			s.mu.Unlock()
			if blocked != "" {
				return api.Failf(api.ExitBlocked, "%q is blocked for this session (%s); a person can allow it in the console", u, blocked)
			}
			if why != "" {
				return api.Failf(api.ExitHost, "%q could not be reached: %s", u, why)
			}
		}
	}
	if err == nil {
		if say := t.wordless(); say != "" {
			t.note("%s", say)
		}
	}
	if errors.Is(err, errPartial) {
		r.Text = errPartial.Error()
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) && t.answers() {
		return api.Failf(api.ExitTimeout, "%s sent nothing in time; the page did not change", hostOf(to))
	}
	return err
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return net.JoinHostPort(egress.CleanHost(u.Hostname()), api.FirstOf(u.Port(), map[string]string{"http": "80", "https": "443"}[u.Scheme]))
}

func doHistory(by int) func(context.Context, *session, api.Options, *api.Call, *api.Reply) error {
	return func(ctx context.Context, s *session, o api.Options, _ *api.Call, _ *api.Reply) error {
		return act(ctx, s, o, func(t *tab) error { return t.moved(ctx, func() error { return t.history(ctx, by) }) })
	}
}

// moved runs a command that must change the page, and waits for it to begin to.
func (t *tab) moved(ctx context.Context, do func() error) error {
	t.mu.Lock()
	navs, at := t.navs, t.url
	t.mu.Unlock()
	if err := do(); err != nil {
		return err
	}
	c, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := t.until(c, func() bool { return t.navs != navs || t.url != at }); err != nil && ctx.Err() == nil && c.Err() != nil {
		t.note("the page has not moved yet")
		return nil
	} else if err != nil {
		return err
	}
	t.finish(ctx, t.usable)
	return ctx.Err()
}

func (t *tab) history(ctx context.Context, by int) error {
	var h struct {
		CurrentIndex int
		Entries      []struct{ ID int }
	}
	if err := t.call(ctx, "Page.getNavigationHistory", nil, &h); err != nil {
		return err
	}
	i := h.CurrentIndex + by
	if i < 0 || i >= len(h.Entries) {
		return api.Failf(api.ExitUsage, "there is nothing to go to that way")
	}
	return t.call(ctx, "Page.navigateToHistoryEntry", map[string]any{"entryId": h.Entries[i].ID}, nil)
}

func doReload(ctx context.Context, s *session, o api.Options, _ *api.Call, _ *api.Reply) error {
	return act(ctx, s, o, func(t *tab) error { return t.moved(ctx, func() error { return t.call(ctx, "Page.reload", nil, nil) }) })
}
