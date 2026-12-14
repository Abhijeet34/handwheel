package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

//go:embed all:ui
var uiFiles embed.FS

const (
	sessionIdle = 30 * time.Minute // an agent that died mid-task leaves its session
	browserIdle = time.Minute
	hostIdle    = 15 * time.Minute
	maxSessions = 32
)

// host owns the browsers and every session. Agents reach it over loopback with
// the token in its state directory; the console has its own key, which no agent
// command returns.
type host struct {
	token, cookie string
	// path hides the console. A cookie is sent to every port of 127.0.0.1, so one
	// for "/" would reach an agent's dev server as soon as the person opened it.
	path        string
	port        int
	allow       []string // applied to every session
	showConsole func(url string) error

	stop chan os.Signal

	mu       sync.Mutex
	sessions map[string]*session
	order    []string
	lists    map[string]limit // each name's --allow, which ending a session does not lift
	pubMu    sync.Mutex       // keeps states in the order they were true
	bmu      sync.Mutex
	browsers map[bool]*browser
	unused   map[bool]time.Time
	subs     map[chan []byte]bool
	held     atomic.Int64         // bytes of uploads in memory
	big      chan struct{}        // held while a large request is read
	keys     map[string]time.Time // one-time console keys; zero once used
	leave    context.CancelFunc   // ends every open console
	console  context.Context
	last     time.Time
	asked    time.Time // when an agent's request last opened a console
}

// lastHost is the host this process runs, for the tests beside it.
var lastHost atomic.Pointer[host]

func secret() string {
	b := make([]byte, 32)
	rand.Read(b) //nolint:errcheck // crypto/rand.Read never fails since Go 1.24
	return base64.RawURLEncoding.EncodeToString(b)
}

func (h *host) logf(f string, a ...any) { log.Printf(f, a...) }

func stateDir() string {
	if d := os.Getenv("HANDWHEEL_HOME"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".handwheel")
}

// runDir holds what lives no longer than the host: browser profiles, downloads
// and uploads.
func runDir() string { return filepath.Join(stateDir(), "run") }

// confined reports whether this process may not do what a browser must: every
// Chromium binds a local socket as it starts. Found out before the port is taken,
// because a host that cannot start a browser would only keep out one that can.
func confined() bool {
	dir, err := os.MkdirTemp("", "hw")
	if err != nil {
		return true
	}
	defer os.RemoveAll(dir)
	ln, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		return errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES)
	}
	ln.Close()
	return false
}

