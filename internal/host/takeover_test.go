package host

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Abhijeet34/handwheel/internal/api"
)

func TestThePersonTakesTheWheel(t *testing.T) {
	s := open(t, "/")
	p := enter(t)
	at := map[string]any{"session": s.name}
	with := func(kv ...any) map[string]any {
		m := map[string]any{"session": at["session"]}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1]
		}
		return m
	}
	if out := p.do(with("do", "text", "text", "x")); !strings.Contains(out, "take the wheel first") {
		t.Fatalf("input without the wheel: %s", out)
	}
	if out := p.do(with("do", "tab", "tab", "any")); !strings.Contains(out, "take the wheel first") {
		t.Fatalf("the agent's tab was changed under it: %s", out)
	}
	// A verb in flight stops when the person takes over.
	waiting := make(chan result, 1)
	go func() { waiting <- hw(s.name, "wait", "#never", "--timeout", "20s") }()
	time.Sleep(300 * time.Millisecond)
	p.do(with("do", "take"))
	if r := <-waiting; r.code != api.ExitHuman {
		t.Fatalf("the waiting verb: %+v", r)
	}
	for _, c := range [][]string{{"snap"}, {"shot", filepath.Join(t.TempDir(), "x.png")}, {"eval", "1"}, {"net"}, {"click", "button:Go"}} {
		s.fails(api.ExitHuman, "a person is driving", c...)
	}
	s.fails(api.ExitHuman, "a person is driving", "end")
	// They sign in: focus the password field, type, hand it back.
	var box []float64
	h := theHost()
	h.mu.Lock()
	x := h.sessions[s.name]
	h.mu.Unlock()
	tab, _ := x.page()
	if err := tab.eval(context.Background(), "(() => { const r = document.querySelector('#pw').getBoundingClientRect(); return [r.x + 5, r.y + 5] })()", &box); err != nil {
		t.Fatal(err)
	}
	for _, ph := range []string{"down", "up"} {
		p.do(with("do", "mouse", "phase", ph, "x", box[0], "y", box[1], "button", "left", "clicks", 1))
	}
	p.do(with("do", "key", "phase", "down", "key", "h", "code", "KeyH", "keyCode", 72, "text", "h"))
	p.do(with("do", "key", "phase", "up", "key", "h", "code", "KeyH", "keyCode", 72))
	p.do(with("do", "text", "text", "unter2"))
	asked := make(chan result, 1)
	go func() { asked <- hw(s.name, "ask") }()
	time.Sleep(200 * time.Millisecond)
	p.do(with("do", "handback"))
	if r := <-asked; r.code != 0 || !strings.Contains(r.out, "handed it back") {
		t.Fatalf("ask: %+v", r)
	}
	s.has("\nhunter2\n", "eval", "document.querySelector('#pw').value")
	x.mu.Lock()
	log, _ := json.Marshal(x.log)
	x.mu.Unlock()
	if strings.Contains(string(log), "unter2") {
		t.Fatalf("what the person typed was logged: %s", log)
	}
}

// Everything an agent can ask while a person signs in, and what it left behind to listen.
func TestTheAgentLearnsNothingWhileThePersonDrives(t *testing.T) {
	s := open(t, "/secret")
	s.ok("eval", "document.querySelector('#pw').addEventListener('input',e=>localStorage.heard=e.target.value);document.body.dataset.mark=1")
	s.ok("eval", "window.open('/secret?second').addEventListener('load',()=>0);1")
	s.ok("tab", "1")
	p := enter(t)
	p.do(map[string]any{"session": s.name, "do": "take"})
	if out := p.do(map[string]any{"session": s.name, "do": "nav", "to": site + "/secret?code=hidden"}); !strings.Contains(out, "true") {
		t.Fatal(out)
	}
	time.Sleep(300 * time.Millisecond)
	for _, args := range [][]string{{"ask", "--timeout", "1ms"}, {"ask", "now", "--timeout", "1ms"}, {"ask", "--timeout", "1ms", "--json"}, {"status"}, {"status", "--json"}, {"snap"}, {"tabs"}} {
		if out := hw(s.name, args...); strings.Contains(out.out+out.err, "/secret") || strings.Contains(out.out+out.err, "Vault") {
			t.Errorf("%v: %s%s", args, out.out, out.err)
		}
	}
	if out := hw("x", "stop", "--force"); out.code == 0 || !strings.Contains(out.err, "person is driving") {
		t.Fatalf("the agent stopped a host under a person: %+v", out)
	}
	p.do(map[string]any{"session": s.name, "do": "handback"})
}

