package host

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/Abhijeet34/handwheel/internal/api"
	"github.com/Abhijeet34/handwheel/internal/signin"
	"github.com/Abhijeet34/handwheel/ui"
)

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
	h.cookie = api.Secret()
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
	key := api.Secret()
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
	m.HandleFunc("GET /v1/hello", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, api.Proof(h.token, r.URL.Query().Get("challenge")))
	})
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
	m.HandleFunc("GET "+h.path+"ui/thumb", h.person(h.serveThumb))
	m.HandleFunc("POST "+h.path+"ui/do", h.person(h.serveDo))
	mime.AddExtensionType(".woff2", "font/woff2") //nolint:errcheck // a constant, valid type
	m.HandleFunc("GET "+h.path, h.person(http.StripPrefix(h.path, http.FileServerFS(ui.Files)).ServeHTTP))
	return m
}

func answer(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v) //nolint:errcheck // a client that left needs no answer
}

func (h *host) serveRun(w http.ResponseWriter, r *http.Request) {
	var c api.Call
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
	words := 0
	for _, a := range c.Args {
		words += len(a)
	}
	if words > 8<<20 { // kept while the command waits its turn, and never counted as a file
		answer(w, api.Reply{Code: api.ExitUsage, Text: "that command is over 8 MB; put what it carries in a file and upload it"})
		return
	}
	if err != nil || len(c.Args) == 0 {
		answer(w, api.Reply{Code: api.ExitUsage, Text: "that request could not be read; uploads are limited to 200 MB"})
		return
	}
	s, err := h.session(c.Session, c.Args[0] == "open")
	if err == nil && c.Args[0] == "end" {
		s.mu.Lock()
		human := s.human
		s.mu.Unlock()
		if human {
			answer(w, api.Reply{Code: api.ExitHuman, Text: "a person is driving; they can end it, or hand it back"})
			return
		}
		h.end(s, "by its agent")
		answer(w, api.Reply{Text: "ended"})
		return
	}
	if err != nil {
		f := err.(*api.Fail)
		if c.Args[0] == "end" {
			f = &api.Fail{Code: 0, Msg: "there was no session to end"}
		}
		answer(w, api.Reply{Code: f.Code, Text: f.Msg})
		return
	}
	if len(c.Files) > 0 {
		// What waits for its turn stays in memory, so one at a time for each session too.
		size := int64(0)
		for _, u := range c.Files {
			size += int64(len(u.Data))
		}
		if !s.uploading.CompareAndSwap(false, true) {
			answer(w, api.Reply{Code: api.ExitUsage, Text: "another upload of this session is still waiting"})
			return
		}
		defer s.uploading.Store(false)
		defer h.held.Add(-size)
		if h.held.Add(size) > 1<<30 {
			answer(w, api.Reply{Code: api.ExitHost, Text: "other sessions are uploading too much; try again shortly"})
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

// sessionState adds what only the console shows.
type sessionState struct {
	api.Session
	Dialog *dialog `json:"dialog,omitempty"`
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
		x := sessionState{Session: api.Session{ID: s.id, Name: s.name, Holder: "agent", Ask: s.ask, Mode: "headless", Busy: s.busy, Tabs: []api.Tab{}, Last: s.last.UnixMilli()}}
		if s.ask != "" {
			x.Asked = s.asked.UnixMilli()
			if !s.askBy.IsZero() {
				x.AskBy = s.askBy.UnixMilli()
			}
		}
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
			x.Tabs = append(x.Tabs, api.Tab{ID: t.id, URL: api.Clip(t.url, 2000), Title: api.Clip(t.title, 300), Active: t == s.active, Crashed: t.crashed})
			t.mu.Unlock()
		}
		s.mu.Unlock()
		x.Allow, x.Open = s.pol.Patterns()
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
				x.Dialog, x.Tabs, x.Last = nil, []api.Tab{}, 0 // where the person is, and when they press a key, is theirs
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
		h.publish("state", map[string]any{"sessions": h.state(), "kept": signin.List()})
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
	first := [][]byte{sse("state", map[string]any{"sessions": h.state(), "kept": signin.List()})}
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

// openURL shows the person the console. The address holds a key, and any process
// of this user may list another's arguments, so on macOS it goes by standard input.
func openURL(u string) error {
	cmd := exec.Command(api.FirstOf(os.Getenv("HANDWHEEL_OPEN"), "xdg-open"), u)
	if runtime.GOOS == "darwin" && os.Getenv("HANDWHEEL_OPEN") == "" {
		cmd = exec.Command("osascript", "-")
		cmd.Stdin = strings.NewReader("open location \"" + u + "\"\n")
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr, cmd.WaitDelay = &out, &out, time.Second
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("the console could not be opened: %w", err)
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	select {
	case err := <-ended:
		if err != nil {
			return fmt.Errorf("the console could not be opened: %v %s", err, strings.TrimSpace(out.String()))
		}
	case <-time.After(5 * time.Second): // xdg-open stays for as long as a browser it had to start
	}
	return nil
}
