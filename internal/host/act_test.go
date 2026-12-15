package host

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Abhijeet34/handwheel/internal/api"
)

func TestActionsWaitForTheirTarget(t *testing.T) {
	s := open(t, "/late")
	s.has(`"ok"`, "click", "button:Late")
	s.ok("open", site+"/tricky")
	s.has(`"slid"`, "click", "#slide")
	s.has(`"far"`, "click", "#far")
	s.has(`"shadow"`, "click", "button:Inside")
	s.ok("open", site+"/covered")
	s.fails(api.ExitTimeout, "covered by <div#cover>", "click", "#b", "--timeout", "2s")
	s.ok("open", site+"/")
	s.fails(api.ExitTimeout, "disabled", "click", "#off", "--timeout", "2s")
	s.fails(api.ExitTimeout, "nothing on the page matches", "click", "#nope", "--timeout", "300ms")
}

func TestForms(t *testing.T) {
	s := open(t, "/form")
	s.ok("fill", "#s", "Two")
	s.has("\n2\n", "eval", "document.querySelector('#s').value")
	s.fails(api.ExitUsage, "handwheel fill", "click", "option:Two")
	s.fails(api.ExitUsage, `it has "One", "Two"`, "fill", "#s", "Three")
	s.ok("check", "#c")
	s.has("already", "check", "#c")
	s.has("true", "eval", "document.querySelector('#c').checked")
	s.ok("uncheck", "#c")
	s.has("false", "eval", "document.querySelector('#c').checked")
	s.ok("fill", "#d", "2026-12-14")
	s.has("2026-12-14", "eval", "document.querySelector('#d').value")
	s.fails(api.ExitUsage, "takes yyyy-mm-dd", "fill", "#d", "tomorrow")
	s.ok("fill", "#ce", "new text")
	s.has("new text", "text", "#ce")
	s.has(`now holds "ABC"`, "fill", "#up", "abc")
	s.ok("click", "#k")
	s.has(`"Escape"`, "press", "Escape")
	s.has(`"A+S"`, "press", "Shift+A")
	s.fails(api.ExitUsage, "not a key", "press", "Entr")
	s.ok("type", "hé")
	s.has("hé", "text", "#k")

	f := filepath.Join(t.TempDir(), "note.txt")
	os.WriteFile(f, []byte("uploaded words"), 0o600)
	twin := filepath.Join(t.TempDir(), "note.txt")
	os.WriteFile(twin, []byte("other words"), 0o600)
	s.ok("eval", "document.querySelector('#f').multiple = true")
	s.ok("upload", "#f", f, twin)
	s.has("uploaded words|other words", "eval", "Promise.all([...document.querySelector('#f').files].map(f => f.text())).then(x => x.join('|'))")
	s.ok("upload", "#f", f)
	s.ok("click", "role:button:Send") // as an agent that took "role:name" at its word has typed it
	s.has(`"body":"uploaded words"`, "text")
	s.has(`"name":"note.txt"`, "text")
	s.fails(api.ExitUsage, "no such file", "upload", "#f", "/nowhere/x")
}

func TestDragAndDrop(t *testing.T) {
	s := open(t, "/drag")
	s.ok("drag", "#a", "#far")
	s.has("dropped card", "eval", "document.title")
	s.ok("drag", "#knob", "#end")
	s.has("slid", "eval", "document.title")
	s.ok("click", "#after") // the button is up again
	s.has("clicked", "eval", "document.title")
	s.fails(api.ExitTimeout, "#nowhere", "drag", "#a", "#nowhere", "--timeout", "500ms")
	s.ok("click", "#after")
	// One given up after the press must not be what the next one meets.
	s.fails(api.ExitTimeout, "not visible", "drag", "#a", "#hid", "--timeout", "3s") // a slow machine is to get as far as the press
	s.ok("drag", "text:Card", "text:Drop here")
	s.has("dropped card", "eval", "document.title")
}

