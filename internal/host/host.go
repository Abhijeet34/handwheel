// Package host owns the browsers and every session. Agents reach it over loopback, and
// a person through the console it serves.
package host

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Abhijeet34/handwheel/internal/api"
	"github.com/Abhijeet34/handwheel/internal/egress"
)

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
	starting map[bool]chan struct{} // holds one while a browser of that kind starts; bmu is not held for that long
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

func (h *host) logf(f string, a ...any) { log.Printf(f, a...) }

// runDir holds what lives no longer than the host: browser profiles, downloads
// and uploads.
func runDir() string { return filepath.Join(api.StateDir(), "run") }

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

func Run(inherited bool, allow string) error {
	dir := api.StateDir()
	if confined() {
		return api.Failf(api.ExitHost, "%s", api.NeedsInstall)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("cannot use %s: %w", dir, err)
	}
	lists, err := readLimits(dir)
	if err != nil {
		return err
	}
	h := &host{token: api.Secret(), cookie: api.Secret(), path: "/" + api.Secret() + "/", lists: lists, big: make(chan struct{}, 1), sessions: map[string]*session{}, browsers: map[bool]*browser{},
		unused: map[bool]time.Time{}, starting: map[bool]chan struct{}{true: make(chan struct{}, 1), false: make(chan struct{}, 1)}, subs: map[chan []byte]bool{}, keys: map[string]time.Time{}, last: time.Now(), showConsole: openURL}
	if allow != "" {
		p := &egress.Policy{}
		if err := p.Restrict(strings.Split(allow, ",")); err != nil {
			return err
		}
		h.allow, _ = p.Patterns()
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
		ln, err = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", api.Port()))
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
	egress.OwnPorts.Store(h.port, true)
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
	for _, c := range h.starting { // one that is starting is stopped too, and none starts after
		c <- struct{}{}
	}
	h.bmu.Lock()
	defer h.bmu.Unlock()
	for _, b := range h.browsers {
		b.kill()
		select {
		case <-b.Done:
		case <-time.After(6 * time.Second):
		}
		os.RemoveAll(b.dir) //nolint:errcheck // also removed when the process is reaped
	}
}

func (h *host) browser(ctx context.Context, headed bool) (*browser, error) {
	select {
	case h.starting[headed] <- struct{}{}:
		defer func() { <-h.starting[headed] }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	h.bmu.Lock()
	h.unused[headed] = time.Now()
	b := h.browsers[headed]
	h.bmu.Unlock()
	if b != nil && b.alive() {
		return b, nil
	}
	b, err := startBrowser(ctx, headed)
	if err != nil {
		return nil, err
	}
	h.bmu.Lock()
	h.browsers[headed], h.unused[headed] = b, time.Now()
	h.bmu.Unlock()
	h.logf("started %s (headed %v)", b.version, headed)
	return b, nil
}

var sessionName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,80}$`)

func (h *host) session(name string, create bool) (*session, error) {
	if !sessionName.MatchString(name) {
		return nil, api.Failf(api.ExitUsage, "a session name is 1 to 80 letters, digits, dots, dashes or underscores; got %q", api.Clip(name, 80))
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.last = time.Now()
	if s := h.sessions[name]; s != nil {
		return s, nil
	}
	if !create {
		return nil, api.Failf(api.ExitHost, "no page is open; run `handwheel open <url>`")
	}
	if len(h.sessions) >= maxSessions {
		return nil, api.Failf(api.ExitHost, "%d sessions are open, the most this host keeps; `handwheel end` closes yours", maxSessions)
	}
	// Log numbers start at the clock, so a session reopened under its old name still
	// counts up, and a console keeps its place.
	allow := h.allow
	if l, ok := h.lists[name]; ok && time.Now().Before(l.Until) {
		both := l.Hosts
		if len(allow) > 0 { // this host has a limit of its own, perhaps newer: only what both allow
			if both = egress.Common(allow, l.Hosts); len(both) == 0 {
				return nil, api.Failf(api.ExitBlocked, "this session is limited to %s, and the host to %s: no site is in both; another --session is free of the first", strings.Join(l.Hosts, ", "), strings.Join(allow, ", "))
			}
		}
		allow = both
	}
	s := &session{h: h, id: name, name: name, nLog: int(time.Now().UnixMilli()), pol: egress.NewPolicy(allow), op: make(chan struct{}, 1), last: time.Now(), seen: map[string]string{}, refused: map[string]bool{}, dead: map[string]string{}, watch: map[chan []byte]bool{}}
	h.sessions[name] = s
	h.order = append(h.order, name)
	return s, nil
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
