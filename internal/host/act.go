package host

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Abhijeet34/handwheel/internal/api"
	"github.com/Abhijeet34/handwheel/internal/cdp"
)

var plainWords = regexp.MustCompile(`^[\pL\d][\pL\d ,!?']*$`)

var errMoving = errors.New("it is still moving")

var errNone = errors.New("nothing matches")

// probe reports, in the element's own frame, whether a click at its centre would
// land on it: rendered, enabled, in view, and not covered.
const probe = `function (first, fill) {
  const el = this.nodeType === 1 ? this : this.parentElement
  if (!el || !el.isConnected) return { gone: true }
  if (fill && el.localName === 'select' && !el.matches(':disabled')) {
    const r = el.getBoundingClientRect()
    if (r.width > 1 && r.height > 1 && getComputedStyle(el).opacity !== '0') el.scrollIntoView({ block: 'nearest', inline: 'nearest', behavior: 'instant' })
    const b = el.getBoundingClientRect(), top = el.getRootNode().elementFromPoint(b.x + b.width / 2, b.y + b.height / 2)
    return { list: true, under: top !== el || getComputedStyle(el).opacity === '0' }
  }
  if (el.localName === 'option' && el.closest('select') && !el.getClientRects().length) return { option: true }
  const rects = () => [...el.getClientRects()]
  let list = rects(), i = list.findIndex(r => r.width > 1 && r.height > 1)
  if (i < 0 || getComputedStyle(el).visibility !== 'visible') return { wait: 'it is not visible' }
  if (el.matches(':disabled') || el.closest('[aria-disabled="true"]')) return { wait: 'it is disabled' }
  const mid = r => [r.x + r.width / 2, r.y + r.height / 2]
  let [x, y] = mid(list[i])
  if (x < 0 || y < 0 || x >= innerWidth || y >= innerHeight) {
    el.scrollIntoView({ block: 'center', inline: 'center', behavior: 'instant' })
    list = rects(); [x, y] = mid(list[i] || list[0])
  } else {
    // Inside the window, and still out of sight in a pane that scrolls by itself.
    for (let p = el.parentElement || el.getRootNode().host; p && p !== document.body && p !== document.documentElement; p = p.parentElement || p.getRootNode().host) {
      const r = p.getBoundingClientRect()
      if ((x < r.left || x >= r.right || y < r.top || y >= r.bottom) && getComputedStyle(p).overflow !== 'visible') {
        el.scrollIntoView({ block: 'center', inline: 'center', behavior: 'instant' })
        list = rects(); [x, y] = mid(list[i] || list[0])
        break
      }
    }
  }
  let hit
  const around = [] // the shadow trees it is in: a closed one does not show from outside
  for (let r = el.getRootNode(); r.host; r = r.host.getRootNode()) around.push(r)
  const open = () => {
    hit = document.elementFromPoint(x, y)
    for (let r; hit && (r = hit.shadowRoot || around.find((s) => s.host === hit));) { const h = r.elementFromPoint(x, y); if (!h || h === hit) break; hit = h }
    for (let n = hit; n; n = n.parentNode || n.host) if (n === el) return true
    const label = hit && hit.closest && hit.closest('label')
    return !!label && label.control === el
  }
  if (open()) return { i, framed: parent !== self }
  // A bar that stays put as the page scrolls covers it here and not elsewhere.
  if (first) for (const block of ['center', 'end', 'start']) {
    el.scrollIntoView({ block, inline: 'nearest', behavior: 'instant' })
    list = rects(); [x, y] = mid(list[i] || list[0])
    if (open()) return { i, framed: parent !== self }
  }
  if (!hit) return { wait: 'it is outside the visible page' }
  const c = typeof hit.className === 'string' && hit.className.trim() ? '.' + hit.className.trim().split(/\s+/)[0].slice(0, 40) : ''
  return { wait: 'it is covered by <' + hit.localName + (hit.id ? '#' + hit.id : c) + '>' }
}`

// drawn waits until what moves on the page has had the time to: its timers a turn, and the
// page a new frame, as between two of them everything seems to be at rest. An animation about
// to begin stands where it starts until the browser has taken it up, and for a frame more.
// After a second with no frame it is false if something is being animated, as the machine is
// then slow to draw; a page where nothing is, as a frame out of sight, is taken as it is.
const drawn = `function () {
  if (document.hidden) return true
  const after = (ms) => new Promise((done) => setTimeout(done, ms))
  const frame = () => new Promise((done) => requestAnimationFrame(done))
  const begins = document.getAnimations().filter((a) => a.pending).map((a) => a.ready.catch(() => {}))
  const turn = begins.length ? Promise.all(begins).then(frame).then(frame) : Promise.all([after(16), frame()])
  return Promise.race([turn.then(() => true), after(1000).then(() => !document.getAnimations().some((a) => a.playState === 'running'))])
}`

type point struct{ x, y float64 }

// aim waits until target is one element that can take a click, and returns where.
func (t *tab) aim(ctx context.Context, target string) (node, point, error) {
	return t.aimed(ctx, target, false)
}

// aimed is aim, for a click or to fill a field. A list is filled without a click, so one
// that a page hides under a prettier copy of it will do.
func (t *tab) aimed(ctx context.Context, target string, fill bool) (node, point, error) {
	var why error
	var moving time.Time // since when it has been seen to move
	var last point
	still, first, fresh := false, true, true // fresh: the page has been drawn since the last look
	if pointForm.MatchString(target) {
		return t.spot(ctx, target)
	}
	var n node
	for {
		var err error
		began := time.Now()
		if !still { // found once, only its place is in question: a role is looked up in the whole tree
			n, err = t.locate(ctx, target)
		}
		if err == nil {
			var p struct {
				I      int
				Wait   string
				Gone   bool
				Option bool
				List   bool
				Under  bool
				Framed bool
			}
			err = t.on(ctx, n, probe, &p, first, fill)
			first = first && p.Wait == "" // once: a page that jumps about does not come to rest
			if err == nil && p.Option {
				return node{}, point{}, api.Failf(api.ExitUsage, "%s is an option of a closed list; run `handwheel fill <the list> <the option>`", target)
			}
			if err == nil && p.List {
				if p.Under {
					t.note("%s is a list the page hides and draws another in place of; if that one does not show the choice, click it and then the option", target)
				}
				return n, point{}, nil
			}
			if err == nil && p.Gone {
				err = errGone
			}
			if err != nil {
				still = false
			}
			if err == nil && p.Wait != "" {
				err, still = fmt.Errorf("%q", api.Clip(p.Wait, 200)), false // the page can change these words
			}
			if err == nil {
				var q struct{ Quads [][]float64 }
				err = t.placed(ctx, n.sid, "DOM.getContentQuads", map[string]any{"backendNodeId": n.backend}, &q)
				if err == nil && p.I < len(q.Quads) {
					c := q.Quads[p.I]
					at := point{(c[0] + c[2] + c[4] + c[6]) / 4, (c[1] + c[3] + c[5] + c[7]) / 4}
					moved := !still || !fresh || math.Abs(at.x-last.x) >= 1 || math.Abs(at.y-last.y) >= 1
					if !still || moving.IsZero() {
						moving = time.Now()
					}
					last, still, err = at, true, errMoving
					// What never rests, as a ticker or a game piece, is taken where it is.
					never := time.Since(moving) > 2*time.Second
					if !moved || never {
						why := ""
						if p.Framed {
							why = t.overInner(ctx, n, at)
						}
						if why == "" {
							why = t.overFrame(ctx, n.sid, at)
						}
						if why == "" {
							if moved {
								t.note("%s never came to rest, so it was taken as it moved and may have been missed; look at what it did", target)
							}
							return n, at, nil
						}
						err, still = fmt.Errorf("%q", api.Clip(why, 200)), false
					}
				}
			}
		}
		var f *api.Fail
		if errors.As(err, &f) || errors.Is(err, cdp.ErrGone) {
			return node{}, point{}, err
		}
		if errors.Is(err, errGone) && refForm.MatchString(target) {
			return node{}, point{}, api.Failf(api.ExitUsage, "%s is no longer on the page; run `handwheel snap` for current refs", target)
		}
		if ctx.Err() == nil && (why == nil || !errors.Is(err, errMoving)) { // each check begins with it; what was found before says more
			why = err
		}
		pause := rest(began)
		if still {
			pause = 0
			if t.on(ctx, n, drawn, &fresh) != nil { // the next look says what is wrong
				pause = 16 * time.Millisecond
			}
		}
		select {
		case <-ctx.Done():
			return node{}, point{}, t.timeout(target, why)
		case <-time.After(pause):
		}
	}
}

