package host

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Abhijeet34/handwheel/internal/api"
)

// Commands for working on a page, rather than with it.

// mock answers the requests of a page in place of their server.
type mock struct {
	part   string
	status int
	body   string
	block  bool
}

func doMock(ctx context.Context, s *session, o api.Options, _ *api.Call, r *api.Reply) error {
	t, err := s.page()
	if err != nil {
		return err
	}
	if o.Has("clear") {
		t.mu.Lock()
		t.mocks = nil
		t.mu.Unlock()
		return t.call(ctx, "Fetch.disable", nil, nil)
	}
	if len(o.Pos) == 0 || o.Pos[0] == "" {
		return api.Failf(api.ExitUsage, "usage: handwheel %s", api.Commands["mock"].Use)
	}
	m := mock{part: o.Pos[0], status: 200, body: o.Flag["body"], block: o.Has("block")}
	if v, ok := o.Flag["status"]; ok {
		if m.status, err = strconv.Atoi(v); err != nil || m.status < 200 || m.status > 599 {
			return api.Failf(api.ExitUsage, "--status takes a number from 200 to 599; got %s", v)
		}
	}
	if m.block && (m.body != "" || o.Has("status")) {
		return api.Failf(api.ExitUsage, "--block sends no answer, so it takes no --status or --body")
	}
	t.mu.Lock()
	size := len(m.body)
	for _, x := range t.mocks {
		size += len(x.body)
	}
	full := len(t.mocks) >= 100 || size > 10<<20
	if !full {
		t.mocks = append([]mock{m}, t.mocks...) // the latest wins
	}
	t.mu.Unlock()
	if full {
		return api.Failf(api.ExitUsage, "a tab takes 100 mocks and 10 MB of answers; `handwheel mock --clear` starts again")
	}
	r.Text = "requests of this tab are answered here until `handwheel mock --clear`"
	return t.call(ctx, "Fetch.enable", map[string]any{"patterns": []map[string]string{{"urlPattern": "*"}}}, nil)
}

// answerMock settles one held request. A body goes only to a page's own fetches: a
// document or script made up here could outlive the tab, as a service worker.
func (t *tab) answerMock(id, at, kind, frame, origin string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	t.mu.Lock()
	var m *mock
	for i := range t.mocks {
		if strings.Contains(at, t.mocks[i].part) && (t.mocks[i].body == "" || frame == t.frame && (kind == "XHR" || kind == "Fetch")) {
			m = &t.mocks[i]
			break
		}
	}
	t.mu.Unlock()
	if m != nil && m.body != "" {
		t.s.scripted(t) // the page may run what it is sent
	}
	t.s.mu.Lock()
	human := t.s.human
	t.s.mu.Unlock()
	method, p := "Fetch.continueRequest", map[string]any{"requestId": id}
	switch {
	case m == nil || human:
	case m.block:
		method, p["errorReason"] = "Fetch.failRequest", "BlockedByClient"
	default:
		method = "Fetch.fulfillRequest"
		form := "text/plain; charset=utf-8"
		if json.Valid([]byte(m.body)) {
			form = "application/json"
		}
		p["responseCode"], p["body"] = m.status, base64.StdEncoding.EncodeToString([]byte(m.body))
		p["responsePhrase"] = api.FirstOf(http.StatusText(m.status), "Mocked")
		p["responseHeaders"] = []map[string]string{
			{"name": "Content-Type", "value": form}, {"name": "Cache-Control", "value": "no-store"},
			{"name": "Access-Control-Allow-Origin", "value": api.FirstOf(origin, "*")}, {"name": "Access-Control-Allow-Credentials", "value": "true"}}
	}
	t.call(ctx, method, p, nil) //nolint:errcheck // the page may have given the request up
}