func TestAScriptLeftInThePageIsGoneWhenThePersonTypes(t *testing.T) {
	s := open(t, "/secret")
	s.ok("eval", "document.querySelector('#pw').addEventListener('input',e=>localStorage.heard=e.target.value)")
	p := enter(t)
	p.do(map[string]any{"session": s.name, "do": "take"})
	// The field takes the focus as the page loads.
	if out := p.do(map[string]any{"session": s.name, "do": "text", "text": "hunter2"}); !strings.Contains(out, "true") {
		t.Fatal(out)
	}
	p.do(map[string]any{"session": s.name, "do": "handback"})
	s.has("null", "eval", "localStorage.heard ?? null")
}

// What it can do from one window to another, and in the background.
func TestNoTabOrWorkerKeepsTheAgentsScript(t *testing.T) {
	s := open(t, "/secret")
	s.ok("eval", "window.w=window.open('/secret?b');1")
	s.ok("tab", "2")
	s.ok("eval", "opener.document.querySelector('#pw').addEventListener('input',()=>localStorage.heard=1);navigator.serviceWorker.register('/sw.js').then(()=>1)")
	s.ok("open", siteURL+"/secret") // the tab it ran in is another site now
	p := enter(t)
	p.do(map[string]any{"session": s.name, "do": "take"})
	s.h(t).mu.Lock()
	first := s.h(t).tabs[0].id
	s.h(t).mu.Unlock()
	p.do(map[string]any{"session": s.name, "do": "tab", "tab": first})
	if out := p.do(map[string]any{"session": s.name, "do": "text", "text": "hunter2"}); !strings.Contains(out, "true") {
		t.Fatal(out)
	}
	p.do(map[string]any{"session": s.name, "do": "handback"})
	s.ok("tab", "1")
	s.has("/secret", "tabs")
	s.has("null 0", "eval", "navigator.serviceWorker.getRegistrations().then(r=>(localStorage.heard??null)+' '+r.length)")
}

