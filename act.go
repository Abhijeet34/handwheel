package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var plainWords = regexp.MustCompile(`^[\pL\d][\pL\d ,!?']*$`)

var errMoving = errors.New("it is still moving")

var errNone = errors.New("nothing matches")

// probe reports, in the element's own frame, whether a click at its centre would
// land on it: rendered, enabled, in view, and not covered.
const probe = `function () {
  const el = this.nodeType === 1 ? this : this.parentElement
  if (!el || !el.isConnected) return { gone: true }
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
  }
  let hit = document.elementFromPoint(x, y)
  while (hit && hit.shadowRoot) { const h = hit.shadowRoot.elementFromPoint(x, y); if (!h || h === hit) break; hit = h }
  for (let n = hit; n; n = n.parentNode || n.host) if (n === el) return { i, framed: parent !== self }
  const label = hit && hit.closest && hit.closest('label')
  if (label && label.control === el) return { i, framed: parent !== self }
  if (!hit) return { wait: 'it is outside the visible page' }
  const c = typeof hit.className === 'string' && hit.className.trim() ? '.' + hit.className.trim().split(/\s+/)[0].slice(0, 40) : ''
  return { wait: 'it is covered by <' + hit.localName + (hit.id ? '#' + hit.id : c) + '>' }
}`

type point struct{ x, y float64 }

// aim waits until target is one element that can take a click, and returns where.
func (t *tab) aim(ctx context.Context, target string) (node, point, error) {
	var why error
	var last point
	still := false
	if pointForm.MatchString(target) {
		return t.spot(ctx, target)
	}
	for {
		n, err := t.locate(ctx, target)
		if err == nil {
			var p struct {
				I      int
				Wait   string
				Gone   bool
				Option bool
				Framed bool
			}
			err = t.on(ctx, n, probe, &p)
			if err == nil && p.Option {
				return node{}, point{}, failf(exitUsage, "%s is an option of a closed list; run `handwheel fill <the list> <the option>`", target)
			}
			if err == nil && p.Gone {
				err = errGone
			}
			if err == nil && p.Wait != "" {
				err, still = fmt.Errorf("%q", clip(p.Wait, 200)), false // the page can change these words
			}
			if err == nil {
				var q struct{ Quads [][]float64 }
				err = t.b.call(ctx, n.sid, "DOM.getContentQuads", map[string]any{"backendNodeId": n.backend}, &q)
				if err == nil && p.I < len(q.Quads) {
					c := q.Quads[p.I]
					at := point{(c[0] + c[2] + c[4] + c[6]) / 4, (c[1] + c[3] + c[5] + c[7]) / 4}
					moving := !still || math.Abs(at.x-last.x) >= 1 || math.Abs(at.y-last.y) >= 1
					last, still, err = at, true, errMoving
					if !moving {
						why := ""
						if p.Framed {
							why = t.overInner(ctx, n, at)
						}
						if why == "" {
							why = t.overFrame(ctx, n.sid, at)
						}
						if why == "" {
							return n, at, nil
						}
						err, still = fmt.Errorf("%q", clip(why, 200)), false
					}
				}
			}
		}
		var f *fail
		if errors.As(err, &f) || errors.Is(err, errBrowserGone) {
			return node{}, point{}, err
		}
		if errors.Is(err, errGone) && refForm.MatchString(target) {
			return node{}, point{}, failf(exitUsage, "%s is no longer on the page; run `handwheel snap` for current refs", target)
		}
		if ctx.Err() == nil && (why == nil || !errors.Is(err, errMoving)) { // each check begins with it; what was found before says more
			why = err
		}
		pause := 50 * time.Millisecond
		if still {
			pause = 16 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return node{}, point{}, t.timeout(target, why)
		case <-time.After(pause):
		}
	}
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
		return node{}, point{}, failf(exitUsage, "%s is outside the visible page, which is %.0fx%.0f", target, size[0], size[1])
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
	if err := t.b.call(ctx, n.sid, "Page.getLayoutMetrics", nil, &m); err != nil {
		return "its frame does not answer"
	}
	if v := m.CSSVisualViewport; p.x < 0 || p.y < 0 || p.x >= v.ClientWidth || p.y >= v.ClientHeight {
		t.b.call(ctx, n.sid, "DOM.scrollIntoViewIfNeeded", map[string]any{"backendNodeId": n.backend}, nil) //nolint:errcheck // the next look decides
		return "its frame is outside the visible page"
	}
	var hit struct{ BackendNodeID int64 }
	if err := t.b.call(ctx, n.sid, "DOM.getNodeForLocation", map[string]any{"x": int(p.x + m.CSSVisualViewport.PageX), "y": int(p.y + m.CSSVisualViewport.PageY)}, &hit); err != nil {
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
	return t.b.call(ctx, a.sid, "DOM.resolveNode", map[string]any{"backendNodeId": a.backend, "objectGroup": "hw"}, &x) == nil &&
		t.b.call(ctx, b.sid, "DOM.resolveNode", map[string]any{"backendNodeId": b.backend, "objectGroup": "hw"}, &y) == nil &&
		t.b.call(ctx, a.sid, "Runtime.callFunctionOn", map[string]any{"functionDeclaration": "function (e) { return e.ownerDocument === this.ownerDocument }",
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
		if parent == sid || t.b.call(ctx, parent, "DOM.getFrameOwner", map[string]any{"frameId": frame}, &o) != nil {
			continue
		}
		why := ""
		t.on(ctx, node{parent, o.BackendNodeID}, clear, &why, p.x, p.y) //nolint:errcheck // a frame that just went is found gone by the click
		return why
	}
	return ""
}

// timeout says what was awaited and what stood in the way.
// others lists what a page has of a role, for an agent that got the name wrong.
func (t *tab) others(role string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, all, err := t.snapshot(ctx, nil, true, false)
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
			out = append(out, fmt.Sprintf("%s %q", t.ref(f.n), clip(f.name, 60)))
		}
	}
	if n > 8 {
		out = append(out, fmt.Sprintf("and %d more", n-8))
	}
	return strings.Join(out, ", ")
}

