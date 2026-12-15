package host

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/Abhijeet34/handwheel/internal/api"
)

type emulation struct {
	W, H         int
	DPR          float64
	Mobile       bool
	Scheme       string
	ReduceMotion bool
	Contrast     string
	Forced       bool
	Print        bool
	CPU          float64
	Offline      bool
	Net          string
	Geo          bool
	Lat, Lon     float64
	Locale, Zone string
	Agent        string
}

// lines are the connections a page can be slowed to: latency in milliseconds, then
// bytes a second down and up, as Chromium's own tools set them.
var lines = map[string][3]float64{"": {0, -1, -1}, "3g": {562.5, 180000, 84375}, "4g": {165, 1012500, 168750}}

var systemPart = regexp.MustCompile(`\([^)]*\)`)

func media(e emulation) map[string]any {
	on := func(yes bool, v string) string {
		if yes {
			return v
		}
		return ""
	}
	return map[string]any{"media": on(e.Print, "print"), "features": []map[string]string{
		{"name": "prefers-color-scheme", "value": api.FirstOf(e.Scheme, "light")}, {"name": "prefers-reduced-motion", "value": on(e.ReduceMotion, "reduce")},
		{"name": "prefers-contrast", "value": e.Contrast}, {"name": "forced-colors", "value": on(e.Forced, "active")}}}
}

func (t *tab) emulate(ctx context.Context, e emulation) error {
	t.mu.Lock()
	t.emu = e
	t.mu.Unlock()
	var err error
	if e.W == 0 && e.DPR == 0 && !e.Mobile {
		err = t.placed(ctx, t.sid, "Emulation.clearDeviceMetricsOverride", nil, nil)
	} else {
		err = t.placed(ctx, t.sid, "Emulation.setDeviceMetricsOverride", map[string]any{"width": e.W, "height": e.H, "deviceScaleFactor": e.DPR, "mobile": e.Mobile}, nil)
	}
	if err != nil {
		return err
	}
	phone := ""
	if e.Mobile { // a site may choose its layout by this alone
		phone = strings.Replace(systemPart.ReplaceAllString(t.b.agent, "(Linux; Android 10; K)"), " Safari/", " Mobile Safari/", 1)
	}
	for _, c := range []struct {
		m string
		p any
	}{
		{"Emulation.setTouchEmulationEnabled", map[string]any{"enabled": e.Mobile}},
		{"Emulation.setEmulatedMedia", media(e)},
		{"Emulation.setCPUThrottlingRate", map[string]any{"rate": max(e.CPU, 1)}},
		{"Network.emulateNetworkConditions", map[string]any{"offline": e.Offline, "latency": lines[e.Net][0], "downloadThroughput": lines[e.Net][1], "uploadThroughput": lines[e.Net][2]}},
		{"Emulation.setLocaleOverride", map[string]any{"locale": e.Locale}},
		{"Emulation.setTimezoneOverride", map[string]any{"timezoneId": e.Zone}},
		{"Emulation.setUserAgentOverride", map[string]any{"userAgent": api.FirstOf(e.Agent, phone), "acceptLanguage": e.Locale}},
	} {
		if err := t.call(ctx, c.m, c.p, nil); err != nil {
			return err
		}
	}
	if !e.Geo {
		return t.call(ctx, "Emulation.setGeolocationOverride", nil, nil) // with no place, there is none
	}
	t.s.mu.Lock()
	id := t.s.ctxID
	t.s.mu.Unlock()
	if err := t.b.Call(ctx, "", "Browser.grantPermissions", map[string]any{"permissions": granted(true), "browserContextId": id}, nil); err != nil {
		return err
	}
	return t.call(ctx, "Emulation.setGeolocationOverride", map[string]any{"latitude": e.Lat, "longitude": e.Lon, "accuracy": 20}, nil)
}

