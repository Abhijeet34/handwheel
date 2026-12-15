package host

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Abhijeet34/handwheel/internal/api"
	"github.com/Abhijeet34/handwheel/internal/egress"
)

// The browser must offer a key exchange that a recording made today does not give
// away to a later quantum computer, and the session's proxy must not be in its way.
func TestTrafficIsOfferedAQuantumSafeKeyExchange(t *testing.T) {
	offered := make(chan []tls.CurveID, 8)
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.TLS = &tls.Config{GetConfigForClient: func(c *tls.ClientHelloInfo) (*tls.Config, error) {
		select {
		case offered <- c.SupportedCurves:
		default:
		}
		return nil, nil
	}}
	srv.StartTLS()
	defer srv.Close()
	hw("pq", "open", "https://localhost"+srv.URL[strings.LastIndex(srv.URL, ":"):]) // refused: nobody signed its certificate
	defer hw("pq", "end")
	select {
	case got := <-offered:
		if !slices.Contains(got, tls.X25519MLKEM768) {
			t.Fatalf("the browser offered only %v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no handshake arrived")
	}
	for kex, want := range map[string]string{"X25519MLKEM768": ", quantum safe", "X25519": "not quantum safe"} {
		if out := sealed("TLS 1.3", kex); !strings.Contains(out, want) {
			t.Error(out)
		}
	}
}

func TestNetNamesABlock(t *testing.T) {
	s := open(t, "/", "--allow", "localhost")
	s.ok("eval", "fetch('https://example.com/x').catch(() => 1)")
	s.has("blocked (not on this session's list)", "net", "--failed")
}

// ---------------------------------------------------------------- egress

func TestEgressListHoldsForEveryRoute(t *testing.T) {
	var reached atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		w.Header().Set("Access-Control-Allow-Origin", "*")
	}))
	defer other.Close()
	udp, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	var packets atomic.Int32
	go func() {
		b := make([]byte, 2000)
		for {
			if _, _, err := udp.ReadFrom(b); err != nil {
				return
			}
			packets.Add(1)
		}
	}()
	target := other.URL // a 127.0.0.1 address, while the session may reach only localhost
	routes := map[string]string{
		"fetch":   "fetch('%s/f', {mode: 'no-cors'}).then(r => r.type, () => 'refused')",
		"image":   "new Promise(r => { const i = new Image(); i.onload = i.onerror = () => r('done'); i.src = '%s/i' })",
		"beacon":  "navigator.sendBeacon('%s/b', 'x')",
		"socket":  "new Promise(r => { const w = new WebSocket('%s/w'.replace('http', 'ws')); w.onopen = w.onerror = () => r('done') })",
		"events":  "new Promise(r => { const e = new EventSource('%s/e'); e.onopen = e.onerror = () => { e.close(); r('done') } })",
		"frame":   "new Promise(r => { const f = document.createElement('iframe'); f.onload = () => r('done'); f.src = '%s/fr'; document.body.append(f) })",
		"worker":  "new Promise(r => { const w = new Worker(URL.createObjectURL(new Blob([`fetch('%s/wk',{mode:'no-cors'}).finally(()=>postMessage(1))`]))); w.onmessage = () => r('done') })",
		"prefetc": "(() => { const l = document.createElement('link'); l.rel = 'prefetch'; l.href = '%s/p'; document.head.append(l); return new Promise(r => setTimeout(r, 300)) })()",
		"service": "navigator.serviceWorker.register('/sw.js').then(() => navigator.serviceWorker.ready).then(g => new Promise(r => { navigator.serviceWorker.onmessage = e => r(e.data); g.active.postMessage('%s/s') }))",
	}
	// The control: with no list every route arrives, so a zero below means refused.
	_, tp, _ := net.SplitHostPort(strings.TrimPrefix(target, "http://"))
	free := open(t, "/sw", "--local", tp)
	for name, js := range routes {
		n := reached.Load()
		free.ok("eval", fmt.Sprintf(js, target))
		for i := 0; i < 20 && reached.Load() == n; i++ {
			time.Sleep(50 * time.Millisecond)
		}
		if reached.Load() == n {
			t.Errorf("control: %s did not arrive, so the test below proves nothing", name)
		}
	}
	s := sess{t, "listed-" + free.name}
	defer hw(s.name, "end")
	s.ok("open", site+"/sw", "--allow", "localhost")
	reached.Store(0)
	for _, js := range routes {
		s.ok("eval", fmt.Sprintf(js, target))
	}
	s.ok("eval", fmt.Sprintf(`(async () => { const c = new RTCPeerConnection({iceServers: [{urls: 'stun:127.0.0.1:%d'}]}); c.createDataChannel('x'); await c.setLocalDescription(await c.createOffer()); await new Promise(r => setTimeout(r, 1500)) })()`, udp.LocalAddr().(*net.UDPAddr).Port))
	time.Sleep(300 * time.Millisecond)
	if n := reached.Load(); n != 0 {
		t.Errorf("%d requests got past the list", n)
	}
	if n := packets.Load(); n != 0 {
		t.Errorf("WebRTC sent %d packets past the proxy", n)
	}
	s.fails(api.ExitBlocked, "blocked for this session", "open", target)
	s.fails(api.ExitBlocked, "", "open", site+"/away")
	s.fails(api.ExitBlocked, "only a person", "open", site, "--allow", "localhost,evil.example")
}

