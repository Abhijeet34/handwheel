package host

import (
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Abhijeet34/handwheel/internal/api"
)

// What real sites are made of, beyond plain pages and forms: component trees, widgets with
// no role, sockets, files shown as pages, and pages that arrive late.

func init() {
	fixtures["/components"] = `<title>Parts</title><p id=log>-</p>
		<div id=open></div><div id=shut></div><iframe srcdoc="<button id=inner onclick='this.textContent=&quot;pressed&quot;'>In</button>"></iframe>
		<script>const say = (t) => log.textContent = t
		const a = document.getElementById('open').attachShadow({mode: 'open'}); a.innerHTML = '<button id=sb>Shadow</button>'; a.querySelector('button').onclick = () => say('shadow')
		const b = shut.attachShadow({mode: 'closed'}); b.innerHTML = '<button>Closed</button>'; b.querySelector('button').onclick = () => say('closed')</script>`
	fixtures["/widgets"] = `<title>Widgets</title><style>.hand{cursor:pointer}</style><p id=log>-</p>
		<span class=hand onclick="say('span')">Span link</span><div id=big class=hand>wraps <a href="#x">a link</a></div>
		<div class="hand icon-close" style="width:20px;height:20px" onclick="say('icon')"></div><div class="hand a8f3" style="width:20px;height:20px"></div>
		<span>` + "" + ` Glyph</span><button onclick="say('glyph')">` + "" + `Shut</button>
		<select id=s style="position:absolute;opacity:0;width:1px;height:1px" onchange="say('chose ' + value)"><option>one<option>two</select>
		<select id=many multiple onchange="say('many ' + [...selectedOptions].map((o) => o.text))"><option>a<option>b<option>c</select>
		<label for=em>Email</label><input id=em onkeyup="say('key ' + value)"><input id=dt type=datetime-local><input id=wk type=week><input id=col type=color>
		<button id=hold>Hold</button><ul><li><div tabindex=-1>Rutland</div></li><li><button><span class=hand onclick="1">Twice said</span></button></li><li onclick="say('row ' + event.shiftKey + event.metaKey)">Row</li></ul>
		<button id=mv style="position:absolute;width:300px;height:200px" onclick="say('caught')">Runner</button>
		<button id=ask onclick="Notification.requestPermission().then((p) => say('notify ' + p))">Notify</button>
		<script>const say = (t) => log.textContent = t; let down; hold.onmousedown = () => down = setTimeout(() => say('held'), 500); hold.onmouseup = () => clearTimeout(down)
		let i = 0; setInterval(() => { i += .05; mv.style.left = 800 + 40 * Math.cos(i) + 'px'; mv.style.top = 400 + 40 * Math.sin(i) + 'px' }, 16) // round and round, and never off the place it was seen at</script>`
	fixtures["/clips"] = `<title>Clips</title><input id=a value="copy me"><input id=b><input id=pw type=password value=hush><div id=rich contenteditable>x</div>
		<div id=sheet tabindex=0>sheet</div><script>sheet.oncopy = (e) => { e.clipboardData.setData('text/plain', 'cell'); e.preventDefault() }
		sheet.onpaste = (e) => { sheet.textContent = 'got ' + e.clipboardData.getData('text/plain'); e.preventDefault() }</script>`
	fixtures["/strokes"] = `<title>Canvas</title><body style="margin:0"><canvas id=c width=300 height=200></canvas><p id=log></p>
		<script>let at = []; c.onmousedown = (e) => at = [[e.x, e.y]]; c.onmousemove = (e) => e.buttons && at.push([e.x, e.y]); c.onmouseup = () => log.textContent = [[100, 10], [100, 100], [10, 100]].map((p) => at.some((q) => q[0] === p[0] && q[1] === p[1]))</script>`
	fixtures["/panes"] = `<title>Panes</title><body style="margin:0;height:3000px"><div id=pane style="width:200px;height:100px;overflow:auto"><p id=in style="width:900px;height:900px;margin:0">in</p></div>
		<div id=bar style="position:fixed;top:0;left:0;right:0;height:60px;background:#ccc">bar</div>
		<div style="height:90px;overflow-y:scroll"><input><br><br><br><input id=low></div>`
	fixtures["/chooser"] = `<title>Chooser</title><p id=log>-</p><button id=one>Choose</button><button id=no>Nothing</button>
		<script>one.onclick = () => { const i = document.createElement('input'); i.type = 'file'; i.onchange = () => log.textContent = 'got ' + i.files[0].name; i.click() }</script>`
	fixtures["/talk"] = `<title>Talk</title><p id=log>-</p>
		<button id=ws onclick="const w = window.sock = new WebSocket('ws://' + location.host + '/socket'); w.onopen = () => w.send('hello server'); w.onmessage = (e) => log.textContent = e.data">Socket</button><script>onkeydown = (e) => window.sock?.send('typed ' + e.key)</script>
		<button id=post onclick="fetch('/post', {method: 'POST', headers: {'X-Api-Key': 'k3y', 'X-Kind': 'plain'}, body: JSON.stringify({q: 'asked'})}).then(() => log.textContent = 'posted')">Post</button>
		<button id=bin onclick="fetch('/pixel').then(() => log.textContent = 'fetched')">Binary</button>
		<button id=sse onclick="new EventSource('/events').onmessage = (e) => log.textContent = e.data">Stream</button>`
	fixtures["/grid"] = `<title>Grid</title><div role=grid aria-label=Stock aria-rowcount=50><div role=row aria-rowindex=1><span role=columnheader aria-colindex=1>Name</span></div>
		<div role=row aria-rowindex=2><span role=gridcell aria-colindex=1>Nut</span></div></div>
		<div role=table aria-label=Split><div><div role=row aria-rowindex=1><span role=cell aria-colindex=1>left</span></div></div><div><div role=row aria-rowindex=1><span role=cell aria-colindex=2>right</span></div></div></div>`
	fixtures["/lateown"] = `<title>Late</title><iframe srcdoc="<button id=go onclick='this.textContent=&quot;hit&quot;'>Ad</button><i class=spinner>x</i>"></iframe><i class=spinner>mine</i>
		<script>setTimeout(() => document.querySelector('.spinner').remove(), 300)
		setTimeout(() => { const b = document.createElement('button'); b.id = 'go'; b.textContent = 'Own'; b.onclick = () => document.title = 'own'; document.body.prepend(b) }, 1200)</script>`
	fixtures["/stuckframe"] = `<title>Stuck</title><iframe src="{{OTHER}}/stuck"></iframe>`
	fixtures["/stuck"] = `<b id=x>still here</b><script>setTimeout(() => { for (const t = Date.now(); Date.now() - t < 6000;); }, 4000)</script>`
	fixtures["/keylog"] = `<title>Keys</title><button id=b>B</button><script>window.saw = []; window.slow = 0; onkeyup = (e) => saw.push('up ' + e.key)
		onkeydown = (e) => { saw.push('down ' + e.key); for (const t = Date.now(); Date.now() - t < slow;); }</script>`
	fixtures["/carry"] = `<title>Carry</title><b id=card draggable=true ondragstart="event.dataTransfer.setData('text/plain', 'x')">card</b><button id=no disabled>No</button>
		<div id=near style="width:200px;height:50px" ondragover="event.preventDefault()" ondrop="document.title = 'dropped'">near</div><button onclick="document.title = 'clicked'">Plain</button>`
	fixtures["/secrets"] = `<title>Secrets</title><fieldset disabled><select id=off><option>one<option>two</select></fieldset><select id=s><option>one<option>two</select><input id=pw type=password>`
	fixtures["/region"] = `<title>App</title><div id=root><h1>Order complete</h1><p>Number 5</p><h2>Address</h2><p>Main St</p></div><div id=card><h3>Card</h3><p>one line</p></div>
		<a href=/file download>Get it</a><script>root.addEventListener('click', () => {}); card.addEventListener('click', () => {})</script>`
	fixtures["/biggrid"] = `<title>Big</title><div role=grid id=g></div><script>g.innerHTML = Array.from({length: 300}, (_, i) => '<div role=row aria-rowindex=' + (i + 1) + '><i role=gridcell aria-colindex=1001>x</i></div>').join('')</script>`
	fixtures["/live"] = `<title>Live</title><p id=log>-</p><script>fetch('/trickle').then(async (r) => { for (const b = r.body.getReader(); !(await b.read()).done;) log.textContent = 'some' })</script>`
	// It lays blur upon blur until a frame takes 50 ms to paint, or 150 frames on a fast machine, while its script has nothing to do.
	fixtures["/slowframes"] = `<title>Slow</title><style>#slide{position:absolute;top:60px}.go{animation:m 700ms linear}@keyframes m{from{left:0}to{left:600px}}
		i{position:fixed;inset:0;pointer-events:none;backdrop-filter:blur(40px)}#hue{animation:h 1s linear infinite}@keyframes h{to{backdrop-filter:blur(40px) hue-rotate(360deg)}}</style>
		<button id=slide onclick="document.title = this.getAnimations().length ? 'early' : 'slid'">Slide</button><i id=hue></i><p id=log></p>
		<script>let n = 0, was = 0; requestAnimationFrame(function step(now) {
			if (++n % 5 === 0) { if (now - was > 250 || n > 150) return log.textContent = 'ready'; for (let k = now - was < 100 ? 6 : 1; k--;) document.body.append(document.createElement('i')); was = now }
			requestAnimationFrame(step) })</script>`
	fixtures["/linkgone"] = `<title>L</title><a href="/404">Lost</a>`
}