func runHost(inherited bool, allow string) error {
	dir := stateDir()
	if confined() {
		return failf(exitHost, "%s", needsInstall)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("cannot use %s: %w", dir, err)
	}
	h := &host{token: secret(), cookie: secret(), path: "/" + secret() + "/", lists: readLimits(dir), big: make(chan struct{}, 1), sessions: map[string]*session{}, browsers: map[bool]*browser{},
		unused: map[bool]time.Time{}, subs: map[chan []byte]bool{}, keys: map[string]time.Time{}, last: time.Now(), showConsole: openURL}
	if allow != "" {
		p := &policy{}
		if err := p.restrict(strings.Split(allow, ",")); err != nil {
			return err
		}
		h.allow = p.allow
	}
	// Held for the host's life. The port alone would let a second host, on another
	// port, clear the first one's files.
	lock, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("cannot write in %s: %w", dir, err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("another host is using %s", dir)
	}
	h.console, h.leave = context.WithCancel(context.Background())
	lastHost.Store(h)
	var ln net.Listener
	if inherited { // launchd passes the listening socket as standard input
		ln, err = net.FileListener(os.Stdin)
	} else {
		ln, err = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port()))
	}
	if err != nil {
		return err
	}
	h.port = ln.Addr().(*net.TCPAddr).Port
	// The lock means no other host is using this, so it was left by one that was killed.
	if err := os.RemoveAll(runDir()); err != nil {
		return err
	}
	if err := os.MkdirAll(runDir(), 0o700); err != nil {
		return err
	}
	ownPorts.Store(h.port, true)
	// Written aside and renamed: a client must never read half a token.
	tmp := filepath.Join(dir, fmt.Sprintf(".token.%d", os.Getpid()))
	if err := os.WriteFile(tmp, []byte(h.token), 0o600); err != nil {
		return fmt.Errorf("cannot write in %s: %w", dir, err)
	}
	if err := os.Rename(tmp, filepath.Join(dir, "token")); err != nil {
		return err
	}
	srv := &http.Server{Handler: h.guard(h.routes()), ReadHeaderTimeout: 10 * time.Second}
	h.stop = make(chan os.Signal, 2)
	signal.Notify(h.stop, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		tick := time.NewTicker(5 * time.Second)
		for {
			select {
			case <-h.stop:
			case <-tick.C:
				if !h.sweep() {
					continue
				}
			}
			h.shutdown()
			srv.Close()
			return
		}
	}()
	h.logf("handwheel host on 127.0.0.1:%d", h.port)
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// sweep ends what nobody uses and reports whether the host itself may go.
func (h *host) sweep() bool {
	now := time.Now()
	h.mu.Lock()
	watched := len(h.subs) > 0
	var idle []*session
	for _, s := range h.sessions {
		s.mu.Lock()
		// A person who took the wheel and closed the console is not coming back to it.
		if (!s.human || !watched) && !s.busy && now.Sub(s.last) > sessionIdle {
			idle = append(idle, s)
		}
		s.mu.Unlock()
	}
	left, last := len(h.sessions)-len(idle), h.last
	h.mu.Unlock()
	for _, s := range idle {
		h.end(s, "after 30 idle minutes")
	}
	h.bmu.Lock()
	for headed, b := range h.browsers {
		b.mu.Lock()
		used := len(b.byCtx) > 0
		b.mu.Unlock()
		if used || !b.alive() {
			h.unused[headed] = now
		}
		if !b.alive() {
			delete(h.browsers, headed)
		} else if now.Sub(h.unused[headed]) > browserIdle {
			b.kill()
			delete(h.browsers, headed)
		}
	}
	n := len(h.browsers)
	h.bmu.Unlock()
	// A console left open does not keep the host: it is told, and closes itself.
	return left == 0 && n == 0 && now.Sub(last) > hostIdle
}

func (h *host) shutdown() {
	h.publish("bye", struct{}{}) // a console cannot follow: the next host has another address
	time.Sleep(50 * time.Millisecond)
	h.mu.Lock()
	all := make([]*session, 0, len(h.sessions))
	for _, s := range h.sessions {
		all = append(all, s)
	}
	h.mu.Unlock()
	for _, s := range all {
		h.end(s, "the host stopped")
	}
	h.bmu.Lock()
	defer h.bmu.Unlock()
	for _, b := range h.browsers {
		b.kill()
		select {
		case <-b.done:
		case <-time.After(6 * time.Second):
		}
		os.RemoveAll(b.dir) //nolint:errcheck // also removed when the process is reaped
	}
}

func (h *host) browser(ctx context.Context, headed bool) (*browser, error) {
	h.bmu.Lock()
	defer h.bmu.Unlock()
	h.unused[headed] = time.Now()
	if b := h.browsers[headed]; b != nil && b.alive() {
		return b, nil
	}
	b, err := startBrowser(ctx, headed)
	if err != nil {
		return nil, err
	}
	h.browsers[headed] = b
	h.logf("started %s (headed %v)", b.version, headed)
	return b, nil
}