func TestPrivateAddressesAndOwnPortsAreRefused(t *testing.T) {
	s := open(t, "/")
	for _, u := range []string{"http://169.254.169.254/", "http://10.0.0.1/", "http://[fd00::1]/", "http://0.0.0.0/", "http://2852039166/", "http://[::ffff:10.0.0.1]/"} {
		s.fails(api.ExitBlocked, "blocked", "open", u, "--timeout", "5s")
	}
	s.fails(api.ExitBlocked, "blocked", "open", fmt.Sprintf("http://127.0.0.1:%d/", theHost().port))
	s.fails(api.ExitBlocked, "blocked", "open", "http://localhost:9222/json")
}

// A refused https address fails inside the browser with no status and no address, so
// the host named must be the one the redirect led to, not the one that was opened.
func TestARedirectToABlockedHostIsABlock(t *testing.T) {
	srv := httptest.NewServer(http.RedirectHandler("https://blocked.example/in", http.StatusFound))
	defer srv.Close()
	s := open(t, "/", "--allow", "localhost")
	s.fails(api.ExitBlocked, `"blocked.example:443" is blocked`, "open", "http://localhost"+srv.URL[strings.LastIndex(srv.URL, ":"):])
}

func TestAPageReachesOnlyNamedPortsOfThisMachine(t *testing.T) {
	var reached atomic.Int32
	dev := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Add(1) }))
	defer dev.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(dev.URL, "http://"))
	s := open(t, "/")
	js := fmt.Sprintf("fetch('http://localhost:%s/', {mode: 'no-cors'}).then(() => 1, () => 0)", port)
	s.has("nobody named", "eval", js)
	if reached.Load() != 0 {
		t.Fatal("a page reached a port its agent never named")
	}
	s.ok("open", site+"/", "--local", port)
	s.ok("eval", js)
	if reached.Load() == 0 {
		t.Fatal("--local did not open the port")
	}
	s.fails(api.ExitUsage, "--local takes", "open", site, "--local", "http")
}

func TestTheListOutlivesTheSessionAndNeverWidens(t *testing.T) {
	s := open(t, "/", "--allow", "localhost")
	s.fails(api.ExitBlocked, "only a person", "open", site, "--allow", "*.localhost")
	s.ok("end")
	s.fails(api.ExitBlocked, "", "open", siteURL+"/")
	s.fails(api.ExitBlocked, "only a person", "open", siteURL, "--allow", "127.0.0.1")
	p := &egress.Policy{}
	if err := p.Restrict([]string{"*.example.com"}); err != nil {
		t.Fatal(err)
	}
	if err := p.Restrict([]string{"a.example.com"}); err != nil {
		t.Fatalf("narrowing was refused: %v", err)
	}
}

func TestAllowingANameDoesNotAllowItsPrivateAddress(t *testing.T) {
	p := egress.NewPolicy([]string{"x.test"})
	p.Permit("10.0.0.7:443", false) // allowed for being off the list, not for being private
	if _, err := p.Check(context.Background(), "10.0.0.7", 443); err != egress.ErrPrivate {
		t.Fatalf("got %v", err)
	}
	p.Permit("10.0.0.7:443", true)
	if _, err := p.Check(context.Background(), "10.0.0.7", 443); err != nil {
		t.Fatal(err)
	}
	if _, err := (&egress.Policy{}).Check(context.Background(), "fe80::5%lo0", 443); err != egress.ErrPrivate {
		t.Fatalf("an address with a zone: %v", err)
	}
	p.Permit("0.0.0.0:9222", true) // another name for this machine, whose debugging ports nobody opens
	if _, err := p.Check(context.Background(), "0.0.0.0", 9222); err == nil {
		t.Fatal("0.0.0.0 reaches a debugging port")
	}
}

