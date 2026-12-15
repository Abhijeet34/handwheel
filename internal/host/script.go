package host

import (
	"context"
	"fmt"
	"strings"

	"github.com/Abhijeet34/handwheel/internal/api"
)

// The commands that change something, and so belong in a script that repeats a session.
// What only reads does not: a replay checks with wait, and reads what it needs again.
var steps = words("open click fill type press drag hover check uncheck scroll wait eval upload save shot tab close back forward reload emulate mock ask")

const maxSteps = 5000

// stable names an element so that the same page, opened again, gives the same one: its
// role and name when they are unique, else a selector that is. A ref lives for one page.
const stableCSS = `function () {
  const el = this.nodeType === 1 ? this : this.parentElement, one = (q) => { try { return document.querySelectorAll(q).length === 1 } catch { return false } }
  const made = (v) => /\d{4,}|[:{}]|^[a-f0-9-]{16,}$/i.test(v) // what a framework generates changes with each build
  if (el.id && !made(el.id) && one('#' + CSS.escape(el.id))) return '#' + CSS.escape(el.id)
  for (const a of ['data-testid', 'data-test', 'data-qa', 'name', 'aria-label', 'placeholder']) {
    const v = el.getAttribute(a)
    if (v && !made(v)) { const q = el.localName + '[' + a + '=' + JSON.stringify(v) + ']'; if (one(q)) return q }
  }
  const path = []
  for (let e = el; e && e.nodeType === 1 && e !== document.documentElement; e = e.parentElement) {
    if (e !== el && e.id && !made(e.id) && one('#' + CSS.escape(e.id))) { path.unshift('#' + CSS.escape(e.id)); break }
    const same = e.parentElement ? [...e.parentElement.children].filter((c) => c.localName === e.localName) : [e]
    path.unshift(e.localName + (same.length > 1 ? ':nth-of-type(' + (same.indexOf(e) + 1) + ')' : ''))
  }
  const q = path.join(' > ')
  return one(q) ? q : ''
}`

func (t *tab) stable(ctx context.Context, ref string) (string, bool) {
	t.mu.Lock()
	n, ok := t.refs[ref]
	t.mu.Unlock()
	if !ok {
		return ref, false
	}
	var ax struct {
		Nodes []struct {
			Role, Name axValue
			Ignored    bool
		}
	}
	if t.b.Call(ctx, n.sid, "Accessibility.getPartialAXTree", map[string]any{"backendNodeId": n.backend, "fetchRelatives": false}, &ax) == nil {
		for _, a := range ax.Nodes {
			role, name := a.Role.str(), fields(a.Name.str())
			if as := named[role]; as != "" {
				role = as
			}
			if a.Ignored || name == "" || !targetable(role) || len(name) > 80 {
				continue
			}
			want := role + ":" + name
			if m, err := t.locate(ctx, want); err == nil && m == n {
				return want, true
			}
		}
	}
	if n.sid == t.sid { // a selector reaches only the top document
		var q string
		if t.on(ctx, n, stableCSS, &q) == nil && q != "" {
			return q, true
		}
	}
	return ref, false
}

// step adds a command that worked to the session's script, its targets made stable.
// It runs before the command, while the elements it names still exist.
func (s *session) step(ctx context.Context, args []string, o api.Options) func(r *api.Reply) {
	if !steps[args[0]] {
		return func(*api.Reply) {}
	}
	t, _ := s.page()
	out := append([]string(nil), args...)
	var lost []string
	if t != nil {
		for i, a := range out[1:] {
			if refForm.MatchString(a) && (i == 0 || args[0] == "drag" || args[0] == "scroll" || args[0] == "fill" && i%2 == 0) {
				if q, ok := t.stable(ctx, a); ok {
					out[i+1] = q
				} else {
					lost = append(lost, a)
				}
			}
		}
	}
	return func(r *api.Reply) {
		if r.Code != 0 {
			return
		}
		line := strings.Join(quoteAll(out), " ")
		switch {
		case args[0] == "open":
			if at, err := address(o.Pos[0]); err == nil && bare(at) != at {
				line = strings.Replace(line, quoteAll(o.Pos[:1])[0], quoteAll([]string{bare(at)})[0], 1)
				line = "# the address carried a sign-in, left out here\n" + line
			}
		// A password is the person's, or the agent's to give again; never kept here.
		case args[0] == "fill":
			s.mu.Lock()
			some := len(s.secret) > 0
			s.mu.Unlock()
			if words, err := api.Parse(out[1:], api.Commands["fill"].Flags); some && err == nil {
				line = "fill " + strings.Join(s.without(words.Pos, func(string) string { return "'{{password}}'" }), " ")
			}
		case args[0] == "type" && t != nil && t.secretFocus(ctx):
			line = "type '{{password}}'"
		}
		if len(lost) > 0 {
			line = fmt.Sprintf("# %s named nothing that stays the same; snap and name it again\n%s", strings.Join(lost, ", "), line)
		}
		s.mu.Lock()
		if len(s.script) < maxSteps {
			s.script = append(s.script, line)
		}
		s.mu.Unlock()
	}
}

func (t *tab) secretFocus(ctx context.Context) bool {
	var r evalReply
	return t.b.Call(ctx, t.focused(ctx), "Runtime.evaluate", map[string]any{"expression": "document.activeElement?.type === 'password'", "returnByValue": true}, &r) == nil && string(r.Result.Value) == "true"
}

func doScript(_ context.Context, s *session, o api.Options, _ *api.Call, r *api.Reply) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if o.Has("clear") {
		s.script = nil
		r.Text = "the script is empty"
		return nil
	}
	if len(s.script) == 0 {
		r.Text = "nothing done yet that a script would repeat"
		return nil
	}
	head := "# handwheel run <this file>, with name=value for each {{name}}"
	r.Page = head + "\n" + strings.Join(s.script, "\n")
	r.Text = fmt.Sprintf("%d steps", len(s.script))
	if len(s.script) >= maxSteps {
		r.Text += fmt.Sprintf("; the first %d only", maxSteps)
	}
	return nil
}