// paper is a PDF of one page that says words.
func paper(words string) []byte {
	var b bytes.Buffer
	var at []int
	put := func(s string) { at = append(at, b.Len()); fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", len(at), s) }
	b.WriteString("%PDF-1.4\n")
	draw := "BT /F1 24 Tf 72 700 Td (" + words + ") Tj ET"
	put("<< /Type /Catalog /Pages 2 0 R >>")
	put("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	put("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>")
	put(fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(draw), draw))
	put("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")
	from := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(at)+1)
	for _, n := range at {
		fmt.Fprintf(&b, "%010d 00000 n \n", n)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(at)+1, from)
	return b.Bytes()
}

// reaching serves what is not HTML. It says whether the address was one of its own.
func reaching(w http.ResponseWriter, r *http.Request) bool {
	switch r.URL.Path {
	case "/paper.pdf":
		w.Header().Set("Content-Type", "application/pdf")
		w.Write(paper("Forty two handwheels"))
	case "/post":
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("thanks"))
	case "/pixel":
		w.Header().Set("Content-Type", "image/png")
		w.Write([]byte("\x89PNG\r\n\x1a\n\x00\xff"))
	case "/events":
		w.Header().Set("Content-Type", "text/event-stream")
		for i := range 3 {
			fmt.Fprintf(w, "data: tick %d\n\n", i)
		}
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	case "/trickle":
		for i := range 8 {
			fmt.Fprintf(w, "private %d\n", i)
			w.(http.Flusher).Flush()
			time.Sleep(100 * time.Millisecond)
		}
	case "/taken":
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusAccepted)
		w.Write([]byte("<title>Taken</title><script></script>Your order is accepted"))
	case "/accepted": // a check that lets the browser through by itself, as Amazon's does
		if _, err := r.Cookie("passed"); err != nil {
			w.WriteHeader(http.StatusAccepted)
			w.Write([]byte("<script>setTimeout(() => { document.cookie = 'passed=1'; location.reload() }, 300)</script>"))
			return true
		}
		w.Write([]byte("<title>Within</title>the page itself"))
	case "/socket":
		h := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
		c, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			panic(err)
		}
		defer c.Close()
		fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", base64.StdEncoding.EncodeToString(h[:]))
		rw.Flush()
		c.Read(make([]byte, 200)) //nolint:errcheck // whatever it says, it is answered
		c.Write(append([]byte{0x81, 5}, "reply"...))
		c.SetDeadline(time.Now().Add(20 * time.Second))
		for b := make([]byte, 200); err == nil; { // until the page leaves
			_, err = c.Read(b)
		}
	default:
		return false
	}
	return true
}

