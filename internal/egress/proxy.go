package egress

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Proxy is one session's proxy, on its own loopback port.
type Proxy struct {
	ln      net.Listener
	srv     *http.Server
	pol     *Policy
	tr      *http.Transport
	blocked func(hostport, why string)
	dead    func(hostport, why string)
	mu      sync.Mutex
	open    map[*func()]struct{} // how to end each connection now under way
}

type dialKey struct{}

// New starts a session's proxy. blocked and dead hear of what was refused and what failed.
func New(pol *Policy, blocked, dead func(string, string)) (*Proxy, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	e := &Proxy{ln: ln, pol: pol, blocked: blocked, dead: dead, open: map[*func()]struct{}{}}
	OwnPorts.Store(ln.Addr().(*net.TCPAddr).Port, true)
	e.tr = &http.Transport{
		Proxy:              nil,
		DisableCompression: true,
		// Each request is checked, and each dials the address its own check chose.
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialAny(ctx, ctx.Value(dialKey{}).([]string))
		},
	}
	e.srv = &http.Server{Handler: e, ReadHeaderTimeout: 20 * time.Second}
	go e.srv.Serve(ln) //nolint:errcheck // ends when close() shuts the listener
	return e, nil
}

// dialAny tries each address in turn: localhost is often ::1 first while the dev
// server listens on 127.0.0.1 alone.
func dialAny(ctx context.Context, addrs []string) (c net.Conn, err error) {
	for _, a := range addrs {
		if c, err = (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", a); err == nil {
			return c, nil
		}
	}
	return nil, err
}

// URL is what the browser is told to use.
func (e *Proxy) URL() string { return "http://" + e.ln.Addr().String() }

// Close ends the proxy and every connection through it.
func (e *Proxy) Close() {
	OwnPorts.Delete(e.ln.Addr().(*net.TCPAddr).Port)
	e.srv.Close()
	e.HangUp()
}

// HangUp ends the connections now open; the next ones are checked again.
func (e *Proxy) HangUp() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for end := range e.open {
		(*end)()
	}
}

// track lists a connection for hangUp, and returns how to take it off again.
func (e *Proxy) track(end func()) (done func()) {
	e.mu.Lock()
	e.open[&end] = struct{}{}
	e.mu.Unlock()
	return func() { e.mu.Lock(); delete(e.open, &end); e.mu.Unlock() }
}

func (e *Proxy) refuse(w http.ResponseWriter, hostport string, err error) {
	if errors.Is(err, errNoSuchHost) {
		e.unreachable(w, hostport, err)
		return
	}
	if !errors.Is(err, errDenied) { // what the agent asked for is no news to it, nor a question for the person
		e.blocked(hostport, err.Error())
	}
	http.Error(w, "handwheel blocked "+hostport+": "+err.Error(), http.StatusForbidden)
}

func (e *Proxy) unreachable(w http.ResponseWriter, hostport string, err error) {
	why := err.Error()
	if errors.Is(err, syscall.ECONNREFUSED) {
		why = "nothing is listening there"
	}
	e.dead(hostport, why)
	http.Error(w, "handwheel could not reach "+hostport+": "+why, http.StatusBadGateway)
}

func (e *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		e.tunnel(w, r)
		return
	}
	if r.URL.Scheme != "http" || r.URL.Host == "" {
		http.Error(w, "handwheel: this is a session's proxy", http.StatusBadRequest)
		return
	}
	port := 80
	if p := r.URL.Port(); p != "" {
		port, _ = strconv.Atoi(p)
	}
	hostport := net.JoinHostPort(CleanHost(r.URL.Hostname()), strconv.Itoa(port))
	// Listed before it is checked: a limit set in between ends it.
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer e.track(cancel)()
	addr, err := e.pol.Check(ctx, r.URL.Hostname(), port)
	if err != nil {
		e.refuse(w, hostport, err)
		return
	}
	out := r.Clone(context.WithValue(ctx, dialKey{}, addr))
	out.RequestURI = ""
	for _, h := range strings.Split(r.Header.Get("Connection"), ",") {
		out.Header.Del(strings.TrimSpace(h))
	}
	for _, h := range []string{"Proxy-Connection", "Connection", "Proxy-Authorization", "Keep-Alive", "Te", "Upgrade"} {
		out.Header.Del(h)
	}
	res, err := e.tr.RoundTrip(out)
	if err != nil {
		e.unreachable(w, hostport, err)
		return
	}
	defer res.Body.Close()
	for k, vs := range res.Header {
		if k == "Connection" || k == "Keep-Alive" || k == "Transfer-Encoding" {
			continue
		}
		w.Header()[k] = vs
	}
	w.WriteHeader(res.StatusCode)
	rc := http.NewResponseController(w)
	buf := make([]byte, 32<<10)
	for {
		n, err := res.Body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			rc.Flush() //nolint:errcheck // a stream (server-sent events) must not sit in a buffer
		}
		if err != nil {
			return
		}
	}
}

func (e *Proxy) tunnel(w http.ResponseWriter, r *http.Request) {
	host, ps, err := net.SplitHostPort(r.Host)
	port, perr := strconv.Atoi(ps)
	if err != nil || perr != nil {
		http.Error(w, "handwheel: bad CONNECT", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithCancel(r.Context()) // listed before it is checked, as above
	defer cancel()
	defer e.track(cancel)()
	addr, err := e.pol.Check(ctx, host, port)
	if err != nil {
		e.refuse(w, net.JoinHostPort(CleanHost(host), ps), err)
		return
	}
	up, err := dialAny(ctx, addr)
	if err != nil {
		e.unreachable(w, net.JoinHostPort(CleanHost(host), ps), err)
		return
	}
	defer up.Close()
	down, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer down.Close()
	defer context.AfterFunc(ctx, func() { down.Close(); up.Close() })()
	io.WriteString(down, "HTTP/1.1 200 Connection established\r\n\r\n") //nolint:errcheck // a dead client ends the copy below
	end := make(chan struct{}, 2)
	go func() { io.Copy(up, rw); end <- struct{}{} }()   //nolint:errcheck // either side closing ends the tunnel
	go func() { io.Copy(down, up); end <- struct{}{} }() //nolint:errcheck // same
	<-end
}