func TestAnUnlimitedSessionSaysSoOnce(t *testing.T) {
	const said = "may reach any public host"
	name := "unlimited"
	defer hw(name, "end")
	if r := hw(name, "open", site+"/"); !strings.Contains(r.out, said) {
		t.Fatalf("not told: %+v", r)
	}
	if r := hw(name, "open", site+"/second"); strings.Contains(r.out, said) {
		t.Fatalf("told again: %+v", r)
	}
	if r := hw(name+"-not", "open", site+"/", "--allow", "localhost"); r.code != 0 || strings.Contains(r.out, said) {
		t.Fatalf("a limited session: %+v", r)
	}
	hw(name+"-not", "end")
}

func TestAFailedOpenLimitsNothing(t *testing.T) {
	s := open(t, "/")
	s.fails(api.ExitUsage, "nothing was limited", "open", site, "--allow", "locallhost")
	s.fails(api.ExitUsage, "port numbers", "open", site, "--allow", "localhost", "--local", "x")
	if _, open := s.h(t).pol.Patterns(); !open {
		t.Fatal("the session was limited by a command that failed")
	}
}

func TestAKeptLimitNeverWidensTheHosts(t *testing.T) {
	h := &host{sessions: map[string]*session{}, allow: []string{"example.com", "c.org"}, lists: map[string]limit{
		"wide": {[]string{"*.com"}, time.Now().Add(time.Hour)}, "part": {[]string{"example.com", "b.com"}, time.Now().Add(time.Hour)}, "same": {[]string{"example.com"}, time.Now().Add(time.Hour)}}}
	for n := range h.lists {
		s, err := h.session(n, true)
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := s.pol.Patterns(); !slices.Equal(got, []string{"example.com"}) {
			t.Errorf("%s may reach %v", n, got)
		}
	}
}

func TestThisMachinesOwnCertificate(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(pages))
	defer srv.Close()
	s := open(t, "/second")
	s.has("Home", "open", strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)+"/")
}

func TestABadCertificateIsAFailure(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(pages))
	defer srv.Close()
	s := open(t, "/")
	noneOwn.Store(true)
	defer noneOwn.Store(false)
	port := srv.URL[strings.LastIndex(srv.URL, ":")+1:]
	s.fails(api.ExitHost, "its certificate is not valid", "open", "https://localhost:"+port+"/", "--local", port)
}

func TestLimitsOutliveTheHost(t *testing.T) {
	s := open(t, "/", "--allow", "localhost")
	lists, err := readLimits(os.Getenv("HANDWHEEL_HOME"))
	if err != nil {
		t.Fatal(err)
	}
	kept := lists[s.name]
	if !slices.Equal(kept.Hosts, []string{"localhost"}) || time.Until(kept.Until) < 23*time.Hour {
		t.Fatalf("%+v", kept)
	}
}

// Starting with no lists would free every session from its own.
func TestUnreadableLimitsStopTheHost(t *testing.T) {
	dir := t.TempDir()
	if m, err := readLimits(dir); err != nil || len(m) != 0 {
		t.Fatalf("no file yet: %v, %v", m, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "limits.json"), []byte(`{"a":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readLimits(dir); err == nil || !strings.Contains(err.Error(), "delete "+dir) {
		t.Fatalf("a damaged file was passed over: %v", err)
	}
}

func TestANewLimitEndsOldConnections(t *testing.T) {
	s := open(t, "/")
	x := s.h(t)
	x.mu.Lock()
	eg := x.eg
	x.mu.Unlock()
	c, err := net.Dial("tcp", strings.TrimPrefix(eg.URL(), "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	at := strings.TrimPrefix(site, "http://")
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", at, at)
	buf := make([]byte, 200)
	if n, _ := c.Read(buf); !strings.Contains(string(buf[:n]), "200") {
		t.Fatalf("%q", buf[:n])
	}
	s.ok("open", site+"/", "--allow", "localhost")
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := c.Read(buf); err != io.EOF {
		t.Fatal("the connection lives on:", err)
	}
}
