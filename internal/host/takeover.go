package host

import (
	"context"
	"fmt"
	"net/url"
	"sync"
	"time"

	"github.com/Abhijeet34/handwheel/internal/api"
)

// dialog is a confirm or the like that a page opened while the person drives. It
// is theirs to answer.
type dialog struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
	Hint string `json:"hint"` // what a prompt suggests
	Tab  string `json:"tab"`
	t    *tab
	sid  string
}

// take gives the wheel to the person and stops the agent's verb in flight.
func (s *session) take() {
	s.mu.Lock()
	if s.human || s.ended {
		s.mu.Unlock()
		return
	}
	clean := make(chan struct{})
	s.human, s.back, s.clean, s.took = true, make(chan struct{}), clean, time.Now()
	if len(s.script) > 0 && len(s.script) < maxSteps {
		s.script = append(s.script, "# a person drove here; `ask` would wait for them")
	}
	for _, t := range s.tabs {
		t.mu.Lock()
		t.had = [2]int{t.dropped + len(t.console), t.netGone + len(t.net)}
		for _, q := range t.net { // a socket opened before goes on talking, of what the person does
			q.had = q.lost + len(q.talk)
			q.theirs = q.theirs || q.end == 0
		}
		t.mu.Unlock()
	}
	if s.stop != nil {
		s.stop()
	}
	s.mu.Unlock()
	go s.scrub(clean)
	s.record("human", "You took the wheel", "", true, 0)
	s.changed()
}

// scrub makes the session fit to type a password in. A script the agent ran could
// still be listening: in its page, in a window that page can reach, or in a worker.
// Which of them it touched cannot be known, so once it has run any, every old tab is
// closed, the browser is asked whether they are gone, and their pages open in new ones.
func (s *session) scrub(clean chan struct{}) {
	s.scrubbing.Lock() // a person may hand back and take again before the first is done
	defer s.scrubbing.Unlock()
	err := s.renew()
	s.mu.Lock()
	if err == nil && s.human && s.clean == clean {
		s.fit = clean
		s.asks.Store(true)
	}
	s.mu.Unlock()
	close(clean)    // only says that it is over; obey looks at fit
	if err != nil { // better no session than one that listens
		s.h.logf("session %s: its pages could not be made safe for the person: %v", s.name, err)
		s.h.end(s, "as its pages could not be made safe to type in")
	}
}