// rest is how long to wait before looking again: as long as the look took, within
// bounds, because finding a role reads the whole page and 1000 links take a quarter second.
func rest(began time.Time) time.Duration {
	return min(max(time.Since(began), 50*time.Millisecond), 500*time.Millisecond)
}

var pointForm = regexp.MustCompile(`^\d{1,5},\d{1,5}$`)

// spot is a point of the visible page, for what has no elements: a canvas, a map.
func (t *tab) spot(ctx context.Context, target string) (node, point, error) {
	var p point
	fmt.Sscanf(target, "%f,%f", &p.x, &p.y) //nolint:errcheck // pointForm has checked it
	var size [2]float64
	if err := t.eval(ctx, "[innerWidth, innerHeight]", &size); err != nil {
		return node{}, point{}, err
	}
	if p.x >= size[0] || p.y >= size[1] {
		return node{}, point{}, api.Failf(api.ExitUsage, "%s is outside the visible page, which is %.0fx%.0f", target, size[0], size[1])
	}
	return node{sid: t.sid}, p, nil
}

// clear reports, from the page around a frame, whether a point inside the frame
// can be seen: the frame cannot tell that a banner of its parent lies over it.
const clear = `function (x, y) {
  const at = () => {
    const r = this.getBoundingClientRect()
    return [r.x + (this.clientLeft + x) * r.width / (this.offsetWidth || 1), r.y + (this.clientTop + y) * r.height / (this.offsetHeight || 1)]
  }
  const out = p => p[0] < 0 || p[1] < 0 || p[0] >= innerWidth || p[1] >= innerHeight
  let p = at()
  if (out(p)) { this.scrollIntoView({ block: 'center', inline: 'center', behavior: 'instant' }); p = at() }
  if (out(p)) { scrollBy({ left: p[0] - innerWidth / 2, top: p[1] - innerHeight / 2, behavior: 'instant' }); p = at() }
  let hit = document.elementFromPoint(...p)
  while (hit && hit.shadowRoot) { const h = hit.shadowRoot.elementFromPoint(...p); if (!h || h === hit) break; hit = h }
  if (!hit || hit === this) return ''
  return 'its frame is covered by <' + hit.localName + (hit.id ? '#' + hit.id : '') + '>'
}`

// overInner says what covers a point of a frame that shares its parent's process, or
// nothing. The browser is asked, because the frame sees only itself.
func (t *tab) overInner(ctx context.Context, n node, p point) string {
	// The point of the page, which may be scrolled, and not of the window.
	var m struct {
		CSSVisualViewport struct{ PageX, PageY, ClientWidth, ClientHeight float64 }
	}
	if err := t.placed(ctx, n.sid, "Page.getLayoutMetrics", nil, &m); err != nil {
		return "its frame does not answer"
	}
	if v := m.CSSVisualViewport; p.x < 0 || p.y < 0 || p.x >= v.ClientWidth || p.y >= v.ClientHeight {
		t.b.Call(ctx, n.sid, "DOM.scrollIntoViewIfNeeded", map[string]any{"backendNodeId": n.backend}, nil) //nolint:errcheck // the next look decides
		return "its frame is outside the visible page"
	}
	var hit struct{ BackendNodeID int64 }
	if err := t.placed(ctx, n.sid, "DOM.getNodeForLocation", map[string]any{"x": int(p.x + m.CSSVisualViewport.PageX), "y": int(p.y + m.CSSVisualViewport.PageY)}, &hit); err != nil {
		return "its frame is outside the visible page"
	}
	if t.together(ctx, n, node{n.sid, hit.BackendNodeID}) {
		return "" // what covers it inside its own frame, the probe has seen
	}
	name := "something"
	t.on(ctx, node{n.sid, hit.BackendNodeID}, "function () { const e = this.nodeType === 1 ? this : this.parentElement; return '<' + e.localName + (e.id ? '#' + e.id : '') + '>' }", &name) //nolint:errcheck // it is covered, whatever by
	return "its frame is covered by " + name
}

// together says whether two elements are in one frame. The browser refuses to
// hand an element of one frame to a function of another, which is the answer too.
func (t *tab) together(ctx context.Context, a, b node) bool {
	var x, y struct{ Object remote }
	var r evalReply
	return t.b.Call(ctx, a.sid, "DOM.resolveNode", map[string]any{"backendNodeId": a.backend, "objectGroup": "hw"}, &x) == nil &&
		t.b.Call(ctx, b.sid, "DOM.resolveNode", map[string]any{"backendNodeId": b.backend, "objectGroup": "hw"}, &y) == nil &&
		t.b.Call(ctx, a.sid, "Runtime.callFunctionOn", map[string]any{"functionDeclaration": "function (e) { return e.ownerDocument === this.ownerDocument }",
			"objectId": x.Object.ObjectID, "arguments": []map[string]any{{"objectId": y.Object.ObjectID}}, "returnByValue": true}, &r) == nil &&
		string(r.Result.Value) == "true"
}

