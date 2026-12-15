// Package egress decides which hosts a session's pages may reach, and is the proxy that
// holds them to it.
package egress

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/Abhijeet34/handwheel/internal/api"
)

// Policy decides which hosts one session may reach. It is enforced in that
// session's own proxy, outside the page and the agent: a service worker, a
// WebSocket or a redirect meets the same check as a click.
type Policy struct {
	mu    sync.Mutex
	allow []string        // host patterns; empty means any public host
	deny  []string        // host patterns the agent wants kept out
	extra map[string]bool // host:port a person allowed; true when they knew it was private
	local map[int]bool    // ports on this machine the agent named itself
}

// NewPolicy starts with a list, which may be empty.
func NewPolicy(allow []string) *Policy { return &Policy{allow: append([]string{}, allow...)} }

// Why an address is refused that a person may still allow.
var (
	ErrPrivate = errors.New("a private network address")
	ErrSelf    = errors.New("an address of this machine; localhost is the usual way")
)

// Never reachable, whatever a session is allowed: the browser debugging ports
// other tools open on this machine, which would hand over another browser.
var deniedPorts = map[int]bool{9222: true, 9229: true, 9333: true}

// OwnPorts are this host's listeners: a page must not reach the console that
// steers it, nor leave through another session's proxy.
var OwnPorts sync.Map

func denied(port int) bool { _, own := OwnPorts.Load(port); return own || deniedPorts[port] }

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

// MatchHost says whether a pattern, example.com or *.example.com, covers a host.
func MatchHost(pattern, host string) bool {
	if rest, ok := strings.CutPrefix(pattern, "*."); ok {
		return host == rest || strings.HasSuffix(host, "."+rest)
	}
	return pattern == host
}

// CleanHost is a host as the lists hold it.
func CleanHost(h string) string {
	return strings.ToLower(strings.TrimSuffix(strings.Trim(h, "[]"), "."))
}

// Patterns is everything allowed, for a person to read, and whether there is no list.
func (p *Policy) Patterns() (allow []string, open bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	allow = append([]string{}, p.allow...)
	for e := range p.extra {
		allow = append(allow, e)
	}
	sort.Strings(allow)
	return allow, len(p.allow) == 0
}

// Limit is the list the agent set, without what a person added.
func (p *Policy) Limit() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string{}, p.allow...)
}

// Permit is a person's decision. A name allowed as a public host stays one: if
// it later resolves to a private address, they are asked again.
func (p *Policy) Permit(hostport string, private bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.extra == nil {
		p.extra = map[string]bool{}
	}
	p.extra[hostport] = private || p.extra[hostport]
}

// UseLocal opens one port of this machine to the session.
func (p *Policy) UseLocal(port int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.local == nil {
		p.local = map[int]bool{}
	}
	p.local[port] = true
}

