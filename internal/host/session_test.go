package host

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Abhijeet34/handwheel/internal/api"
	"github.com/Abhijeet34/handwheel/internal/cli"
)

func TestHelpForOneCommand(t *testing.T) {
	for _, args := range [][]string{{"help", "click"}, {"click", "--help"}} {
		if out := hw("x", args...); out.code != 0 || !strings.Contains(out.out, "--accept agrees") {
			t.Error(args, out)
		}
	}
	for name := range cli.Hosts { // asked how it works, a command does not do it
		for _, args := range [][]string{{"help", name}, {name, "--help"}} {
			if out := hw("x", args...); out.code != 0 || !strings.HasPrefix(out.out, "handwheel "+name) || strings.Count(out.out, "\n") < 2 {
				t.Error(args, out)
			}
		}
	}
	if !api.Running() {
		t.Fatal("a question about stop stopped the host")
	}
	if out := hw("x", "help", "fly"); out.code != api.ExitUsage {
		t.Error(out)
	}
}

func TestCrashIsNamedAndRecovers(t *testing.T) {
	s := open(t, "/")
	h := theHost()
	h.mu.Lock()
	x := h.sessions[s.name]
	h.mu.Unlock()
	p, err := x.page()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	p.call(ctx, "Page.crash", nil, nil)
	s.fails(api.ExitCrashed, "", "snap", "--timeout", "2s")
	s.has(`"Home"`, "open", site+"/")
	s.ok("snap")
}

func TestSessionsShareNothing(t *testing.T) {
	a := open(t, "/")
	b := sess{t, "b-" + a.name}
	defer hw(b.name, "end")
	b.ok("open", site+"/")
	a.ok("eval", "document.cookie = 'who=a'; localStorage.who = 'a'")
	b.has("\n[\"\",null]\n", "eval", "[document.cookie, localStorage.getItem('who')]")
	a.has("who=a", "eval", "document.cookie")
}

func TestManyAgentsAtOnce(t *testing.T) {
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n := fmt.Sprintf("many-%d", i)
			defer hw(n, "end")
			for _, c := range [][]string{{"open", site + "/"}, {"fill", "#name", n}, {"click", "button:Go"}} {
				if r := hw(n, c...); r.code != 0 {
					t.Errorf("%s %v: %s", n, c, r.err)
					return
				}
			}
			if r := hw(n, "text", "#name"); !strings.Contains(r.out, n) {
				t.Errorf("%s read another agent's page: %s", n, r.out)
			}
		}()
	}
	wg.Wait()
}

func TestACommandStopsWithItsCaller(t *testing.T) {
	s := open(t, "/")
	body, _ := json.Marshal(api.Call{Session: s.name, Args: []string{"wait", "#never", "--timeout", "60s"}})
	ctx, cancel := context.WithCancel(context.Background())
	r, _ := http.NewRequestWithContext(ctx, "POST", fmt.Sprintf("http://127.0.0.1:%d/v1/run", theHost().port), bytes.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+theHost().token)
	go func() { time.Sleep(200 * time.Millisecond); cancel() }()
	if _, err := http.DefaultClient.Do(r); err == nil {
		t.Fatal("the call was not cancelled")
	}
	start := time.Now()
	s.ok("snap")
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("a dead caller held the session %v", d)
	}
}

func TestStatusShowsOnlyYourOwn(t *testing.T) {
	a := open(t, "/second")
	b := sess{t, "b-" + a.name}
	defer hw(b.name, "end")
	b.ok("open", site+"/table")
	if out := hw(b.name, "status").out; strings.Contains(out, "/second") || !strings.Contains(out, "other sessions") {
		t.Fatal(out)
	}
}

func TestAWindowNeedsADisplay(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux can be without one")
	}
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	if _, err := startBrowser(context.Background(), true); err == nil || !strings.Contains(err.Error(), "no display") {
		t.Fatal(err)
	}
}

func TestBadCommands(t *testing.T) {
	s := open(t, "/")
	s.fails(api.ExitUsage, "no command", "clack")
	s.fails(api.ExitUsage, "--find is an option of audit, cookies, css, data, html, log, net, snap, text", "find", "words")
	s.fails(api.ExitUsage, "usage: handwheel click", "click")
	s.fails(api.ExitUsage, "no option --fast", "click", "#x", "--fast")
	for _, u := range []string{"file:///etc/hosts", "javascript:alert(1)", "data:text/html,x", "chrome://version", "view-source:http://localhost/", "http://"} {
		s.fails(api.ExitUsage, "only http and https", "open", u)
	}
	s.fails(api.ExitUsage, "not a ref, role:name or CSS", "click", "<<<")
	r := hw("../etc", "open", site)
	if r.code != api.ExitUsage {
		t.Fatalf("a path as a session name: %+v", r)
	}
	if r := hw("nobody", "snap"); r.code != api.ExitHost || !strings.Contains(r.err, "handwheel open") {
		t.Fatalf("%+v", r)
	}
}

func TestBatch(t *testing.T) {
	s := open(t, "/")
	var o, e bytes.Buffer
	in := "# a comment\nfill #name 'two words'\n\ntext #name\nclick #nope --timeout 200ms\ntext\n"
	code := cli.Program{}.Run([]string{"--session", s.name, "run"}, strings.NewReader(in), &o, &e)
	if code != api.ExitTimeout || !strings.Contains(o.String(), "two words") || !strings.Contains(e.String(), "stopped at line 5") || strings.Contains(o.String(), "Second page") {
		t.Fatalf("exit %d\n%s\n%s", code, o.String(), e.String())
	}
}

func TestAnAbandonedSessionEnds(t *testing.T) {
	s, p := open(t, "/"), enter(t)
	p.do(map[string]any{"session": s.name, "do": "take"})
	x := s.h(t)
	age := func() {
		x.mu.Lock()
		x.last = time.Now().Add(-sessionIdle - time.Minute)
		x.mu.Unlock()
	}
	stream, err := p.c.Get(p.u + "/ui/events")
	if err != nil {
		t.Fatal(err)
	}
	age()
	theHost().sweep()
	if s.h(t) == nil {
		t.Fatal("a session ended under a person who is watching it")
	}
	stream.Body.Close()
	for range 100 {
		age()
		if theHost().sweep(); s.h(t) == nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("a session stays open for a person who closed the console")
}

func TestASessionsFilesAreBounded(t *testing.T) {
	s := open(t, "/form")
	x := s.h(t)
	x.mu.Lock()
	x.sent = diskQuota - 1
	x.mu.Unlock()
	p := filepath.Join(t.TempDir(), "f")
	os.WriteFile(p, []byte("two"), 0o600)
	s.fails(api.ExitUsage, "the most it may", "upload", "#f", p)
}

func TestNotesAreBounded(t *testing.T) {
	s := open(t, "/")
	out := s.ok("eval", "for(let i=0;i<200;i++)alert(i)", "--timeout", "20s")
	if n := strings.Count(out, "note:"); n > 21 || !strings.Contains(out, "more happened") {
		t.Fatal(n, out)
	}
}
