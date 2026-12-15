package egress

import (
	"context"
	"net"
	"net/netip"
	"testing"
)

func TestPublicNameForThisMachineIsRefused(t *testing.T) {
	p := &Policy{}
	p.UseLocal(80)
	for host, ok := range map[string]bool{"localhost": true, "127.0.0.1": true, "::1": true, "localtest.me": false} {
		_, err := p.Check(context.Background(), host, 80)
		if err == errNoSuchHost {
			t.Logf("%s does not resolve here", host)
			continue
		}
		if (err == nil) != ok {
			t.Errorf("%s: %v", host, err)
		}
	}
}

// The unspecified address is dialled as this machine, so a person's yes to a "private
// network" address must not open this machine's own ports.
func TestTheUnspecifiedAddressIsThisMachine(t *testing.T) {
	for _, host := range []string{"0.0.0.0", "::"} {
		p := &Policy{}
		p.Permit(net.JoinHostPort(host, "6379"), true)
		if to, err := p.Check(context.Background(), host, 6379); err == nil {
			t.Errorf("%s is reached at %v", host, to)
		}
	}
}

func TestHostPatterns(t *testing.T) {
	for _, c := range []struct {
		pattern, host string
		want          bool
	}{
		{"example.com", "example.com", true}, {"example.com", "a.example.com", false}, {"*.example.com", "a.b.example.com", true},
		{"*.example.com", "example.com", true}, {"*.example.com", "badexample.com", false}, {"example.com", "example.com.evil.net", false},
	} {
		if MatchHost(c.pattern, c.host) != c.want {
			t.Errorf("%+v", c)
		}
	}
}

func TestThisMachinesOwnPublicAddressIsRefused(t *testing.T) {
	was := ownNets
	defer func() { ownNets = was }()
	ownNets = func() ([]netip.Addr, []netip.Prefix) {
		return []netip.Addr{netip.MustParseAddr("2600:1f02::5")}, []netip.Prefix{netip.MustParsePrefix("2600:1f00::/64")}
	}
	for _, at := range []string{"2600:1f02::5", "2600:1f00::9"} {
		if _, err := (&Policy{}).Check(context.Background(), at, 3000); err == nil {
			t.Errorf("%s is reached", at)
		}
	}
	if _, err := (&Policy{}).Check(context.Background(), "2600:1f01::5", 3000); err != nil {
		t.Error(err)
	}
}