// Check returns the addresses to dial, or why the host is refused. The caller
// dials those and no other: a second lookup could answer differently,
// which is how DNS rebinding reaches a private address.
func (p *Policy) Check(ctx context.Context, host string, port int) ([]string, error) {
	host = CleanHost(host)
	p.mu.Lock()
	private, named := p.extra[net.JoinHostPort(host, strconv.Itoa(port))]
	// Through a proxy every page looks local to the browser, which switches off its
	// own guard on this machine's services. So a page reaches only the ports its
	// agent opened or named, unless localhost itself is on the list.
	local := named || p.local[port]
	if !named && slices.ContainsFunc(p.deny, func(d string) bool { return MatchHost(d, host) }) {
		p.mu.Unlock()
		return nil, errDenied
	}
	listed := len(p.allow) == 0
	for _, a := range p.allow {
		listed = listed || MatchHost(a, host)
		local = local || MatchHost(a, host)
	}
	p.mu.Unlock()
	if denied(port) && (host == "localhost" || IsLoopback(host)) {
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
			return nil, ErrSelf
		}
		if !private && slices.ContainsFunc(link, func(n netip.Prefix) bool { return n.Contains(ip) }) {
			return nil, ErrPrivate
		}
		if ip.IsLoopback() || ip.IsUnspecified() {
			// A dev server is the commonest page an agent opens. A public name that
			// points here is an attack on it, so only the loopback names count.
			if host != "localhost" && !strings.HasSuffix(host, ".localhost") && !IsLoopback(host) {
				if ip.IsUnspecified() { // no site is there: it is how a DNS that filters adverts says no
					return nil, errors.New("the DNS of this machine or its network answers 0.0.0.0 for it, as one that filters sites does")
				}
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
				return nil, ErrPrivate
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
	errDenied     = errors.New("kept out with --deny")
	errLocal      = errors.New("a port of this machine nobody named; add `--local <port>` to open")
)

// OwnName is a name that always means this machine.
func OwnName(h string) bool {
	return h == "localhost" || strings.HasSuffix(h, ".localhost") || IsLoopback(h)
}

func IsLoopback(h string) bool {
	ip, err := netip.ParseAddr(h)
	return err == nil && ip.Unmap().IsLoopback()
}

// within reports whether a list already covers a pattern. A wildcard fits only
// under a wildcard: *.example.com is more than example.com.
func within(list []string, h string) bool {
	return slices.ContainsFunc(list, func(a string) bool {
		return a == h || (strings.HasPrefix(a, "*.") || !strings.HasPrefix(h, "*.")) && MatchHost(a, strings.TrimPrefix(h, "*."))
	})
}

// Common is what two lists both allow.
func Common(a, b []string) []string {
	var both []string
	for _, x := range append(append([]string{}, a...), b...) {
		if within(a, x) && within(b, x) && !slices.Contains(both, x) {
			both = append(both, x)
		}
	}
	return both
}

// adverts are hosts that serve adverts, trackers and coin miners and nothing a page
// needs. A short list of the largest: a full one changes daily and would be out of date here.
const adverts = `*.doubleclick.net *.googlesyndication.com *.googleadservices.com *.google-analytics.com *.googletagservices.com
	*.adnxs.com *.adsrvr.org *.amazon-adsystem.com *.criteo.com *.criteo.net *.taboola.com *.outbrain.com *.pubmatic.com
	*.rubiconproject.com *.openx.net *.casalemedia.com *.scorecardresearch.com *.quantserve.com *.moatads.com *.hotjar.com
	*.coinhive.com *.coin-hive.com *.crypto-loot.com *.cryptoloot.pro *.coinimp.com *.webminepool.com *.jsecoin.com *.minero.cc`

// DenyList reads what --deny was given: hosts, or the word ads.
func DenyList(hosts []string) ([]string, error) {
	var named []string
	for _, h := range hosts {
		if strings.TrimSpace(h) == "ads" {
			named = append(named, strings.Fields(adverts)...)
		} else {
			named = append(named, h)
		}
	}
	return patterns("--deny", named)
}

// Deny keeps hosts out. It only ever takes away, so the agent may add to it.
func (p *Policy) Deny(list []string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	add := slices.DeleteFunc(slices.Clone(list), func(h string) bool { return slices.Contains(p.deny, h) }) // an agent may say the same with every open
	slices.Sort(add)
	add = slices.Compact(add)
	if len(p.deny)+len(add) > 1000 {
		return api.Failf(api.ExitUsage, "this session would keep out %d hosts; the most is 1000", len(p.deny)+len(add))
	}
	p.deny = append(p.deny, add...)
	return nil
}

func patterns(option string, hosts []string) ([]string, error) {
	var list []string
	for _, h := range hosts {
		h = CleanHost(strings.TrimSpace(h))
		if h == "" {
			continue
		}
		if strings.ContainsAny(h, "/ :") && !strings.Contains(h, "::") && net.ParseIP(h) == nil || strings.Contains(strings.TrimPrefix(h, "*."), "*") {
			return nil, api.Failf(api.ExitUsage, "%s takes hosts such as example.com or *.example.com; got %s", option, h)
		}
		list = append(list, h)
	}
	if len(list) == 0 {
		return nil, api.Failf(api.ExitUsage, "%s needs at least one host", option)
	}
	return list, nil
}

// Restrict sets the session's list. It can be set once and never widened from
// the agent's side: text on a page must not be able to talk an agent out of it.
func (p *Policy) Restrict(hosts []string) error {
	list, err := patterns("--allow", hosts)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.allow) > 0 {
		for _, h := range list {
			if !within(p.allow, h) {
				return api.Failf(api.ExitBlocked, "this session is limited to %s; only a person can add %s, in the console", strings.Join(p.allow, ", "), h)
			}
		}
	}
	p.allow = list
	return nil
}
