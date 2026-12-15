package host

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Abhijeet34/handwheel/internal/api"
)

func TestFindKeepsTheLinesAskedFor(t *testing.T) {
	s := open(t, "/names")
	out := s.ok("text", "--find", "TWICE")
	if !strings.Contains(out, "ok 2 of") || strings.Contains(out, "Plain") {
		t.Fatal(out)
	}
	s.has("ok 0 of", "snap", "--find", "absent")
}

// On a slow machine a form is sent some time after the click that sends it. Until then,
// what is read next would be the page it leaves. This page is as slow on any machine.
func TestAClickWaitsForANavigationItAskedFor(t *testing.T) {
	s := open(t, "/slowtoleave")
	s.has("/second", "click", "button:Leave")
}

// ---------------------------------------------------------------- the person

type person struct {
	t testing.TB
	c *http.Client
	u string
}

func enter(t testing.TB) person {
	t.Helper()
	if out := hw("x", "console"); out.code != 0 || strings.Contains(out.out, "key=") {
		t.Fatalf("console: %+v", out)
	}
	raw, err := os.ReadFile(filepath.Join(os.Getenv("HANDWHEEL_HOME"), "url"))
	if err != nil {
		t.Fatal(err)
	}
	still := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := still.Get(string(raw))
	if err != nil || res.StatusCode != http.StatusSeeOther {
		t.Fatalf("enter: %v %v", res, err)
	}
	res.Body.Close()
	ck := res.Cookies()[0]
	if !ck.HttpOnly || ck.SameSite != http.SameSiteStrictMode || ck.Path != theHost().path || len(ck.Path) < 40 {
		t.Fatalf("the console cookie is loose: %+v", ck)
	}
	p := person{t, &http.Client{Transport: cookieJar{ck}}, fmt.Sprintf("http://127.0.0.1:%d%s", theHost().port, strings.TrimSuffix(theHost().path, "/"))}
	return p
}

type cookieJar struct{ c *http.Cookie }

func (j cookieJar) RoundTrip(r *http.Request) (*http.Response, error) {
	r.AddCookie(j.c)
	return http.DefaultTransport.RoundTrip(r)
}