// overFrame says what covers a point of an out-of-process frame, or nothing.
func (t *tab) overFrame(ctx context.Context, sid string, p point) string {
	t.mu.Lock()
	frame := ""
	for f, s := range t.frames {
		if s == sid {
			frame = f
		}
	}
	t.mu.Unlock()
	if frame == "" {
		return ""
	}
	for _, parent := range t.sessions() { // the frame's owner is in one of them
		var o struct{ BackendNodeID int64 }
		if parent == sid || t.b.Call(ctx, parent, "DOM.getFrameOwner", map[string]any{"frameId": frame}, &o) != nil {
			continue
		}
		why := ""
		t.on(ctx, node{parent, o.BackendNodeID}, clear, &why, p.x, p.y) //nolint:errcheck // a frame that just went is found gone by the click
		return why
	}
	return ""
}

// others lists what a page has of a role, for an agent that got the name wrong.
func (t *tab) others(role string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	all, err := t.roles(ctx)
	if err != nil {
		return ""
	}
	var out []string
	n := 0
	for _, f := range all {
		if f.role != role {
			continue
		}
		if n++; n <= 8 {
			out = append(out, fmt.Sprintf("%s %q", t.ref(f.n), api.Clip(f.name, 60)))
		}
	}
	if n > 8 {
		out = append(out, fmt.Sprintf("and %d more", n-8))
	}
	return strings.Join(out, ", ")
}

// timeout says what was awaited and what stood in the way.
func (t *tab) timeout(target string, why error) error {
	if !t.answers() {
		return api.Failf(api.ExitCrashed, "the page does not answer: a script is holding it; `handwheel open <url>` or `handwheel end` gets out")
	}
	if why == nil {
		why = errNone
	}
	if errors.Is(why, errNone) && refForm.MatchString(target) {
		return api.Failf(api.ExitTimeout, "the page was too busy to look at %s in time; run it again, or `handwheel snap` for current refs", target)
	}
	if errors.Is(why, errNone) {
		if plainWords.MatchString(target) {
			return api.Failf(api.ExitTimeout, "nothing on the page matches the CSS selector %s; to name words on the page use 'text:%s', or 'button:%s' for a control", target, target, target)
		}
		if m := roleForm.FindStringSubmatch(target); m != nil && targetable(m[1]) {
			if has := t.others(m[1]); has != "" {
				return api.Failf(api.ExitTimeout, "nothing on the page matches %s; of that role it has %s", target, has)
			}
		}
		return api.Failf(api.ExitTimeout, "nothing on the page matches %s; run `handwheel snap` to see what is there", target)
	}
	return api.Failf(api.ExitTimeout, "%s cannot be used: %v", target, why)
}

func (t *tab) mouse(ctx context.Context, sid, kind string, p point, button string, clicks, mods int) error {
	buttons := map[string]int{"left": 1, "right": 2, "middle": 4}[button]
	if kind == "mouseReleased" {
		buttons = 0
	}
	return t.placed(ctx, sid, "Input.dispatchMouseEvent", map[string]any{
		"type": kind, "x": p.x, "y": p.y, "button": api.FirstOf(button, "none"), "buttons": buttons, "clickCount": clicks, "modifiers": mods}, nil)
}

// clicking is how a click is made: with which button, how often, with which keys held
// down, and how long the button stays down.
type clicking struct {
	button string
	times  int
	with   []string
	hold   time.Duration
}

func (t *tab) click(ctx context.Context, target string, how clicking) error {
	n, p, err := t.aim(ctx, target)
	if err != nil {
		return err
	}
	if err := t.mouse(ctx, n.sid, "mouseMoved", p, "", 0, 0); err != nil {
		return err
	}
	button, mods := how.button, 0
	for _, k := range how.with {
		mods |= modBits[k]
		defer t.keyUp(n.sid, k) // also if its going down is not answered in time
		if err := t.key(ctx, n.sid, "rawKeyDown", k, mods); err != nil {
			return err
		}
	}
	down := false
	defer func() {
		if down { // stopped halfway, perhaps by a person who now drives this page
			t.letUp(n.sid, button)
		}
	}()
	for i := 1; i <= how.times; i++ {
		down = true
		if err := t.mouse(ctx, n.sid, "mousePressed", p, button, i, mods); err != nil {
			return err
		}
		if err := pause(ctx, how.hold); err != nil {
			return err
		}
		if err := t.mouse(ctx, n.sid, "mouseReleased", p, button, i, mods); err != nil {
			return err
		}
		down = false
	}
	return nil
}