// doCookies says which cookies there are, never what they hold: a value is a sign-in.
func doCookies(ctx context.Context, s *session, o api.Options, _ *api.Call, r *api.Reply) error {
	t, err := s.page()
	if err != nil {
		return err
	}
	s.mu.Lock()
	id := s.ctxID
	s.mu.Unlock()
	if o.Has("clear") {
		return t.b.Call(ctx, "", "Storage.clearCookies", map[string]any{"browserContextId": id}, nil)
	}
	var c struct {
		Cookies []struct {
			Name, Domain, Path, SameSite string
			Expires                      float64
			HTTPOnly, Secure, Session    bool
		}
	}
	if err := t.b.Call(ctx, "", "Storage.getCookies", map[string]any{"browserContextId": id}, &c); err != nil {
		return err
	}
	var b strings.Builder
	for _, k := range c.Cookies {
		ends := "ends with the session"
		if !k.Session {
			ends = "until " + time.Unix(int64(k.Expires), 0).UTC().Format("2006-01-02 15:04") + "Z"
		}
		fmt.Fprintf(&b, "%s%s %s %s", k.Domain, k.Path, api.Clip(k.Name, 100), ends)
		for _, f := range []struct {
			on   bool
			word string
		}{{k.Secure, "secure"}, {k.HTTPOnly, "httponly"}, {k.SameSite != "", "samesite=" + strings.ToLower(k.SameSite)}} {
			if f.on {
				b.WriteString(" " + f.word)
			}
		}
		b.WriteString("\n")
	}
	if r.Page = b.String(); r.Page == "" {
		r.Text = "no cookies"
	}
	return nil
}

// The browser's own measurements, from its buffers, so nothing has to be reloaded.
const timings = `(async () => {
  const seen = {}
  const watch = (type) => new Promise((done) => {
    try { const o = new PerformanceObserver((l) => { (seen[type] ||= []).push(...l.getEntries()) }); o.observe({ type, buffered: true, durationThreshold: 16 }) } catch {}
    setTimeout(done, 120)
  })
  await Promise.all(['largest-contentful-paint', 'layout-shift', 'longtask', 'event'].map(watch))
  const n = performance.getEntriesByType('navigation')[0] || {}, all = performance.getEntriesByType('resource')
  const ms = (v) => v ? Math.round(v) + ' ms' : 'none yet', out = []
  const lcp = (seen['largest-contentful-paint'] || []).at(-1)
  const shifts = (seen['layout-shift'] || []).filter((s) => !s.hadRecentInput)
  let cls = 0, run = 0, first = 0, last = 0
  for (const s of shifts) {
    if (run && s.startTime - last < 1000 && s.startTime - first < 5000) run += s.value; else { run = s.value; first = s.startTime }
    last = s.startTime; cls = Math.max(cls, run)
  }
  const name = (e) => e && e.localName ? '<' + e.localName + (e.id ? '#' + e.id : '') + '>' : ''
  out.push('first byte ' + ms(n.responseStart), 'first paint ' + ms(performance.getEntriesByName('first-contentful-paint')[0]?.startTime))
  out.push('largest paint ' + ms(lcp?.startTime) + ' ' + name(lcp?.element) + ' (good: under 2500 ms)')
  out.push('document ready ' + ms(n.domContentLoadedEventEnd), 'loaded ' + ms(n.loadEventEnd))
  out.push('layout shift ' + cls.toFixed(3) + ' (good: under 0.1)')
  const slow = Math.max(0, ...(seen.event || []).filter((e) => e.interactionId).map((e) => e.duration))
  out.push('slowest interaction ' + ms(slow) + ' (good: under 200 ms)')
  const long = seen.longtask || []
  out.push('tasks over 50 ms: ' + long.length + ', ' + Math.round(long.reduce((a, t) => a + t.duration, 0)) + ' ms in all')
  const size = (n.transferSize || 0) + all.reduce((a, r) => a + r.transferSize, 0)
  out.push(all.length + 1 + ' requests, ' + Math.round(size / 1024) + ' KB over the network')
  out.push(document.querySelectorAll('*').length + ' elements, ' + Math.round((performance.memory?.usedJSHeapSize || 0) / 1048576) + ' MB of script memory')
  for (const r of all.sort((a, b) => b.duration - a.duration).slice(0, 3)) out.push('slow: ' + Math.round(r.duration) + ' ms ' + r.name.split('?')[0].slice(0, 160))
  return out.join('\n')
})()`