func (p person) do(v map[string]any) string {
	p.t.Helper()
	b, _ := json.Marshal(v)
	r, _ := http.NewRequest("POST", p.u+"/ui/do", bytes.NewReader(b))
	r.Header.Set("X-Handwheel", "1")
	res, err := p.c.Do(r)
	if err != nil {
		p.t.Fatal(err)
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	return string(out)
}

func TestALinkUsedTwiceSignsEveryConsoleOut(t *testing.T) {
	p := enter(t)
	stream, err := p.c.Get(p.u + "/ui/events")
	if err != nil || stream.StatusCode != http.StatusOK {
		t.Fatal(stream, err)
	}
	defer stream.Body.Close()
	raw, err := os.ReadFile(filepath.Join(os.Getenv("HANDWHEEL_HOME"), "url"))
	if err != nil {
		t.Fatal(err)
	}
	again, err := http.Get(string(raw))
	if err != nil || again.StatusCode != http.StatusUnauthorized {
		t.Fatal("a console link works twice")
	}
	again.Body.Close()
	ended := make(chan struct{})
	go func() { io.Copy(io.Discard, stream.Body); close(ended) }()
	select {
	case <-ended:
	case <-time.After(3 * time.Second):
		t.Fatal("the first console still watches")
	}
	if out := p.do(map[string]any{"session": "x", "do": "take"}); !strings.Contains(out, "Open this console") {
		t.Fatal("the first console still drives: " + out)
	}
	if q := enter(t); !strings.Contains(q.do(map[string]any{"session": "nobody", "do": "take"}), "error") {
		t.Fatal("a new console cannot be opened afterwards")
	}
}

func TestASlowViewerEndsOnTheLastPicture(t *testing.T) {
	s := open(t, "/")
	x := s.h(t)
	ch := make(chan []byte, 1)
	x.mu.Lock()
	x.watch[ch] = true
	at := x.active
	x.mu.Unlock()
	for _, n := range []string{"b25l", "dHdv", "bGFzdA=="} {
		x.frame(at, json.RawMessage(`{"data":"`+n+`","metadata":{"deviceWidth":1,"deviceHeight":1}}`))
	}
	x.mu.Lock()
	delete(x.watch, ch)
	x.mu.Unlock()
	if got := string(<-ch); !strings.Contains(got, "bGFzdA==") {
		t.Fatal(got)
	}
}

func TestAConsoleThatCannotOpenTellsNoKey(t *testing.T) {
	h := theHost()
	was := h.showConsole
	defer func() { h.showConsole = was }()
	key := ""
	h.showConsole = func(u string) error {
		key = u[strings.Index(u, "key=")+4:]
		return fmt.Errorf("no way to open %s", u)
	}
	if out := hw("x", "console"); out.code == 0 || strings.Contains(out.err+out.out, key) {
		t.Fatalf("%+v", out)
	}
	res, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/enter?key=%s", h.port, key))
	if err != nil || res.StatusCode != http.StatusUnauthorized {
		t.Fatal("the key still works", res, err)
	}
	res.Body.Close()
}

// stop and status look for a host as it goes, and must not start another.
func TestLookingForAHostStartsNone(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	dir := t.TempDir()
	t.Setenv("HANDWHEEL_PORT", fmt.Sprint(p))
	t.Setenv("HANDWHEEL_HOME", dir)
	if out := hw("x", "status"); !strings.Contains(out.out, "not running") {
		t.Fatal(out)
	}
	if left, _ := os.ReadDir(dir); len(left) > 0 {
		t.Fatalf("a host was started: %v", left)
	}
}

// An agent that asks is heard: the console opens by itself, once for several.
func TestAskOpensTheConsole(t *testing.T) {
	s := open(t, "/")
	h := theHost()
	for i := 0; ; i++ { // consoles of the tests before this one
		h.mu.Lock()
		n := len(h.subs)
		h.asked = time.Time{}
		h.mu.Unlock()
		if n == 0 {
			break
		}
		if i == 100 {
			t.Fatalf("%d consoles are still open", n)
		}
		time.Sleep(20 * time.Millisecond)
	}
	var opened atomic.Int32
	was := h.showConsole
	defer func() { h.showConsole = was }()
	h.showConsole = func(string) error { opened.Add(1); return nil }
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() { s.fails(api.ExitTimeout, "nobody answered", "ask", "Sign in", "--timeout", "300ms") })
	}
	wg.Wait()
	if n := opened.Load(); n != 1 {
		t.Fatalf("three requests opened %d consoles", n)
	}
	h.mu.Lock()
	h.asked = time.Time{}
	h.mu.Unlock()
	h.showConsole = func(string) error { return errors.New("no display") }
	s.fails(api.ExitHost, "nobody can see the request", "ask", "Sign in")
	h.showConsole = was
	p := enter(t)
	stream, err := p.c.Get(p.u + "/ui/events")
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	s.fails(api.ExitTimeout, "nobody answered", "ask", "Sign in", "--timeout", "300ms") // one is open, so none is needed
	x := s.h(t)
	x.mu.Lock()
	defer x.mu.Unlock()
	if last := x.log[len(x.log)-1].Text; !strings.HasPrefix(last, "Nobody answered") {
		t.Fatalf("the log leaves the request open: %q", last)
	}
}