func TestASelectorReachesComponentsAndFrames(t *testing.T) {
	s := open(t, "/components")
	s.ok("click", "#sb")
	s.ok("wait", "#log", "--value", "shadow")
	s.ok("click", "button:Closed")
	s.ok("wait", "#log", "--value", "closed")
	s.ok("click", "#inner")
	s.has("pressed", "text", "#inner")
	s.ok("wait", "#inner", "--count", "1")
}

func TestWhatHasNoRoleIsStillFound(t *testing.T) {
	s := open(t, "/widgets")
	snap := s.ok("snap", "-i")
	for _, want := range []string{`clickable "Span link" [e`, `link "a link" [e`, `class="icon-close"`, `button "Shut" [e`} {
		if !strings.Contains(snap, want) {
			t.Errorf("want %s in:\n%s", want, snap)
		}
	}
	for _, not := range []string{`clickable "Twice said"`, "wraps", "a8f3", ""} { // a wrapper, a name nobody chose, an icon font's glyph
		if strings.Contains(snap, not) {
			t.Errorf("%q says nothing, in:\n%s", not, snap)
		}
	}
	s.has(`clickable "Rutland" [e`, "snap", "-i")
	s.ok("click", "clickable:Span link")
	s.has("span", "text", "#log")
	s.ok("click", regexp.MustCompile(`clickable \[(e\d+)\]`).FindStringSubmatch(snap)[1])
	s.has("icon", "text", "#log")
}

