package host

import (
	"encoding/json"
	"image/png"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Abhijeet34/handwheel/internal/api"
)

func TestEmulationLastsAndShotsMatchIt(t *testing.T) {
	s := open(t, "/")
	s.ok("emulate", "--size", "400x300", "--dpr", "2", "--dark", "--reduced-motion")
	s.has("[400,2,true,true]", "eval", "[innerWidth, devicePixelRatio, matchMedia('(prefers-color-scheme: dark)').matches, matchMedia('(prefers-reduced-motion: reduce)').matches]")
	f := filepath.Join(t.TempDir(), "a.png")
	s.ok("shot", f)
	size := func() (int, int) {
		r, err := os.Open(f)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		c, err := png.DecodeConfig(r)
		if err != nil {
			t.Fatal(err)
		}
		return c.Width, c.Height
	}
	if w, h := size(); w != 800 || h != 600 {
		t.Fatalf("a 400x300 page at dpr 2 is %dx%d", w, h)
	}
	s.ok("open", site+"/tricky")
	s.ok("shot", f, "--full")
	if _, h := size(); h < 6000 {
		t.Fatalf("a full shot is only %d px tall", h)
	}
	s.ok("shot", f, "--target", "#far")
	if w, h := size(); w > 300 || h > 100 {
		t.Fatalf("a button's shot is %dx%d", w, h)
	}
	s.ok("shot", strings.TrimSuffix(f, "png")+"pdf")
	s.fails(api.ExitUsage, ".png", "shot", "x.gif")
	s.ok("emulate", "--offline")
	s.fails(api.ExitHost, "ERR_INTERNET_DISCONNECTED", "open", site+"/")
	s.ok("emulate", "--reset")
	s.ok("open", site+"/")
}

func TestLogAndNetwork(t *testing.T) {
	s := open(t, "/")
	s.ok("eval", "console.log('plain', 7); console.error('bad'); setTimeout(() => { throw new Error('later') }); fetch('/404')")
	s.ok("wait", "--idle")
	s.has("log: plain 7", "log")
	if out := s.has("later", "log", "--errors"); strings.Contains(out, "plain") {
		t.Fatal(out)
	}
	out := s.has("404", "net", "--failed")
	n := regexp.MustCompile(`(\d+) GET 404 fetch`).FindStringSubmatch(out)
	if n == nil {
		t.Fatal(out)
	}
	s.has("not here", "net", n[1])
	s.fails(api.ExitUsage, "no request", "net", "999")
}

func TestAPasswordInAnAddressIsNotRepeated(t *testing.T) {
	s := open(t, "/")
	s.fails(api.ExitHost, "asks for a name and password", "open", site+"/private")
	withAuth := strings.Replace(site, "://", "://ada:sesame@", 1) + "/private"
	for _, args := range [][]string{{"open", withAuth}, {"eval", "1"}, {"net"}, {"tabs"}} {
		if out := s.ok(args...); strings.Contains(out, "sesame") {
			t.Fatalf("%v repeated the password: %s", args, out)
		}
	}
	s.has("Come in", "text")
	if out := s.fails(api.ExitUsage, "cannot be read", "open", strings.TrimPrefix(withAuth, "http://")); strings.Contains(out, "sesame") {
		t.Fatal(out)
	}
	if out := s.fails(api.ExitUsage, "cannot be read", "open", "https://ada:sesame%zz@"+strings.TrimPrefix(site, "http://")); strings.Contains(out, "sesame") {
		t.Fatal(out)
	}
	s.ok("open", site+"/vanish")
	s.ok("fill", "input", "sesame")
	x := s.h(t)
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, l := range x.log {
		if strings.Contains(l.Text, "sesame") {
			t.Fatal("the log holds the password: " + l.Text)
		}
	}
}