func pause(ctx context.Context, d time.Duration) error {
	if d == 0 {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// key sends half of a key that only modifies others.
func (t *tab) key(ctx context.Context, sid, kind, name string, mods int) error {
	k := held[modBits[name]]
	return t.b.Call(ctx, sid, "Input.dispatchKeyEvent", map[string]any{"type": kind, "key": k.name, "code": k.name + "Left", "windowsVirtualKeyCode": k.vk, "modifiers": mods}, nil)
}

// keyUp lets go of a key that modifies others, though the page may be too busy to answer.
func (t *tab) keyUp(sid, name string) {
	c, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	t.key(c, sid, "keyUp", name, 0) //nolint:errcheck // best effort on a page that may be gone
}

// held is the keys that modify others, by the bit each sets.
var held = map[int]struct {
	name string
	vk   int
}{1: {"Alt", 18}, 2: {"Control", 17}, 4: {"Meta", 91}, 8: {"Shift", 16}}

// letUp ends a press that will not be finished. It does so off the page, so that nothing
// is clicked and nothing carried is dropped. Off the page is off it at any scale, so it
// does not wait for a picture, and is sent though the page is too busy to answer.
func (t *tab) letUp(sid, button string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	t.b.Call(ctx, sid, "Input.dispatchMouseEvent", map[string]any{"type": "mouseReleased", "x": -1, "y": -1, "button": api.FirstOf(button, "left"), "buttons": 0, "clickCount": 1}, nil) //nolint:errcheck // best effort on a page that may be gone
}

// drag presses on one element and lets go on another. A page that uses the
// browser's own drag and drop gets its events; one that follows the mouse gets that.
// Between the two it may pass over others, as a line that is drawn does.
func (t *tab) drag(ctx context.Context, from string, stops []string) error {
	// Before anything is pressed: a drag given up halfway is work to undo.
	for _, to := range stops {
		if !pointForm.MatchString(to) {
			if _, err := t.one(ctx, to); err != nil {
				return err
			}
		}
	}
	n, p, err := t.aim(ctx, from)
	if err != nil {
		return err
	}
	began := make(chan json.RawMessage, 1)
	t.mu.Lock()
	t.drags = began
	t.mu.Unlock()
	if err := t.b.Call(ctx, n.sid, "Input.setInterceptDrags", map[string]any{"enabled": true}, nil); err != nil {
		return err
	}
	at, down, dropped := p, false, false
	var data json.RawMessage // what the browser carries, if the page uses its own drag and drop
	defer func() {
		// Also after a failure: a button left down would turn the next click into a drag.
		c, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if down && !dropped {
			if data == nil {
				select {
				case data = <-began:
				case <-time.After(100 * time.Millisecond):
				}
			}
			if data != nil { // it is carrying it still, and would ignore the next drag
				t.b.Call(c, n.sid, "Input.dispatchDragEvent", map[string]any{"type": "dragCancel", "x": at.x, "y": at.y, "data": data}, nil) //nolint:errcheck // best effort on a page that may be gone
			}
		}
		if down {
			t.letUp(n.sid, "left")
		}
		t.b.Call(c, n.sid, "Input.setInterceptDrags", map[string]any{"enabled": false}, nil) //nolint:errcheck // same
	}()
	if err := t.mouse(ctx, n.sid, "mouseMoved", p, "", 0, 0); err != nil {
		return err
	}
	down = true // even if its answer does not come
	if err := t.mouse(ctx, n.sid, "mousePressed", p, "left", 1, 0); err != nil {
		return err
	}
	letGo := func() error {
		err := t.mouse(ctx, n.sid, "mouseReleased", at, "left", 1, 0)
		down = err != nil
		return err
	}
	for i := 1.0; i <= 3; i++ { // past the distance at which a press becomes a drag
		at = point{p.x + 4*i, p.y + 4*i}
		if err := t.mouse(ctx, n.sid, "mouseMoved", at, "left", 0, 0); err != nil {
			return err
		}
	}
	for i, to := range stops {
		m, q, err := t.aim(ctx, to)
		if err != nil {
			return err
		}
		if m.sid != n.sid {
			return api.Failf(api.ExitUsage, "%s and %s are in different sites' frames; a drag cannot cross them", from, to)
		}
		if i == 0 {
			select {
			case data = <-began:
			case <-time.After(100 * time.Millisecond):
				dropped = true // nothing is carried
			}
		}
		if data != nil {
			for _, kind := range []string{"dragEnter", "dragOver"} {
				if err := t.placed(ctx, n.sid, "Input.dispatchDragEvent", map[string]any{"type": kind, "x": q.x, "y": q.y, "data": data}, nil); err != nil {
					return err
				}
			}
			at = q
			continue
		}
		start := at
		if i == 0 { // not from where the press was proved a drag: a list that sorts itself goes by the way it moves
			start = p
		}
		for i := 1.0; i <= 5; i++ {
			at = point{start.x + (q.x-start.x)*i/5, start.y + (q.y-start.y)*i/5}
			if err := t.mouse(ctx, n.sid, "mouseMoved", at, "left", 0, 0); err != nil {
				return err
			}
		}
	}
	if data != nil {
		if err := t.placed(ctx, n.sid, "Input.dispatchDragEvent", map[string]any{"type": "drop", "x": at.x, "y": at.y, "data": data}, nil); err != nil {
			return err
		}
		dropped = true
	}
	return letGo()
}

// fill sets a field as typing would: focus, select what is there, insert. Pickers
// and selects, which typing cannot drive, are set directly and told about it.
const fillStart = `function (text) {
  const el = this, tag = el.localName, type = (el.type || '').toLowerCase()
  const tell = () => { for (const e of ['input', 'change']) el.dispatchEvent(new Event(e, { bubbles: true })) }
  if (tag === 'select') {
    const all = [...el.options]
    const named = (t) => all.find(o => o.value === t) || all.find(o => o.label.trim().toLowerCase() === t.trim().toLowerCase())
    let picked = [named(text)]
    if (el.multiple && !picked[0]) picked = text.trim() ? text.split(',').map((t) => named(t.trim())) : []
    if (picked.includes(undefined)) return { no: 'it has no such option', options: all.slice(0, 20).map(o => o.label.trim()) }
    if (picked.some(o => o.disabled)) return { no: 'that option is disabled' }
    if (el.multiple) for (const o of all) o.selected = picked.includes(o); else el.value = picked[0].value
    tell(); return { done: true, value: picked.map(o => o.label.trim()).join(', ') }
  }
  if (tag === 'input' && ['checkbox', 'radio', 'file', 'button', 'submit', 'image', 'reset'].includes(type)) return { no: 'it is a ' + type + ', not a text field' }
  if (tag !== 'input' && tag !== 'textarea' && !el.isContentEditable) {
    return { no: 'it is <' + tag + '>, not a field' }
  }
  if (el.readOnly) return { no: 'it is read-only' }
  el.focus()
  if (['date', 'time', 'datetime-local', 'month', 'week', 'color', 'range'].includes(type)) {
    if (type === 'datetime-local') text = text.trim().replace(' ', 'T')
    const was = el.value, set = (v) => Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(el, v)
    set(text)
    if (text && !el.value) { // it holds nothing that it cannot read
      set(was)
      return { no: 'a ' + type + ' field takes ' + { date: 'yyyy-mm-dd', time: 'hh:mm', 'datetime-local': 'yyyy-mm-ddThh:mm', month: 'yyyy-mm', week: 'yyyy-Www, such as 2026-W05' }[type] + ', not ' + JSON.stringify(text) }
    }
    if (type === 'color' && el.value !== text.toLowerCase()) { set(was); return { no: 'a color field takes #rrggbb, not ' + JSON.stringify(text) } }
    tell()
    return { done: true, value: el.value }
  }
  if (el.select) el.select(); else getSelection().selectAllChildren(el)
  return { secret: type === 'password', plain: tag !== 'div' && !el.isContentEditable }
}`

// fill also says whether the field takes a secret, which is then kept out of every log.
func (t *tab) fill(ctx context.Context, target, text string) (said string, secret bool, err error) {
	var r struct {
		No, Value           string
		Options             []string
		Done, Secret, Plain bool
	}
	n, _, err := t.aimed(ctx, target, true)
	if err == nil { // a label stands for its field
		n, err = t.via(ctx, n, "function () { return this.control || this }")
	}
	if err != nil {
		return "", r.Secret, err
	}
	for began := time.Now(); ; { // a list that depends on another is filled a moment after it
		if err := t.on(ctx, n, fillStart, &r, text); err != nil {
			return "", r.Secret, err
		}
		if len(r.Options) == 0 || time.Since(began) > 2*time.Second {
			break
		}
		select {
		case <-ctx.Done():
			return "", r.Secret, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
		r.No, r.Options = "", nil
		if n, err = t.one(ctx, target); err != nil { // the page may have put a new list in its place
			return "", r.Secret, err
		}
	}
	if r.No != "" {
		for i, v := range r.Options {
			r.Options[i] = strconv.Quote(api.Clip(v, 60))
		}
		if len(r.Options) > 0 {
			return "", false, api.Failf(api.ExitUsage, "%s has no option %q; it has %s", target, text, strings.Join(r.Options, ", "))
		}
		return "", false, api.Failf(api.ExitUsage, "%s cannot be filled: %q", target, api.Clip(r.No, 200))
	}
	if r.Done {
		return fmt.Sprintf("now %q", api.Clip(r.Value, 200)), false, nil
	}
	if text == "" {
		err = t.press(ctx, "Delete")
	} else {
		// All but the last character at once, and that as a key: a field that offers
		// suggestions, or checks itself, may listen for keys alone.
		last := ""
		if c := text[len(text)-1]; r.Plain && c > ' ' && c < 0x7f {
			text, last = text[:len(text)-1], string(c)
		}
		if text != "" {
			err = t.b.Call(ctx, n.sid, "Input.insertText", map[string]any{"text": text}, nil)
		}
		if err == nil && last != "" {
			err = t.pressIn(ctx, n.sid, last, 0)
		}
		text += last
	}
	if err != nil {
		return "", r.Secret, err
	}
	var now string
	if err := t.on(ctx, n, `function () { return 'value' in this ? this.value : this.innerText }`, &now); err != nil {
		if r.Secret { // what keeps it out of the log
			return fmt.Sprintf("(%d characters)", utf8.RuneCountInString(text)), true, nil
		}
		return "", false, nil //nolint:nilerr // filling a field may remove it; the fill itself happened
	}
	if r.Secret {
		return fmt.Sprintf("(%d characters)", utf8.RuneCountInString(now)), true, nil
	}
	if strings.TrimSpace(now) != strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n")) {
		t.note("the field now holds %q", api.Clip(now, 200))
	}
	return "", false, nil
}

type keyDef struct {
	code string
	vk   int
	text string
}

var keys = map[string]keyDef{
	"Enter": {"Enter", 13, "\r"}, "Tab": {"Tab", 9, ""}, "Escape": {"Escape", 27, ""}, "Backspace": {"Backspace", 8, ""},
	"Delete": {"Delete", 46, ""}, "Space": {"Space", 32, " "}, "ArrowUp": {"ArrowUp", 38, ""}, "ArrowDown": {"ArrowDown", 40, ""},
	"ArrowLeft": {"ArrowLeft", 37, ""}, "ArrowRight": {"ArrowRight", 39, ""}, "Home": {"Home", 36, ""}, "End": {"End", 35, ""},
	"PageUp": {"PageUp", 33, ""}, "PageDown": {"PageDown", 34, ""}, "Insert": {"Insert", 45, ""},
	"F1": {"F1", 112, ""}, "F2": {"F2", 113, ""}, "F3": {"F3", 114, ""}, "F4": {"F4", 115, ""}, "F5": {"F5", 116, ""}, "F6": {"F6", 117, ""},
	"F7": {"F7", 118, ""}, "F8": {"F8", 119, ""}, "F9": {"F9", 120, ""}, "F10": {"F10", 121, ""}, "F11": {"F11", 122, ""}, "F12": {"F12", 123, ""},
}

var modBits = map[string]int{"Alt": 1, "Option": 1, "Control": 2, "Ctrl": 2, "Meta": 4, "Cmd": 4, "Command": 4, "Shift": 8}

// clipping is the keys that copy, cut and paste, on any system.
var clipping = map[string]string{}

func init() {
	for _, m := range []string{"Control", "Ctrl", "Meta", "Cmd", "Command"} {
		for k, do := range map[string]string{"c": "copy", "x": "cut", "v": "paste"} {
			for _, shift := range []string{"+", "+Shift+"} {
				clipping[m+shift+k], clipping[m+shift+strings.ToUpper(k)] = do, do
			}
		}
	}
}

// clip copies, cuts and pastes with a clipboard of the session's own. The machine's is the
// person's, and may hold a password, so no key is sent: the page gets the event a key would
// cause, and may put in or take out what it likes, as a spreadsheet does.
func (t *tab) clip(ctx context.Context, sid, do string) (string, error) {
	const script = `((kind, text, html) => {
  let a = document.activeElement || document.body
  for (let b; (b = a.shadowRoot?.activeElement || a.contentDocument?.activeElement);) a = b
  const doc = a.ownerDocument, field = typeof a.selectionStart === 'number', data = new doc.defaultView.DataTransfer()
  if (kind === 'paste') { data.setData('text/plain', text); if (html) data.setData('text/html', html) }
  const its = !a.dispatchEvent(new doc.defaultView.ClipboardEvent(kind, { clipboardData: data, bubbles: true, cancelable: true, composed: true }))
  const edits = field ? !a.readOnly && !a.disabled : a.isContentEditable || a.localName === 'input'
  if (kind === 'paste') return { its, edits }
  if (its) return { its, text: data.getData('text/plain'), html: data.getData('text/html') }
  if (a.type === 'password') return { secret: true }
  if (field) return { edits, text: a.value.slice(a.selectionStart, a.selectionEnd) }
  const s = doc.getSelection(), box = doc.createElement('div')
  if (s.rangeCount) box.append(s.getRangeAt(0).cloneContents())
  return { edits, text: s.toString(), html: box.innerHTML }
})`
	t.s.mu.Lock()
	had := t.s.clipped
	t.s.mu.Unlock()
	if do == "paste" && had == ([2]string{}) {
		return "", api.Failf(api.ExitUsage, "this session has copied nothing; its clipboard is its own, and not the person's")
	}
	var r struct {
		Its, Edits, Secret bool
		Text, HTML         string
	}
	if err := t.in(ctx, place{sid: sid}, fmt.Sprintf("%s(%s, %s, %s)", script, quoted(do), quoted(had[0]), quoted(had[1])), &r); err != nil {
		return "", err
	}
	if do == "paste" {
		if !r.Its && !r.Edits {
			return "", api.Failf(api.ExitUsage, "nothing that takes text has the focus; click it first")
		}
		if !r.Its {
			return "", t.b.Call(ctx, sid, "Input.insertText", map[string]any{"text": had[0]}, nil)
		}
		return "", nil
	}
	if r.Secret {
		return "", api.Failf(api.ExitUsage, "a password field gives nothing to copy")
	}
	if r.Text == "" && r.HTML == "" {
		return "", api.Failf(api.ExitUsage, "nothing is selected to %s", do)
	}
	if len(r.Text)+len(r.HTML) > 10<<20 {
		return "", api.Failf(api.ExitUsage, "that is over 10 MB, the most a session copies")
	}
	t.s.mu.Lock()
	t.s.clipped = [2]string{r.Text, r.HTML}
	t.s.mu.Unlock()
	if do == "cut" && !r.Its && r.Edits {
		if err := t.pressIn(ctx, sid, "Delete", 0); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("%d characters, for this session alone", utf8.RuneCountInString(r.Text)), nil
}

// clipboardKey says whether a browser would copy, cut or paste at this key. The clipboard
// is the person's, and may hold a password, so an agent has no use of it. macOS does these
// by menu command, not by key, so there the key alone does nothing.
func clipboardKey(system string, mods int, name string) bool {
	ctrl, shift := mods&2 != 0, mods&8 != 0
	if system == "darwin" {
		return false
	}
	return ctrl && slices.Contains([]string{"c", "v", "x", "insert"}, strings.ToLower(name)) || shift && (name == "Insert" || name == "Delete")
}

var agentEdits = map[string]string{"a": "selectAll", "z": "undo"}

var personEdits = map[string]string{"a": "selectAll", "z": "undo", "c": "copy", "x": "cut"}

func (t *tab) press(ctx context.Context, combo string) error {
	return t.pressIn(ctx, t.focused(ctx), combo, 0)
}

func (t *tab) pressIn(ctx context.Context, sid, combo string, hold time.Duration) error {
	parts := strings.Split(combo, "+")
	if strings.HasSuffix(combo, "+") { // "+" itself, alone or with modifiers
		parts = append(parts[:len(parts)-2], "+")
	}
	mods := 0
	for _, m := range parts[:len(parts)-1] {
		bit, ok := modBits[m]
		if !ok {
			return api.Failf(api.ExitUsage, "%s is not a modifier; use Alt, Control, Meta or Shift", m)
		}
		mods |= bit
	}
	name := parts[len(parts)-1]
	if clipboardKey(runtime.GOOS, mods, name) {
		return api.Failf(api.ExitUsage, "%s would use the clipboard, which is the person's; use fill or type to enter text, and text to read it", combo)
	}
	if bit, ok := modBits[name]; ok { // alone, as a game or an editor may use it
		defer t.keyUp(sid, name)
		if err := t.key(ctx, sid, "rawKeyDown", name, mods|bit); err != nil {
			return err
		}
		return pause(ctx, hold)
	}
	if _, ok := keys[name]; !ok && len(name) > 1 {
		for known := range keys {
			if strings.EqualFold(known, name) {
				name = known
			}
		}
	}
	k, ok := keys[name]
	key := name
	if name == "Space" {
		key = " "
	}
	if !ok {
		if utf8.RuneCountInString(name) != 1 {
			return api.Failf(api.ExitUsage, "%s is not a key; use a character, or Enter, Tab, Escape, ArrowDown, F5 and the like", name)
		}
		k = keyDef{text: name}
		if c := strings.ToUpper(name)[0]; c >= 'A' && c <= 'Z' {
			k.code, k.vk = "Key"+string(c), int(c)
		} else if c >= '0' && c <= '9' {
			k.code, k.vk = "Digit"+string(c), int(c)
		}
	}
	ev := map[string]any{"type": "rawKeyDown", "key": key, "code": k.code, "windowsVirtualKeyCode": k.vk, "modifiers": mods}
	if k.text != "" && mods&^8 == 0 {
		ev["type"], ev["text"] = "keyDown", k.text
	}
	if c, ok := agentEdits[strings.ToLower(name)]; ok && mods&(2|4) != 0 {
		ev["commands"] = []string{c}
	}
	up := map[string]any{"type": "keyUp", "key": key, "code": k.code, "windowsVirtualKeyCode": k.vk, "modifiers": mods}
	if hold == 0 { // the browser takes them in order, so both are on their way at once
		down, release := t.b.Send(sid, "Input.dispatchKeyEvent", ev), t.b.Send(sid, "Input.dispatchKeyEvent", up)
		if err := down(ctx, nil); err != nil {
			return err
		}
		return release(ctx, nil)
	}
	for began := time.Now(); ; {
		if err := t.b.Call(ctx, sid, "Input.dispatchKeyEvent", ev, nil); err != nil {
			t.b.Send(sid, "Input.dispatchKeyEvent", up)
			return err
		}
		left := hold - time.Since(began)
		if left <= 0 {
			return t.b.Call(ctx, sid, "Input.dispatchKeyEvent", up, nil)
		}
		if err := pause(ctx, min(left, 33*time.Millisecond)); err != nil {
			t.b.Send(sid, "Input.dispatchKeyEvent", up) // a key left down would go on repeating for the page
			return err
		}
		ev["autoRepeat"] = true // as a keyboard does, about 30 times a second
	}
}

// focused is the process that should get the keyboard: an out-of-process frame
// when the focus is inside one.
func (t *tab) focused(ctx context.Context) string {
	t.mu.Lock()
	var kids [][2]string
	for f, s := range t.frames {
		kids = append(kids, [2]string{f, s})
	}
	t.mu.Unlock()
	// All at once: a frame that is stuck must not hold up the keys meant for another.
	ctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	has := make(chan string, len(kids))
	ask := func(k [2]string) string {
		sid := k[1]
		// Asked in a world the frame cannot reach: it could claim the keyboard otherwise.
		var w struct{ ExecutionContextID int }
		var r evalReply
		if t.b.Call(ctx, sid, "Page.createIsolatedWorld", map[string]any{"frameId": k[0], "worldName": "handwheel"}, &w) == nil &&
			t.b.Call(ctx, sid, "Runtime.evaluate", map[string]any{"contextId": w.ExecutionContextID, "expression": "document.hasFocus() && !!document.activeElement && document.activeElement !== document.body", "returnByValue": true}, &r) == nil && string(r.Result.Value) == "true" {
			return sid
		}
		return ""
	}
	for _, k := range kids {
		go func() { has <- ask(k) }()
	}
	for range kids {
		if sid := <-has; sid != "" {
			return sid
		}
	}
	return t.sid
}

func (t *tab) wheel(ctx context.Context, p point, dx, dy float64, mods int) error {
	return t.placed(ctx, t.sid, "Input.dispatchMouseEvent", map[string]any{"type": "mouseWheel", "x": p.x, "y": p.y, "deltaX": dx, "deltaY": dy, "modifiers": mods}, nil)
}

func (t *tab) shot(ctx context.Context, format, target string, full bool) ([]byte, error) {
	var r struct{ Data string }
	if format == "pdf" {
		if err := t.call(ctx, "Page.printToPDF", map[string]any{"printBackground": true, "preferCSSPageSize": true}, &r); err != nil {
			return nil, err
		}
		return base64.StdEncoding.DecodeString(r.Data)
	}
	p := map[string]any{"format": format}
	if target != "" {
		n, err := t.one(ctx, target)
		if err != nil {
			return nil, err
		}
		if n.sid != t.sid {
			return nil, api.Failf(api.ExitUsage, "%s is inside another site's frame; take the whole page", target)
		}
		// Measured by the browser: an element in a frame knows its place in that frame only.
		var q struct{ Quads [][]float64 }
		var at [2]float64
		if err := t.placed(ctx, t.sid, "DOM.getContentQuads", map[string]any{"backendNodeId": n.backend}, &q); err != nil && ctx.Err() != nil {
			return nil, err
		}
		if err := t.eval(ctx, "[scrollX, scrollY]", &at); err != nil {
			return nil, err
		}
		l, u, r, b := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
		for _, c := range q.Quads {
			for i := 0; i < 8; i += 2 {
				l, r, u, b = min(l, c[i]), max(r, c[i]), min(u, c[i+1]), max(b, c[i+1])
			}
		}
		if r-l < 1 || b-u < 1 {
			return nil, api.Failf(api.ExitUsage, "%s is not visible", target)
		}
		p["clip"] = map[string]any{"x": l + at[0], "y": u + at[1], "width": r - l, "height": b - u, "scale": 1}
		p["captureBeyondViewport"] = true
	} else if full {
		var m struct {
			CSSContentSize struct{ Width, Height float64 }
		}
		if err := t.call(ctx, "Page.getLayoutMetrics", nil, &m); err != nil {
			return nil, err
		}
		// Past 16384 device pixels the compositor repeats or drops tiles.
		t.mu.Lock()
		dpr := max(t.emu.DPR, 1)
		t.mu.Unlock()
		h := m.CSSContentSize.Height
		if limit := 16384 / dpr; h > limit {
			t.note("the page is %.0f px tall; the picture stops at %.0f", h, limit)
			h = limit
		}
		p["clip"] = map[string]any{"x": 0, "y": 0, "width": m.CSSContentSize.Width, "height": h, "scale": 1}
		p["captureBeyondViewport"] = true
	}
	return t.picture(ctx, p)
}

// evalText runs the agent's JavaScript and renders its value.
func (t *tab) evalText(ctx context.Context, src string) (string, error) {
	// A function is called, so both `document.title` and `() => document.title` work.
	q, _ := json.Marshal(src)
	var r evalReply
	err := t.call(ctx, "Runtime.evaluate", map[string]any{
		"expression": src, "returnByValue": false, "awaitPromise": true, "userGesture": true, "replMode": true, "objectGroup": "hw"}, &r)
	if err == nil {
		err = r.err()
	}
	if err != nil {
		return "", err
	}
	if r.Result.ObjectID != "" {
		var v evalReply
		fn := `async function () { const v = typeof this === 'function' ? await this() : this; return v instanceof Node ? v.outerHTML || v.textContent : v instanceof Error ? String(v) : v }`
		if err := t.call(ctx, "Runtime.callFunctionOn", map[string]any{"functionDeclaration": fn, "objectId": r.Result.ObjectID, "returnByValue": true, "awaitPromise": true}, &v); err != nil {
			return "", api.Failf(api.ExitBug, "the value of %s cannot be returned: %v", api.Clip(string(q), 80), err)
		}
		if err := v.err(); err != nil {
			return "", err
		}
		r = v
	}
	if r.Result.UnserializableValue != "" {
		return r.Result.UnserializableValue, nil
	}
	if r.Result.Type == "undefined" {
		return "undefined", nil
	}
	var s string
	if json.Unmarshal(r.Result.Value, &s) == nil && r.Result.Type == "string" {
		return s, nil
	}
	return string(r.Result.Value), nil
}

// act runs an action and waits for the navigation it may have started.
func act(ctx context.Context, s *session, o api.Options, do func(*tab) error) error {
	t, err := s.page()
	if err != nil {
		return err
	}
	t.mu.Lock()
	navs, opens, wants, loader := t.navs, t.opens, t.wants, t.loader
	t.choosing = nil
	t.dialogOK, t.dialogIn = o.Has("accept") || o.Has("answer"), o.Flag["answer"]
	t.mu.Unlock()
	s.mu.Lock()
	files := len(s.files)
	s.mu.Unlock()
	if o.Script {
		// Before and after: the page may move on while the script is on its way.
		s.scripted(t)
		defer s.scripted(t)
	}
	defer func() { // an agreement is for this action's dialog, not for the next one
		t.mu.Lock()
		t.dialogOK, t.dialogIn = false, ""
		t.mu.Unlock()
	}()
	for _, sid := range t.sessions() { // told of, and not left open where nobody sees it
		t.b.Send(sid, "Page.setInterceptFileChooserDialog", map[string]any{"enabled": true})
		defer t.b.Send(sid, "Page.setInterceptFileChooserDialog", map[string]any{"enabled": false})
	}
	if err := do(t); err != nil {
		return err
	}
	t.settle(ctx, navs, opens, wants)
	t.mu.Lock()
	t.acted = time.Now()
	stayed := t.navs != navs && t.loader == loader
	if t.loader != loader && t.status >= 400 {
		t.tell("the page it led to is an error: HTTP %d", t.status)
	}
	if t.loader != loader && t.robots != "" && t.robots == t.loader {
		t.tell("%s", "this is the site's check for robots, not the page you asked for; `handwheel wait` for what lies behind it, or `handwheel ask` a person to pass it")
	}
	if t.choosing != nil {
		t.tell("%s", "it asks for files, and has none: `handwheel upload <the same target> <file>...` gives them")
	}
	t.mu.Unlock()
	s.arrived(ctx, files, stayed)
	return nil
}

func doDrag(ctx context.Context, s *session, o api.Options, _ *api.Call, _ *api.Reply) error {
	return act(ctx, s, o, func(t *tab) error { return t.drag(ctx, o.Pos[0], o.Pos[1:]) })
}

func doClick(ctx context.Context, s *session, o api.Options, _ *api.Call, _ *api.Reply) error {
	how := clicking{button: "left", times: 1}
	if o.Has("right") {
		how.button = "right"
	}
	if o.Has("double") {
		how.times = 2
	}
	if v, ok := o.Flag["with"]; ok {
		how.with = strings.Split(v, "+")
		for _, k := range how.with {
			if modBits[k] == 0 {
				return api.Failf(api.ExitUsage, "--with takes Alt, Control, Meta or Shift, or several joined with +; got %s", v)
			}
		}
	}
	var err error
	if how.hold, err = holding(o); err != nil {
		return err
	}
	return act(ctx, s, o, func(t *tab) error { return t.click(ctx, o.Pos[0], how) })
}

// holding is how long a key or a button is to stay down.
func holding(o api.Options) (time.Duration, error) {
	v, ok := o.Flag["hold"]
	if !ok {
		return 0, nil
	}
	d, err := duration(v)
	if err != nil {
		return 0, api.Failf(api.ExitUsage, "--hold takes a time such as 800ms or 2s; got %s", v)
	}
	return d, nil
}

func doFill(ctx context.Context, s *session, o api.Options, _ *api.Call, r *api.Reply) error {
	if len(o.Pos)%2 != 0 {
		return api.Failf(api.ExitUsage, "fill takes a target and a text for each field; %s has no text", o.Pos[len(o.Pos)-1])
	}
	s.mu.Lock()
	s.secret = map[int]bool{}
	s.mu.Unlock()
	return act(ctx, s, o, func(t *tab) error {
		var said []string
		for i := 0; i < len(o.Pos); i += 2 {
			text, secret, err := t.fill(ctx, o.Pos[i], o.Pos[i+1])
			if secret {
				s.mu.Lock()
				s.secret[i+1] = true
				s.mu.Unlock()
			}
			if err != nil {
				if i > 0 {
					t.note("the first %d of %d fields were filled", i/2, len(o.Pos)/2)
				}
				return err
			}
			if text != "" {
				said = append(said, text)
			}
		}
		r.Text = strings.Join(said, "; ")
		return nil
	})
}

func doType(ctx context.Context, s *session, o api.Options, _ *api.Call, _ *api.Reply) error {
	return act(ctx, s, o, func(t *tab) error {
		sid := t.focused(ctx)
		for _, c := range o.Pos[0] {
			var err error
			switch {
			case c == '\n':
				err = t.pressIn(ctx, sid, "Enter", 0)
				sid = t.focused(ctx) // a form may have moved on to its next field
			case c < 0x80:
				err = t.pressIn(ctx, sid, string(c), 0)
			default:
				err = t.b.Call(ctx, sid, "Input.insertText", map[string]any{"text": string(c)}, nil)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
}

func doPress(ctx context.Context, s *session, o api.Options, _ *api.Call, r *api.Reply) error {
	hold, err := holding(o)
	if err != nil {
		return err
	}
	return act(ctx, s, o, func(t *tab) error {
		if do := clipping[o.Pos[0]]; do != "" {
			r.Text, err = t.clip(ctx, t.focused(ctx), do)
			return err
		}
		return t.pressIn(ctx, t.focused(ctx), o.Pos[0], hold)
	})
}

func doHover(ctx context.Context, s *session, o api.Options, _ *api.Call, _ *api.Reply) error {
	return act(ctx, s, o, func(t *tab) error {
		n, p, err := t.aim(ctx, o.Pos[0])
		if err != nil {
			return err
		}
		return t.mouse(ctx, n.sid, "mouseMoved", p, "", 0, 0)
	})
}

func doCheck(want bool) func(context.Context, *session, api.Options, *api.Call, *api.Reply) error {
	// A label stands for its field, and is what to click when the field itself is drawn
	// too small to see.
	const field = `function () { return this.control || this }`
	const face = `function () { const r = this.getBoundingClientRect(); return (r.width <= 1 || r.height <= 1 || getComputedStyle(this).visibility !== 'visible') && this.labels?.[0] || this }`
	const state = `function () { return this.type === 'checkbox' || this.type === 'radio' ? [this.checked] : this.ariaChecked === null ? [] : [this.ariaChecked === 'true'] }`
	return func(ctx context.Context, s *session, o api.Options, _ *api.Call, r *api.Reply) error {
		return act(ctx, s, o, func(t *tab) error {
			n, err := t.one(ctx, o.Pos[0])
			if err != nil {
				return err
			}
			if n, err = t.via(ctx, n, field); err != nil {
				return err
			}
			var on []bool
			if err := t.on(ctx, n, state, &on); err != nil {
				return err
			}
			if len(on) == 0 { // pressed first, it could be a button that does something
				return api.Failf(api.ExitUsage, "%s has no tick to set; click it if that is what you mean", o.Pos[0])
			}
			if on[0] == want {
				r.Text = "it already was"
				return nil
			}
			at, err := t.via(ctx, n, face)
			if err != nil {
				return err
			}
			if err := t.click(ctx, t.ref(at), clicking{button: "left", times: 1}); err != nil {
				return err
			}
			for began := time.Now(); ; { // a switch may ask its server first
				on = nil
				if err := t.on(ctx, n, state, &on); err != nil || len(on) == 0 || on[0] == want {
					return nil //nolint:nilerr // the click may have taken the field away
				}
				if time.Since(began) > 3*time.Second || ctx.Err() != nil {
					return api.Failf(api.ExitBug, "%s was clicked and did not change", o.Pos[0])
				}
				time.Sleep(30 * time.Millisecond)
			}
		})
	}
}

// pane finds what scrolls: the part of the page a target is in or, without one, the
// document or, in an application that fills the window, its largest part that scrolls by
// itself. Sideways is a question of its own: a wide table scrolls where the page does not.
const pane = `const d = document.scrollingElement || document.documentElement
  const runs = (x) => (side ? x.scrollWidth > x.clientWidth + 1 : x.scrollHeight > x.clientHeight + 1) && /auto|scroll/.test(getComputedStyle(x)[side ? 'overflowX' : 'overflowY'])
  let e = d
  if (within) {
    e = this.nodeType === 1 ? this : this.parentElement
    while (e && e !== d && !runs(e)) e = e.parentElement || e.getRootNode().host
    e ||= d
  } else if (side ? d.scrollWidth <= innerWidth + 1 : d.scrollHeight <= innerHeight + 1) {
    let most = 0
    for (const x of document.querySelectorAll('*')) {
      if (x === d || x === document.body || x.clientHeight * x.clientWidth <= most || !runs(x) || !x.checkVisibility({ visibilityProperty: true })) continue
      e = x; most = x.clientHeight * x.clientWidth
    }
  }
  const size = e === d ? (side ? innerWidth : innerHeight) : side ? e.clientWidth : e.clientHeight, all = side ? e.scrollWidth : e.scrollHeight;`

const scrolling = `function (way, within) {
  const side = way === 'left' || way === 'right'
  ` + pane + `
  const was = side ? e.scrollLeft : e.scrollTop
  const to = { down: was + size * .9, right: was + size * .9, up: was - size * .9, left: was - size * .9, top: 0, bottom: all }[way]
  e.scrollTo({ [side ? 'left' : 'top']: to, behavior: 'instant' })
  return [Math.round(side ? e.scrollLeft : e.scrollTop), Math.max(0, all - size), +(e !== d)]
}`

func doScroll(ctx context.Context, s *session, o api.Options, _ *api.Call, r *api.Reply) error {
	t, err := s.page()
	if err != nil {
		return err
	}
	way, within := o.Pos[0], len(o.Pos) == 2
	if !slices.Contains([]string{"down", "up", "left", "right", "top", "bottom"}, way) {
		if within {
			return api.Failf(api.ExitUsage, "usage: handwheel %s", api.Commands["scroll"].Use)
		}
		n, err := t.one(ctx, way)
		if err != nil {
			return err
		}
		return t.on(ctx, n, "function () { (this.nodeType === 1 ? this : this.parentElement).scrollIntoView({block: 'center', inline: 'nearest', behavior: 'instant'}) }", nil)
	}
	var at []int
	if within {
		n, err := t.one(ctx, o.Pos[1])
		if err != nil {
			return err
		}
		err = t.on(ctx, n, scrolling, &at, way, true)
		if err != nil {
			return err
		}
	} else if err := t.eval(ctx, "("+scrolling+")("+quoted(way)+", false)", &at); err != nil {
		return err
	}
	if len(at) != 3 {
		return nil
	}
	r.Text = fmt.Sprintf("at %d of %d px", at[0], at[1])
	if at[2] == 1 {
		r.Text += ", in the part of the page that scrolls"
	}
	return nil
}