func (t *tab) timeout(target string, why error) error {
	if !t.answers() {
		return failf(exitCrashed, "the page does not answer: a script is holding it; `handwheel open <url>` or `handwheel end` gets out")
	}
	if why == nil {
		why = errNone
	}
	if errors.Is(why, errNone) {
		if plainWords.MatchString(target) {
			return failf(exitTimeout, "nothing on the page matches the CSS selector %s; to name words on the page use 'text:%s', or 'button:%s' for a control", target, target, target)
		}
		if m := roleForm.FindStringSubmatch(target); m != nil && targetable(m[1]) {
			if has := t.others(m[1]); has != "" {
				return failf(exitTimeout, "nothing on the page matches %s; of that role it has %s", target, has)
			}
		}
		return failf(exitTimeout, "nothing on the page matches %s; run `handwheel snap` to see what is there", target)
	}
	return failf(exitTimeout, "%s cannot be used: %v", target, why)
}

func (t *tab) mouse(ctx context.Context, sid, kind string, p point, button string, clicks, mods int) error {
	buttons := map[string]int{"left": 1, "right": 2, "middle": 4}[button]
	if kind == "mouseReleased" {
		buttons = 0
	}
	return t.b.call(ctx, sid, "Input.dispatchMouseEvent", map[string]any{
		"type": kind, "x": p.x, "y": p.y, "button": firstOf(button, "none"), "buttons": buttons, "clickCount": clicks, "modifiers": mods}, nil)
}

func (t *tab) click(ctx context.Context, target, button string, clicks int) error {
	n, p, err := t.aim(ctx, target)
	if err != nil {
		return err
	}
	if err := t.mouse(ctx, n.sid, "mouseMoved", p, "", 0, 0); err != nil {
		return err
	}
	for i := 1; i <= clicks; i++ {
		if err := t.mouse(ctx, n.sid, "mousePressed", p, button, i, 0); err != nil {
			return err
		}
		if err := t.mouse(ctx, n.sid, "mouseReleased", p, button, i, 0); err != nil {
			return err
		}
	}
	return nil
}

