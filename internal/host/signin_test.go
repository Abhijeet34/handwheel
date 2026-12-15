package host

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Abhijeet34/handwheel/internal/api"
	"github.com/Abhijeet34/handwheel/internal/signin"
)

func TestMovingBetweenHeadlessAndHeadedKeepsTheSignIn(t *testing.T) {
	s := open(t, "/")
	s.ok("eval", "document.cookie = 'signed=in; max-age=3600'")
	s.ok("open", site+"/", "--headed")
	s.has("signed=in", "eval", "document.cookie")
	s.has("headed, agent", "status")
	s.ok("open", site+"/second", "--headless")
	s.has("signed=in", "eval", "document.cookie")
}

// signInAs signs the person in to a page that keeps a cookie and some storage.
func signInAs(t *testing.T, s sess, p person) {
	t.Helper()
	s.ok("open", site+"/account")
	s.has("signed out", "text")
	if out := p.do(map[string]any{"session": s.name, "do": "keep", "host": strings.TrimPrefix(site, "http://")}); !strings.Contains(out, "take the wheel first") {
		t.Fatal("kept without the person driving: " + out)
	}
	p.do(map[string]any{"session": s.name, "do": "take"})
	if out := p.do(map[string]any{"session": s.name, "do": "nav", "to": site + "/account?signin"}); !strings.Contains(out, "true") {
		t.Fatal(out)
	}
	time.Sleep(600 * time.Millisecond)
}

func TestAKeptSignInServesTheNextSession(t *testing.T) {
	s, p := open(t, "/"), enter(t)
	signInAs(t, s, p)
	if out := p.do(map[string]any{"session": s.name, "do": "nav", "to": siteURL + "/account?signin"}); !strings.Contains(out, "true") {
		t.Fatal(out)
	}
	time.Sleep(600 * time.Millisecond)
	if out := p.do(map[string]any{"session": s.name, "do": "keep", "host": strings.TrimPrefix(site, "http://")}); !strings.Contains(out, "has moved") {
		t.Fatal("a page chose which sign-in is replaced: " + out)
	}
	p.do(map[string]any{"session": s.name, "do": "nav", "to": site + "/account"})
	time.Sleep(600 * time.Millisecond)
	if out := p.do(map[string]any{"session": s.name, "do": "keep", "host": strings.TrimPrefix(site, "http://")}); !strings.Contains(out, "true") {
		t.Fatal(out)
	}
	p.do(map[string]any{"session": s.name, "do": "handback"})
	s.ok("end")
	host := strings.TrimPrefix(site, "http://")
	raw, err := os.ReadFile(signin.File(host))
	if err != nil {
		t.Fatal(err)
	}
	box, err := signin.Sealer(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if in, err := box.Open(nil, nil, raw, []byte(host)); err != nil || strings.Contains(string(in), "127.0.0.1") || !strings.Contains(string(in), "golden") {
		t.Fatalf("what is kept should be this site's and no other's: %v %s", err, in)
	}
	if strings.Contains(string(raw), "golden") || strings.Contains(string(raw), "member") {
		t.Fatal("the sign-in is on disk in the clear")
	}
	s.has("keeps a sign-in for "+host, "open", site+"/account")
	s.has("signed out", "text")
	s.ok("end")
	s.ok("open", site+"/account", "--signed-in")
	s.has("signed in, token golden", "text")
	if out := s.ok("cookies"); strings.Contains(out, "127.0.0.1") {
		t.Fatal("another site's sign-in was kept with this one: " + out)
	}
	s.ok("eval", "localStorage.clear()")
	s.ok("reload")
	s.has("token undefined", "text") // signing out stays done
	if out := s.ok("cookies"); strings.Contains(out, "=member") || !strings.Contains(out, "who") || !strings.Contains(out, "httponly") {
		t.Fatal("cookies should be named, and their values withheld: " + out)
	}
	if signin.For("sub."+host) != host || signin.For("other.example") != "" || signin.For("x"+host) != "" {
		t.Fatal("a kept sign-in serves its own family of hosts, and no other")
	}
	s.ok("cookies", "--clear")
	s.ok("reload")
	s.has("signed out", "text")
	if out := hw("x", "forget", host); out.code != 0 {
		t.Fatal(out)
	}
	s.fails(api.ExitUsage, "no sign-in is kept", "open", site+"/account", "--signed-in")
}

func TestAnOldOrAlteredSignInIsRefused(t *testing.T) {
	s, p := open(t, "/"), enter(t)
	host := strings.TrimPrefix(site, "http://")
	defer signin.Forget(host) //nolint:errcheck // the test may have done it
	signInAs(t, s, p)
	p.do(map[string]any{"session": s.name, "do": "keep", "host": strings.TrimPrefix(site, "http://")})
	p.do(map[string]any{"session": s.name, "do": "handback"})
	raw, err := os.ReadFile(signin.File(host))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(signin.File("other.example"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	defer signin.Forget("other.example") //nolint:errcheck // same
	s.fails(api.ExitHost, "cannot be read", "open", "https://other.example", "--signed-in")
	old := time.Now().Add(-signin.Lifetime - time.Hour)
	if err := os.Chtimes(signin.File(host), old, old); err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(signin.List(), func(k signin.Entry) bool { return k.Host == host }) {
		t.Fatal("a sign-in outlived its 30 days")
	}
}

func TestOldRequestsKeepTheirNumbers(t *testing.T) {
	s := open(t, "/api")
	s.ok("eval", "Promise.all(Array.from({length: 520}, (_, i) => fetch('/data?' + i).then((r) => r.text()))).then(() => 1)")
	s.has("older ones dropped", "net")
	last := s.ok("net", "--find", "data?519")
	n := regexp.MustCompile(`(?m)^(\d+) GET`).FindStringSubmatch(last)
	if n == nil {
		t.Fatal(last)
	}
	s.has("real", "net", n[1])
	s.fails(api.ExitUsage, "lists", "net", "1")
}

func TestAForgetThatFailsSaysItIsStillKept(t *testing.T) {
	const host = "stuck.example"
	in := filepath.Join(signin.File(host), "x") // a folder with something in it cannot be removed
	if err := os.MkdirAll(in, 0o700); err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(signin.File(host))
	if r := hw("x", "forget", host); r.code == 0 || !strings.Contains(r.err, "still kept") {
		t.Fatalf("%+v", r)
	}
	if r := hw("x", "forget", "never.example"); !strings.Contains(r.err, "no sign-in is kept") {
		t.Fatalf("%+v", r)
	}
}
