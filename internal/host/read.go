package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Abhijeet34/handwheel/internal/api"
	"github.com/Abhijeet34/handwheel/internal/cdp"
)

var reads = words("script html data snap text eval shot log net tabs cookies css perf audit")

// one resolves a target without needing it clickable, waiting for it to exist.
func (t *tab) one(ctx context.Context, target string) (node, error) {
	for {
		began := time.Now()
		n, err := t.locate(ctx, target)
		if err != nil && !errors.Is(err, cdp.ErrGone) && ctx.Err() != nil {
			return node{}, t.timeout(target, errNone) // cut off while looking: what was not found says more than the clock
		}
		if err == nil || !errors.Is(err, errNone) {
			return n, err
		}
		select {
		case <-ctx.Done():
			return node{}, t.timeout(target, errNone)
		case <-time.After(rest(began)):
		}
	}
}

func doSnap(ctx context.Context, s *session, o api.Options, _ *api.Call, r *api.Reply) error {
	t, err := s.page()
	if err != nil {
		return err
	}
	var root *node
	if len(o.Pos) == 1 {
		n, err := t.one(ctx, o.Pos[0])
		if err != nil {
			return err
		}
		root = &n
	}
	r.Page, _, err = t.snapshot(ctx, root, o.Has("i"), o.Has("urls"))
	if err == nil && root == nil && !o.Has("i") && !o.Has("urls") {
		lines := strings.Split(strings.TrimRight(r.Page, "\n"), "\n")
		t.mu.Lock()
		was := t.was
		t.was = lines
		t.mu.Unlock()
		if o.Has("changed") && was != nil {
			if r.Page = changes(was, lines); r.Page == "" {
				r.Text = "nothing changed"
			}
			return nil
		}
	} else if err == nil && o.Has("changed") {
		return api.Failf(api.ExitUsage, "--changed compares whole snapshots, so it takes no target, -i or --urls")
	}
	if err == nil && r.Page == "" {
		r.Text = "the page has nothing to show"
		if o.Has("i") {
			r.Text = "nothing here takes a ref; `handwheel snap` shows the words, and text:<words> names one"
		}
	}
	if errors.Is(err, errGone) {
		return api.Failf(api.ExitUsage, "%s is not in the accessibility tree: it is hidden or gone", o.Pos[0])
	}
	return err
}

