package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"time"

	"github.com/Abhijeet34/handwheel/internal/api"
	"github.com/Abhijeet34/handwheel/internal/cdp"
	"github.com/Abhijeet34/handwheel/internal/signin"
)

// carry reads what signs a session in: its cookies, and the local storage of the
// pages it has open. One that does not answer is left out, and named.
func (s *session) carry(ctx context.Context) (signin.State, []string, error) {
	s.mu.Lock()
	b, id, tabs := s.b, s.ctxID, append([]*tab{}, s.tabs...)
	s.mu.Unlock()
	got := signin.State{Storage: map[string]map[string]string{}}
	var silent []string
	if b == nil {
		return got, nil, cdp.ErrGone
	}
	if err := b.Call(ctx, "", "Storage.getCookies", map[string]any{"browserContextId": id}, &got); err != nil {
		return got, nil, err
	}
	for _, t := range tabs {
		at := t.origin()
		if at == nil {
			continue
		}
		var all map[string]string
		c, cancel := context.WithTimeout(ctx, time.Second)
		err := t.apart(c, "location.origin === "+quoted(at[0])+" ? {...localStorage} : {}", &all)
		cancel()
		if err != nil {
			silent = append(silent, at[0])
		} else if len(all) > 0 {
			got.Storage[at[0]] = all
		}
	}
	return got, silent, nil
}

func quoted(s string) string { b, _ := json.Marshal(s); return string(b) }

// apart evaluates in a world of its own, where the page's scripts cannot answer instead.
func (t *tab) apart(ctx context.Context, expr string, out any) error {
	t.mu.Lock()
	frame := t.frame
	t.mu.Unlock()
	var w struct{ ExecutionContextID int }
	if err := t.call(ctx, "Page.createIsolatedWorld", map[string]any{"frameId": frame, "worldName": "handwheel"}, &w); err != nil {
		return err
	}
	var r evalReply
	if err := t.call(ctx, "Runtime.evaluate", map[string]any{"contextId": w.ExecutionContextID, "expression": expr, "returnByValue": true, "awaitPromise": true}, &r); err != nil {
		return err
	}
	if err := r.err(); err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(r.Result.Value, out)
}

// lend gives a session the cookies and storage of another. The storage is written as
// the page being opened starts; the caller ends that once it has, because a site
// empties its storage to sign out, and must not find it filled again.
func (t *tab) lend(ctx context.Context, in signin.State) (end func(), err error) {
	end = func() {}
	if len(in.Cookies) > 0 {
		t.s.mu.Lock()
		id := t.s.ctxID
		t.s.mu.Unlock()
		if err := t.b.Call(ctx, "", "Storage.setCookies", map[string]any{"cookies": in.Cookies, "browserContextId": id}, nil); err != nil {
			return end, err
		}
	}
	if len(in.Storage) == 0 {
		return end, nil
	}
	all, err := json.Marshal(in.Storage)
	if err != nil {
		return end, err
	}
	src := "{ const mine = (" + string(all) + ")[location.origin]; if (mine && !localStorage.length) for (const k in mine) localStorage.setItem(k, mine[k]) }"
	var r struct{ Identifier string }
	err = t.call(ctx, "Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": src, "worldName": "handwheel"}, &r)
	return func() {
		t.b.Send(t.sid, "Page.removeScriptToEvaluateOnNewDocument", map[string]any{"identifier": r.Identifier})
	}, err
}

// keep seals the sign-in of one host, if it is still the one on screen: a page could
// move to another as the person presses, and have that one replaced.
func (s *session) keep(ctx context.Context, want string) error {
	s.mu.Lock()
	t, human := s.active, s.human
	s.mu.Unlock()
	if !human {
		return errors.New("take the wheel first")
	}
	host := ""
	if t != nil {
		t.mu.Lock()
		host = api.SiteOf(t.url)
		t.mu.Unlock()
	}
	if host == "" {
		return errors.New("no site is open to keep a sign-in for")
	}
	if host != want {
		return fmt.Errorf("the page has moved to %s; nothing was kept", host)
	}
	in, silent, err := s.carry(ctx)
	if err != nil {
		return err
	}
	in = in.Only(host)
	for _, at := range silent {
		if u, err := url.Parse(at); err == nil && signin.Family(u.Hostname(), (&url.URL{Host: host}).Hostname()) {
			return fmt.Errorf("%s does not answer, so its sign-in cannot be kept", at)
		}
	}
	if len(in.Cookies) == 0 && len(in.Storage) == 0 {
		return fmt.Errorf("%s has stored nothing here, so there is no sign-in to keep", host)
	}
	in.Host, in.Kept = host, time.Now()
	if err := signin.Keep(ctx, in); err != nil {
		return err
	}
	s.record("human", "You kept the sign-in for "+host+" for 30 days", "", true, 0)
	s.changed()
	return nil
}

// signIn uses a kept sign-in in this session.
func (t *tab) signIn(ctx context.Context, host string) (end func(), err error) {
	end = func() {}
	asked := host
	host = signin.For(asked)
	raw, err := os.ReadFile(signin.File(host))
	if host == "" || err != nil {
		return end, api.Failf(api.ExitUsage, "no sign-in is kept for %s; open it, then `handwheel ask` a person to sign in and press Keep", asked)
	}
	box, err := signin.Sealer(ctx, false)
	if err != nil {
		return end, api.Failf(api.ExitHost, "%v", err)
	}
	var in signin.State
	if raw, err = box.Open(nil, nil, raw, []byte(host)); err == nil {
		err = json.Unmarshal(raw, &in)
	}
	if err != nil {
		return end, api.Failf(api.ExitHost, "the sign-in kept for %s cannot be read; a person can keep it again", host)
	}
	if time.Since(in.Kept) > signin.Lifetime {
		signin.Forget(host) //nolint:errcheck // refused either way
		return end, api.Failf(api.ExitUsage, "the sign-in kept for %s is over 30 days old; ask a person to sign in again", host)
	}
	if end, err = t.lend(ctx, in.Only(asked)); err != nil {
		return end, err
	}
	t.s.record("note", "The agent used the sign-in you kept for "+host, "", true, 0)
	return end, nil
}