func TestFieldsThatTypingDoesNotDrive(t *testing.T) {
	s := open(t, "/widgets")
	s.has("a list the page hides", "fill", "#s", "two")
	s.has("chose two", "text", "#log")
	s.ok("fill", "#many", "a, c")
	s.has("many a,c", "text", "#log")
	s.ok("fill", "#many", "b")
	s.has("many b", "text", "#log")
	s.fails(api.ExitUsage, "given twice", "text", "--find", "a", "--find", "b")
	s.fails(api.ExitUsage, `it has "a", "b", "c"`, "fill", "#many", "a, z")
	s.ok("fill", "text:Email", "a@b.ie")
	s.has("key a@b.ie", "text", "#log")
	s.has("2026-01-02T10:30", "fill", "#dt", "2026-01-02 10:30")
	s.has("fill as yyyy-mm-ddThh:mm", "snap", "#dt")
	s.fails(api.ExitUsage, "2026-W05", "fill", "#wk", "2026")
	s.fails(api.ExitUsage, "#rrggbb", "fill", "#col", "red")
}

func TestPressesOfEveryKind(t *testing.T) {
	s := open(t, "/widgets")
	s.ok("click", "#hold")
	s.has("-", "text", "#log")
	s.ok("click", "#hold", "--hold", "900ms")
	s.has("held", "text", "#log")
	s.ok("click", "text:Row", "--with", "Shift+Meta")
	s.has("row truetrue", "text", "#log")
	s.ok("click", "text:Row") // nothing stays down
	s.has("row falsefalse", "text", "#log")
	s.fails(api.ExitUsage, "--with takes", "click", "text:Row", "--with", "Hyper")
	s.has("never came to rest", "click", "#mv")
	s.has("caught", "text", "#log")
	s.ok("eval", "window.keys = []; onkeydown = (e) => keys.push(e.key + e.repeat); 1")
	s.ok("press", "Shift")
	s.ok("press", "arrowRight", "--hold", "300ms")
	if out := s.ok("eval", "keys.join()"); !strings.Contains(out, "Shiftfalse,ArrowRightfalse,ArrowRighttrue,ArrowRighttrue") {
		t.Fatal(out)
	}
}

// Nobody sees the browser's own question in a page with no window, so it must not wait.
func TestAPermissionIsRefusedAtOnce(t *testing.T) {
	s := open(t, "/widgets")
	s.ok("click", "#ask")
	s.ok("wait", "#log", "--value", "notify denied")
}