func TestTheHostAnswersOnlyItsOwn(t *testing.T) {
	u := fmt.Sprintf("http://127.0.0.1:%d", theHost().port)
	try := func(method, path string, set func(*http.Request)) int {
		r, _ := http.NewRequest(method, u+path, strings.NewReader(`{"args":["snap"],"session":"x"}`))
		if set != nil {
			set(r)
		}
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	auth := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+theHost().token) }
	ck := func(r *http.Request) { r.AddCookie(&http.Cookie{Name: "handwheel", Value: theHost().cookie}) }
	for _, c := range []struct {
		name, method, path string
		set                func(*http.Request)
		want               int
	}{
		{"no token", "POST", "/v1/run", nil, 401},
		{"token", "POST", "/v1/run", auth, 200},
		{"rebound name", "POST", "/v1/run", func(r *http.Request) { auth(r); r.Host = "evil.example:80" }, 403},
		{"console at the root", "GET", "/", ck, 404},
		{"console without cookie", "GET", theHost().path, nil, 401},
		{"console with the agent's token", "GET", theHost().path, auth, 401},
		{"console", "GET", theHost().path, ck, 200},
		{"forged post", "POST", theHost().path + "ui/do", ck, 403},
		{"old link", "GET", "/enter?key=x", nil, 401},
	} {
		if got := try(c.method, c.path, c.set); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
	st, err := os.Stat(filepath.Join(os.Getenv("HANDWHEEL_HOME"), "token"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("token file: %v %v", st, err)
	}
}

func TestTheConsoleIsToldTheHostIsStopping(t *testing.T) {
	h := &host{sessions: map[string]*session{}, subs: map[chan []byte]bool{}}
	ch := make(chan []byte, 1)
	h.subs[ch] = true
	h.shutdown()
	if m := string(<-ch); !strings.HasPrefix(m, "event: bye\n") {
		t.Fatal(m)
	}
}

func TestFramesReachTheConsole(t *testing.T) {
	s := open(t, "/")
	p := enter(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r, _ := http.NewRequestWithContext(ctx, "GET", p.u+"/ui/frames?session="+s.name, nil)
	res, err := p.c.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b := make([]byte, 200)
	if _, err := io.ReadAtLeast(res.Body, b, 100); err != nil || !strings.HasPrefix(string(b), "event: frame\ndata: {\"h\":") {
		t.Fatalf("%v %s", err, b)
	}
}

// The list of sessions shows a still of each page. Taking one must not change the
// picture a person is watching, which a scaled capture did: it shrank to a quarter.
func TestTheConsoleShowsAStillOfEachSession(t *testing.T) {
	s := open(t, "/")
	p := enter(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	r, _ := http.NewRequestWithContext(ctx, "GET", p.u+"/ui/frames?session="+s.name, nil)
	live, err := p.c.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Body.Close()
	lines := bufio.NewScanner(live.Body)
	lines.Buffer(nil, 8<<20)
	width := func() float64 {
		for lines.Scan() {
			if d, ok := strings.CutPrefix(lines.Text(), "data: "); ok {
				var f struct{ W float64 }
				json.Unmarshal([]byte(d), &f) //nolint:errcheck // a zero width fails below
				return f.W
			}
		}
		t.Fatal("the picture stopped", lines.Err())
		return 0
	}
	want := width()
	for i := range 3 {
		res, err := p.c.Get(p.u + "/ui/thumb?session=" + s.name)
		if err != nil {
			t.Fatal(err)
		}
		pic, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "image/jpeg" || len(pic) < 3 || pic[0] != 0xff || pic[1] != 0xd8 {
			t.Fatalf("%d %s, %d bytes", res.StatusCode, res.Header.Get("Content-Type"), len(pic))
		}
		s.ok("eval", fmt.Sprintf("document.body.style.background = '#%d%d%d'; 1", i, i, i))
		if got := width(); got != want {
			t.Fatalf("the picture went from %v wide to %v", want, got)
		}
		time.Sleep(2100 * time.Millisecond) // past the reuse of a recent still
	}
	if res, err := p.c.Get(p.u + "/ui/thumb?session=nobody"); err != nil || res.StatusCode != http.StatusNotFound {
		t.Fatalf("an unknown session: %v %v", res, err)
	}
}

// The console counts down to when an ask gives up, so it must be told when that is.
func TestTheConsoleIsToldWhenAnAskGivesUp(t *testing.T) {
	s := open(t, "/")
	p := enter(t)
	go hw(s.name, "ask", "Sign in", "--timeout", "7s")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r, _ := http.NewRequestWithContext(ctx, "GET", p.u+"/ui/events", nil)
	stream, err := p.c.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	lines := bufio.NewScanner(stream.Body)
	lines.Buffer(nil, 8<<20)
	for lines.Scan() {
		d, ok := strings.CutPrefix(lines.Text(), "data: ")
		if !ok {
			continue
		}
		var st struct{ Sessions []api.Session }
		if json.Unmarshal([]byte(d), &st) != nil {
			continue
		}
		for _, x := range st.Sessions {
			if x.ID != s.name || x.Ask == "" {
				continue
			}
			if left := x.AskBy - x.Asked; left < 6000 || left > 7500 {
				t.Fatalf("asked at %d, gives up at %d: %d ms apart, not about 7 s", x.Asked, x.AskBy, left)
			}
			return
		}
	}
	t.Fatal("no state carried the ask", lines.Err())
}

// A host that hangs keeps its connection open, so only the beat tells the console.
func TestTheConsoleHearsThatTheHostIsAlive(t *testing.T) {
	p := enter(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	r, _ := http.NewRequestWithContext(ctx, "GET", p.u+"/ui/events", nil)
	res, err := p.c.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	lines := bufio.NewScanner(res.Body)
	lines.Buffer(nil, 8<<20)
	for lines.Scan() {
		if lines.Text() == "event: beat" {
			return
		}
	}
	t.Fatalf("no beat: %v", lines.Err())
}