// drag presses on one element and lets go on another. A page that uses the
// browser's own drag and drop gets its events; one that follows the mouse gets that.
func (t *tab) drag(ctx context.Context, from, to string) error {
	// Before anything is pressed: a drag given up halfway is work to undo.
	if !pointForm.MatchString(to) {
		if _, err := t.one(ctx, to); err != nil {
			return err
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
	if err := t.b.call(ctx, n.sid, "Input.setInterceptDrags", map[string]any{"enabled": true}, nil); err != nil {
		return err
	}
	at, down, dropped := p, false, false
	defer func() {
		// Also after a failure: a button left down would turn the next click into a drag.
		c, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if down && !dropped {
			select {
			case data := <-began: // the browser is still carrying it, and would ignore the next drag
				t.b.call(c, n.sid, "Input.dispatchDragEvent", map[string]any{"type": "dragCancel", "x": at.x, "y": at.y, "data": data}, nil) //nolint:errcheck // best effort on a page that may be gone
			case <-time.After(100 * time.Millisecond):
			}
		}
		if down {
			t.mouse(c, n.sid, "mouseReleased", at, "left", 1, 0) //nolint:errcheck // best effort on a page that may be gone
		}
		t.b.call(c, n.sid, "Input.setInterceptDrags", map[string]any{"enabled": false}, nil) //nolint:errcheck // same
	}()
	if err := t.mouse(ctx, n.sid, "mouseMoved", p, "", 0, 0); err != nil {
		return err
	}
	if err := t.mouse(ctx, n.sid, "mousePressed", p, "left", 1, 0); err != nil {
		return err
	}
	down = true
	for i := 1.0; i <= 3; i++ { // past the distance at which a press becomes a drag
		at = point{p.x + 4*i, p.y + 4*i}
		if err := t.mouse(ctx, n.sid, "mouseMoved", at, "left", 0, 0); err != nil {
			return err
		}
	}
	m, q, err := t.aim(ctx, to)
	if err != nil {
		return err
	}
	if m.sid != n.sid {
		return failf(exitUsage, "%s and %s are in different sites' frames; a drag cannot cross them", from, to)
	}
	var data json.RawMessage
	select {
	case data = <-began:
	case <-time.After(100 * time.Millisecond):
	}
	if data != nil {
		for _, kind := range []string{"dragEnter", "dragOver", "drop"} {
			if err := t.b.call(ctx, n.sid, "Input.dispatchDragEvent", map[string]any{"type": kind, "x": q.x, "y": q.y, "data": data}, nil); err != nil {
				return err
			}
		}
		at, dropped = q, true
		return nil
	}
	dropped = true
	for i := 1.0; i <= 5; i++ {
		at = point{p.x + (q.x-p.x)*i/5, p.y + (q.y-p.y)*i/5}
		if err := t.mouse(ctx, n.sid, "mouseMoved", at, "left", 0, 0); err != nil {
			return err
		}
	}
	return nil
}

// fill sets a field as typing would: focus, select what is there, insert. Pickers
// and selects, which typing cannot drive, are set directly and told about it.
const fillStart = `function (text) {
  const el = this, tag = el.localName, type = (el.type || '').toLowerCase()
  const tell = () => { for (const e of ['input', 'change']) el.dispatchEvent(new Event(e, { bubbles: true })) }
  if (tag === 'select') {
    const want = text.trim().toLowerCase(), all = [...el.options]
    const o = all.find(o => o.value === text) || all.find(o => o.label.trim().toLowerCase() === want)
    if (!o) return { no: 'it has no such option', options: all.slice(0, 20).map(o => o.label.trim()) }
    if (o.disabled) return { no: 'that option is disabled' }
    if (el.multiple) o.selected = true; else el.value = o.value
    tell(); return { done: true, value: o.label.trim() }
  }
  if (tag === 'input' && ['checkbox', 'radio', 'file', 'button', 'submit', 'image', 'reset'].includes(type)) return { no: 'it is a ' + type + ', not a text field' }
  if (tag !== 'input' && tag !== 'textarea' && !el.isContentEditable) {
    return { no: 'it is <' + tag + '>, not a field' }
  }
  if (el.readOnly) return { no: 'it is read-only' }
  el.focus()
  if (['date', 'time', 'datetime-local', 'month', 'week', 'color', 'range'].includes(type)) {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(el, text); tell()
    if (el.value !== text && type !== 'range') return { no: 'a ' + type + ' field refused ' + JSON.stringify(text) }
    return { done: true, value: el.value }
  }
  if (el.select) el.select(); else getSelection().selectAllChildren(el)
  return { secret: type === 'password' }
}`

func (t *tab) fill(ctx context.Context, target, text string) (string, error) {
	n, _, err := t.aim(ctx, target)
	if err != nil {
		return "", err
	}
	var r struct {
		No, Value    string
		Options      []string
		Done, Secret bool
	}
	if err := t.on(ctx, n, fillStart, &r, text); err != nil {
		return "", err
	}
	if r.No != "" {
		for i, v := range r.Options {
			r.Options[i] = strconv.Quote(clip(v, 60))
		}
		if len(r.Options) > 0 {
			return "", failf(exitUsage, "%s has no option %q; it has %s", target, text, strings.Join(r.Options, ", "))
		}
		return "", failf(exitUsage, "%s cannot be filled: %q", target, clip(r.No, 200))
	}
	if r.Done {
		return fmt.Sprintf("now %q", clip(r.Value, 200)), nil
	}
	if text == "" {
		err = t.press(ctx, "Delete")
	} else {
		err = t.b.call(ctx, n.sid, "Input.insertText", map[string]any{"text": text}, nil)
	}
	if err != nil {
		return "", err
	}
	var now string
	if err := t.on(ctx, n, `function () { return 'value' in this ? this.value : this.innerText }`, &now); err != nil {
		if r.Secret { // what keeps it out of the log
			return fmt.Sprintf("(%d characters)", utf8.RuneCountInString(text)), nil
		}
		return "", nil //nolint:nilerr // filling a field may remove it; the fill itself happened
	}
	if r.Secret {
		return fmt.Sprintf("(%d characters)", utf8.RuneCountInString(now)), nil
	}
	if strings.TrimSpace(now) != strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n")) {
		t.note("the field now holds %q", clip(now, 200))
	}
	return "", nil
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

// macOS edits by menu command, not by key code, so the shortcut alone does nothing.
// An agent gets no copy or paste: the clipboard is the person's, and may hold a
// password.
var agentEdits = map[string]string{"a": "selectAll", "z": "undo"}
var personEdits = map[string]string{"a": "selectAll", "z": "undo", "c": "copy", "x": "cut"}

func (t *tab) press(ctx context.Context, combo string) error {
	parts := strings.Split(combo, "+")
	if strings.HasSuffix(combo, "+") { // "+" itself, alone or with modifiers
		parts = append(parts[:len(parts)-2], "+")
	}
	mods := 0
	for _, m := range parts[:len(parts)-1] {
		bit, ok := modBits[m]
		if !ok {
			return failf(exitUsage, "%s is not a modifier; use Alt, Control, Meta or Shift", m)
		}
		mods |= bit
	}
	name := parts[len(parts)-1]
	k, ok := keys[name]
	key := name
	if name == "Space" {
		key = " "
	}
	if !ok {
		if utf8.RuneCountInString(name) != 1 {
			return failf(exitUsage, "%s is not a key; use a character, or Enter, Tab, Escape, ArrowDown, F5 and the like", name)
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
	sid := t.focused(ctx)
	if err := t.b.call(ctx, sid, "Input.dispatchKeyEvent", ev, nil); err != nil {
		return err
	}
	return t.b.call(ctx, sid, "Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": key, "code": k.code, "windowsVirtualKeyCode": k.vk, "modifiers": mods}, nil)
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
	for _, k := range kids {
		sid := k[1]
		// A frame that is stuck must not hold up the keys meant for another.
		ctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		defer cancel()
		// Asked in a world the frame cannot reach: it could claim the keyboard otherwise.
		var w struct{ ExecutionContextID int }
		var r evalReply
		if t.b.call(ctx, sid, "Page.createIsolatedWorld", map[string]any{"frameId": k[0], "worldName": "handwheel"}, &w) == nil &&
			t.b.call(ctx, sid, "Runtime.evaluate", map[string]any{"contextId": w.ExecutionContextID, "expression": "document.hasFocus() && !!document.activeElement && document.activeElement !== document.body", "returnByValue": true}, &r) == nil && string(r.Result.Value) == "true" {
			return sid
		}
	}
	return t.sid
}

func (t *tab) wheel(ctx context.Context, p point, dx, dy float64, mods int) error {
	return t.call(ctx, "Input.dispatchMouseEvent", map[string]any{"type": "mouseWheel", "x": p.x, "y": p.y, "deltaX": dx, "deltaY": dy, "modifiers": mods}, nil)
}

type emulation struct {
	W, H         int
	DPR          float64
	Mobile       bool
	Scheme       string
	ReduceMotion bool
	CPU          float64
	Offline      bool
	Net          string
	Geo          bool
	Lat, Lon     float64
	Locale, Zone string
	Agent        string
}

// lines are the connections a page can be slowed to: latency in milliseconds, then
// bytes a second down and up, as Chromium's own tools set them.
var lines = map[string][3]float64{"": {0, -1, -1}, "3g": {562.5, 180000, 84375}, "4g": {165, 1012500, 168750}}

var systemPart = regexp.MustCompile(`\([^)]*\)`)

func media(scheme, motion string) map[string]any {
	return map[string]any{"features": []map[string]string{
		{"name": "prefers-color-scheme", "value": firstOf(scheme, "light")}, {"name": "prefers-reduced-motion", "value": motion}}}
}

func (t *tab) emulate(ctx context.Context, e emulation) error {
	t.mu.Lock()
	t.emu = e
	t.mu.Unlock()
	var err error
	if e.W == 0 && e.DPR == 0 && !e.Mobile {
		err = t.call(ctx, "Emulation.clearDeviceMetricsOverride", nil, nil)
	} else {
		err = t.call(ctx, "Emulation.setDeviceMetricsOverride", map[string]any{"width": e.W, "height": e.H, "deviceScaleFactor": e.DPR, "mobile": e.Mobile}, nil)
	}
	if err != nil {
		return err
	}
	phone := ""
	if e.Mobile { // a site may choose its layout by this alone
		phone = strings.Replace(systemPart.ReplaceAllString(t.b.agent, "(Linux; Android 10; K)"), " Safari/", " Mobile Safari/", 1)
	}
	motion := ""
	if e.ReduceMotion {
		motion = "reduce"
	}
	for _, c := range []struct {
		m string
		p any
	}{
		{"Emulation.setTouchEmulationEnabled", map[string]any{"enabled": e.Mobile}},
		{"Emulation.setEmulatedMedia", media(e.Scheme, motion)},
		{"Emulation.setCPUThrottlingRate", map[string]any{"rate": max(e.CPU, 1)}},
		{"Network.emulateNetworkConditions", map[string]any{"offline": e.Offline, "latency": lines[e.Net][0], "downloadThroughput": lines[e.Net][1], "uploadThroughput": lines[e.Net][2]}},
		{"Emulation.setLocaleOverride", map[string]any{"locale": e.Locale}},
		{"Emulation.setTimezoneOverride", map[string]any{"timezoneId": e.Zone}},
		{"Emulation.setUserAgentOverride", map[string]any{"userAgent": firstOf(e.Agent, phone), "acceptLanguage": e.Locale}},
	} {
		if err := t.call(ctx, c.m, c.p, nil); err != nil {
			return err
		}
	}
	if !e.Geo {
		return t.call(ctx, "Emulation.setGeolocationOverride", nil, nil) // with no place, there is none
	}
	t.s.mu.Lock()
	id := t.s.ctxID
	t.s.mu.Unlock()
	if err := t.b.call(ctx, "", "Browser.grantPermissions", map[string]any{"permissions": []string{"geolocation"}, "browserContextId": id}, nil); err != nil {
		return err
	}
	return t.call(ctx, "Emulation.setGeolocationOverride", map[string]any{"latitude": e.Lat, "longitude": e.Lon, "accuracy": 20}, nil)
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
		n, err := t.locate(ctx, target)
		if err != nil {
			if errors.Is(err, errNone) {
				return nil, t.timeout(target, err)
			}
			return nil, err
		}
		if n.sid != t.sid {
			return nil, failf(exitUsage, "%s is inside another site's frame; take the whole page", target)
		}
		// Measured by the browser: an element in a frame knows its place in that frame only.
		var q struct{ Quads [][]float64 }
		var at [2]float64
		if err := t.call(ctx, "DOM.getContentQuads", map[string]any{"backendNodeId": n.backend}, &q); err != nil && ctx.Err() != nil {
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
			return nil, failf(exitUsage, "%s is not visible", target)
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
	if err := t.call(ctx, "Page.captureScreenshot", p, &r); err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(r.Data)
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
			return "", failf(exitBug, "the value of %s cannot be returned: %v", clip(string(q), 80), err)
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