func TestASessionHasItsOwnClipboard(t *testing.T) {
	s := open(t, "/clips")
	s.ok("click", "#b")
	s.fails(api.ExitUsage, "copied nothing", "press", "Control+v")
	s.ok("click", "#a")
	s.fails(api.ExitUsage, "nothing is selected", "press", "Meta+c")
	s.ok("eval", "a.select()")
	s.has("7 characters", "press", "Meta+c")
	s.ok("click", "#b")
	s.ok("press", "Control+v")
	s.has("copy me", "eval", "b.value")
	s.ok("eval", "a.select()")
	s.ok("press", "Control+x")
	s.has("0", "eval", "a.value.length")
	s.ok("eval", "pw.focus(); pw.select()")
	s.fails(api.ExitUsage, "password", "press", "Meta+c")
	s.ok("eval", "sheet.focus()")
	s.ok("press", "Meta+v")
	s.has("got copy me", "text", "#sheet")
	s.ok("press", "Meta+c") // an application that keeps its own selection says what is copied
	s.ok("click", "#rich")
	s.ok("press", "Meta+v")
	s.has("cell", "text", "#rich")
	other := sess{t, t.Name() + "-other"}
	t.Cleanup(func() { hw(other.name, "end") })
	other.ok("open", site+"/clips")
	other.ok("click", "#b")
	other.fails(api.ExitUsage, "copied nothing", "press", "Meta+v")
}

func TestADragDrawsALine(t *testing.T) {
	s := open(t, "/strokes")
	s.ok("drag", "10,10", "100,10", "100,100", "10,100")
	s.has("true,true,true", "text", "#log")
}

// A list that sorts itself goes by the way the pointer moves, so a drag up is only up.
func TestADragGoesStraight(t *testing.T) {
	s := open(t, "/strokes")
	s.ok("eval", "c.addEventListener('mouseup', () => log.textContent = at.slice(5).map((p) => p[0]))")
	s.ok("drag", "150,150", "150,50")
	s.has("150,150,150,150", "text", "#log")
}

func TestScrollMovesThePaneAskedFor(t *testing.T) {
	s := open(t, "/panes")
	s.has("at 90 of 8", "scroll", "down", "#in")
	s.has("at 180 of 7", "scroll", "right", "#in")
	s.has("0 0", "eval", "scrollX + ' ' + scrollY")
	s.ok("scroll", "#low")
	s.ok("eval", "document.querySelector('#low').scrollIntoView({block: 'start'})") // under the bar
	s.ok("fill", "#low", "reached")
	s.has("reached", "eval", "document.querySelector('#low').value")
	s.fails(api.ExitUsage, "usage", "scroll", "#in", "#low")
}

func TestAButtonThatAsksForFilesGetsThem(t *testing.T) {
	s := open(t, "/chooser")
	f := filepath.Join(t.TempDir(), "note.txt")
	os.WriteFile(f, []byte("x"), 0o600)
	s.has("it asks for files", "click", "#one")
	s.ok("upload", "#one", f)
	s.has("got note.txt", "text", "#log")
	s.fails(api.ExitUsage, "takes one file", "upload", "#one", f, f)
	s.fails(api.ExitUsage, "asked for no file", "upload", "#no", f)
}

func TestNetShowsWhatWasSaid(t *testing.T) {
	s := open(t, "/talk")
	number := func(of string) string {
		t.Helper()
		m := regexp.MustCompile(`(?m)^(\d+) `).FindStringSubmatch(s.ok("net", "--find", of))
		if m == nil {
			t.Fatalf("no request for %s", of)
		}
		return m[1]
	}
	s.ok("click", "#ws")
	s.ok("wait", "#log", "--value", "reply")
	s.has("2 messages", "net", "--find", "socket")
	s.has("> hello server\n< reply", "net", number("websocket"))
	s.ok("click", "#post")
	s.ok("wait", "#log", "--value", "posted")
	full := s.ok("net", number("/post"), "--full")
	for _, want := range []string{`{"q":"asked"}`, "x-kind: plain", "x-api-key: (kept back)", "thanks"} {
		if !strings.Contains(full, want) {
			t.Errorf("want %s in:\n%s", want, full)
		}
	}
	if strings.Contains(full, "k3y") {
		t.Error("a key was repeated")
	}
	s.ok("click", "#bin")
	s.ok("wait", "#log", "--value", "fetched")
	to := filepath.Join(t.TempDir(), "pixel")
	s.has("10 bytes; `handwheel save net:", "net", number("pixel"))
	s.ok("save", "net:"+number("pixel"), to)
	if b, _ := os.ReadFile(to); string(b) != "\x89PNG\r\n\x1a\n\x00\xff" {
		t.Fatalf("%q", b)
	}
	s.ok("click", "#sse") // and it stays open, which is not a page that is still loading
	s.ok("wait", "#log", "--value", "tick 2")
	s.has("< tick 0\n< tick 1\n< tick 2", "net", number("eventsource"))
	s.has("open for over 5 seconds", "wait", "--idle")
}