func TestACoverOverAnotherSitesFrameIsSeen(t *testing.T) {
	s := open(t, "/coveredframe")
	s.fails(api.ExitTimeout, "covered by <div#cover>", "click", "button:Inner button", "--timeout", "1s")
	s.ok("eval", "cover.remove()")
	s.ok("click", "button:Inner button")
	s.has("pressed", "snap")
}

// A frame of the same site is drawn by the page's own process, and knows no better than
// another site's what its parent lays over it.
func TestACoverOverAFrameOfTheSameSiteIsSeen(t *testing.T) {
	s := open(t, "/samecover")
	s.ok("wait", "--idle")
	refs := regexp.MustCompile(`button "Inner button" \[(e\d+)\]`).FindAllStringSubmatch(s.ok("snap"), -1)
	if len(refs) != 2 {
		t.Fatal("want a button in each frame")
	}
	s.fails(api.ExitTimeout, "covered by <div#cover>", "click", refs[0][1], "--timeout", "1s")
	if out := s.ok("tabs"); strings.Contains(out, `"cover"`) {
		t.Fatal("the click landed on the cover")
	}
	s.ok("click", refs[1][1]) // far below: the page is scrolled to it
	s.ok("eval", "cover.remove()")
	s.ok("click", refs[0][1])
	if out := s.ok("snap"); strings.Count(out, `button "pressed"`) != 2 {
		t.Fatalf("a click inside a frame missed:\n%s", out)
	}
}

func TestScrollMovesAnApplicationsOwnPane(t *testing.T) {
	s := open(t, "/app")
	s.has("at 64", "scroll", "down")
	s.has("part of the page that scrolls", "scroll", "down")
	s.has("\n0\n", "eval", "document.querySelector('aside').scrollTop")
	s.ok("scroll", "bottom")
	s.has("true", "eval", "const m = document.querySelector('main'); m.scrollTop + m.clientHeight >= m.scrollHeight - 1")
	s.has("at 0 of ", "scroll", "top")
}

func TestUploadTakesOptions(t *testing.T) {
	s := open(t, "/form")
	p := filepath.Join(t.TempDir(), "note.txt")
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.has("1 attached", "upload", "#f", "--timeout", "5s", p)
	s.has("1 attached", "upload", "--timeout", "5s", "#f", p)
}

func TestABackgroundPopupDoesNotTakeTheKeyboard(t *testing.T) {
	s := open(t, "/popup")
	s.ok("eval", "setTimeout(() => document.querySelector('a').click(), 700)")
	s.ok("open", site+"/", "--new")
	s.ok("click", "#name")
	time.Sleep(time.Second)
	s.ok("type", "mine")
	s.has("mine", "text", "#name")
}

func TestALinkThatLeadsNowhereIsNotWaitedFor(t *testing.T) {
	s := open(t, "/nowhere")
	began := time.Now()
	s.ok("click", "link:Here")
	s.ok("click", "link:Nothing")
	if took := time.Since(began); took > 2*time.Second {
		t.Fatalf("it took %v", took)
	}
	s.has("old words", "text")
}

// A page that is busy right after an action has changed all the same, and "ok" with
// nothing after it would say that it has not.
func TestABusyPagesNewTitleIsTold(t *testing.T) {
	s := open(t, "/busy")
	s.ok("click", "#k")
	s.has(`"Escape"`, "press", "Escape")
}

func TestAPointIsATarget(t *testing.T) {
	s := open(t, "/canvas")
	s.ok("click", "120,80")
	s.has("120,80", "eval", "document.title")
	s.ok("drag", "20,20", "200,150")
	s.has("20,20 to 200,150", "eval", "document.title")
	s.fails(api.ExitUsage, "outside the visible page", "click", "9000,10")
}

func TestAFrameCannotClaimTheKeyboard(t *testing.T) {
	s := open(t, "/thief")
	s.ok("click", "#name")
	s.ok("type", "mine")
	s.has("mine", "eval", "document.querySelector('#name').value")
}