var sessionName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,80}$`)

func (h *host) session(name string, create bool) (*session, error) {
	if !sessionName.MatchString(name) {
		return nil, failf(exitUsage, "a session name is 1 to 80 letters, digits, dots, dashes or underscores; got %q", clip(name, 80))
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.last = time.Now()
	if s := h.sessions[name]; s != nil {
		return s, nil
	}
	if !create {
		return nil, failf(exitHost, "no page is open; run `handwheel open <url>`")
	}
	if len(h.sessions) >= maxSessions {
		return nil, failf(exitHost, "%d sessions are open, the most this host keeps; `handwheel end` closes yours", maxSessions)
	}
	// Log numbers start at the clock, so a session reopened under its old name still
	// counts up, and a console keeps its place.
	allow := append([]string{}, h.allow...)
	pol := &policy{allow: allow}
	if l, ok := h.lists[name]; ok && time.Now().Before(l.Until) {
		both := l.Hosts
		if len(allow) > 0 { // this host has a limit of its own, perhaps newer: only what both allow
			both = nil
			for _, x := range append(append([]string{}, allow...), l.Hosts...) {
				if within(allow, x) && within(l.Hosts, x) && !slices.Contains(both, x) {
					both = append(both, x)
				}
			}
			if len(both) == 0 {
				return nil, failf(exitBlocked, "this session is limited to %s, and the host to %s: no site is in both; another --session is free of the first", strings.Join(l.Hosts, ", "), strings.Join(allow, ", "))
			}
		}
		pol.allow = both
	}
	s := &session{h: h, id: name, name: name, nLog: int(time.Now().UnixMilli()), pol: pol, op: make(chan struct{}, 1), last: time.Now(), seen: map[string]string{}, dead: map[string]string{}, watch: map[chan []byte]bool{}}
	h.sessions[name] = s
	h.order = append(h.order, name)
	return s, nil
}

// limit is a session's list, kept after it ends and after the host does: otherwise
// an agent would shed it by ending either one.
type limit struct {
	Hosts []string
	Until time.Time
}

const limitKept = 24 * time.Hour

func readLimits(dir string) map[string]limit {
	m := map[string]limit{}
	raw, err := os.ReadFile(filepath.Join(dir, "limits.json"))
	if err == nil {
		err = json.Unmarshal(raw, &m)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("the kept limits could not be read: %v", err)
	}
	for n, l := range m {
		if time.Now().After(l.Until) {
			delete(m, n)
		}
	}
	return m
}

func (h *host) remember(s *session) {
	s.pol.mu.Lock()
	hosts := append([]string{}, s.pol.allow...)
	s.pol.mu.Unlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(hosts) == 0 || slices.Equal(hosts, h.allow) {
		return
	}
	h.lists[s.id] = limit{hosts, time.Now().Add(limitKept)}
	for n, l := range h.lists {
		if len(h.lists) > 10000 && n != s.id || time.Now().After(l.Until) {
			delete(h.lists, n)
		}
	}
	raw, err := json.Marshal(h.lists)
	tmp := filepath.Join(stateDir(), ".limits.json")
	if err == nil {
		err = os.WriteFile(tmp, raw, 0o600)
	}
	if err == nil {
		err = os.Rename(tmp, filepath.Join(stateDir(), "limits.json"))
	}
	if err != nil {
		h.logf("the limits could not be kept: %v", err)
	}
}

func (h *host) end(s *session, why string) {
	h.mu.Lock()
	if h.sessions[s.id] == s {
		delete(h.sessions, s.id)
		for i, n := range h.order {
			if n == s.id {
				h.order = append(h.order[:i:i], h.order[i+1:]...)
				break
			}
		}
	}
	h.mu.Unlock()
	h.remember(s)
	s.record("note", "Session ended "+why, "", true, 0)
	s.close()
	h.publishState()
}

// guard refuses what is not a local client: a web page that rebinds its name to
// this address still sends its own Host.
func (h *host) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, _, err := net.SplitHostPort(r.Host)
		if err != nil || (name != "127.0.0.1" && name != "localhost") {
			http.Error(w, "handwheel: not for this host name", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func same(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

func (h *host) agent(f http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !same(r.Header.Get("Authorization"), "Bearer "+h.token) {
			http.Error(w, "handwheel: wrong token", http.StatusUnauthorized)
			return
		}
		f(w, r)
	}
}

// revoke signs out every console. A one-time link that arrives twice was read by
// somebody on its way to the browser, and which of the two was the person is unknown.
func (h *host) revoke() {
	h.mu.Lock()
	h.cookie = secret()
	h.leave()
	h.console, h.leave = context.WithCancel(context.Background())
	h.mu.Unlock()
	h.logf("a console link was used twice; every console was signed out")
}

func (h *host) person(f http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		cookie, console := h.cookie, h.console
		h.mu.Unlock()
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		defer context.AfterFunc(console, cancel)()
		r = r.WithContext(ctx)
		c, err := r.Cookie("handwheel")
		if err != nil || !same(c.Value, cookie) {
			http.Error(w, "Open this console with `handwheel console`.", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodPost && r.Header.Get("X-Handwheel") != "1" {
			http.Error(w, "handwheel: missing header", http.StatusForbidden)
			return
		}
		f(w, r)
	}
}

// openConsole shows the person the console. The host opens it and the key never
// reaches the caller, so an agent cannot drive as the person by asking for it.
func (h *host) openConsole() error {
	key := secret()
	h.mu.Lock()
	for k, until := range h.keys {
		if !until.IsZero() && time.Now().After(until) {
			delete(h.keys, k)
		}
	}
	h.keys[key] = time.Now().Add(time.Minute)
	h.mu.Unlock()
	err := h.showConsole(fmt.Sprintf("http://127.0.0.1:%d/enter?key=%s", h.port, key))
	if err == nil {
		return nil
	}
	h.mu.Lock()
	delete(h.keys, key)
	h.mu.Unlock()
	// The opener's own words may hold the key, so they are not passed on.
	h.logf("%s", strings.ReplaceAll(err.Error(), key, "<key>"))
	return errors.New("the console could not be opened in a browser on this machine")
}

// summon opens the console for an agent's request, unless one is open to show it or
// is on its way: several agents may ask at once, and one console shows them all.
func (h *host) summon() error {
	h.mu.Lock()
	seen := len(h.subs) > 0 || time.Since(h.asked) < 10*time.Second
	if !seen {
		h.asked = time.Now()
	}
	h.mu.Unlock()
	if seen {
		return nil
	}
	err := h.openConsole()
	if err != nil {
		h.mu.Lock()
		h.asked = time.Time{}
		h.mu.Unlock()
	}
	return err
}

func (h *host) routes() *http.ServeMux {
	m := http.NewServeMux()
	m.HandleFunc("POST /v1/run", h.agent(h.serveRun))
	m.HandleFunc("GET /v1/status", h.agent(h.serveStatus))
	m.HandleFunc("POST /v1/console", h.agent(func(w http.ResponseWriter, r *http.Request) {
		if err := h.openConsole(); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	}))
	m.HandleFunc("POST /v1/stop", h.agent(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		others, human := 0, false
		for n, s := range h.sessions {
			s.mu.Lock()
			human = human || s.human
			s.mu.Unlock()
			if n != r.URL.Query().Get("session") {
				others++
			}
		}
		h.mu.Unlock()
		if human {
			http.Error(w, "a person is driving a session; they can hand it back or end it in the console", http.StatusConflict)
			return
		}
		if others > 0 && r.URL.Query().Get("force") == "" {
			http.Error(w, fmt.Sprintf("%d other sessions are open and would end; `handwheel stop --force` ends them", others), http.StatusConflict)
			return
		}
		fmt.Fprint(w, os.Getpid())
		h.stop <- syscall.SIGTERM
	}))
	m.HandleFunc("GET /enter", func(w http.ResponseWriter, r *http.Request) {
		key := r.URL.Query().Get("key")
		h.mu.Lock()
		until, ok := h.keys[key]
		if ok {
			h.keys[key] = time.Time{}
		}
		cookie := h.cookie
		h.mu.Unlock()
		if ok && until.IsZero() {
			h.revoke()
			http.Error(w, "This link was used twice, so every console was signed out: something may have read it on its way here. Run `handwheel console` again.", http.StatusUnauthorized)
			return
		}
		if !ok || time.Now().After(until) {
			http.Error(w, "This link was already used or is too old. Run `handwheel console` again.", http.StatusUnauthorized)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "handwheel", Value: cookie, Path: h.path, HttpOnly: true, SameSite: http.SameSiteStrictMode})
		http.Redirect(w, r, h.path, http.StatusSeeOther)
	})
	m.HandleFunc("GET "+h.path+"ui/events", h.person(h.serveEvents))
	m.HandleFunc("GET "+h.path+"ui/frames", h.person(h.serveFrames))
	m.HandleFunc("POST "+h.path+"ui/do", h.person(h.serveDo))
	mime.AddExtensionType(".woff2", "font/woff2") //nolint:errcheck // a constant, valid type
	static, err := fs.Sub(uiFiles, "ui")
	if err != nil {
		panic(err) // the embed pattern above guarantees it
	}
	m.HandleFunc("GET "+h.path, h.person(http.StripPrefix(h.path, http.FileServerFS(static)).ServeHTTP))
	return m
}

func answer(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v) //nolint:errcheck // a client that left needs no answer
}

func (h *host) serveRun(w http.ResponseWriter, r *http.Request) {
	var c call
	large := r.ContentLength < 0 || r.ContentLength > 1<<20
	if large {
		// Uploads one at a time, and not for ever: each may fill 300 MB of memory.
		select {
		case h.big <- struct{}{}:
		case <-r.Context().Done():
			return
		}
		http.NewResponseController(w).SetReadDeadline(time.Now().Add(30 * time.Second)) //nolint:errcheck // the size limit still holds
	}
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 300<<20)).Decode(&c)
	if large {
		<-h.big
		http.NewResponseController(w).SetReadDeadline(time.Time{}) //nolint:errcheck // same
	}
	if err != nil || len(c.Args) == 0 {
		answer(w, reply{Code: exitUsage, Text: "that request could not be read; uploads are limited to 200 MB"})
		return
	}
	s, err := h.session(c.Session, c.Args[0] == "open")
	if err == nil && c.Args[0] == "end" {
		s.mu.Lock()
		human := s.human
		s.mu.Unlock()
		if human {
			answer(w, reply{Code: exitHuman, Text: "a person is driving; they can end it, or hand it back"})
			return
		}
		h.end(s, "by its agent")
		answer(w, reply{Text: "ended"})
		return
	}
	if err != nil {
		f := err.(*fail)
		if c.Args[0] == "end" {
			f = &fail{code: 0, msg: "there was no session to end"}
		}
		answer(w, reply{Code: f.code, Text: f.msg})
		return
	}
	if len(c.Files) > 0 {
		// What waits for its turn stays in memory, so one at a time for each session too.
		size := int64(0)
		for _, u := range c.Files {
			size += int64(len(u.Data))
		}
		if !s.uploading.CompareAndSwap(false, true) {
			answer(w, reply{Code: exitUsage, Text: "another upload of this session is still waiting"})
			return
		}
		defer s.uploading.Store(false)
		defer h.held.Add(-size)
		if h.held.Add(size) > 1<<30 {
			answer(w, reply{Code: exitHost, Text: "other sessions are uploading too much; try again shortly"})
			return
		}
	}
	res := s.do(r.Context(), &c)
	s.mu.Lock()
	unused := len(s.log) <= 1 && len(s.tabs) == 0 && s.b == nil && !s.busy // another command may be opening it
	s.mu.Unlock()
	if unused && res.Code != 0 { // a first `open` that failed leaves nothing behind
		h.end(s, "before it began")
	}
	answer(w, res)
}

type tabState struct {
	ID      string `json:"id"`
	URL     string `json:"url"`
	Title   string `json:"title"`
	Active  bool   `json:"active"`
	Crashed bool   `json:"crashed"`
}

type sessionState struct {
	ID     string     `json:"id"`
	Name   string     `json:"name"`
	Holder string     `json:"holder"`
	Ask    string     `json:"ask"`
	Mode   string     `json:"mode"`
	Busy   bool       `json:"busy"`
	Allow  []string   `json:"allow"`
	Open   bool       `json:"open"`
	Tabs   []tabState `json:"tabs"`
	Last   int64      `json:"last"`
	Dialog *dialog    `json:"dialog,omitempty"`
}

func (h *host) state() []sessionState {
	h.mu.Lock()
	list := make([]*session, 0, len(h.order))
	for _, n := range h.order {
		list = append(list, h.sessions[n])
	}
	h.mu.Unlock()
	out := []sessionState{}
	for _, s := range list {
		s.mu.Lock()
		x := sessionState{ID: s.id, Name: s.name, Holder: "agent", Ask: s.ask, Mode: "headless", Busy: s.busy, Tabs: []tabState{}, Last: s.last.UnixMilli()}
		if s.human {
			x.Holder = "human"
		}
		if s.headed {
			x.Mode = "headed"
		}
		for _, t := range s.tabs {
			t.mu.Lock()
			if t.dialog != nil && (x.Dialog == nil || t == s.active) {
				x.Dialog = t.dialog
			}
			x.Tabs = append(x.Tabs, tabState{t.id, clip(t.url, 2000), clip(t.title, 300), t == s.active, t.crashed})
			t.mu.Unlock()
		}
		s.mu.Unlock()
		x.Allow, x.Open = s.pol.patterns()
		out = append(out, x)
	}
	return out
}

// serveStatus tells an agent about its own session alone; the others are a count.
func (h *host) serveStatus(w http.ResponseWriter, r *http.Request) {
	mine, others := []sessionState{}, 0
	for _, x := range h.state() {
		if x.Name == r.URL.Query().Get("session") {
			if x.Holder == "human" {
				x.Dialog, x.Tabs, x.Last = nil, []tabState{}, 0 // where the person is, and when they press a key, is theirs
			}
			mine = append(mine, x)
		} else {
			others++
		}
	}
	h.bmu.Lock()
	v := []string{}
	for _, b := range h.browsers {
		v = append(v, b.version)
	}
	h.bmu.Unlock()
	answer(w, map[string]any{"sessions": mine, "others": others, "browsers": v, "pid": os.Getpid()})
}

func (h *host) publishState() {
	h.mu.Lock()
	none := len(h.subs) == 0
	h.mu.Unlock()
	if !none {
		h.pubMu.Lock()
		defer h.pubMu.Unlock()
		h.publish("state", map[string]any{"sessions": h.state(), "kept": kept()})
	}
}

func sse(kind string, v any) []byte {
	raw, _ := json.Marshal(v)
	return fmt.Appendf(nil, "event: %s\ndata: %s\n\n", kind, raw)
}

func (h *host) publish(kind string, v any) {
	msg := sse(kind, v)
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- msg:
		default: // too far behind: end it, and the console reconnects to a fresh state
			close(ch)
			delete(h.subs, ch)
		}
	}
}

func (h *host) serveEvents(w http.ResponseWriter, r *http.Request) {
	ch := make(chan []byte, 256)
	h.mu.Lock()
	h.subs[ch] = true
	h.mu.Unlock()
	first := [][]byte{sse("state", map[string]any{"sessions": h.state(), "kept": kept()})}
	h.mu.Lock()
	var lines []logLine
	for _, s := range h.sessions {
		s.mu.Lock()
		lines = append(lines, s.log...)
		s.mu.Unlock()
	}
	h.mu.Unlock()
	sort.SliceStable(lines, func(i, j int) bool { return lines[i].T < lines[j].T })
	for _, l := range lines {
		first = append(first, sse("log", l))
	}
	stream(w, r, first, ch)
	h.mu.Lock()
	if h.subs[ch] {
		delete(h.subs, ch)
	}
	h.last = time.Now()
	h.mu.Unlock()
}

func stream(w http.ResponseWriter, r *http.Request, first [][]byte, ch chan []byte) {
	w.Header().Set("Content-Type", "text/event-stream")
	rc := http.NewResponseController(w)
	for _, m := range first {
		w.Write(m) //nolint:errcheck // the flush below reports a client that left
	}
	beat := time.NewTicker(15 * time.Second)
	defer beat.Stop()
	for {
		if rc.Flush() != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-beat.C:
			w.Write([]byte(": still here\n\n")) //nolint:errcheck // same
		case m, ok := <-ch:
			if !ok {
				return
			}
			w.Write(m) //nolint:errcheck // same
		}
	}
}

// serveFrames streams the active tab while somebody looks, and only then.
func (h *host) serveFrames(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	s := h.sessions[r.URL.Query().Get("session")]
	h.mu.Unlock()
	if s == nil {
		http.Error(w, "no such session", http.StatusNotFound)
		return
	}
	ch := make(chan []byte, 1)
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
	s.watch[ch] = true
	s.mu.Unlock()
	done := make(chan struct{})
	go s.cast(done)
	stream(w, r, nil, ch)
	close(done)
	s.mu.Lock()
	delete(s.watch, ch)
	s.mu.Unlock()
}

// cast keeps the screencast on whichever tab is active until done.
func (s *session) cast(done chan struct{}) {
	var on *tab
	stop := func() {
		s.mu.Lock()
		last := len(s.watch) == 0
		s.mu.Unlock()
		if on != nil && last {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			on.call(ctx, "Page.stopScreencast", nil, nil) //nolint:errcheck // the tab may be gone, which also stops it
		}
	}
	for {
		s.mu.Lock()
		t := s.active
		s.mu.Unlock()
		if t != on {
			if on != nil {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				on.call(ctx, "Page.stopScreencast", nil, nil) //nolint:errcheck // same
				cancel()
			}
			if on = t; t != nil {
				s.page() //nolint:errcheck // for its effect: the tab must be in view to be drawn
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				if err := t.call(ctx, "Page.startScreencast", map[string]any{"format": "jpeg", "quality": 70, "maxWidth": 1600, "maxHeight": 1600}, nil); err != nil {
					on = nil
				}
				cancel()
			}
		}
		select {
		case <-done:
			time.Sleep(50 * time.Millisecond) // a reload of the console rejoins before the cast stops
			stop()
			return
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func (s *session) frame(t *tab, raw json.RawMessage) {
	var p struct {
		Data      string
		SessionID int
		Metadata  struct{ DeviceWidth, DeviceHeight float64 }
	}
	if json.Unmarshal(raw, &p) != nil {
		return
	}
	s.mu.Lock()
	if s.active == t {
		msg := sse("frame", map[string]any{"jpg": p.Data, "w": p.Metadata.DeviceWidth, "h": p.Metadata.DeviceHeight})
		for ch := range s.watch {
			select {
			case <-ch: // a slow viewer misses the older picture, never the last one
			default:
			}
			ch <- msg // there is room: nobody else sends, and s.mu is held
		}
	}
	s.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		t.call(ctx, "Page.screencastFrameAck", map[string]any{"sessionId": p.SessionID}, nil) //nolint:errcheck // the cast may have stopped
	}()
}

type order struct {
	Yes                                                        bool
	Session, Do, Host, Tab, Phase, Button, Key, Code, Text, To string
	X, Y, DX, DY                                               float64
	Clicks, Mods, KeyCode                                      int
}

func (h *host) serveDo(w http.ResponseWriter, r *http.Request) {
	var o order
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&o); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	h.mu.Lock()
	s := h.sessions[o.Session]
	h.mu.Unlock()
	err := errors.New("that session has ended")
	if s != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		err = h.obey(ctx, s, o)
	}
	if err != nil {
		answer(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	answer(w, map[string]any{"ok": true})
}

func (h *host) obey(ctx context.Context, s *session, o order) error {
	switch o.Do {
	case "take":
		s.take()
		return nil
	case "handback":
		s.handback()
		return nil
	case "end":
		h.end(s, "by you")
		return nil
	case "keep":
		return s.keep(ctx, o.Host)
	case "forget":
		if err := forget(o.Host); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		s.record("human", "You forgot the sign-in for "+o.Host, "", true, 0)
		h.publishState()
		return nil
	case "allow":
		if _, _, err := net.SplitHostPort(o.Host); err != nil {
			return errors.New("that is not a host and port")
		}
		s.mu.Lock()
		why := s.seen[o.Host]
		delete(s.seen, o.Host)
		s.mu.Unlock()
		s.pol.permit(o.Host, why == errPrivate.Error() || why == errSelf.Error())
		s.record("human", "You allowed "+o.Host+"; reload the page to use it", o.Host, true, 0)
		s.changed()
		return nil
	case "dialog":
		s.mu.Lock()
		var d *dialog
		human := s.human
		for _, t := range s.tabs {
			t.mu.Lock()
			if t.id == o.Tab {
				d = t.dialog
			}
			t.mu.Unlock()
		}
		s.mu.Unlock()
		if d == nil || !human {
			return errors.New("the page is no longer asking")
		}
		d.answer(o.Yes, o.Text)
		return nil
	case "tab":
		s.mu.Lock()
		for _, t := range s.tabs {
			if t.id == o.Tab {
				s.active = t
			}
		}
		s.mu.Unlock()
		s.changed()
		return nil
	}
	s.mu.Lock()
	s.last = time.Now()
	human, clean := s.human, s.clean
	s.mu.Unlock()
	if !human {
		return errors.New("take the wheel first")
	}
	select { // nothing is typed into a page that is still being loaded afresh
	case <-clean:
	case <-ctx.Done():
		return errors.New("the page is still being made ready; try again")
	}
	s.mu.Lock()
	t, fit := s.active, s.human && !s.ended && s.clean == clean && s.fit == clean
	s.mu.Unlock()
	if !fit { // handed back, or given up, while this waited
		return errors.New("take the wheel first")
	}
	if t == nil {
		return errors.New("no page is open")
	}
	switch o.Do {
	case "mouse":
		kind := map[string]string{"down": "mousePressed", "up": "mouseReleased", "move": "mouseMoved"}[o.Phase]
		return t.mouse(ctx, t.sid, kind, point{o.X, o.Y}, o.Button, o.Clicks, o.Mods)
	case "wheel":
		return t.wheel(ctx, point{o.X, o.Y}, o.DX, o.DY, o.Mods)
	case "text":
		return t.b.call(ctx, t.focused(ctx), "Input.insertText", map[string]any{"text": o.Text}, nil)
	case "key":
		ev := map[string]any{"type": "keyUp", "key": o.Key, "code": o.Code, "windowsVirtualKeyCode": o.KeyCode, "modifiers": o.Mods}
		if o.Phase == "down" {
			ev["type"] = "rawKeyDown"
			if o.Key == "Enter" {
				o.Text = "\r"
			}
			if o.Text != "" && o.Mods&^9 == 0 {
				ev["type"], ev["text"] = "keyDown", o.Text
			}
			if c, ok := personEdits[strings.ToLower(o.Key)]; ok && o.Mods&(2|4) != 0 {
				ev["commands"] = []string{c}
			}
		}
		return t.b.call(ctx, t.focused(ctx), "Input.dispatchKeyEvent", ev, nil)
	case "nav":
		switch o.To {
		case "back":
			return t.history(ctx, -1)
		case "forward":
			return t.history(ctx, 1)
		case "reload":
			return t.call(ctx, "Page.reload", nil, nil)
		}
		to, err := address(o.To)
		if err != nil {
			return err
		}
		return t.call(ctx, "Page.navigate", map[string]any{"url": to}, nil)
	}
	return errors.New("unknown request")
}

// openURL shows the person the console. The address holds a key, and any process
// of this user may list another's arguments, so on macOS it goes by standard input.
func openURL(u string) error {
	cmd := exec.Command(firstOf(os.Getenv("HANDWHEEL_OPEN"), "xdg-open"), u)
	if runtime.GOOS == "darwin" && os.Getenv("HANDWHEEL_OPEN") == "" {
		cmd = exec.Command("osascript", "-")
		cmd.Stdin = strings.NewReader("open location \"" + u + "\"\n")
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("the console could not be opened: %v %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