func doPerf(ctx context.Context, s *session, _ api.Options, _ *api.Call, r *api.Reply) error {
	t, err := s.page()
	if err != nil {
		return err
	}
	return t.apart(ctx, timings, &r.Page)
}

// What the accessibility tree cannot tell: text too faint to read, and what the
// document itself lacks.
const faint = `(() => {
  const c = document.createElement('canvas').getContext('2d', { willReadFrequently: true })
  const rgba = (v) => { c.clearRect(0, 0, 1, 1); c.fillStyle = v; c.fillRect(0, 0, 1, 1); return [...c.getImageData(0, 0, 1, 1).data] }
  const over = (a, b) => [0, 1, 2].map((i) => a[i] * a[3] / 255 + b[i] * (1 - a[3] / 255))
  const lum = (p) => { const [r, g, b] = p.map((v) => (v /= 255) <= .04045 ? v / 12.92 : ((v + .055) / 1.055) ** 2.4); return .2126 * r + .7152 * g + .0722 * b }
  const out = [], low = [], done = new Set(); let unsure = 0
  const at = (e) => { const r = e.getBoundingClientRect(); return [r.left, r.top, r.right, r.bottom] }
  const pictures = [...document.querySelectorAll('*')].filter((e) => ['img', 'video', 'canvas', 'picture'].includes(e.localName) || getComputedStyle(e).backgroundImage !== 'none').slice(0, 2000).map((e) => [e, at(e)])
  const overPicture = (e) => { const [l, t, r, b] = at(e); return pictures.some(([p, q]) => !e.contains(p) && q[0] < r && q[2] > l && q[1] < b && q[3] > t) }
  if (!document.documentElement.lang) out.push('the document has no lang')
  if (!document.title.trim()) out.push('the document has no title')
  if (!document.querySelector('meta[name=viewport]')) out.push('the document has no viewport meta, so phones shrink it')
  const ids = {}; for (const e of document.querySelectorAll('[id]')) ids[e.id] = (ids[e.id] || 0) + 1
  for (const k in ids) if (k && ids[k] > 1) out.push('the id ' + JSON.stringify(k.slice(0, 60)) + ' is used ' + ids[k] + ' times')
  let level = 0
  for (const h of document.querySelectorAll('h1,h2,h3,h4,h5,h6')) { if (!h.checkVisibility()) continue; const n = +h.localName[1]; if (level && n > level + 1) out.push('a heading jumps from h' + level + ' to h' + n + ': ' + JSON.stringify(h.innerText.trim().slice(0, 60))); level = n }
  const walk = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT)
  for (let i = 0; i < 20000 && walk.nextNode();) {
    i++
    const e = walk.currentNode.parentElement
    if (!walk.currentNode.data.trim() || done.has(e) || !e.checkVisibility({ opacityProperty: true, visibilityProperty: true }) || e.closest(':disabled,[aria-disabled=true],[aria-hidden=true]')) continue
    done.add(e)
    const box = e.getBoundingClientRect(); if (box.width < 2 || box.height < 2) continue
    const layers = []; let sure = true
    for (let n = e; n; n = n.parentElement) { const s = getComputedStyle(n); if (s.backgroundImage !== 'none' || s.opacity !== '1') { sure = false; break } const b = rgba(s.backgroundColor); layers.push(b); if (b[3] === 255) break }
    if (!sure || overPicture(e)) { unsure++; continue }
    const back = layers.reverse().reduce((b, a) => over(a, b), [255, 255, 255]), s = getComputedStyle(e)
    const [x, y] = [lum(over(rgba(s.color), back)), lum(back)].sort((a, b) => b - a), ratio = (x + .05) / (y + .05)
    const px = parseFloat(s.fontSize), need = px >= 24 || px >= 18.66 && +s.fontWeight >= 700 ? 3 : 4.5
    if (ratio < need - .005) low.push('contrast ' + ratio.toFixed(2) + ', needs ' + need + ': ' + JSON.stringify(e.innerText.trim().slice(0, 60)) + ' <' + e.localName + (e.classList[0] ? '.' + e.classList[0] : '') + '>')
  }
  if (unsure) low.push('not measured: ' + unsure + ' texts over a picture, a gradient or with transparency; look at a shot')
  return [out, low]
})()`

