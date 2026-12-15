package host

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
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

// The console is opened on a phone's screen and worked with fingers, and the page it
// drives says what reached it.
func TestFingersDriveThePage(t *testing.T) {
	s := open(t, "/")
	p := enter(t)
	// A session may not reach its own host, so the phone goes by way of the test.
	to, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", theHost().port))
	way := httptest.NewServer(&httputil.ReverseProxy{FlushInterval: -1, ErrorLog: log.New(io.Discard, "", 0), Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(to)
		r.Out.Header.Del("Origin")
		r.Out.AddCookie(p.c.Transport.(cookieJar).c)
	}})
	defer func() { hw(s.name+"-phone", "end"); way.CloseClientConnections(); way.Close() }() // the live picture never ends by itself
	phone := sess{t, s.name + "-phone"}
	phone.ok("open", way.URL+theHost().path+"#"+s.name)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c, err := phone.h(t).page()
	if err != nil {
		t.Fatal(err)
	}
	for m, v := range map[string]map[string]any{
		"Emulation.setDeviceMetricsOverride": {"width": 390, "height": 844, "deviceScaleFactor": 2, "mobile": true},
		"Emulation.setTouchEmulationEnabled": {"enabled": true, "maxTouchPoints": 2},
	} {
		if err := c.call(ctx, m, v, nil); err != nil {
			t.Fatal(err)
		}
	}
	p.do(map[string]any{"session": s.name, "do": "take"})
	defer p.do(map[string]any{"session": s.name, "do": "handback"}) // or the session cannot be ended
	phone.ok("wait", "#keys", "--timeout", "10s")
	phone.ok("wait", "#shot", "--timeout", "10s")
	phone.ok("eval", "document.querySelector('#frame').scrollIntoView({ block: 'center' }); 1")
	var r [4]float64
	if err := c.eval(ctx, "(() => { const r = document.querySelector('#frame').getBoundingClientRect(); return [r.x, r.y, r.width, r.height] })()", &r); err != nil {
		t.Fatal(err)
	}
	put := func(kind string, at ...[2]float64) { // places in the picture, 0 to 1
		t.Helper()
		pts := []map[string]any{}
		for i, a := range at {
			pts = append(pts, map[string]any{"x": r[0] + a[0]*r[2], "y": r[1] + a[1]*r[3], "id": i})
		}
		if err := c.placed(ctx, c.sid, "Input.dispatchTouchEvent", map[string]any{"type": kind, "touchPoints": pts}, nil); err != nil {
			t.Fatal(err)
		}
	}
	// Taking the wheel opened the page again, without what an agent's script did to it.
	x := s.h(t)
	x.scrubbing.Lock()
	x.scrubbing.Unlock() //nolint:staticcheck // only to wait for it
	driven, _ := x.page()
	if err := driven.eval(ctx, `document.body.innerHTML = '<div style="height:4000px;background:linear-gradient(red,blue)"></div>'; window.saw = []; for (const k of ['mousedown', 'mouseup', 'click']) addEventListener(k, e => saw.push(k + ' ' + e.clientX + ' ' + e.clientY)); 1`, new(int)); err != nil {
		t.Fatal(err)
	}
	until := func(what, js string) {
		t.Helper()
		ok := false
		for end := time.Now().Add(5 * time.Second); !ok && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			driven.eval(ctx, js, &ok)
		}
		if !ok {
			var saw string
			driven.eval(ctx, "JSON.stringify([scrollY, saw])", &saw)
			t.Fatalf("%s: the page has %s", what, saw)
		}
	}
	put("touchStart", [2]float64{.5, .8})
	for _, y := range []float64{.7, .6, .5, .4, .3} {
		put("touchMove", [2]float64{.5, y})
	}
	put("touchEnd")
	until("a finger drawn up scrolls", "scrollY > 200 && saw.length === 0")
	put("touchStart", [2]float64{.5, .5})
	put("touchEnd")
	until("a tap clicks once", "saw.map(x => x.split(' ')[0]).join() === 'mousedown,mouseup,click'")
	phone.has("keys", "eval", "document.activeElement.id") // so a phone's keyboard comes up
	phone.has("pinch to enlarge", "eval", "document.querySelector('#hint').innerText")
	driven.eval(ctx, "saw = [], 1", new(int))
	put("touchStart", [2]float64{.2, .5})
	time.Sleep(700 * time.Millisecond)
	put("touchMove", [2]float64{.6, .5})
	put("touchEnd")
	until("held, then moved, drags", "saw.length >= 2 && saw[0].startsWith('mousedown') && saw[1].startsWith('mouseup') && saw[1].split(' ')[1] - saw[0].split(' ')[1] > innerWidth * .3")
	driven.eval(ctx, "saw = [], window.was = scrollY, 1", new(int))
	put("touchStart", [2]float64{0, .5}, [2]float64{.2, .5})
	put("touchMove", [2]float64{0, .5}, [2]float64{.4, .5})
	put("touchEnd")
	var by float64
	if err := c.eval(ctx, "new DOMMatrix(getComputedStyle(document.querySelector('#shot')).transform).a", &by); err != nil || by < 1.8 || by > 2.2 {
		t.Fatalf("two fingers drawn apart enlarged the picture %v times, %v", by, err)
	}
	put("touchStart", [2]float64{.5, .5})
	put("touchEnd")
	until("a tap on the enlarged picture lands on what is under it, and the pinch was not told", "scrollY === was && saw.length === 3 && Math.abs(saw[2].split(' ')[1] - innerWidth * .25) < innerWidth * .03")
	p.do(map[string]any{"session": s.name, "do": "handback"})
	phone.ok("wait", "#shot:not([style*=scale])", "--timeout", "5s")
}

// The browser puts a click at another scale while it takes a picture of a page whose
// screen is emulated, and the console takes one of every session for its list.
func TestAPictureDoesNotMoveAClick(t *testing.T) {
	s := open(t, "/")
	s.ok("emulate", "--size", "390x844", "--dpr", "2")
	s.ok("eval", "window.at = []; addEventListener('mousedown', e => at.push(e.clientX + ',' + e.clientY), true); 1")
	p, x := enter(t), s.h(t)
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan int)
	defer stop()
	go func() {
		n := 0
		for i := 0; ctx.Err() == nil; i++ {
			x.mu.Lock()
			x.thumbAt = time.Time{} // or it is taken once in two seconds
			x.mu.Unlock()
			c, cancel := context.WithCancel(ctx)
			if i%2 == 1 { // a console that leaves does not stop the picture it asked for
				c, cancel = context.WithTimeout(ctx, 10*time.Millisecond)
			}
			r, _ := http.NewRequestWithContext(c, "GET", p.u+"/ui/thumb?session="+s.name, nil)
			if res, err := p.c.Do(r); err == nil {
				res.Body.Close()
			}
			cancel()
			x.mu.Lock()
			if !x.thumbAt.IsZero() {
				n++
			}
			x.mu.Unlock()
		}
		done <- n
	}()
	for range 40 {
		s.ok("click", "200,700")
	}
	stop()
	if n := <-done; n < 10 {
		t.Fatalf("only %d pictures were taken", n)
	}
	s.has("\n40 at 200,700\n", "eval", "at.length + ' at ' + [...new Set(at)].join(' ')")
}