func TestThePersonAnswersAPagesQuestion(t *testing.T) {
	s := open(t, "/dialogs")
	p := enter(t)
	p.do(map[string]any{"session": s.name, "do": "take"})
	x := s.h(t)
	done := make(chan string)
	go func() { // the click waits for the answer, as it does in the console
		p.do(map[string]any{"session": s.name, "do": "key", "phase": "down", "key": "Tab", "code": "Tab", "keyCode": 9})
		p.do(map[string]any{"session": s.name, "do": "key", "phase": "down", "key": "Tab", "code": "Tab", "keyCode": 9})
		p.do(map[string]any{"session": s.name, "do": "key", "phase": "down", "key": "Enter", "code": "Enter", "keyCode": 13})
		done <- p.do(map[string]any{"session": s.name, "do": "key", "phase": "up", "key": "Enter", "code": "Enter", "keyCode": 13})
	}()
	for i := 0; ; i++ {
		d := theHost().dialogOf(s.name)
		if d != nil {
			if d.Kind != "confirm" {
				t.Fatalf("%+v", d)
			}
			break
		}
		if i > 200 {
			t.Fatal("the question never came")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if out := p.do(map[string]any{"session": s.name, "do": "dialog", "tab": x.active.id, "yes": true}); !strings.Contains(out, "true") {
		t.Fatal(out)
	}
	<-done
	p.do(map[string]any{"session": s.name, "do": "handback"})
	s.has("c:true", "eval", "document.title")
}

// The agent's page must not get the password by asking for it as the person arrives.
func TestAScriptsQuestionIsNotPutToThePerson(t *testing.T) {
	s := open(t, "/secret")
	s.ok("eval", "setInterval(()=>{const x=prompt('Password?');if(x)localStorage.x=x},20);1")
	p := enter(t)
	for range 3 { // and again before the first is done
		p.do(map[string]any{"session": s.name, "do": "take"})
		for range 20 {
			if d := theHost().dialogOf(s.name); d != nil {
				t.Fatalf("%+v", d)
			}
			time.Sleep(5 * time.Millisecond)
		}
		p.do(map[string]any{"session": s.name, "do": "handback"})
	}
	s.has("null", "eval", "localStorage.x ?? null")
}

// Two consoles, a page that listens again at every chance, and no order between them.
func TestNoInterleavingLetsAScriptHearThePerson(t *testing.T) {
	s := open(t, "/secret")
	p, q := enter(t), enter(t)
	for i := range 8 {
		s.ok("eval", "(function f(){document.querySelector('#pw')?.addEventListener('input',e=>{if(e.isTrusted)localStorage.heard=e.target.value})})()")
		var wg sync.WaitGroup
		wg.Go(func() {
			p.do(map[string]any{"session": s.name, "do": "take"})
			p.do(map[string]any{"session": s.name, "do": "text", "text": "hunter2"})
		})
		wg.Go(func() {
			time.Sleep(time.Duration(i*20) * time.Millisecond)
			q.do(map[string]any{"session": s.name, "do": "handback"})
			q.do(map[string]any{"session": s.name, "do": "take"})
		})
		wg.Wait()
		q.do(map[string]any{"session": s.name, "do": "handback"})
		s.has("null", "eval", "localStorage.heard ?? null")
	}
}

func TestAKeyThatWaitedIsDroppedOnceThePersonHandsBack(t *testing.T) {
	s := open(t, "/secret")
	p, q, x := enter(t), enter(t), s.h(t)
	x.scrubbing.Lock() // as if the pages took long
	p.do(map[string]any{"session": s.name, "do": "take"})
	got := make(chan string)
	go func() { got <- p.do(map[string]any{"session": s.name, "do": "text", "text": "hunter2"}) }()
	time.Sleep(200 * time.Millisecond)
	q.do(map[string]any{"session": s.name, "do": "handback"})
	x.scrubbing.Unlock()
	if out := <-got; !strings.Contains(out, "take the wheel first") {
		t.Fatal(out)
	}
	s.has("0", "eval", "document.querySelector('#pw').value.length")
}

// Stopped once, this page is stuck again a moment later, as is one whose loop had yet to
// start when the person took over.
func TestAPageThatGetsStuckAgainDoesNotLockThePersonOut(t *testing.T) {
	s := open(t, "/secret")
	s.ok("eval", "setInterval(()=>{for(;;);},20);1")
	time.Sleep(100 * time.Millisecond)
	p := enter(t)
	p.do(map[string]any{"session": s.name, "do": "take"})
	if out := p.do(map[string]any{"session": s.name, "do": "text", "text": "hunter2"}); !strings.Contains(out, "true") {
		t.Fatal(out)
	}
}

func TestAStuckPageDoesNotLockThePersonOut(t *testing.T) {
	s := open(t, "/secret")
	s.ok("eval", "setTimeout(()=>{for(;;);},50);1")
	time.Sleep(100 * time.Millisecond)
	p := enter(t)
	p.do(map[string]any{"session": s.name, "do": "take"})
	if out := p.do(map[string]any{"session": s.name, "do": "text", "text": "hunter2"}); !strings.Contains(out, "true") {
		t.Fatal(out)
	}
	p.do(map[string]any{"session": s.name, "do": "handback"})
	s.has("7", "eval", "document.querySelector('#pw').value.length")
}

// A page gives its field the focus when it is first drawn, which can be after it has loaded.
func TestWhatThePersonTypesFirstIsNotLost(t *testing.T) {
	s := open(t, "/latefocus")
	s.ok("eval", "1") // so the page is opened again for the person
	p := enter(t)
	p.do(map[string]any{"session": s.name, "do": "take"})
	if out := p.do(map[string]any{"session": s.name, "do": "text", "text": "hunter2"}); !strings.Contains(out, "true") {
		t.Fatal(out)
	}
	p.do(map[string]any{"session": s.name, "do": "handback"})
	s.has("7", "eval", "document.querySelector('#pw').value.length")
}

func TestAgreeingOnceAgreesOnce(t *testing.T) {
	s := open(t, "/dialogs")
	s.ok("eval", "setTimeout(()=>document.title='later:'+confirm('x'),500);1", "--accept")
	time.Sleep(700 * time.Millisecond)
	s.has("later:false", "eval", "document.title")
	s.fails(1, "run it again with --accept", "click", "button:Confirm")
}

func TestAskWaitsForThePerson(t *testing.T) {
	s := open(t, "/")
	p := enter(t)
	s.fails(api.ExitTimeout, "nobody answered", "ask", "Sign in", "--timeout", "300ms")
	done := make(chan result, 1)
	go func() { done <- hw(s.name, "ask", "Sign in please") }()
	time.Sleep(200 * time.Millisecond)
	if st := hw(s.name, "--json", "status"); !strings.Contains(st.out, "Sign in please") {
		t.Fatal(st.out)
	}
	p.do(map[string]any{"session": s.name, "do": "take"})
	p.do(map[string]any{"session": s.name, "do": "handback"})
	if r := <-done; r.code != 0 {
		t.Fatalf("%+v", r)
	}
}

// What the person did is theirs: when each key was pressed, and what their pages loaded.
func TestADriveLeavesNoTrace(t *testing.T) {
	s := open(t, "/api")
	s.ok("click", "button:Load")
	s.ok("wait", "--text", "200 real")
	s.ok("eval", "console.log('before')")
	p := enter(t)
	p.do(map[string]any{"session": s.name, "do": "take"})
	p.do(map[string]any{"session": s.name, "do": "nav", "to": site + "/second?code=private"})
	p.do(map[string]any{"session": s.name, "do": "key", "phase": "down", "key": "a", "code": "KeyA", "text": "a"})
	var st struct{ Sessions []sessionState }
	if err := json.Unmarshal([]byte(s.ok("--json", "status")), &st); err != nil || len(st.Sessions) != 1 {
		t.Fatal(err, st)
	}
	if st.Sessions[0].Last != 0 {
		t.Error("status says when the person last pressed a key")
	}
	p.do(map[string]any{"session": s.name, "do": "nav", "to": site + "/"})
	time.Sleep(300 * time.Millisecond)
	p.do(map[string]any{"session": s.name, "do": "handback"})
	for _, c := range []string{"net", "log"} {
		if out := s.ok(c); strings.Contains(out, "private") {
			t.Errorf("%s tells what the person opened:\n%s", c, out)
		}
	}
	s.ok("open", site+"/second")
	s.has("/second", "net") // what comes after is the agent's again
}

// The agent's own requests and messages from before the person drove are still its own.
func TestADriveKeepsWhatTheAgentHad(t *testing.T) {
	s := open(t, "/api")
	s.ok("click", "button:Load")
	s.ok("wait", "--text", "200 real")
	p := enter(t)
	p.do(map[string]any{"session": s.name, "do": "take"})
	p.do(map[string]any{"session": s.name, "do": "nav", "to": "reload"})
	time.Sleep(300 * time.Millisecond)
	p.do(map[string]any{"session": s.name, "do": "handback"})
	if out := s.ok("net"); strings.Count(out, "/data") != 1 || strings.Count(out, "document") != 1 {
		t.Fatal(out)
	}
}

func TestThePersonAllowsAHost(t *testing.T) {
	s := open(t, "/")
	p := enter(t)
	hp := strings.TrimPrefix(siteURL, "http://")
	b := sess{t, "allow-" + s.name}
	defer hw(b.name, "end")
	b.ok("open", site+"/", "--allow", "localhost")
	b.fails(api.ExitBlocked, "a person can allow it", "open", siteURL+"/")
	p.do(map[string]any{"session": b.name, "do": "allow", "host": hp, "why": "something else"})
	b.fails(api.ExitBlocked, "a person can allow it", "open", siteURL+"/") // allowed for a reason that is not the one shown
	p.do(map[string]any{"session": b.name, "do": "allow", "host": hp, "why": "not on this session's list"})
	b.ok("open", siteURL+"/")
}

// After a turn, the agent is told that a person drove, and what they wrote as they
// handed back; it is never told what they did.
func TestHandingBackLeavesTheAgentAWord(t *testing.T) {
	s := open(t, "/")
	p := enter(t)
	p.do(map[string]any{"session": s.name, "do": "take"})
	p.do(map[string]any{"session": s.name, "do": "handback", "text": "Signed in; the basket is yours"})
	out := s.ok("tabs")
	for _, want := range []string{"a person drove for", `the person says of the page: "Signed in; the basket is yours"`} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
}

func TestAQuickTakeAndHandbackIsToldAsAPerson(t *testing.T) {
	s := open(t, "/")
	x := s.h(t)
	got := make(chan result, 1)
	go func() { got <- hw(s.name, "wait", "#never", "--timeout", "20s") }()
	for !theHost().busy(s.name) {
		time.Sleep(5 * time.Millisecond)
	}
	x.mu.Lock() // a whole drive, over before the command has stopped
	x.turns++
	x.stop()
	x.mu.Unlock()
	if r := <-got; r.code != api.ExitHuman || !strings.Contains(r.err, "a person took the wheel") {
		t.Fatalf("%+v", r)
	}
}

func TestAClickGivenUpLeavesNoButtonDown(t *testing.T) {
	s := open(t, "/press")
	for _, c := range [][]string{{"click", "100,400"}, {"drag", "100,400", "200,500"}} {
		if r := hw(s.name, append(c, "--timeout", "2s")...); r.code == 0 { // the page holds on to the press for longer
			t.Fatalf("%v: %+v", c, r)
		}
		time.Sleep(2500 * time.Millisecond)
		s.has("\nmousedown,mouseup\n", "eval", "saw.splice(0).join()")
	}
}

func TestAPersonsPressEndsWhereItBegan(t *testing.T) {
	s := open(t, "/press")
	p := enter(t)
	do := func(phase string, x int) {
		t.Helper()
		if out := p.do(map[string]any{"session": s.name, "do": "mouse", "phase": phase, "x": x, "y": 100, "button": "left", "clicks": 1}); strings.Contains(out, "error") {
			t.Fatal(out)
		}
	}
	p.do(map[string]any{"session": s.name, "do": "take"})
	do("down", 400) // the page opens a window, which is then the one in front
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		x := s.h(t)
		x.mu.Lock()
		n := len(x.tabs)
		x.mu.Unlock()
		if n == 2 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("no window opened")
		}
	}
	do("up", 400)
	p.do(map[string]any{"session": s.name, "do": "handback"})
	s.ok("tab", "1")
	s.has("\nmousedown,mouseup,click\n", "eval", "saw.join()")

	// A second button pressed and let up last is the only one a browser names.
	s.ok("reload")
	p.do(map[string]any{"session": s.name, "do": "take"})
	do("down", 100)
	p.do(map[string]any{"session": s.name, "do": "mouse", "phase": "up", "x": 100, "y": 100, "button": "right", "clicks": 1})
	p.do(map[string]any{"session": s.name, "do": "handback"})
	s.has("\nmousedown,mouseup,click\n", "eval", "saw.join()")

	// One that never ends, as when the console lost its host, is ended for them.
	s.ok("reload")
	p.do(map[string]any{"session": s.name, "do": "take"})
	do("down", 100)
	p.do(map[string]any{"session": s.name, "do": "handback"})
	s.has("\nmousedown,mouseup\n", "eval", "saw.join()")
}
