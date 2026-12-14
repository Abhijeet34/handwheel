package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// policy decides which hosts one session may reach. It is enforced in that
// session's own proxy, outside the page and the agent: a service worker, a
// WebSocket or a redirect meets the same check as a click.
type policy struct {
	mu    sync.Mutex
	allow []string        // host patterns; empty means any public host
	extra map[string]bool // host:port a person allowed; true when they knew it was private
	local map[int]bool    // ports on this machine the agent named itself
}

var (
	errPrivate = errors.New("a private network address")
	errSelf    = errors.New("an address of this machine; localhost is the usual way")
)

// Never reachable, whatever a session is allowed: the browser debugging ports
// other tools open on this machine, which would hand over another browser.
var deniedPorts = map[int]bool{9222: true, 9229: true, 9333: true}

// ownPorts are this host's listeners: a page must not reach the console that
// steers it, nor leave through another session's proxy.
var ownPorts sync.Map

func denied(port int) bool { _, own := ownPorts.Load(port); return own || deniedPorts[port] }

var blockedNets = func() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "169.254.0.0/16", "172.16.0.0/12",
		"192.0.0.0/24", "192.168.0.0/16", "198.18.0.0/15", "224.0.0.0/3",
		"::/128", "64:ff9b::/96", "64:ff9b:1::/48", "fc00::/7", "fe80::/10", "ff00::/8", "2002::/16",
	} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

// ownNets lists this machine's own addresses and the networks it sits on. With
// IPv6 these are public addresses, so no fixed list of private ranges holds them.
var ownNets = func() (self []netip.Addr, link []netip.Prefix) {
	all, err := net.InterfaceAddrs()
	if err != nil {
		return nil, nil // the fixed ranges still hold
	}
	for _, a := range all {
		p, err := netip.ParsePrefix(a.String())
		if err != nil || p.Addr().IsLoopback() {
			continue
		}
		self = append(self, p.Addr().Unmap())
		if p.Bits() > 0 {
			link = append(link, p.Masked())
		}
	}
	return self, link
}

func matchHost(pattern, host string) bool {
	if rest, ok := strings.CutPrefix(pattern, "*."); ok {
		return host == rest || strings.HasSuffix(host, "."+rest)
	}
	return pattern == host
}

func cleanHost(h string) string {
	return strings.ToLower(strings.TrimSuffix(strings.Trim(h, "[]"), "."))
}

func (p *policy) patterns() (allow []string, open bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	allow = append([]string{}, p.allow...)
	for e := range p.extra {
		allow = append(allow, e)
	}
	sort.Strings(allow)
	return allow, len(p.allow) == 0
}

// permit is a person's decision. A name allowed as a public host stays one: if
// it later resolves to a private address, they are asked again.
func (p *policy) permit(hostport string, private bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.extra == nil {
		p.extra = map[string]bool{}
	}
	p.extra[hostport] = private || p.extra[hostport]
}

// useLocal opens one port of this machine to the session.
func (p *policy) useLocal(port int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.local == nil {
		p.local = map[int]bool{}
	}
	p.local[port] = true
}

