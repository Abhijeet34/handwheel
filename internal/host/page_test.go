package host

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Abhijeet34/handwheel/internal/api"
)

func TestDialogs(t *testing.T) {
	s := open(t, "/dialogs")
	if out := s.has(`alert dialog accepted: "hello"`, "click", "button:Alert"); !strings.Contains(out, `"after"`) {
		t.Fatal(out)
	}
	s.fails(1, "run it again with --accept", "click", "button:Confirm")
	s.has("c:false", "eval", "document.title")
	s.has(`"c:true"`, "click", "button:Confirm", "--accept")
	s.has(`"p:Ada"`, "click", "button:Prompt", "--answer", "Ada")
	s.fails(1, "told no", "click", "button:Prompt")
	s.has("p:null", "eval", "document.title")
}

func TestANewTabSaysWhereItCameFrom(t *testing.T) {
	s := open(t, "/")
	s.ok("open", site+"/popup", "--new")
	s.has("`handwheel tab 2` goes back", "click", "link:Open it")
}

func TestPopupsAndTabs(t *testing.T) {
	s := open(t, "/popup")
	s.has("new tab (2)", "click", "link:Open it")
	s.has(`*2 `+site+`/second "Second"`, "tabs")
	s.ok("tab", "1")
	s.has("Open it", "snap")
	s.ok("tab", "2")
	s.ok("close")
	s.has("*1 ", "tabs")
	s.ok("open", site+"/second", "--new")
	s.has("*2 ", "tabs")
	s.fails(api.ExitUsage, "no tab 9", "tab", "9")
}

func TestTheTabInUseIsTheOneShown(t *testing.T) {
	s := open(t, "/")
	s.ok("open", site+"/second", "--new")
	s.has("visible", "eval", "document.visibilityState")
	s.ok("tab", "1")
	s.has("visible", "eval", "document.visibilityState")
}

func TestADownloadIsNotToldAsNoChange(t *testing.T) {
	s := open(t, "/dl")
	if out := s.has("report.csv", "click", "link:Get", "--changed"); strings.Contains(out, "nothing else changed") {
		t.Fatalf("a download read as nothing: %s", out)
	}
}

func TestDownloads(t *testing.T) {
	s := open(t, "/dl")
	s.has(`report.csv"; `+"`handwheel save 1", "click", "link:Get")
	s.has("downloaded", "net")
	s.has("0 requests", "net", "--failed")
	s.fails(api.ExitUsage, "download's number", "save", "e1", "x.csv")
	dest := filepath.Join(t.TempDir(), "r.csv")
	s.ok("save", "1", dest)
	if b, _ := os.ReadFile(dest); string(b) != "a,b\n1,2\n" {
		t.Fatalf("saved %q", b)
	}
	s.fails(api.ExitUsage, "no download 2", "save", "2", dest)
	s.fails(api.ExitUsage, "no folder", "save", "1", "/nowhere/at/all")
}

func TestLoadingLimits(t *testing.T) {
	s := open(t, "/")
	s.has("still loading", "open", site+"/never", "--timeout", "3s")
	s.has("partial", "text")
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	closed := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	s.fails(api.ExitHost, "nothing is listening there", "open", fmt.Sprintf("http://localhost:%d/", closed), "--timeout", "5s")
	s.fails(api.ExitHost, "nothing is listening there", "open", fmt.Sprintf("https://localhost:%d/", closed), "--timeout", "5s")
	s.fails(api.ExitHost, "no such host", "open", "https://nowhere.invalid/")
	s.fails(api.ExitTimeout, "sent nothing in time", "open", site+"/silent", "--timeout", "700ms")
	s.has("did not change", "open", site+"/204")
}

func TestWaits(t *testing.T) {
	s := open(t, "/late")
	s.ok("wait", "button:Late")
	s.ok("wait", "--text", "Late")
	s.fails(api.ExitTimeout, "to go", "wait", "#box", "--gone", "--timeout", "200ms")
	s.ok("eval", "setTimeout(() => { history.pushState(0, '', '/moved'); box.remove() }, 200)")
	s.ok("wait", "--url", "/moved")
	s.ok("wait", "#box", "--gone")
	s.ok("wait", "--idle")
	s.fails(api.ExitUsage, "usage", "wait")
	s.fails(api.ExitUsage, "--timeout takes", "wait", "--idle", "--timeout", "soon")
}

func TestEndingDuringTheFirstOpenLeavesNothing(t *testing.T) {
	for i := range 5 {
		n := fmt.Sprintf("early-%d", i)
		go hw(n, "open", site+"/slow")
		time.Sleep(time.Duration(i*15) * time.Millisecond)
		hw(n, "end")
	}
	deadline := time.Now().Add(8 * time.Second)
	for {
		h := theHost()
		left := 0
		h.mu.Lock()
		for n, s := range h.sessions {
			if strings.HasPrefix(n, "early-") {
				go h.end(s, "in a test")
				left++
			}
		}
		h.mu.Unlock()
		h.bmu.Lock()
		for _, b := range h.browsers {
			b.mu.Lock()
			for _, s := range b.byCtx {
				if strings.HasPrefix(s.id, "early-") {
					left++
				}
			}
			b.mu.Unlock()
		}
		h.bmu.Unlock()
		if left == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d remain", left)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestOpenDoesNotWaitForASlowPicture(t *testing.T) {
	s := open(t, "/")
	at := time.Now()
	s.has("still loading", "open", site+"/slowpicture")
	if d := time.Since(at); d > 4*time.Second {
		t.Fatalf("a picture held the page for %v", d)
	}
	s.ok("click", "button:Ready")
	s.has("pressed", "text")
	at = time.Now()
	s.has("still loading", "reload")
	if d := time.Since(at); d > 4*time.Second {
		t.Fatalf("a picture held the reload for %v", d)
	}
}

func TestWaitTakesAnyOfSeveral(t *testing.T) {
	s := open(t, "/several")
	s.ok("wait", ".row")
	s.ok("wait", "button:Row")
	s.ok("wait", ".hidden", "--gone")
	s.fails(api.ExitTimeout, "did not happen", "wait", ".hidden", "--timeout", "300ms")
	s.fails(api.ExitTimeout, "did not happen", "wait", ".row", "--gone", "--timeout", "300ms")
}

func TestARobotCheckIsNotTakenForThePage(t *testing.T) {
	s := open(t, "/")
	s.has("check for robots", "open", site+"/challenge")
}

func TestATypoDoesNotEndASessionThatIsOpening(t *testing.T) {
	name := "typo"
	defer hw(name, "end")
	done := make(chan result, 1)
	go func() { done <- hw(name, "open", site+"/slow", "--new") }()
	for theHost().busy(name) == false {
		time.Sleep(time.Millisecond)
	}
	// Opening a browser takes a while, and the session has nothing to show until it has.
	h := theHost()
	h.mu.Lock()
	x := h.sessions[name]
	h.mu.Unlock()
	x.mu.Lock()
	b, tabs := x.b, x.tabs
	x.b, x.tabs = nil, nil
	x.mu.Unlock()
	if r := hw(name, "snap", "--bogus"); r.code != api.ExitUsage {
		t.Error(r)
	}
	h.mu.Lock()
	there := h.sessions[name] == x
	h.mu.Unlock()
	x.mu.Lock()
	x.b, x.tabs = b, tabs
	x.mu.Unlock()
	<-done
	if !there {
		t.Fatal("a mistyped command ended the session another was opening")
	}
}