// A socket the agent's page opened goes on while a person types, and that is theirs.
func TestASocketDoesNotTellWhatThePersonDid(t *testing.T) {
	s := open(t, "/talk")
	s.ok("click", "#ws")
	s.ok("wait", "#log", "--value", "reply")
	p := enter(t)
	p.do(map[string]any{"session": s.name, "do": "take"})
	p.do(map[string]any{"session": s.name, "do": "key", "phase": "down", "key": "q", "code": "KeyQ", "text": "q"})
	time.Sleep(300 * time.Millisecond)
	p.do(map[string]any{"session": s.name, "do": "handback"})
	n := regexp.MustCompile(`(?m)^(\d+) `).FindStringSubmatch(s.ok("net", "--find", "websocket"))[1]
	if out := s.ok("net", n); !strings.Contains(out, "< reply") || strings.Contains(out, "typed") {
		t.Fatal(out)
	}
	s.ok("press", "z")
	for end := time.Now().Add(5 * time.Second); !strings.Contains(s.ok("net", n), "> typed z"); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the agent's own messages are not kept after the person's")
		}
	}
}

func TestAPDFIsRead(t *testing.T) {
	s := open(t, "/")
	s.has("is a PDF", "open", site+"/paper.pdf")
	s.has("Forty two handwheels", "text")
	s.ok("wait", "--text", "forty two") // in any case, as --find
	to := filepath.Join(t.TempDir(), "paper.pdf")
	s.ok("save", "page", to)
	if b, _ := os.ReadFile(to); !bytes.Equal(b, paper("Forty two handwheels")) {
		t.Fatalf("%.80q", b)
	}
}

func TestAGridOfRolesIsATable(t *testing.T) {
	s := open(t, "/grid")
	s.has("table, 50 rows", "data")
	out := s.ok("data", "grid:Stock")
	if !strings.Contains(out, "Name\nNut") || !strings.Contains(out, "holds 2 of them") {
		t.Fatal(out)
	}
	s.has("left,right", "data", "table:Split")
}

func TestOpenWaitsForACheckThatEndsItself(t *testing.T) {
	s := open(t, "/")
	if out := s.ok("open", site+"/accepted"); !strings.Contains(out, `"Within"`) || strings.Contains(out, "robots") {
		t.Fatal(out)
	}
}

func TestAnActionSaysItLedToAnError(t *testing.T) {
	s := open(t, "/linkgone")
	s.has("HTTP 404", "click", "link:Lost")
}

// An element of the page that is on its way is meant before one of a frame.
func TestThePagesOwnElementComesBeforeAFrames(t *testing.T) {
	s := open(t, "/lateown")
	s.ok("wait", ".spinner", "--gone") // the page's, which was there; the frame's stays
	s.ok("click", "#go")
	s.has("own", "eval", "document.title")
}

func TestAnElementOfAStuckFrameIsNotGone(t *testing.T) {
	s := open(t, "/stuckframe")
	s.ok("wait", "#x")
	s.fails(api.ExitTimeout, "to go", "wait", "#x", "--gone", "--timeout", "6s")
}

func TestNoKeyStaysDown(t *testing.T) {
	s := open(t, "/keylog")
	for _, c := range []struct{ key, line string }{{"a", "press a --hold 5s"}, {"Shift", "press Shift --hold 5s"}, {"Shift", "click #b --with Shift"}} {
		s.ok("eval", "saw = []; slow = 600; 1")
		s.fails(api.ExitTimeout, "", append(strings.Fields(c.line), "--timeout", "300ms")...)
		s.ok("eval", "slow = 0; 1", "--timeout", "20s")
		for end := time.Now().Add(5 * time.Second); !strings.Contains(s.ok("eval", "saw.join()"), "up "+c.key); time.Sleep(50 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%s left %s down: %s", c.line, c.key, s.ok("eval", "saw.join()"))
			}
		}
	}
}

