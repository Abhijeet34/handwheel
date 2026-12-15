package host

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/Abhijeet34/handwheel/internal/api"
)

// A person who watches can say something about a part of the page without taking the
// wheel: they point at it, and the agent reads their words with its next result.

const maxComments = 50

var tagChars = regexp.MustCompile(`[^a-z0-9-]`)

// pointed is the part of the page at a point of its picture: a ref the agent can use, and
// what to call it.
func (t *tab) pointed(ctx context.Context, x, y float64) (ref, name string, err error) {
	var m struct {
		CSSVisualViewport struct{ PageX, PageY float64 }
	}
	if err := t.call(ctx, "Page.getLayoutMetrics", nil, &m); err != nil {
		return "", "", err
	}
	var hit struct{ BackendNodeID int64 }
	if err := t.placed(ctx, t.sid, "DOM.getNodeForLocation", map[string]any{"x": int(x + m.CSSVisualViewport.PageX), "y": int(y + m.CSSVisualViewport.PageY)}, &hit); err != nil {
		return "", "", errors.New("nothing of the page is there")
	}
	n, err := t.via(ctx, node{t.sid, hit.BackendNodeID}, `function () { const e = this.nodeType === 1 ? this : this.parentElement; return e.closest('a, button, input, select, textarea, label, [role]') || e }`)
	if err != nil {
		return "", "", err
	}
	var what struct{ Tag, Said string }
	if err := t.on(ctx, n, `function () { return { tag: this.localName, said: (this.ariaLabel || this.alt || this.placeholder || (this.type === 'password' ? '' : this.innerText) || '').trim().replace(/\s+/g, ' ') } }`, &what); err != nil {
		return "", "", err
	}
	name = "<" + api.Clip(tagChars.ReplaceAllString(what.Tag, ""), 40) + ">" // the page could make it say anything
	if what.Said != "" {
		name += fmt.Sprintf(" %q", api.Clip(what.Said, 60))
	}
	return t.ref(n), name, nil
}

// comment keeps the person's words for the agent. ref is empty for the page as a whole.
func (s *session) comment(ref, name, text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return errors.New("write what the agent should know")
	}
	if utf8.RuneCountInString(text) > 2000 {
		return errors.New("that is too long; keep it under 2000 characters")
	}
	about := "the page"
	if ref != "" {
		if !refForm.MatchString(ref) {
			return errors.New("that is not a part of the page")
		}
		about = ref + " " + name
	}
	s.mu.Lock()
	if len(s.comments) >= maxComments {
		s.mu.Unlock()
		return fmt.Errorf("%d comments are waiting for the agent already", maxComments)
	}
	s.comments = append(s.comments, fmt.Sprintf("the person says of %s: %q", about, text))
	s.mu.Unlock()
	s.record("human", "You said of "+about+": "+text, "", true, 0)
	s.changed()
	return nil
}