func TestMock(t *testing.T) {
	s := open(t, "/api")
	s.has("real", "text")
	s.ok("mock", "/data", "--status", "503", "--body", `{"say":"mocked"}`)
	s.ok("click", "button:Load")
	s.ok("wait", "--text", "503 mocked")
	s.ok("mock", "/data", "--block")
	s.ok("click", "button:Load")
	s.ok("wait", "--text", "failed")
	s.ok("mock", "/api", "--body", "<script>document.title='made up'</script>")
	s.ok("reload")
	s.has("Api", "eval", "document.title")
	s.ok("mock", "--clear")
	s.ok("click", "button:Load")
	s.ok("wait", "--text", "200 real")
	s.fails(api.ExitUsage, "--status takes", "mock", "/x", "--status", "99")
	s.ok("end") // no script has run in the next one, so the mock alone must count
	s.ok("open", site+"/api")
	p := enter(t)
	s.ok("mock", "/data", "--body", `{"say":"mocked"}`)
	s.ok("click", "button:Load")
	s.ok("wait", "--text", "200 mocked")
	x := s.h(t)
	active := func() *tab {
		x.mu.Lock()
		defer x.mu.Unlock()
		return x.active
	}
	was := active()
	p.do(map[string]any{"session": s.name, "do": "take"})
	if out := p.do(map[string]any{"session": s.name, "do": "mouse", "phase": "move", "x": 1, "y": 1}); !strings.Contains(out, "true") { // it waits for the pages
		t.Fatal(out)
	}
	p.do(map[string]any{"session": s.name, "do": "handback"})
	if active() == was {
		t.Fatal("a page that ran an answer the agent made up was given to the person")
	}
}

func TestAuditAndPerf(t *testing.T) {
	s := open(t, "/poor")
	out := s.ok("audit")
	for _, want := range []string{"no lang", "to say: button e1", "to say: img e", "to say: textbox e", "contrast 1.", "not measured: 1 texts", "jumps from h1 to h4", `the id "twice"`} {
		if !strings.Contains(out, want) {
			t.Errorf("audit missed %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "say: text e") || strings.Contains(out, `id ""`) || strings.Contains(out, "Readable") {
		t.Error("audit faults text that is dark enough:\n" + out)
	}
	out = s.ok("perf")
	for _, want := range []string{"largest paint", "layout shift 0.", "requests"} {
		if !strings.Contains(out, want) {
			t.Errorf("perf missed %q in:\n%s", want, out)
		}
	}
}

func TestEmulatePlaceAndLanguage(t *testing.T) {
	s := open(t, "/")
	s.ok("emulate", "--geo", "52.52,13.40", "--locale", "de-DE", "--timezone", "Asia/Tokyo", "--agent", "Testbot 9")
	s.has("Asia/Tokyo 1.234,5 Testbot 9", "eval", "Intl.DateTimeFormat().resolvedOptions().timeZone + ' ' + (1234.5).toLocaleString() + ' ' + navigator.userAgent")
	s.has("52.52,13.4", "eval", "new Promise((y, n) => navigator.geolocation.getCurrentPosition((p) => y(p.coords.latitude + ',' + p.coords.longitude), (e) => y(e.message)))")
	s.fails(api.ExitUsage, "--net takes", "emulate", "--net", "2g")
	s.fails(api.ExitUsage, "no such language or timezone", "emulate", "--timezone", "Mars/Crater")
	s.ok("emulate", "--reset")
	if out := s.ok("eval", "navigator.userAgent"); strings.Contains(out, "Testbot") {
		t.Fatal(out)
	}
	s.ok("emulate", "--net", "3g")
	at := time.Now()
	s.ok("reload")
	if time.Since(at) < 400*time.Millisecond {
		t.Fatal("the slow line was not slow")
	}
}

func TestPasswordsStayOutOfTheLog(t *testing.T) {
	s := open(t, "/")
	s.has("(6 characters)", "fill", "#pw", "s3cret")
	s.ok("fill", "#name", "Ada")
	s.ok("click", "#pw")
	s.ok("type", "more")
	h := theHost()
	h.mu.Lock()
	x := h.sessions[s.name]
	h.mu.Unlock()
	x.mu.Lock()
	log, _ := json.Marshal(x.log)
	x.mu.Unlock()
	if strings.Contains(string(log), "s3cret") || strings.Contains(string(log), "more") || !strings.Contains(string(log), `fill '#name' Ada`) {
		t.Fatalf("%s", log)
	}
}