func (s *session) renew() error {
	for range 400 { // the command just stopped may still be on its way out
		s.mu.Lock()
		busy := s.busy && s.stop != nil
		s.mu.Unlock()
		if !busy {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	s.mu.Lock()
	ran, b, id, was := s.ran, s.b, s.ctxID, s.active
	none := len(ran) == 0 && !s.empty
	s.empty = false
	old := append([]*tab{}, s.tabs...)
	s.ran = nil
	s.mu.Unlock()
	if none || b == nil || !b.alive() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	first, err := s.newTab(ctx)
	if err == nil {
		err = s.only(ctx, b, id, first)
	}
	if err != nil {
		return err
	}
	if ran == nil {
		ran = map[string]bool{}
	}
	for _, t := range old {
		for _, o := range t.origin() {
			ran[o] = true
		}
	}
	for origin := range ran {
		if err := first.call(ctx, "Storage.clearDataForOrigin", map[string]any{"origin": origin, "storageTypes": "service_workers,cache_storage"}, nil); err != nil {
			return fmt.Errorf("the workers of %s: %w", origin, err)
		}
	}
	var wg sync.WaitGroup
	active := first
	for i, o := range old {
		t := first
		if i > 0 {
			if t, err = s.newTab(ctx); err != nil {
				s.record("note", fmt.Sprintf("%d of your pages did not open again", len(old)-i), "", false, 0)
				break
			}
		}
		if o == was {
			active = t
			s.mu.Lock()
			s.shown = t
			s.mu.Unlock()
			t.show(nil) // behind another tab it would not be drawn, and would not place the cursor
		}
		o.mu.Lock()
		to, emu := o.url, o.emu
		o.mu.Unlock()
		wg.Go(func() {
			if err := t.reopen(to, emu); err != nil {
				s.h.logf("session %s: %s did not open again: %v", s.name, to, err)
				s.record("note", "This page did not open again in time: "+to, "", false, 0)
			}
		})
	}
	s.mu.Lock()
	s.active = active
	s.mu.Unlock()
	wg.Wait()
	s.record("note", "Every page was opened again in a new tab, because the agent had run scripts of its own here", "", true, 0)
	return nil
}

// only closes every page of the session but one, and returns when the browser itself
// lists no other.
func (s *session) only(ctx context.Context, b *browser, id string, keep *tab) error {
	for calm := 0; calm < 2; {
		s.mu.Lock()
		left := append([]*tab{}, s.tabs...)
		s.mu.Unlock()
		for _, t := range left {
			if t == keep {
				continue
			}
			for _, sid := range t.sessions() {
				// A page in an endless loop would not close, and one that was stopped can
				// start another, so it is told each time round. Its answer is not waited
				// for: the list of what is left decides.
				b.Send(sid, "Runtime.terminateExecution", nil)
			}
		}
		var r struct {
			TargetInfos []targetInfo
		}
		if err := b.Call(ctx, "", "Target.getTargets", nil, &r); err != nil {
			return err
		}
		calm++
		for _, x := range r.TargetInfos {
			if x.Type != "page" || x.BrowserContextID != id || x.TargetID == keep.id {
				continue
			}
			calm = 0
			if err := b.Call(ctx, "", "Target.closeTarget", map[string]any{"targetId": x.TargetID}, nil); err != nil && ctx.Err() != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	s.mu.Lock()
	s.tabs = []*tab{keep}
	s.mu.Unlock()
	return nil
}

// reopen puts a page into a new tab, as far as its document's arrival.
func (t *tab) reopen(to string, emu emulation) error {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if emu != (emulation{}) {
		if err := t.emulate(ctx, emu); err != nil {
			return err
		}
	}
	if to == "" || to == "about:blank" {
		return nil
	}
	if err := t.call(ctx, "Page.navigate", map[string]any{"url": to}, nil); err != nil {
		return err
	}
	if err := t.until(ctx, func() bool { return t.url != "about:blank" }); err != nil {
		return err
	}
	// A quick page is worth its whole load: the field that takes the first key may come last.
	c, done := context.WithTimeout(ctx, 2*time.Second)
	defer done()
	if t.until(c, func() bool { return !t.loading }) == nil { // a slow one is shown as it is
		// A field gets its autofocus when the page is first drawn, and a hidden page is not.
		t.eval(c, "document.hidden || new Promise(r => requestAnimationFrame(() => requestAnimationFrame(() => r(true))))", nil) //nolint:errcheck // same
	}
	return nil
}

// origin is the site a tab shows, if it shows one.
func (t *tab) origin() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if u, err := url.Parse(t.url); err == nil && u.Host != "" {
		return []string{u.Scheme + "://" + u.Host}
	}
	return nil
}

// scripted remembers where the agent ran a script.
func (s *session) scripted(t *tab) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ran == nil {
		s.ran = map[string]bool{}
	}
	at := t.origin()
	if at == nil { // an empty page belongs to the one that opened it, whichever that was
		for _, x := range s.tabs {
			at = append(at, x.origin()...)
		}
	}
	for _, o := range at {
		s.ran[o] = true
	}
	s.empty = s.empty || len(at) == 0
}

func (d *dialog) answer(yes bool, text string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	d.t.b.Call(ctx, d.sid, "Page.handleJavaScriptDialog", map[string]any{"accept": yes, "promptText": text}, nil) //nolint:errcheck // the page may have closed it first
}

func (s *session) handback(ctx context.Context) {
	s.mu.Lock()
	b, held := s.b, s.pressed
	s.pressed = nil
	s.mu.Unlock()
	if held != nil {
		held.t.letUp(held.t.sid, held.button)
	}
	if b != nil {
		// What the pages did while the person drove may still be on its way in.
		b.Flush(ctx) //nolint:errcheck // a browser that is gone has nothing more to say
	}
	s.mu.Lock()
	if !s.human || s.ended {
		s.mu.Unlock()
		return
	}
	s.human, s.ask, s.last = false, "", time.Now()
	held, s.pressed = s.pressed, nil // pressed since, in another console
	// The agent cannot see what the person did, and should know that something happened.
	s.comments = append(s.comments, fmt.Sprintf("a person drove for %s and handed it back; snap to see the page as they left it", time.Since(s.took).Round(time.Second)))
	for _, t := range s.tabs { // what happened while the person drove is theirs
		t.mu.Lock()
		t.drop()
		t.mu.Unlock()
	}
	s.turns++
	close(s.back)
	s.asks.Store(false)
	var left []*dialog
	for _, t := range s.tabs {
		t.mu.Lock()
		if t.dialog != nil {
			left = append(left, t.dialog)
		}
		t.mu.Unlock()
	}
	s.mu.Unlock()
	if held != nil {
		held.t.letUp(held.t.sid, held.button)
	}
	for _, d := range left {
		go d.answer(false, "")
	}
	s.record("human", "You handed it back", "", true, 0)
	s.changed()
}

// request asks the person to act and waits until they take the wheel and hand it back.
func (s *session) request(ctx context.Context, what string) error {
	s.mu.Lock()
	s.ask, s.asked = what, time.Now()
	s.askBy, _ = ctx.Deadline()
	turns := s.turns
	s.mu.Unlock()
	if what != "" {
		s.record("note", "Asked you: "+what, "", true, 0)
	}
	s.changed()
	defer func() {
		s.mu.Lock()
		s.ask = ""
		s.mu.Unlock()
		s.changed()
	}()
	if what != "" {
		if err := s.h.summon(); err != nil {
			return api.Failf(api.ExitHost, "%v, so nobody can see the request", err)
		}
	}
	for {
		s.mu.Lock()
		human, back, ended, turned := s.human, s.back, s.ended, s.turns != turns
		s.mu.Unlock()
		if ended {
			return api.Failf(api.ExitHost, "the person ended this session")
		}
		if turned {
			return nil
		}
		if human {
			select {
			case <-back:
				continue
			case <-ctx.Done():
				return api.Failf(api.ExitHuman, "the person is still driving; run the same command to keep waiting")
			}
		}
		select {
		case <-ctx.Done():
			if what != "" {
				s.record("note", "Nobody answered in time; the agent was told", "", true, 0)
			}
			return api.Failf(api.ExitTimeout, "nobody answered; `handwheel console` shows the person this session")
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// asked answers a page's dialog for the agent.
func (t *tab) asked(d *dialog, agreed bool, answer string) {
	if d.Kind == "alert" || d.Kind == "beforeunload" || agreed {
		t.note("%s dialog accepted: %q", d.Kind, api.Clip(d.Text, 300))
		d.answer(true, answer)
		return
	}
	t.note("%s dialog dismissed: %q; run it again with --accept to agree", d.Kind, api.Clip(d.Text, 300))
	d.answer(false, "")
}
