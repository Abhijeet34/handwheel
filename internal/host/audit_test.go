package host

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Abhijeet34/handwheel/internal/api"
)

func init() {
	for p, b := range map[string]string{
		"/pane": `<title>Pane</title><style>body{margin:0}</style><div style="height:150px;width:300px;overflow:auto"><div style="height:400px">top</div><button onclick="document.title='zambia'">Zambia</button><input aria-label=City oninput="document.title=value"><div style="height:200px"></div></div><footer style="height:900px;background:#ddd">footer</footer>`,
		"/hops": `<title>Hops</title><script>location.replace('/second')</script><img src="/never">`,
		"/checks": `<title>Checks</title><label><input type=checkbox id=t>I accept the terms</label><button onclick="document.title='deleted'">Delete</button>
			<div role=switch aria-checked=false tabindex=0 aria-label=Wifi onclick="setTimeout(()=>this.setAttribute('aria-checked', this.ariaChecked==='true'?'false':'true'),400)">w</div>
			<label><input type=checkbox id=h style="position:absolute;width:1px;height:1px;clip-path:inset(50%);overflow:hidden">Send me news</label>`,
		"/latedialog": `<title>LD</title><button onclick="setTimeout(()=>confirm('Really?'),700)">Delete</button><button onclick="document.title='saved'">Save</button>`,
		"/closer":     `<title>Closer</title><script>setTimeout(()=>close(),50)</script>`,
		"/opener":     `<title>Opener</title><button onclick="window.open('/closer')">Sign in</button>`,
		"/debounce":   `<title>Debounce</title><input id=q oninput="clearTimeout(this.t);this.t=setTimeout(()=>fetch('/data').then(()=>{r.textContent='results for '+value}),300)"><p id=r>none</p>`,
		"/selects":    `<title>Selects</title><select id=c onchange="setTimeout(()=>{s.innerHTML='<option>Ohio<option>Texas'},500)"><option>-<option>US</select><select id=s><option>-</select><script>setTimeout(()=>{const d=document.createElement('div');d.id='chart';d.textContent='chart';document.body.append(d)},500)</script>`,
		"/pieces":     `<title>Pieces</title><button id=b></button><p id=p></p><script>b.append('3',' ','items');p.append('Total: ','$','5')</script>`,
		"/autosend":   `<title>Autosend</title><form action="/echo" method=post enctype="multipart/form-data"><input type=file name=f onchange="setTimeout(()=>this.form.submit(),0)"></form>`,
		"/slowdl":     `<title>SD</title><a href="/slowfile" download>Get it</a>`,
	} {
		fixtures[p] = b
	}
}

func TestWhatAPaneHidesIsScrolledTo(t *testing.T) {
	s := open(t, "/pane")
	s.ok("click", "button:Zambia", "--timeout", "3s")
	s.has("zambia", "eval", "document.title")
	s.ok("eval", "document.querySelector('div').scrollTop = 0")
	s.ok("fill", "textbox:City", "Lusaka", "--timeout", "3s")
	s.has("Lusaka", "eval", "document.title")
}

func TestOpenFollowsAPageThatMovesOnByItself(t *testing.T) {
	s := open(t, "/")
	s.has("/second", "open", site+"/hops", "--timeout", "6s")
}

func TestCheckActsOnWhatHoldsTheTick(t *testing.T) {
	s := open(t, "/checks")
	s.ok("check", "text:I accept the terms")
	s.has("already", "check", "text:I accept the terms")
	s.has("true", "eval", "document.querySelector('#t').checked")
	s.fails(api.ExitUsage, "no tick", "check", "button:Delete")
	s.has("Checks", "eval", "document.title")
	s.ok("check", "switch:Wifi")
	s.has("already", "check", "switch:Wifi")
	s.ok("check", "#h", "--timeout", "3s")
	s.has("true", "eval", "document.querySelector('#h').checked")
}

func TestALateQuestionDoesNotFailAnotherCommand(t *testing.T) {
	s := open(t, "/latedialog")
	s.ok("click", "button:Delete")
	time.Sleep(1200 * time.Millisecond)
	s.has("dismissed", "click", "button:Save")
	s.has("saved", "eval", "document.title")
}