// granted is what pages may do without being asked about it. The browser refuses the rest.
func granted(place bool) []string {
	out := []string{"clipboardSanitizedWrite", "storageAccess", "backgroundSync", "sensors", "paymentHandler", "durableStorage", "wakeLockScreen", "backgroundFetch"}
	if place {
		out = append(out, "geolocation")
	}
	return out
}

func (t *tab) sessions() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := []string{t.sid}
	for _, sid := range t.frames {
		out = append(out, sid)
	}
	return out
}

func doEmulate(ctx context.Context, s *session, o api.Options, _ *api.Call, _ *api.Reply) error {
	t, err := s.page()
	if err != nil {
		return err
	}
	t.mu.Lock()
	e := t.emu
	t.mu.Unlock()
	if o.Has("reset") {
		e = emulation{}
	} else if len(o.Flag) == 0 {
		return api.Failf(api.ExitUsage, "usage: handwheel %s", api.Commands["emulate"].Use)
	}
	if v, ok := o.Flag["size"]; ok {
		if n, err := fmt.Sscanf(v+"|", "%dx%d|", &e.W, &e.H); n != 2 || err != nil || e.W < 1 || e.H < 1 || e.W > 10000 || e.H > 10000 {
			return api.Failf(api.ExitUsage, "--size takes <width>x<height>, 1 to 10000 each; got %s", v)
		}
	}
	for _, x := range []struct {
		name  string
		least float64
		to    *float64
	}{{"dpr", 0.5, &e.DPR}, {"cpu", 1, &e.CPU}} { // a page can be slowed, never hurried
		if v, ok := o.Flag[x.name]; ok {
			n, err := strconv.ParseFloat(v, 64)
			if err != nil || !(n >= x.least && n <= 20) {
				return api.Failf(api.ExitUsage, "--%s takes a number from %g to 20; got %s", x.name, x.least, v)
			}
			*x.to = n
		}
	}
	if v, ok := o.Flag["geo"]; ok {
		if n, err := fmt.Sscanf(v+"|", "%f,%f|", &e.Lat, &e.Lon); n != 2 || err != nil || math.Abs(e.Lat) > 90 || math.Abs(e.Lon) > 180 {
			return api.Failf(api.ExitUsage, "--geo takes <latitude>,<longitude> such as 52.52,13.40; got %s", v)
		}
		e.Geo = true
	}
	if v, ok := o.Flag["net"]; ok {
		if _, known := lines[v]; !known {
			return api.Failf(api.ExitUsage, "--net takes 3g or 4g; got %s", v)
		}
		e.Net = v
	}
	e.Locale, e.Zone, e.Agent = api.FirstOf(o.Flag["locale"], e.Locale), api.FirstOf(o.Flag["timezone"], e.Zone), api.FirstOf(o.Flag["agent"], e.Agent)
	if e.Locale != "" || e.Zone != "" { // the browser takes a name that does not exist without a word
		if err := t.apart(ctx, "new Intl.DateTimeFormat("+quoted(api.FirstOf(e.Locale, "en"))+", {timeZone: "+quoted(api.FirstOf(e.Zone, "UTC"))+"}), true", nil); errors.As(err, new(*jsError)) {
			return api.Failf(api.ExitUsage, "there is no such language or timezone; they look like de-DE and Europe/Berlin")
		}
	}
	if o.Has("dark") {
		e.Scheme = "dark"
	}
	if o.Has("light") {
		e.Scheme = "light"
	}
	e.Mobile = e.Mobile || o.Has("mobile")
	e.ReduceMotion = e.ReduceMotion || o.Has("reduced-motion")
	e.Offline = e.Offline || o.Has("offline")
	e.Forced, e.Print = e.Forced || o.Has("forced-colors"), e.Print || o.Has("print")
	if v, ok := o.Flag["contrast"]; ok {
		if v != "more" && v != "less" {
			return api.Failf(api.ExitUsage, "--contrast takes more or less; got %s", v)
		}
		e.Contrast = v
	}
	return t.emulate(ctx, e)
}