// changing runs an action and prints what it changed, or the page it led to.
func (s *session) changing(ctx context.Context, r *api.Reply, do func() error) error {
	whole := func() (*tab, string, []string, error) {
		t, err := s.page()
		if err != nil {
			return nil, "", nil, err
		}
		text, _, err := t.snapshot(ctx, nil, false, false)
		lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
		t.mu.Lock()
		defer t.mu.Unlock()
		if err == nil {
			t.was = lines
		}
		return t, t.loader, lines, err
	}
	from, left, was, err := whole()
	if err != nil {
		return err
	}
	if err := do(); err != nil {
		return err
	}
	last := ""
	for began := time.Now(); ; {
		at, loader, now, err := whole()
		if err != nil {
			if ctx.Err() == nil && time.Since(began) < time.Second { // between two pages
				time.Sleep(50 * time.Millisecond)
				continue
			}
			t := "the page could not be read afterwards; `handwheel snap` tries again"
			r.Notes = append(r.Notes, t)
			return nil //nolint:nilerr // the action itself was done, and must not look as if it was not
		}
		if at != from || loader != left {
			r.Page = strings.Join(now, "\n")
			return nil
		}
		r.Page = changes(was, now)
		// The focus moves at once and what the action does comes later, so a move of the
		// focus alone does not end the wait, and anything else must hold still first.
		more := changes(unfocused(was), unfocused(now)) != ""
		if more && r.Page == last {
			return nil
		}
		last = r.Page
		if time.Since(began) > 600*time.Millisecond || ctx.Err() != nil {
			s.mu.Lock()
			t := s.active
			s.mu.Unlock()
			if !more && !t.hasNews() { // a download or a dialog is what it did, and its note says so
				r.Text = strings.TrimSpace(r.Text + " nothing else changed yet")
			}
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func unfocused(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = strings.Replace(l, " focused", "", 1)
	}
	return out
}

// changes lists the lines only one of two snapshots has (- and +), and those both have
// that moved (~): what stayed in order is the longest run of shared lines that did.
func changes(was, now []string) string {
	key := func(l string) string { return strings.TrimSpace(l) }
	left := func(a, b []string, sign string) (out []string) {
		n := map[string]int{}
		for _, l := range b {
			n[key(l)]++
		}
		for _, l := range a {
			k := key(l)
			if n[k]--; n[k] < 0 {
				out = append(out, sign+" "+l)
			}
		}
		return out
	}
	// Where each shared line of now stood before: the k-th "x" of now is the k-th "x" of was.
	at, seen := map[string][]int{}, map[string]int{}
	for i, l := range was {
		at[key(l)] = append(at[key(l)], i)
	}
	var pos, line []int
	for i, l := range now {
		k := key(l)
		if seen[k] < len(at[k]) {
			pos, line = append(pos, at[k][seen[k]]), append(line, i)
		}
		seen[k]++
	}
	// The longest increasing run of those places, by patience sorting.
	tops, back := []int{}, make([]int, len(pos))
	for i, p := range pos {
		j, _ := slices.BinarySearchFunc(tops, p, func(t, p int) int { return pos[t] - p })
		back[i] = -1
		if j > 0 {
			back[i] = tops[j-1]
		}
		if j == len(tops) {
			tops = append(tops, i)
		} else {
			tops[j] = i
		}
	}
	stayed := make([]bool, len(pos))
	if len(tops) > 0 {
		for k := tops[len(tops)-1]; k >= 0; k = back[k] {
			stayed[k] = true
		}
	}
	var moved []string
	for i, ok := range stayed {
		if !ok {
			moved = append(moved, "~ "+now[line[i]])
		}
	}
	return strings.Join(append(append(left(was, now, "-"), left(now, was, "+")...), moved...), "\n")
}

// deepText is what an element shows, with what its components draw in shadow trees of
// their own, which innerText leaves out. Those come after the text around them.
const deepText = `function deep(e) {
  const out = [e.innerText ?? '']
  for (const h of [e, ...e.querySelectorAll('*')]) {
    if (!h.shadowRoot || !h.checkVisibility()) continue
    for (const c of h.shadowRoot.children) if (!['style', 'script', 'link', 'template'].includes(c.localName)) out.push(deep(c))
  }
  return out.map((t) => t.trim()).filter(Boolean).join('\n')
}`

func doText(ctx context.Context, s *session, o api.Options, _ *api.Call, r *api.Reply) error {
	t, err := s.page()
	if err != nil {
		return err
	}
	if len(o.Pos) == 0 {
		r.Page, _, err = t.words(ctx, true)
		return err
	}
	n, err := t.one(ctx, o.Pos[0])
	if err != nil {
		return err
	}
	var got struct {
		Text   string
		Hidden bool
	}
	err = t.on(ctx, n, "function () { return { hidden: !this.checkVisibility({visibilityProperty: true}), text: 'value' in this && this.type !== 'password' && this.localName !== 'button' ? String(this.value) : ("+deepText+")(this) } }", &got)
	if r.Page = got.Text; got.Hidden {
		t.note("%s is hidden on the page", o.Pos[0])
	}
	return err
}

// words is the text of the page and of every frame in it that can be seen. Each is
// read in a world of its own, which a page's script cannot reach to change the answer.
// With heads, each frame's text comes under its address. whole is false when a frame
// that is still there could not be read: then words missing are not words gone.
func (t *tab) words(ctx context.Context, heads bool) (text string, whole bool, err error) {
	whole = true
	type tree struct {
		Frame       struct{ ID, URL string }
		ChildFrames []tree
	}
	var out []string
	for i, sid := range t.sessions() {
		var r struct{ FrameTree tree }
		if err := t.b.Call(ctx, sid, "Page.getFrameTree", nil, &r); err != nil {
			if i == 0 {
				return "", false, err
			}
			whole = whole && vanished(err)
			continue
		}
		var read func(f tree, top bool) error
		read = func(f tree, top bool) error {
			var w struct{ ExecutionContextID int }
			var e evalReply
			err := t.b.Call(ctx, sid, "Page.createIsolatedWorld", map[string]any{"frameId": f.Frame.ID, "worldName": "handwheel"}, &w)
			if err == nil {
				err = t.b.Call(ctx, sid, "Runtime.evaluate", map[string]any{"contextId": w.ExecutionContextID, "returnByValue": true,
					"expression": "document.body && innerWidth > 2 && innerHeight > 2 ? (" + deepText + ")(document.body) : ''"}, &e)
			}
			if err == nil && !top && e.ExceptionDetails != nil {
				err = e.err() // a frame that threw was not read
			}
			if err != nil && (top || ctx.Err() != nil) {
				return err
			}
			if err != nil {
				whole = whole && vanished(err)
				return nil
			}
			var text string
			if e.Result.Value != nil {
				if err := json.Unmarshal(e.Result.Value, &text); err != nil {
					return err
				}
			}
			if text = strings.TrimSpace(text); text != "" {
				if !top && heads {
					text = "frame " + api.Clip(f.Frame.URL, 200) + "\n" + text
				}
				out = append(out, text)
			}
			for _, c := range f.ChildFrames {
				if err := read(c, false); err != nil {
					return err
				}
			}
			return nil
		}
		if err := read(r.FrameTree, i == 0); err != nil {
			return "", false, err
		}
	}
	return strings.Join(out, "\n\n"), whole, nil
}

// vanished is whether a frame could not be read because it is no longer there.
func vanished(err error) bool {
	var e *cdp.Error
	return errors.As(err, &e) && (e.Code == -32001 || strings.Contains(strings.ToLower(e.Message), "not found") || strings.Contains(strings.ToLower(e.Message), "no frame"))
}

func doWait(ctx context.Context, s *session, o api.Options, _ *api.Call, _ *api.Reply) error {
	t, err := s.page()
	if err != nil {
		return err
	}
	what, ok := "", func() (bool, error) { return false, nil }
	switch {
	case o.Has("idle"):
		what = "the network to go quiet"
		began := time.Now()
		ok = func() (bool, error) {
			t.mu.Lock()
			defer t.mu.Unlock()
			// Counted from the question, too: what the last action sets off may not have begun.
			return !t.loading && len(t.inflight) == 0 && time.Since(t.quiet) > 500*time.Millisecond && time.Since(began) > 500*time.Millisecond, nil
		}
	case o.Has("url"):
		what = "the address to contain " + o.Flag["url"]
		ok = func() (bool, error) {
			t.mu.Lock()
			defer t.mu.Unlock()
			return strings.Contains(t.url, o.Flag["url"]), nil
		}
	case o.Has("text"):
		what = "the text " + strconv.Quote(o.Flag["text"])
		ok = func() (bool, error) {
			body, whole, err := t.words(ctx, false)
			if err != nil { // a page mid-navigation has nothing to read yet
				if errors.Is(err, cdp.ErrGone) {
					return false, err
				}
				return false, nil
			}
			has := strings.Contains(strings.Join(strings.Fields(body), " "), strings.Join(strings.Fields(o.Flag["text"]), " "))
			return has != o.Has("gone") && (has || whole), nil // words in a frame not read are not gone
		}
	case len(o.Pos) == 1 && o.Has("count"):
		want, err := strconv.Atoi(o.Flag["count"])
		if err != nil || want < 0 {
			return api.Failf(api.ExitUsage, "--count takes a number; got %s", o.Flag["count"])
		}
		what = fmt.Sprintf("%d of %s", want, o.Pos[0])
		ok = func() (bool, error) {
			n, err := t.count(ctx, o.Pos[0])
			return n == want, err
		}
	case len(o.Pos) == 1 && o.Has("value"):
		what = fmt.Sprintf("%s to hold %q", o.Pos[0], o.Flag["value"])
		ok = func() (bool, error) {
			n, err := t.locate(ctx, o.Pos[0])
			if errors.Is(err, errNone) || errors.Is(err, errGone) {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			var v string
			if err := t.on(ctx, n, "function () { return 'value' in this && this.localName !== 'button' ? String(this.value) : this.innerText }", &v); err != nil {
				return false, nil //nolint:nilerr // gone in between: asked again
			}
			return strings.Contains(strings.Join(strings.Fields(v), " "), strings.Join(strings.Fields(o.Flag["value"]), " ")), nil
		}
	case len(o.Pos) == 1:
		what = o.Pos[0]
		ok = func() (bool, error) {
			n, err := t.locate(ctx, o.Pos[0])
			vis := false
			if err == nil {
				err = t.on(ctx, n, "function () { return this.checkVisibility({visibilityProperty: true}) }", &vis)
			}
			if x := (*api.Fail)(nil); errors.As(err, &x) && x.Many { // any of them will do, as nothing is done to it
				vis, err = true, nil
				if !roleForm.MatchString(o.Pos[0]) {
					q, _ := json.Marshal(o.Pos[0])
					err = t.eval(ctx, "[...document.querySelectorAll("+string(q)+")].some((e) => e.checkVisibility({visibilityProperty: true}))", &vis)
				}
			}
			// A page that does not answer has not lost the element.
			if errors.Is(err, errNone) || errors.Is(err, errGone) || ctx.Err() == nil && errors.As(err, new(*api.Fail)) && refForm.MatchString(o.Pos[0]) {
				return o.Has("gone"), nil
			}
			return vis != o.Has("gone"), err
		}
	default:
		return api.Failf(api.ExitUsage, "usage: handwheel %s", api.Commands["wait"].Use)
	}
	for {
		began := time.Now()
		done, err := ok()
		if done && err == nil {
			return nil
		}
		if err != nil && ctx.Err() == nil {
			var js *jsError
			if !errors.As(err, &js) { // a page mid-navigation throws; a refused target does not
				return err
			}
		}
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) && t.answers() {
				gone := ""
				if o.Has("gone") {
					gone = " to go"
				}
				busy := ""
				if o.Has("idle") {
					busy = t.waiting()
				}
				return api.Failf(api.ExitTimeout, "waited for %s%s; it did not happen%s", what, gone, busy)
			}
			return ctx.Err()
		case <-time.After(rest(began)):
		}
	}
}

func doHTML(ctx context.Context, s *session, o api.Options, _ *api.Call, r *api.Reply) error {
	t, err := s.page()
	if err != nil {
		return err
	}
	if len(o.Pos) == 0 {
		return t.apart(ctx, "document.documentElement.outerHTML", &r.Page)
	}
	n, err := t.one(ctx, o.Pos[0])
	if err != nil {
		return err
	}
	return t.on(ctx, n, "function () { return this.nodeType === 1 ? this.outerHTML : this.textContent }", &r.Page)
}

func doEval(ctx context.Context, s *session, o api.Options, _ *api.Call, r *api.Reply) error {
	o.Script = true
	return act(ctx, s, o, func(t *tab) (err error) { r.Page, err = t.evalText(ctx, o.Pos[0]); return err })
}

func doShot(ctx context.Context, s *session, o api.Options, _ *api.Call, r *api.Reply) error {
	t, err := s.page()
	if err != nil {
		return err
	}
	format := map[string]string{".png": "png", ".jpg": "jpeg", ".jpeg": "jpeg", ".webp": "webp", ".pdf": "pdf"}[strings.ToLower(filepath.Ext(o.Pos[0]))]
	if format == "" {
		return api.Failf(api.ExitUsage, "a shot is a .png, .jpg, .webp or .pdf file; got %s", o.Pos[0])
	}
	if o.Has("refs") {
		clean, err := t.label(ctx)
		defer clean()
		if err != nil {
			return err
		}
	}
	r.File, err = t.shot(ctx, format, o.Flag["target"], o.Has("full"))
	return err
}

func doLog(_ context.Context, s *session, o api.Options, _ *api.Call, r *api.Reply) error {
	t, err := s.page()
	if err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []string
	for _, l := range t.console {
		if !o.Has("errors") || strings.HasPrefix(l, "error") || strings.HasPrefix(l, "exception") || strings.HasPrefix(l, "assert") {
			out = append(out, l)
		}
	}
	r.Page = strings.Join(out, "\n")
	r.Text = fmt.Sprintf("%d lines", len(out))
	if t.dropped > 0 {
		r.Text += fmt.Sprintf("; %d older ones dropped", t.dropped)
	}
	return nil
}

func doNet(ctx context.Context, s *session, o api.Options, _ *api.Call, r *api.Reply) error {
	t, err := s.page()
	if err != nil {
		return err
	}
	t.mu.Lock()
	reqs, gone := append([]*netReq{}, t.net...), t.netGone
	t.mu.Unlock()
	if len(o.Pos) == 1 {
		n, err := strconv.Atoi(o.Pos[0])
		if n -= gone; err != nil || n < 1 || n > len(reqs) {
			return api.Failf(api.ExitUsage, "there is no request %s; `handwheel net` lists %d to %d", o.Pos[0], gone+1, gone+len(reqs))
		}
		q := reqs[n-1]
		t.mu.Lock()
		r.Text = strings.TrimSpace(fmt.Sprintf("%q %s %s", q.method, api.FirstOf(strings.TrimPrefix(q.err, "net::"), strconv.Itoa(q.status)), sealed(q.tls, q.kex)))
		t.mu.Unlock()
		var b struct {
			Body          string
			Base64Encoded bool
		}
		for _, sid := range t.sessions() {
			if err = t.b.Call(ctx, sid, "Network.getResponseBody", map[string]any{"requestId": reqs[n-1].id}, &b); err == nil {
				break
			}
		}
		if err != nil {
			r.Text += "; the browser kept no body"
			return nil
		}
		if b.Base64Encoded {
			r.Text += fmt.Sprintf(", a binary body of about %d bytes", len(b.Body)*3/4)
			return nil
		}
		r.Page = b.Body
		return nil
	}
	var out []string
	s.mu.Lock()
	blocked := maps.Clone(s.seen)
	s.mu.Unlock()
	t.mu.Lock()
	for i, q := range reqs {
		bad := (q.err != "" && !q.saved) || q.status >= 400
		if o.Has("failed") && !bad {
			continue
		}
		state := api.FirstOf(strings.TrimPrefix(q.err, "net::"), strconv.Itoa(q.status))
		if why := blocked[hostOf(q.url)]; why != "" && q.err != "" {
			state = "blocked (" + why + ")"
		} else if q.saved {
			state = "downloaded"
		} else if q.status == 0 && q.err == "" {
			state = "pending"
		}
		ms := ""
		if q.end > q.start {
			ms = fmt.Sprintf(" %.0fms", (q.end-q.start)*1000)
		}
		out = append(out, fmt.Sprintf("%d %s %s %s %s%s", gone+i+1, q.method, state, strings.ToLower(q.kind), api.Clip(q.url, 200), ms))
	}
	t.mu.Unlock()
	r.Page, r.Text = strings.Join(out, "\n"), fmt.Sprintf("%d requests", len(out))
	if gone > 0 {
		r.Text += fmt.Sprintf("; %d older ones dropped", gone)
	}
	return nil
}

// sealed says how a response was protected on its way, and whether traffic
// recorded today stays secret from a quantum computer built later.
func sealed(tls, kex string) string {
	if tls == "" {
		return "not encrypted, or from a cache"
	}
	if strings.Contains(kex, "MLKEM") {
		return tls + " " + kex + ", quantum safe key exchange"
	}
	return tls + " " + kex + ", key exchange not quantum safe: the server or the browser offers none"
}

func doTabs(_ context.Context, s *session, _ api.Options, _ *api.Call, r *api.Reply) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for i, t := range s.tabs {
		t.mu.Lock()
		mark := " "
		if t == s.active {
			mark = "*"
		}
		out = append(out, fmt.Sprintf("%s%d %s %q", mark, i+1, api.Clip(t.url, 200), api.Clip(t.title, 100)))
		t.mu.Unlock()
	}
	r.Page = strings.Join(out, "\n")
	return nil
}

func doTab(_ context.Context, s *session, o api.Options, _ *api.Call, _ *api.Reply) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, err := strconv.Atoi(o.Pos[0])
	if err != nil || n < 1 || n > len(s.tabs) {
		return api.Failf(api.ExitUsage, "there is no tab %s; this session has %d", o.Pos[0], len(s.tabs))
	}
	s.active = s.tabs[n-1]
	return nil
}

func doClose(_ context.Context, s *session, _ api.Options, _ *api.Call, _ *api.Reply) error {
	t, err := s.page()
	if err != nil {
		return err
	}
	s.closeTab(t)
	return nil
}

func (s *session) closeTab(t *tab) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	t.b.Call(ctx, "", "Target.closeTarget", map[string]any{"targetId": t.id}, nil) //nolint:errcheck // a crashed tab is dropped below either way
	s.dropTab(t)
}