func TestAPopupThatClosesLeadsBackToItsOpener(t *testing.T) {
	s := open(t, "/opener")
	s.ok("open", site+"/second", "--new")
	s.ok("tab", "1")
	began := time.Now()
	s.ok("click", "button:Sign in")
	if took := time.Since(began); took > 4*time.Second {
		t.Fatal("a window that closed was waited for:", took)
	}
	for range 100 {
		if strings.Count(s.ok("tabs"), "\n") == 4 { // the marks and two tabs
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	s.has("*1", "tabs")
}

func TestAStuckPageHasNotLostItsElements(t *testing.T) {
	s := open(t, "/second")
	ref := refOf(t, s.ok("snap"), `button "Different"`)
	s.ok("eval", "setTimeout(()=>{for(;;);},50);1")
	time.Sleep(200 * time.Millisecond)
	s.fails(api.ExitCrashed, "does not answer", "wait", ref, "--gone", "--timeout", "1s")
}

func TestIdleIsCountedFromTheQuestion(t *testing.T) {
	s := open(t, "/debounce")
	time.Sleep(700 * time.Millisecond)
	s.ok("fill", "#q", "cats")
	s.ok("wait", "--idle")
	s.has("results for cats", "text", "#r")
}

func TestWhatIsNotThereYetIsWaitedFor(t *testing.T) {
	s := open(t, "/selects")
	s.ok("fill", "#c", "US")
	s.ok("fill", "#s", "Texas")
	s.has("Texas", "eval", "document.querySelector('#s').value")
	s.fails(api.ExitUsage, `it has "Ohio", "Texas"`, "fill", "#s", "Utah")
	s.ok("open", site+"/selects")
	s.ok("shot", filepath.Join(t.TempDir(), "a.png"), "--target", "#chart")
}

func TestASplitTextIsOneTarget(t *testing.T) {
	s := open(t, "/pieces")
	out := s.ok("snap")
	if !strings.Contains(out, "3 items") || !strings.Contains(out, "Total: $5") {
		t.Fatal(out)
	}
	s.ok("wait", "text:Total: $5", "--timeout", "2s")
	s.ok("hover", "text:Total: $5", "--timeout", "2s")
}

func TestPartsAreOnLinesOfTheirOwn(t *testing.T) {
	s := open(t, "/parts")
	if out := s.ok("text"); strings.Contains(out, `\n`) {
		t.Fatal(out)
	}
}

func TestAnUploadThatSendsTheFormIsFollowed(t *testing.T) {
	s := open(t, "/autosend")
	f := filepath.Join(t.TempDir(), "a.txt")
	os.WriteFile(f, []byte("words"), 0o600)
	s.has("/echo", "upload", "input", f)
}

func TestSaveWaitsForTheDownload(t *testing.T) {
	s := open(t, "/slowdl")
	s.ok("click", "link:Get it")
	f := filepath.Join(t.TempDir(), "big.txt")
	s.ok("save", "1", f)
	if b, _ := os.ReadFile(f); len(b) != 20000 {
		t.Fatalf("%d bytes were saved", len(b))
	}
}

func TestARedirectIsAnAnswer(t *testing.T) {
	s := open(t, "/")
	s.ok("open", site+"/moved")
	if out := s.ok("net"); strings.Contains(out, "pending") || !strings.Contains(out, "302") {
		t.Fatal(out)
	}
}

// What the browser says of a request it refused is what a developer needs first.
func TestTheLogHoldsWhatTheBrowserRefused(t *testing.T) {
	s := open(t, "/second")
	s.ok("eval", "fetch('"+siteURL+"/data').catch(() => 0).then(() => 1)")
	for range 100 {
		if strings.Contains(s.ok("log", "--errors"), "CORS") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal(s.ok("log"))
}

func TestAnAddressOfMegabytesIsNotKept(t *testing.T) {
	s := open(t, "/second")
	s.ok("eval", "fetch('/data?' + 'x'.repeat(200000)).then(() => 1)")
	x, err := s.h(t).page()
	if err != nil {
		t.Fatal(err)
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, q := range x.net {
		if len(q.url) > 3000 {
			t.Fatalf("%d bytes of address are kept", len(q.url))
		}
	}
}

func TestDownloadsPastTheLimitAreNotTaken(t *testing.T) {
	s := open(t, "/second")
	x := s.h(t)
	x.mu.Lock()
	x.files = make([]*download, maxFiles)
	for i := range x.files {
		x.files[i] = &download{state: "canceled"}
	}
	dir := x.dir
	x.mu.Unlock()
	s.ok("eval", "location.href = '/file'; 1")
	time.Sleep(time.Second)
	x.mu.Lock()
	n := len(x.files)
	x.mu.Unlock()
	left, _ := filepath.Glob(filepath.Join(dir, "*-*-*-*"))
	if n != maxFiles || len(left) > 0 {
		t.Fatal(n, left)
	}
}

func TestAnAgentHasNoClipboard(t *testing.T) {
	for _, c := range []struct {
		system string
		mods   int
		name   string
		want   bool
	}{
		{"linux", 2, "v", true}, {"linux", 2, "C", true}, {"linux", 2 | 8, "x", true}, {"linux", 8, "Insert", true}, {"linux", 8, "Delete", true},
		{"linux", 2, "a", false}, {"linux", 0, "v", false}, {"linux", 8, "V", false}, {"linux", 0, "Delete", false}, {"darwin", 2, "v", false},
	} {
		if got := clipboardKey(c.system, c.mods, c.name); got != c.want {
			t.Error(c, got)
		}
	}
}

// xdg-open stays for as long as a browser it had to start.
func TestAnOpenerThatStaysHoldsNobodyUp(t *testing.T) {
	stays := filepath.Join(t.TempDir(), "opener")
	os.WriteFile(stays, []byte("#!/bin/sh\nexec sleep 20\n"), 0o700)
	t.Setenv("HANDWHEEL_OPEN", stays)
	began := time.Now()
	if err := openURL("http://127.0.0.1/"); err != nil || time.Since(began) > 10*time.Second {
		t.Fatal(err, time.Since(began))
	}
}
