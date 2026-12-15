package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/Abhijeet34/handwheel/internal/api"
	"github.com/Abhijeet34/handwheel/internal/egress"
	"github.com/Abhijeet34/handwheel/internal/signin"
)

type order struct {
	Yes                                                                        bool
	Session, Do, Host, Why, Ref, Name, Tab, Phase, Button, Key, Code, Text, To string
	X, Y, DX, DY                                                               float64
	Clicks, Mods, KeyCode                                                      int
}

func (h *host) serveDo(w http.ResponseWriter, r *http.Request) {
	var o order
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&o); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	h.mu.Lock()
	s := h.sessions[o.Session]
	h.mu.Unlock()
	err := errors.New("that session has ended")
	if s != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		if o.Do == "point" {
			s.mu.Lock()
			t := s.active
			s.mu.Unlock()
			if t == nil {
				answer(w, map[string]any{"ok": false, "error": "no page is open"})
				return
			}
			ref, name, err := t.pointed(ctx, o.X, o.Y)
			if err != nil {
				answer(w, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			answer(w, map[string]any{"ok": true, "ref": ref, "name": name})
			return
		}
		err = h.obey(ctx, s, o)
	}
	if err != nil {
		answer(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	answer(w, map[string]any{"ok": true})
}

func (h *host) obey(ctx context.Context, s *session, o order) error {
	switch o.Do {
	case "take":
		s.take()
		return nil
	case "handback":
		if strings.TrimSpace(o.Text) != "" { // a word for the agent, given as the page goes back
			if err := s.comment("", "", o.Text); err != nil {
				return err
			}
		}
		s.handback(ctx)
		return nil
	case "end":
		h.end(s, "by you")
		return nil
	case "keep":
		return s.keep(ctx, o.Host)
	case "forget":
		if err := signin.Forget(o.Host); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		s.record("human", "You forgot the sign-in for "+o.Host, "", true, 0)
		h.publishState()
		return nil
	case "comment":
		return s.comment(o.Ref, o.Name, o.Text)
	case "allow":
		if _, _, err := net.SplitHostPort(o.Host); err != nil {
			return errors.New("that is not a host and port")
		}
		s.mu.Lock()
		why := s.seen[o.Host]
		if why != o.Why { // what they read is what they allow
			s.mu.Unlock()
			return fmt.Errorf("%s is now refused for another reason (%s); look again", o.Host, api.FirstOf(why, "none is known"))
		}
		delete(s.seen, o.Host)
		s.mu.Unlock()
		s.pol.Permit(o.Host, why == egress.ErrPrivate.Error() || why == egress.ErrSelf.Error())
		s.record("human", "You allowed "+o.Host+"; reload the page to use it", o.Host, true, 0)
		s.changed()
		return nil
	case "dialog":
		s.mu.Lock()
		var d *dialog
		human := s.human
		for _, t := range s.tabs {
			t.mu.Lock()
			if t.id == o.Tab {
				d = t.dialog
			}
			t.mu.Unlock()
		}
		s.mu.Unlock()
		if d == nil || !human {
			return errors.New("the page is no longer asking")
		}
		d.answer(o.Yes, o.Text)
		return nil
	case "tab":
		s.mu.Lock()
		if !s.human { // the agent's next command would land on a page it did not choose
			s.mu.Unlock()
			return errors.New("take the wheel first")
		}
		for _, t := range s.tabs {
			if t.id == o.Tab {
				s.active = t
			}
		}
		s.mu.Unlock()
		s.changed()
		return nil
	}
	s.mu.Lock()
	s.last = time.Now()
	human, clean := s.human, s.clean
	s.mu.Unlock()
	if !human {
		return errors.New("take the wheel first")
	}
	select { // nothing is typed into a page that is still being loaded afresh
	case <-clean:
	case <-ctx.Done():
		return errors.New("the page is still being made ready; try again")
	}
	s.mu.Lock()
	t, fit := s.active, s.human && !s.ended && s.clean == clean && s.fit == clean
	s.mu.Unlock()
	if !fit { // handed back, or given up, while this waited
		return errors.New("take the wheel first")
	}
	if t == nil {
		return errors.New("no page is open")
	}
	if o.Do == "mouse" || o.Do == "wheel" {
		if t, o.Button = s.pressing(t, o.Do, o.Phase, o.Button); t == nil {
			return nil
		}
	}
	switch o.Do {
	case "mouse":
		kind := map[string]string{"down": "mousePressed", "up": "mouseReleased", "move": "mouseMoved"}[o.Phase]
		return t.mouse(ctx, t.sid, kind, point{o.X, o.Y}, o.Button, o.Clicks, o.Mods)
	case "wheel":
		return t.wheel(ctx, point{o.X, o.Y}, o.DX, o.DY, o.Mods)
	case "text":
		return t.b.Call(ctx, t.focused(ctx), "Input.insertText", map[string]any{"text": o.Text}, nil)
	case "key":
		ev := map[string]any{"type": "keyUp", "key": o.Key, "code": o.Code, "windowsVirtualKeyCode": o.KeyCode, "modifiers": o.Mods}
		if o.Phase == "down" {
			ev["type"] = "rawKeyDown"
			if o.Key == "Enter" {
				o.Text = "\r"
			}
			if o.Text != "" && o.Mods&^9 == 0 {
				ev["type"], ev["text"] = "keyDown", o.Text
			}
			if c, ok := personEdits[strings.ToLower(o.Key)]; ok && o.Mods&(2|4) != 0 {
				ev["commands"] = []string{c}
			}
		}
		return t.b.Call(ctx, t.focused(ctx), "Input.dispatchKeyEvent", ev, nil)
	case "nav":
		switch o.To {
		case "back":
			return t.history(ctx, -1)
		case "forward":
			return t.history(ctx, 1)
		case "reload":
			return t.call(ctx, "Page.reload", nil, nil)
		}
		to, err := address(o.To)
		if err != nil {
			return err
		}
		return t.call(ctx, "Page.navigate", map[string]any{"url": to}, nil)
	}
	return errors.New("unknown request")
}

// press is a button the person holds down, and the tab it went down in.
type press struct {
	t      *tab
	button string
}

// pressing says which tab and button a mouse order is for: until a button is let up, the
// ones it went down with, though a window may have opened over the tab, and though a browser
// names only the last of several buttons. The tab is nil for a button let up that was not
// down, and for a person who has just handed back. A press whose end never came, as when the console lost its host, ends first.
func (s *session) pressing(t *tab, do, phase, button string) (*tab, string) {
	s.mu.Lock()
	if !s.human {
		s.mu.Unlock()
		return nil, ""
	}
	was := s.pressed
	held := do == "mouse" && (phase == "up" || phase == "move" && button != "" && button != "none")
	if held && was != nil {
		t, button = was.t, was.button
	}
	if phase == "up" && was == nil {
		t = nil
	}
	if !held || phase == "up" {
		s.pressed = nil
	}
	if do == "mouse" && phase == "down" {
		s.pressed = &press{t, button}
	}
	s.mu.Unlock()
	if was != nil && !held {
		was.t.letUp(was.t.sid, was.button)
	}
	return t, button
}