// check returns the addresses to dial, or why the host is refused. The caller
// dials those and no other: a second lookup could answer differently,
// which is how DNS rebinding reaches a private address.
func (p *policy) check(ctx context.Context, host string, port int) ([]string, error) {
	host = cleanHost(host)
	p.mu.Lock()
	private, named := p.extra[net.JoinHostPort(host, strconv.Itoa(port))]
	// Through a proxy every page looks local to the browser, which switches off its
	// own guard on this machine's services. So a page reaches only the ports its
	// agent opened or named, unless localhost itself is on the list.
	local := named || p.local[port]
	listed := len(p.allow) == 0
	for _, a := range p.allow {
		listed = listed || matchHost(a, host)
		local = local || matchHost(a, host)
	}
	p.mu.Unlock()
	if denied(port) && (host == "localhost" || isLoopback(host)) {
		return nil, fmt.Errorf("port %d controls a browser", port)
	}
	if !listed && !named {
		return nil, errors.New("not on this session's list")
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil || len(ips) == 0 {
		return nil, errNoSuchHost
	}
	self, link := ownNets()
	for _, ip := range ips {
		ip = ip.Unmap().WithZone("")                                           // no network holds an address with a zone
		if (slices.Contains(self, ip) || ip.IsUnspecified()) && denied(port) { // the unspecified address is dialled as this machine
			return nil, fmt.Errorf("port %d controls a browser", port)
		}
		if slices.Contains(self, ip) && !private {
			return nil, errSelf
		}
		if !private && slices.ContainsFunc(link, func(n netip.Prefix) bool { return n.Contains(ip) }) {
			return nil, errPrivate
		}
		if ip.IsLoopback() {
			// A dev server is the commonest page an agent opens. A public name that
			// points here is an attack on it, so only the loopback names count.
			if host != "localhost" && !strings.HasSuffix(host, ".localhost") && !isLoopback(host) {
				return nil, errors.New("a public name that points at this machine")
			}
			if denied(port) {
				return nil, fmt.Errorf("port %d controls a browser", port)
			}
			if !local {
				return nil, errLocal
			}
			continue
		}
		for _, n := range blockedNets {
			if n.Contains(ip) && !private {
				return nil, errPrivate
			}
		}
	}
	out := make([]string, 0, len(ips))
	for _, ip := range ips {
		out = append(out, net.JoinHostPort(ip.Unmap().String(), strconv.Itoa(port)))
	}
	return out, nil
}

var (
	errNoSuchHost = errors.New("no such host")
	errLocal      = errors.New("a port of this machine nobody named; add `--local <port>` to open")
)

// isOwn is a name that always means this machine. (A variable, so a test without a
// second machine can have a site with a bad certificate.)
var isOwn = func(h string) bool {
	return h == "localhost" || strings.HasSuffix(h, ".localhost") || isLoopback(h)
}

func isLoopback(h string) bool {
	ip, err := netip.ParseAddr(h)
	return err == nil && ip.Unmap().IsLoopback()
}

// egress is one session's proxy, on its own loopback port.
type egress struct {
	ln      net.Listener
	srv     *http.Server
	pol     *policy
	tr      *http.Transport
	blocked func(hostport, why string)
	dead    func(hostport, why string)
	mu      sync.Mutex
	open    map[*func()]struct{} // how to end each connection now under way
}

type dialKey struct{}

func newEgress(pol *policy, blocked, dead func(string, string)) (*egress, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	e := &egress{ln: ln, pol: pol, blocked: blocked, dead: dead, open: map[*func()]struct{}{}}
	ownPorts.Store(ln.Addr().(*net.TCPAddr).Port, true)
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

func (e *egress) url() string { return "http://" + e.ln.Addr().String() }

func (e *egress) close() {
	ownPorts.Delete(e.ln.Addr().(*net.TCPAddr).Port)
	e.srv.Close()
	e.hangUp()
}

// hangUp ends the connections now open; the next ones are checked again.
func (e *egress) hangUp() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for end := range e.open {
		(*end)()
	}
}

// track lists a connection for hangUp, and returns how to take it off again.
func (e *egress) track(end func()) (done func()) {
	e.mu.Lock()
	e.open[&end] = struct{}{}
	e.mu.Unlock()
	return func() { e.mu.Lock(); delete(e.open, &end); e.mu.Unlock() }
}

func (e *egress) refuse(w http.ResponseWriter, hostport string, err error) {
	if errors.Is(err, errNoSuchHost) {
		e.unreachable(w, hostport, err)
		return
	}
	e.blocked(hostport, err.Error())
	http.Error(w, "handwheel blocked "+hostport+": "+err.Error(), http.StatusForbidden)
}

func (e *egress) unreachable(w http.ResponseWriter, hostport string, err error) {
	why := err.Error()
	if errors.Is(err, syscall.ECONNREFUSED) {
		why = "nothing is listening there"
	}
	e.dead(hostport, why)
	http.Error(w, "handwheel could not reach "+hostport+": "+why, http.StatusBadGateway)
}

func (e *egress) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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
	hostport := net.JoinHostPort(cleanHost(r.URL.Hostname()), strconv.Itoa(port))
	// Listed before it is checked: a limit set in between ends it.
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer e.track(cancel)()
	addr, err := e.pol.check(ctx, r.URL.Hostname(), port)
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

func (e *egress) tunnel(w http.ResponseWriter, r *http.Request) {
	host, ps, err := net.SplitHostPort(r.Host)
	port, perr := strconv.Atoi(ps)
	if err != nil || perr != nil {
		http.Error(w, "handwheel: bad CONNECT", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithCancel(r.Context()) // listed before it is checked, as above
	defer cancel()
	defer e.track(cancel)()
	addr, err := e.pol.check(ctx, host, port)
	if err != nil {
		e.refuse(w, net.JoinHostPort(cleanHost(host), ps), err)
		return
	}
	up, err := dialAny(ctx, addr)
	if err != nil {
		e.unreachable(w, net.JoinHostPort(cleanHost(host), ps), err)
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

// within reports whether a list already covers a pattern. A wildcard fits only
// under a wildcard: *.example.com is more than example.com.
func within(list []string, h string) bool {
	return slices.ContainsFunc(list, func(a string) bool {
		return a == h || (strings.HasPrefix(a, "*.") || !strings.HasPrefix(h, "*.")) && matchHost(a, strings.TrimPrefix(h, "*."))
	})
}

// restrict sets the session's list. It can be set once and never widened from
// the agent's side: text on a page must not be able to talk an agent out of it.
func (p *policy) restrict(hosts []string) error {
	var list []string
	for _, h := range hosts {
		h = cleanHost(strings.TrimSpace(h))
		if h == "" {
			continue
		}
		if strings.ContainsAny(h, "/ ") || strings.Contains(strings.TrimPrefix(h, "*."), "*") {
			return failf(exitUsage, "--allow takes hosts such as example.com or *.example.com; got %s", h)
		}
		list = append(list, h)
	}
	if len(list) == 0 {
		return failf(exitUsage, "--allow needs at least one host")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.allow) > 0 {
		for _, h := range list {
			if !within(p.allow, h) {
				return failf(exitBlocked, "this session is limited to %s; only a person can add %s, in the console", strings.Join(p.allow, ", "), h)
			}
		}
	}
	p.allow = list
	return nil
}