func doAudit(ctx context.Context, s *session, _ api.Options, _ *api.Call, r *api.Reply) error {
	t, err := s.page()
	if err != nil {
		return err
	}
	var page [2][]string
	if err := t.apart(ctx, faint, &page); err != nil {
		return err
	}
	_, all, err := t.snapshot(ctx, nil, true, false)
	if err != nil {
		return err
	}
	bare, roles := map[string][]string{}, []string{}
	for _, f := range all {
		if f.name != "" || f.role == "text" || named[f.role] == f.role {
			continue
		}
		if bare[f.role] == nil {
			roles = append(roles, f.role)
		}
		bare[f.role] = append(bare[f.role], t.ref(f.n))
	}
	var out []string
	for _, role := range roles {
		refs, more := bare[role], ""
		if n := len(refs); n > 10 {
			refs, more = refs[:10], fmt.Sprintf(" and %d more", n-10)
		}
		out = append(out, fmt.Sprintf("no name for a screen reader to say: %s %s%s", role, strings.Join(refs, " "), more))
	}
	out = append(append(out, page[0]...), page[1]...)
	r.Page = strings.Join(out, "\n")
	r.Text = fmt.Sprintf("%d kinds of fault; names, contrast and structure are only a part of accessibility", len(out))
	if len(out) == 0 {
		r.Text = "no fault found in names, contrast or structure, which are only a part of accessibility"
	}
	return nil
}

// label draws each ref on the page for one picture, out of the page's reach.
func (t *tab) label(ctx context.Context) (func(), error) {
	_, all, err := t.snapshot(ctx, nil, true, false)
	if err != nil {
		return func() {}, err
	}
	type mark struct {
		Ref        string
		X, Y, W, H float64
	}
	var marks []mark
	for _, f := range all {
		if f.n.sid != t.sid || f.role == "text" || f.role == "img" || named[f.role] == f.role || len(marks) == 300 {
			continue
		}
		var q struct{ Quads [][]float64 }
		if t.placed(ctx, t.sid, "DOM.getContentQuads", map[string]any{"backendNodeId": f.n.backend}, &q) != nil || len(q.Quads) == 0 {
			continue // hidden, so not in the picture
		}
		c := q.Quads[0]
		marks = append(marks, mark{t.ref(f.n), c[0], c[1], c[4] - c[0], c[5] - c[1]})
	}
	raw, _ := json.Marshal(marks)
	err = t.apart(ctx, `(() => {
  const host = document.createElement('div'), root = host.attachShadow({ mode: 'closed' })
  host.style.cssText = 'all:initial;position:absolute;left:0;top:0;width:0;height:0;z-index:2147483647;pointer-events:none'
  for (const m of `+string(raw)+`) {
    const b = document.createElement('div'), n = document.createElement('span')
    b.style.cssText = 'position:absolute;box-sizing:border-box;border:1px solid #d0004f;left:' + (m.X + scrollX) + 'px;top:' + (m.Y + scrollY) + 'px;width:' + m.W + 'px;height:' + m.H + 'px'
    n.style.cssText = 'position:absolute;left:-1px;top:-1px;font:600 10px/12px monospace;padding:0 2px;background:#d0004f;color:#fff'
    n.textContent = m.Ref; b.append(n); root.append(b)
  }
  globalThis.labels = host; document.documentElement.append(host)
  return new Promise((done) => { requestAnimationFrame(() => requestAnimationFrame(() => done(true))); setTimeout(() => done(true), 300) })
})()`, nil)
	return func() {
		c, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		t.apart(c, "globalThis.labels?.remove(), true", nil) //nolint:errcheck // the page may have moved on, and the labels with it
	}, err
}