func TestADragGivenUpOnTheWayIsPutDown(t *testing.T) {
	s := open(t, "/carry")
	s.fails(api.ExitTimeout, "disabled", "drag", "#card", "#near", "#no", "--timeout", "3s")
	s.ok("click", "button:Plain")
	s.has("clicked", "eval", "document.title")
	s.ok("drag", "#card", "#near")
	s.has("dropped", "eval", "document.title")
}

func TestAPasswordAmongOtherFieldsIsKeptOut(t *testing.T) {
	s := open(t, "/secrets")
	s.fails(api.ExitTimeout, "", "fill", "#off", "two", "--timeout", "500ms")
	s.ok("fill", "--changed", "#s", "two", "#pw", "hunter2")
	s.has("fill '#s' two '#pw' '{{password}}'", "script")
	x := s.h(t)
	x.mu.Lock()
	log := fmt.Sprint(x.log)
	x.mu.Unlock()
	if strings.Contains(log, "hunter2") || !strings.Contains(log, "(7 characters)") {
		t.Fatal(log)
	}
}

func TestARegionThatListensIsNotAControl(t *testing.T) {
	s := open(t, "/region")
	out := s.ok("snap")
	if !strings.Contains(out, `heading "Order complete"`) || !strings.Contains(out, `clickable "Card one line" [e`) {
		t.Fatal(out)
	}
}

func TestSavePageKeepsThePageOnScreen(t *testing.T) {
	s := open(t, "/region")
	s.ok("open", site+"/paper.pdf")
	s.has("did not change", "open", site+"/file")
	to := filepath.Join(t.TempDir(), "page")
	s.ok("save", "page", to)
	if b, _ := os.ReadFile(to); !bytes.HasPrefix(b, []byte("%PDF")) {
		t.Fatalf("%.80q", b)
	}
}

func TestAnAcceptedOrderIsNoRobotCheck(t *testing.T) {
	s := open(t, "/")
	began := time.Now()
	if out := s.ok("open", site+"/taken"); strings.Contains(out, "robots") || time.Since(began) > 4*time.Second {
		t.Fatal(time.Since(began), out)
	}
}

func TestAHugeGridIsRefused(t *testing.T) {
	s := open(t, "/biggrid")
	s.fails(api.ExitUsage, "200000 cells", "data", "#g")
}

// What was still arriving when the person took the wheel holds what they were shown.
func TestABodyThatArrivedWhileThePersonDroveIsTheirs(t *testing.T) {
	s := open(t, "/live")
	s.ok("wait", "#log", "--value", "some")
	p := enter(t)
	p.do(map[string]any{"session": s.name, "do": "take"})
	time.Sleep(time.Second)
	p.do(map[string]any{"session": s.name, "do": "handback"})
	n := regexp.MustCompile(`(?m)^(\d+) `).FindStringSubmatch(s.ok("net", "--find", "trickle"))[1]
	if out := s.ok("net", n); !strings.Contains(out, "a person was driving") || strings.Contains(out, "private") {
		t.Fatal(out)
	}
	s.fails(api.ExitHuman, "a person was driving", "save", "net:"+n, filepath.Join(t.TempDir(), "x"))
}

func TestHeadersThatSignInAreKeptBack(t *testing.T) {
	for _, h := range []string{"Cookie", "Authorization", "X-Api-Key", "Ocp-Apim-Subscription-Key", "X-Password", "X-Jwt-Assertion", "X-Amz-Signature"} {
		if out := headers(map[string]string{h: "SECRET"}); strings.Contains(out[0], "SECRET") {
			t.Error(out)
		}
	}
}

// A machine with much to paint draws seldom, and between two frames everything seems to be at rest.
func TestWhatMovesOnASlowPageIsNotTakenForStill(t *testing.T) {
	s := open(t, "/slowframes")
	s.ok("wait", "#log", "--value", "ready", "--timeout", "30s")
	for range 3 {
		s.ok("eval", "document.title = ''; slide.className = ''; slide.offsetWidth; slide.className = 'go'")
		s.has(`"slid"`, "click", "#slide")
	}
}
