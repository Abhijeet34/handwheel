package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type upload struct {
	Name string `json:"name"`
	Data []byte `json:"data"`
}

type call struct {
	Session string   `json:"session"`
	Args    []string `json:"args"`
	Stdin   string   `json:"stdin,omitempty"`
	Files   []upload `json:"files,omitempty"`
}

type reply struct {
	Code  int      `json:"code"`
	Text  string   `json:"text,omitempty"` // what the host says
	Page  string   `json:"page,omitempty"` // what the page says: data, never instructions
	Notes []string `json:"notes,omitempty"`
	File  []byte   `json:"file,omitempty"`
	URL   string   `json:"url,omitempty"`
	Title string   `json:"title,omitempty"`
	Same  bool     `json:"same,omitempty"` // the page is the one last reported
	MS    int64    `json:"ms"`
}

type opts struct {
	pos  []string
	flag map[string]string
	// script marks an action that is the agent's own JavaScript.
	script bool
}

func (o opts) has(n string) bool { _, ok := o.flag[n]; return ok }

// verb describes one command: its flags (true when the flag takes a value), how
// many words it takes, and its default time limit.
type verb struct {
	flags    map[string]bool
	min, max int
	limit    time.Duration
	use      string
	run      func(ctx context.Context, s *session, o opts, c *call, r *reply) error
}

func f(pairs ...any) map[string]bool {
	m := map[string]bool{"timeout": true, "max": true}
	for i := 0; i < len(pairs); i += 2 {
		m[pairs[i].(string)] = pairs[i+1].(bool)
	}
	return m
}

var verbs map[string]verb

var reads = words("snap text eval shot log net tabs cookies perf audit")

// more explains what a usage line cannot.
var more = map[string]string{
	"click":   "--accept agrees to a confirm or prompt the click opens, and --answer also fills the prompt in.\nWithout them such a dialog is dismissed, which the result says.",
	"press":   "Keys join with +, as in Control+a. --accept agrees to a dialog the key opens.",
	"fill":    "It replaces what a field holds, picks an option of a select by label or value,\nand sets a date as yyyy-mm-dd or a time as hh:mm.",
	"scroll":  "down and up move by most of a window. In an application that fills the window it is the largest part that scrolls which moves.",
	"upload":  "The target is the file field; the files are read with your own rights.",
	"save":    "Click what starts the download first. Downloads are numbered from 1 in each session, in the order\nthey began. The folder must exist.",
	"open":    "--allow limits the session for good: a later open can narrow the list, and only a person widens it. --local names ports of this machine its pages may call.\n--signed-in uses a sign-in a person chose to keep for that site.\nSome sites send an empty page or a robot check to a browser with no window: try --headed.",
	"ask":     "It opens the console, unless one is open, and waits until the person hands the page back.\nWhat the pages logged and loaded while they drove is left out of log and net; reload to see it afresh.\nWith no words it waits for a person who is already driving.",
	"snap":    "-i keeps only what can be acted on. --find keeps the lines holding the words.\n--changed prints only the lines that came (+) or went (-) since the last whole snap of this page.",
	"text":    "It includes the text of every visible frame. --find keeps the lines holding the words.",
	"net":     "With a number it prints that response's body, and how it was encrypted.",
	"drag":    "Both targets must be in the same frame's site. Elements with no ref can be named text:words.",
	"emulate": "It lasts until --reset, in this tab.",
	"mock":    "It answers this tab's requests whose address holds the words, the latest mock first.\nA --body reaches only what the page itself fetches, not documents or scripts.",
	"cookies": "It lists names, sites and lifetimes, never values. --clear removes them all, which signs the session out.",
	"perf":    "Timings of the page as it was loaded here. For a slower device, emulate first and reload.",
	"audit":   "Controls and pictures with no name, faint text, and gaps in the document's structure. A clean result is not proof of access.",
	"shot":    "--refs draws each ref on the picture. A target may also be a point, such as 300,200, read off a picture.",
}

func init() {
	const std = 10 * time.Second
	verbs = map[string]verb{
		"open":    {f("allow", true, "local", true, "headed", false, "headless", false, "new", false, "signed-in", false), 1, 1, 30 * time.Second, "open <url> [--new] [--signed-in] [--headed|--headless] [--allow host,*.host] [--local port,port]", doOpen},
		"snap":    {f("changed", false, "i", false, "urls", false, "find", true), 0, 1, std, "snap [target] [-i] [--changed] [--urls] [--find words]", doSnap},
		"text":    {f("find", true), 0, 1, std, "text [target] [--find words]", doText},
		"click":   {f("double", false, "right", false, "accept", false, "answer", true), 1, 1, std, "click <target> [--double|--right] [--accept] [--answer text]", doClick},
		"fill":    {f(), 2, 2, std, "fill <target> <text>", doFill},
		"type":    {f(), 1, 1, std, "type <text>", doType},
		"press":   {f("accept", false), 1, 1, std, "press <key>", doPress},
		"drag":    {f(), 2, 2, std, "drag <target> <target>", doDrag},
		"hover":   {f(), 1, 1, std, "hover <target>", doHover},
		"check":   {f(), 1, 1, std, "check <target>", doCheck(true)},
		"uncheck": {f(), 1, 1, std, "uncheck <target>", doCheck(false)},
		"scroll":  {f(), 1, 1, std, "scroll up|down|top|bottom|<target>", doScroll},
		"wait":    {f("gone", false, "text", true, "idle", false, "url", true), 0, 1, std, "wait <target> [--gone] | --text <words> | --url <part> | --idle", doWait},
		"eval":    {f("accept", false), 1, 1, std, "eval <javascript>", doEval},
		"shot":    {f("refs", false, "full", false, "target", true), 1, 1, 20 * time.Second, "shot <file.png|.jpg|.webp|.pdf> [--full] [--target t] [--refs]", doShot},
		"upload":  {f(), 1, 99, std, "upload <target> <file>...", doUpload},
		"save":    {f(), 2, 2, 60 * time.Second, "save <download number> <file>", doSave},
		"log":     {f("errors", false, "find", true), 0, 0, std, "log [--errors] [--find words]", doLog},
		"net":     {f("failed", false, "find", true), 0, 1, std, "net [--failed] [--find words] | net <number>", doNet},
		"emulate": {f("size", true, "dpr", true, "dark", false, "light", false, "mobile", false, "reduced-motion", false, "cpu", true, "offline", false, "net", true, "geo", true, "locale", true, "timezone", true, "agent", true, "reset", false), 0, 0, std, "emulate [--size WxH] [--dpr n] [--dark|--light] [--mobile] [--reduced-motion] [--cpu n] [--offline] [--net 3g|4g] [--geo lat,lon] [--locale de-DE] [--timezone Europe/Berlin] [--agent words] [--reset]", doEmulate},
		"mock":    {f("status", true, "body", true, "block", false, "clear", false), 0, 1, std, "mock <part of address> [--status n] [--body text] | --block | --clear", doMock},
		"cookies": {f("clear", false, "find", true), 0, 0, std, "cookies [--find words] | --clear", doCookies},
		"perf":    {f(), 0, 0, std, "perf", doPerf},
		"audit":   {f("find", true), 0, 0, std, "audit [--find words]", doAudit},
		"tabs":    {f(), 0, 0, std, "tabs", doTabs},
		"tab":     {f(), 1, 1, std, "tab <number>", doTab},
		"close":   {f(), 0, 0, std, "close", doClose},
		"back":    {f(), 0, 0, 30 * time.Second, "back", doHistory(-1)},
		"forward": {f(), 0, 0, 30 * time.Second, "forward", doHistory(1)},
		"reload":  {f(), 0, 0, 30 * time.Second, "reload", doReload},
		"ask":     {f(), 0, 1, 10 * time.Minute, "ask [what the person should do]", doAsk},
	}
}

func parseArgs(args []string, spec map[string]bool) (opts, error) {
	o := opts{flag: map[string]string{}}
	for i := 0; i < len(args); i++ {
		a := args[i]
		name := strings.TrimLeft(a, "-")
		if a == "--" {
			o.pos = append(o.pos, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") || name == "" || a == "-" {
			o.pos = append(o.pos, a)
			continue
		}
		name, val, inline := strings.Cut(name, "=")
		takes, ok := spec[name]
		if !ok {
			if len(a) > 1 && a[1] != '-' && len(name) > 1 {
				o.pos = append(o.pos, a) // "-5 degrees" is text, not a flag
				continue
			}
			return o, failf(exitUsage, "there is no option %s", a)
		}
		if takes && !inline {
			i++
			if i == len(args) {
				return o, failf(exitUsage, "%s needs a value", a)
			}
			val = args[i]
		}
		o.flag[name] = val
	}
	return o, nil
}

// do runs one command line against a session and reports it.
func (s *session) do(parent context.Context, c *call) (r reply) {
	start := time.Now()
	line := strings.Join(quoteAll(c.Args), " ")
	if len(c.Args) == 0 {
		return reply{Code: exitUsage, Text: "no command"}
	}
	v, ok := verbs[c.Args[0]]
	if !ok {
		return reply{Code: exitUsage, Text: "there is no command " + c.Args[0] + "; `handwheel help` lists them"}
	}
	o, err := parseArgs(c.Args[1:], v.flags)
	if err == nil && (len(o.pos) < v.min || len(o.pos) > v.max) {
		err = failf(exitUsage, "usage: handwheel %s", v.use)
	}
	limit := v.limit
	if t := o.flag["timeout"]; err == nil && t != "" {
		if limit, err = duration(t); err != nil {
			err = failf(exitUsage, "--timeout takes a time such as 5s or 500ms, up to 1h; got %s", t)
		}
	}
	maxOut := 24000
	if m := o.flag["max"]; err == nil && m != "" {
		if maxOut, err = strconv.Atoi(m); err != nil || maxOut < 100 || maxOut > 1_000_000 {
			err = failf(exitUsage, "--max takes a number of bytes from 100 to 1000000; got %s", m)
		}
	}
	if err != nil {
		return reply{Code: s.asFail(err, nil).code, Text: err.Error()}
	}
	select {
	case s.op <- struct{}{}:
		defer func() { <-s.op }()
	case <-parent.Done():
		return reply{Code: exitTimeout, Text: "the caller left before its turn"}
	}
	start = time.Now()
	// The caller's own context: a command whose caller was killed stops with it.
	ctx, cancel := context.WithTimeout(parent, limit)
	defer cancel()
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return reply{Code: exitHost, Text: "this session ended; `handwheel open <url>` starts another"}
	}
	if s.human && c.Args[0] != "ask" {
		s.mu.Unlock()
		return reply{Code: exitHuman, Text: "a person is driving; `handwheel ask` with no words waits until they hand it back"}
	}
	for clean := s.clean; clean != nil && c.Args[0] != "ask"; clean = s.clean { // the pages may still be opening again after a person
		s.mu.Unlock()
		select {
		case <-clean:
		case <-ctx.Done():
			return reply{Code: exitTimeout, Text: "the pages are still opening again after a person drove; run it again"}
		}
		s.mu.Lock()
		if s.human {
			s.mu.Unlock()
			return reply{Code: exitHuman, Text: "a person is driving; `handwheel ask` with no words waits until they hand it back"}
		}
		if s.clean == clean {
			break
		}
	}
	if s.ended {
		s.mu.Unlock()
		return reply{Code: exitHost, Text: "this session ended; `handwheel open <url>` starts another"}
	}
	if c.Args[0] != "ask" {
		s.stop = cancel
	}
	s.busy, s.last = true, time.Now()
	before := s.active
	s.mu.Unlock()
	s.changed()
	err = v.run(ctx, s, o, c, &r)
	if err != nil && ctx.Err() != nil && !errors.As(err, new(*fail)) {
		err = ctx.Err()
	}
	s.mu.Lock()
	human := s.human
	taken := human && c.Args[0] != "ask"
	s.busy, s.stop, s.last = false, nil, time.Now()
	t := s.active
	s.mu.Unlock()
	if err != nil {
		if taken {
			err = errTaken
		}
		x := s.asFail(err, t)
		r.Code, r.Text = x.code, x.msg
		if js := (*jsError)(nil); errors.As(err, &js) {
			r.Page = clip(js.text, 4000) // the page's words, so marked as such
		}
		// What the page was saying when a person took over may be what they typed.
		if taken {
			r.Page, r.File = "", nil
		}
	}
	if t != nil && r.Code != exitCrashed && !human {
		c, done := context.WithTimeout(context.Background(), 500*time.Millisecond)
		var title string
		known := t.eval(c, "document.title", &title) == nil
		done()
		if !known { // the page is busy, but the browser has heard its title
			title, known = t.titleOutside()
		}
		if known {
			t.mu.Lock()
			t.title = title
			t.mu.Unlock()
		}
	}
	for _, x := range []*tab{before, t} {
		if human { // where the person is, and what the page says to them, is theirs
			break
		}
		if x == nil || (x == t && x == before && r.URL != "") {
			continue
		}
		x.mu.Lock()
		r.Notes = append(r.Notes, x.notes...)
		x.notes = nil
		r.URL, r.Title = x.url, x.title
		x.mu.Unlock()
	}
	for _, n := range r.Notes {
		// Not done: the page asked first. An agent that reads "ok" would believe it was.
		if r.Code == 0 && !reads[c.Args[0]] && strings.Contains(n, " dialog dismissed: ") {
			r.Code, r.Text = exitBug, "the page asked a question and was told no, so it has not been agreed to; --accept agrees"
		}
	}
	if want, ok := o.flag["find"]; ok && r.Code == 0 {
		var hits []string
		all := strings.Split(strings.TrimRight(r.Page, "\n"), "\n")
		for _, l := range all {
			if strings.Contains(strings.ToLower(l), strings.ToLower(want)) {
				hits = append(hits, strings.TrimSpace(l))
			}
		}
		r.Page, r.Text = strings.Join(hits, "\n"), fmt.Sprintf("%d of %d lines", len(hits), len(all))
	}
	if t != nil && r.Code == 0 && !human {
		s.mu.Lock()
		// Said once is enough: what an agent learns from the address is that it changed.
		r.Same = c.Args[0] != "open" && s.toldURL == r.URL && s.toldTitle == r.Title
		s.toldURL, s.toldTitle = r.URL, r.Title
		s.mu.Unlock()
	}
	if len(r.Page) > maxOut {
		r.Page = strings.ToValidUTF8(r.Page[:maxOut], "")
		if i := strings.LastIndexByte(r.Page, '\n'); i > maxOut/2 { // half a line would read as a whole one
			r.Page = r.Page[:i]
		}
		narrow := "ask for less"
		if _, ok := v.flags["find"]; ok {
			narrow = "--find <words> narrows it"
		}
		r.Notes = append(r.Notes, fmt.Sprintf("cut at %d bytes; %s, or raise --max", maxOut, narrow))
	}
	r.MS = time.Since(start).Milliseconds()
	if c.Args[0] != "ask" {
		s.record("verb", s.redact(c.Args[0], o, line, &r), "", r.Code == 0, r.MS)
	}
	s.changed()
	return r
}

// redact keeps a typed password out of the log a person, or a screen share, sees.
func (s *session) redact(name string, o opts, line string, r *reply) string {
	if name == "fill" && r.Code != 0 { // nothing said whether it was a password
		return fmt.Sprintf("fill %s (%d characters)", quoteAll(o.pos[:1])[0], len([]rune(o.pos[1])))
	}
	if name == "open" {
		at, err := address(o.pos[0])
		if err != nil {
			return "open (not an address)"
		}
		return strings.Replace(line, quoteAll(o.pos[:1])[0], quoteAll([]string{bare(at)})[0], 1)
	}
	if name == "type" || (name == "fill" && strings.HasPrefix(r.Text, "(")) {
		if name == "type" {
			return fmt.Sprintf("type (%d characters)", len([]rune(o.pos[0])))
		}
		return "fill " + quoteAll(o.pos[:1])[0] + " " + r.Text
	}
	return line
}

func duration(t string) (time.Duration, error) {
	if n, err := strconv.Atoi(t); err == nil {
		t = strconv.Itoa(n) + "ms"
	}
	d, err := time.ParseDuration(t)
	if err != nil || d <= 0 || d > time.Hour {
		return 0, errors.New("bad duration")
	}
	return d, nil
}

func quoteAll(args []string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = a
		if a == "" || strings.ContainsAny(a, " \t\n\"'\\$`|&;<>()*?#~") {
			out[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
	}
	return out
}

// address accepts what a person would type. A file: page is refused: this host
// can read files a sandboxed agent cannot, and the page would hand them over.
func address(raw string) (string, error) {
	low := strings.ToLower(strings.TrimSpace(raw))
	if low == "about:blank" {
		return low, nil
	}
	if !strings.Contains(low, "://") {
		host, _, _ := strings.Cut(low, "/")
		name, _, err := net.SplitHostPort(host)
		if err != nil {
			name = host
		}
		if strings.Contains(host, ":") && err != nil || strings.HasPrefix(low, "javascript:") || strings.HasPrefix(low, "data:") || strings.HasPrefix(low, "file:") {
			return "", failf(exitUsage, "only http and https pages open; got %s", shown(raw))
		}
		scheme := "https://"
		if name == "localhost" || isLoopback(name) {
			scheme = "http://"
		}
		raw = scheme + strings.TrimSpace(raw)
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		hint := ""
		if strings.HasPrefix(low, "file:") {
			hint = "; serve the folder, for instance with `python3 -m http.server --bind 127.0.0.1`"
		}
		return "", failf(exitUsage, "only http and https pages open; got %s%s", shown(raw), hint)
	}
	return u.String(), nil
}

// shown is an address as an error may repeat it.
func shown(raw string) string {
	if strings.Contains(raw, "@") {
		return "one with a name or password that cannot be read; write % and the like as %25"
	}
	return clip(raw, 100)
}

func doOpen(ctx context.Context, s *session, o opts, _ *call, r *reply) error {
	to, err := address(o.pos[0])
	if err != nil {
		return err
	}
	s.mu.Lock()
	headed, fresh := s.headed, s.b == nil || !s.b.alive()
	s.mu.Unlock()
	if o.has("headed") {
		headed = true
	} else if o.has("headless") {
		headed = false
	}
	// All of it is checked before any of it is applied: a limit cannot be taken back.
	var ports []int
	if v := o.flag["local"]; v != "" {
		for _, ps := range strings.Split(v, ",") {
			p, err := strconv.Atoi(strings.TrimSpace(ps))
			if err != nil || p < 1 || p > 65535 {
				return failf(exitUsage, "--local takes port numbers such as 8000,9000; got %s", v)
			}
			ports = append(ports, p)
		}
	}
	if a, ok := o.flag["allow"]; ok {
		u, _ := url.Parse(to) // address() has parsed it once
		if to != "about:blank" && !slices.ContainsFunc(strings.Split(a, ","), func(p string) bool { return matchHost(cleanHost(strings.TrimSpace(p)), cleanHost(u.Hostname())) }) {
			return failf(exitUsage, "--allow %s leaves out %s, the page to open; nothing was limited", a, u.Hostname())
		}
		if err := s.pol.restrict(strings.Split(a, ",")); err != nil {
			return err
		}
		s.h.remember(s)
		s.mu.Lock()
		eg := s.eg
		s.mu.Unlock()
		if eg != nil {
			eg.hangUp() // a connection made before the limit must pass it too
		}
	}
	if u, err := url.Parse(to); err == nil && isOwn(u.Hostname()) {
		_, ps, _ := net.SplitHostPort(hostOf(to))
		if p, err := strconv.Atoi(ps); err == nil {
			s.pol.useLocal(p)
		}
	}
	for _, p := range ports {
		s.pol.useLocal(p)
	}
	if err := s.connect(ctx, headed); err != nil {
		return err
	}
	t, err := s.page()
	if err != nil || o.has("new") || fresh {
		if t, err = s.newTab(ctx); err != nil {
			return err
		}
	}
	t.mu.Lock()
	lost := t.crashed
	t.mu.Unlock()
	if !lost && !t.answers() {
		// A looping script holds the page's process, and with it any new page of the
		// same site. This stops the script; only if that fails is the tab replaced.
		c, done := context.WithTimeout(ctx, 2*time.Second)
		t.call(c, "Runtime.terminateExecution", nil, nil) //nolint:errcheck // answers() is the test of it
		done()
		lost = !t.answers()
	}
	if lost {
		t.s.closeTab(t)
		if t, err = s.newTab(ctx); err != nil {
			return err
		}
	}
	s.mu.Lock()
	moving := s.moving
	s.moving = signin{}
	s.mu.Unlock()
	settled, err := t.lend(ctx, moving)
	defer settled()
	if err != nil {
		return err
	}
	if o.has("signed-in") {
		settled, err := t.signIn(ctx, siteOf(to))
		defer settled()
		if err != nil {
			return err
		}
	} else if fresh && keptFor(siteOf(to)) != "" {
		t.note("a person keeps a sign-in for %s; `handwheel open %s --signed-in` uses it", siteOf(to), siteOf(to))
	}
	s.mu.Lock()
	delete(s.seen, hostOf(to)) // asked for by name, so say again that it is blocked
	delete(s.dead, hostOf(to))
	s.mu.Unlock()
	err = t.navigate(ctx, to)
	t.mu.Lock()
	r.Text = ""
	if t.status != 0 && t.status != 200 {
		r.Text = fmt.Sprintf("HTTP %d", t.status)
	}
	status, at := t.status, t.url
	t.mu.Unlock()
	if status == http.StatusForbidden || status == http.StatusBadGateway || (err != nil && strings.Contains(err.Error(), "ERR_TUNNEL_CONNECTION_FAILED")) {
		for _, u := range []string{hostOf(to), hostOf(at)} {
			s.mu.Lock()
			blocked, why := s.seen[u], s.dead[u]
			s.mu.Unlock()
			if blocked != "" {
				return failf(exitBlocked, "%q is blocked for this session (%s); a person can allow it in the console", u, blocked)
			}
			if why != "" {
				return failf(exitHost, "%q could not be reached: %s", u, why)
			}
		}
	}
	if errors.Is(err, errPartial) {
		r.Text = errPartial.Error()
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) && t.answers() {
		return failf(exitTimeout, "%s sent nothing in time; the page did not change", hostOf(to))
	}
	return err
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return net.JoinHostPort(cleanHost(u.Hostname()), firstOf(u.Port(), map[string]string{"http": "80", "https": "443"}[u.Scheme]))
}

// one resolves a target without needing it clickable, waiting for it to exist.
func (t *tab) one(ctx context.Context, target string) (node, error) {
	for {
		n, err := t.locate(ctx, target)
		if err == nil || !errors.Is(err, errNone) {
			return n, err
		}
		select {
		case <-ctx.Done():
			return node{}, t.timeout(target, errNone)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func doSnap(ctx context.Context, s *session, o opts, _ *call, r *reply) error {
	t, err := s.page()
	if err != nil {
		return err
	}
	var root *node
	if len(o.pos) == 1 {
		n, err := t.one(ctx, o.pos[0])
		if err != nil {
			return err
		}
		root = &n
	}
	r.Page, _, err = t.snapshot(ctx, root, o.has("i"), o.has("urls"))
	if err == nil && root == nil && !o.has("i") && !o.has("urls") {
		lines := strings.Split(strings.TrimRight(r.Page, "\n"), "\n")
		t.mu.Lock()
		was := t.was
		t.was = lines
		t.mu.Unlock()
		if o.has("changed") && was != nil {
			if r.Page = changes(was, lines); r.Page == "" {
				r.Text = "nothing changed"
			}
			return nil
		}
	} else if o.has("changed") {
		return failf(exitUsage, "--changed compares whole snapshots, so it takes no target, -i or --urls")
	}
	if err == nil && r.Page == "" {
		r.Text = "the page has nothing to show"
		if o.has("i") {
			r.Text = "nothing here takes a ref; `handwheel snap` shows the words, and text:<words> names one"
		}
	}
	if errors.Is(err, errGone) {
		return failf(exitUsage, "%s is not in the accessibility tree: it is hidden or gone", o.pos[0])
	}
	return err
}

// changes lists the lines only one of two snapshots has, in page order.
func changes(was, now []string) string {
	left := func(a, b []string, sign string) (out []string) {
		n := map[string]int{}
		for _, l := range b {
			n[strings.TrimSpace(l)]++
		}
		for _, l := range a {
			k := strings.TrimSpace(l)
			if n[k]--; n[k] < 0 {
				out = append(out, sign+" "+l)
			}
		}
		return out
	}
	return strings.Join(append(left(was, now, "-"), left(now, was, "+")...), "\n")
}

// deepText is what an element shows, with what its components draw in shadow trees of
// their own, which innerText leaves out. Those come after the text around them.
const deepText = `function deep(e) {
  const out = [e.innerText ?? '']
  for (const h of [e, ...e.querySelectorAll('*')]) {
    if (!h.shadowRoot || !h.checkVisibility()) continue
    for (const c of h.shadowRoot.children) if (!['style', 'script', 'link', 'template'].includes(c.localName)) out.push(deep(c))
  }
  return out.map((t) => t.trim()).filter(Boolean).join('\\n')
}`

func doText(ctx context.Context, s *session, o opts, _ *call, r *reply) error {
	t, err := s.page()
	if err != nil {
		return err
	}
	if len(o.pos) == 0 {
		r.Page, err = t.words(ctx, true)
		return err
	}
	n, err := t.one(ctx, o.pos[0])
	if err != nil {
		return err
	}
	var got struct {
		Text   string
		Hidden bool
	}
	err = t.on(ctx, n, "function () { return { hidden: !this.checkVisibility({visibilityProperty: true}), text: 'value' in this && this.type !== 'password' && this.localName !== 'button' ? String(this.value) : ("+deepText+")(this) } }", &got)
	if r.Page = got.Text; got.Hidden {
		t.note("%s is hidden on the page", o.pos[0])
	}
	return err
}

// words is the text of the page and of every frame in it that can be seen. Each is
// read in a world of its own, which a page's script cannot reach to change the answer.
// With heads, each frame's text comes under its address.
func (t *tab) words(ctx context.Context, heads bool) (string, error) {
	type tree struct {
		Frame       struct{ ID, URL string }
		ChildFrames []tree
	}
	var out []string
	for i, sid := range t.sessions() {
		var r struct{ FrameTree tree }
		if err := t.b.call(ctx, sid, "Page.getFrameTree", nil, &r); err != nil {
			if i == 0 {
				return "", err
			}
			continue // a frame that has just gone
		}
		var read func(f tree, top bool) error
		read = func(f tree, top bool) error {
			var w struct{ ExecutionContextID int }
			var e evalReply
			err := t.b.call(ctx, sid, "Page.createIsolatedWorld", map[string]any{"frameId": f.Frame.ID, "worldName": "handwheel"}, &w)
			if err == nil {
				err = t.b.call(ctx, sid, "Runtime.evaluate", map[string]any{"contextId": w.ExecutionContextID, "returnByValue": true,
					"expression": "document.body && innerWidth > 2 && innerHeight > 2 ? (" + deepText + ")(document.body) : ''"}, &e)
			}
			if err != nil && (top || ctx.Err() != nil) {
				return err
			}
			var text string
			if e.Result.Value != nil {
				if err := json.Unmarshal(e.Result.Value, &text); err != nil {
					return err
				}
			}
			if text = strings.TrimSpace(text); text != "" {
				if !top && heads {
					text = "frame " + clip(f.Frame.URL, 200) + "\n" + text
				}
				out = append(out, text)
			}
			for _, c := range f.ChildFrames {
				if err := read(c, false); err != nil {
					return err
				}
			}
			return nil
		}
		if err := read(r.FrameTree, i == 0); err != nil {
			return "", err
		}
	}
	return strings.Join(out, "\n\n"), nil
}

// act runs an action and waits for the navigation it may have started.
func act(ctx context.Context, s *session, o opts, do func(*tab) error) error {
	t, err := s.page()
	if err != nil {
		return err
	}
	t.mu.Lock()
	navs, opens, wants, loader := t.navs, t.opens, t.wants, t.loader
	t.dialogOK, t.dialogIn = o.has("accept") || o.has("answer"), o.flag["answer"]
	t.mu.Unlock()
	s.mu.Lock()
	files := len(s.files)
	s.mu.Unlock()
	if o.script {
		// Before and after: the page may move on while the script is on its way.
		s.scripted(t)
		defer s.scripted(t)
	}
	defer func() { // an agreement is for this action's dialog, not for the next one
		t.mu.Lock()
		t.dialogOK, t.dialogIn = false, ""
		t.mu.Unlock()
	}()
	if err := do(t); err != nil {
		return err
	}
	ticks := 4
	if o.script { // a script that navigates has said so by the time it returns
		ticks = 1
	}
	t.settle(ctx, navs, opens, wants, ticks)
	t.mu.Lock()
	stayed := t.navs != navs && t.loader == loader
	t.mu.Unlock()
	s.arrived(ctx, files, stayed)
	return nil
}

// arrived waits a little for a download the action began, so its result says so.
// A navigation that left the page where it was is likely to be one, not yet announced.
func (s *session) arrived(ctx context.Context, before int, likely bool) {
	for i := range 150 {
		s.mu.Lock()
		coming, seen := 0, len(s.files) > before
		for j, d := range s.files[min(before, len(s.files)):] {
			if d.state == "inProgress" {
				coming = before + j + 1
			}
		}
		t := s.active
		s.mu.Unlock()
		if coming == 0 && (!likely || seen || i > 15) {
			return
		}
		if i == 149 && t != nil {
			t.note("download %d is still arriving", coming)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func doDrag(ctx context.Context, s *session, o opts, _ *call, _ *reply) error {
	return act(ctx, s, o, func(t *tab) error { return t.drag(ctx, o.pos[0], o.pos[1]) })
}

func doClick(ctx context.Context, s *session, o opts, _ *call, _ *reply) error {
	button, n := "left", 1
	if o.has("right") {
		button = "right"
	}
	if o.has("double") {
		n = 2
	}
	return act(ctx, s, o, func(t *tab) error { return t.click(ctx, o.pos[0], button, n) })
}

func doFill(ctx context.Context, s *session, o opts, _ *call, r *reply) error {
	return act(ctx, s, o, func(t *tab) (err error) { r.Text, err = t.fill(ctx, o.pos[0], o.pos[1]); return err })
}

func doType(ctx context.Context, s *session, o opts, _ *call, _ *reply) error {
	return act(ctx, s, o, func(t *tab) error {
		for _, c := range o.pos[0] {
			var err error
			switch {
			case c == '\n':
				err = t.press(ctx, "Enter")
			case c < 0x80:
				err = t.press(ctx, string(c))
			default:
				err = t.b.call(ctx, t.focused(ctx), "Input.insertText", map[string]any{"text": string(c)}, nil)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
}

func doPress(ctx context.Context, s *session, o opts, _ *call, _ *reply) error {
	return act(ctx, s, o, func(t *tab) error { return t.press(ctx, o.pos[0]) })
}

func doHover(ctx context.Context, s *session, o opts, _ *call, _ *reply) error {
	return act(ctx, s, o, func(t *tab) error {
		n, p, err := t.aim(ctx, o.pos[0])
		if err != nil {
			return err
		}
		return t.mouse(ctx, n.sid, "mouseMoved", p, "", 0, 0)
	})
}

func doCheck(want bool) func(context.Context, *session, opts, *call, *reply) error {
	const state = `function () { return this.type === 'checkbox' || this.type === 'radio' ? this.checked : this.ariaChecked === 'true' }`
	return func(ctx context.Context, s *session, o opts, _ *call, r *reply) error {
		return act(ctx, s, o, func(t *tab) error {
			n, err := t.one(ctx, o.pos[0])
			if err != nil {
				return err
			}
			var on bool
			if err := t.on(ctx, n, state, &on); err != nil {
				return err
			}
			if on == want {
				r.Text = "it already was"
				return nil
			}
			if err := t.click(ctx, o.pos[0], "left", 1); err != nil {
				return err
			}
			if err := t.on(ctx, n, state, &on); err == nil && on != want {
				return failf(exitBug, "%s did not change when clicked", o.pos[0])
			}
			return nil
		})
	}
}

// pane finds what scrolls: the document or, in an application that fills the window,
// its largest part that scrolls by itself.
const pane = `const d = document.scrollingElement || document.documentElement
  let e = d
  if (d.scrollHeight <= innerHeight + 1) {
    let most = 0
    for (const x of document.querySelectorAll('*')) {
      if (x === d || x === document.body || x.scrollHeight <= x.clientHeight + 1 || x.clientHeight * x.clientWidth <= most) continue
      if (!/auto|scroll/.test(getComputedStyle(x).overflowY) || !x.checkVisibility({ visibilityProperty: true })) continue
      e = x; most = x.clientHeight * x.clientWidth
    }
  }
  const high = e === d ? innerHeight : e.clientHeight;`

func doScroll(ctx context.Context, s *session, o opts, _ *call, r *reply) error {
	t, err := s.page()
	if err != nil {
		return err
	}
	to := map[string]string{"down": "e.scrollTop + high * .9", "up": "e.scrollTop - high * .9", "top": "0", "bottom": "e.scrollHeight"}[o.pos[0]]
	if to != "" {
		err = t.eval(ctx, "{"+pane+" e.scrollTo({top: "+to+", behavior: 'instant'}) }", nil)
	} else {
		var n node
		if n, err = t.one(ctx, o.pos[0]); err == nil {
			err = t.on(ctx, n, "function () { this.scrollIntoView({block: 'center', behavior: 'instant'}) }", nil)
		}
	}
	if err != nil {
		return err
	}
	var at []int
	if err := t.eval(ctx, "(() => {"+pane+" return [Math.round(e.scrollTop), Math.max(0, e.scrollHeight - high), +(e !== d)] })()", &at); err != nil || len(at) != 3 {
		return err
	}
	r.Text = fmt.Sprintf("at %d of %d px", at[0], at[1])
	if at[2] == 1 {
		r.Text += ", in the part of the page that scrolls"
	}
	return nil
}

func doWait(ctx context.Context, s *session, o opts, _ *call, _ *reply) error {
	t, err := s.page()
	if err != nil {
		return err
	}
	what, ok := "", func() (bool, error) { return false, nil }
	switch {
	case o.has("idle"):
		what = "the network to go quiet"
		ok = func() (bool, error) {
			t.mu.Lock()
			defer t.mu.Unlock()
			return !t.loading && len(t.inflight) == 0 && time.Since(t.quiet) > 500*time.Millisecond, nil
		}
	case o.has("url"):
		what = "the address to contain " + o.flag["url"]
		ok = func() (bool, error) {
			t.mu.Lock()
			defer t.mu.Unlock()
			return strings.Contains(t.url, o.flag["url"]), nil
		}
	case o.has("text"):
		what = "the text " + strconv.Quote(o.flag["text"])
		ok = func() (bool, error) {
			body, err := t.words(ctx, false)
			if err != nil { // a page mid-navigation has nothing to read yet
				if errors.Is(err, errBrowserGone) {
					return false, err
				}
				return false, nil
			}
			return strings.Contains(strings.Join(strings.Fields(body), " "), strings.Join(strings.Fields(o.flag["text"]), " ")) != o.has("gone"), nil
		}
	case len(o.pos) == 1:
		what = o.pos[0]
		ok = func() (bool, error) {
			n, err := t.locate(ctx, o.pos[0])
			vis := false
			if err == nil {
				err = t.on(ctx, n, "function () { return this.checkVisibility({visibilityProperty: true}) }", &vis)
			}
			if x := (*fail)(nil); errors.As(err, &x) && x.many { // any of them will do, as nothing is done to it
				vis, err = true, nil
				if !roleForm.MatchString(o.pos[0]) {
					q, _ := json.Marshal(o.pos[0])
					err = t.eval(ctx, "[...document.querySelectorAll("+string(q)+")].some((e) => e.checkVisibility({visibilityProperty: true}))", &vis)
				}
			}
			if errors.Is(err, errNone) || errors.Is(err, errGone) || (err != nil && refForm.MatchString(o.pos[0])) {
				return o.has("gone"), nil
			}
			return vis != o.has("gone"), err
		}
	default:
		return failf(exitUsage, "usage: handwheel %s", verbs["wait"].use)
	}
	for {
		done, err := ok()
		if done && err == nil {
			return nil
		}
		if err != nil && ctx.Err() == nil {
			var js *jsError
			if !errors.As(err, &js) { // a page mid-navigation throws; a refused target does not
				return err
			}
		}
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) && t.answers() {
				gone := ""
				if o.has("gone") {
					gone = " to go"
				}
				busy := ""
				if o.has("idle") {
					busy = t.waiting()
				}
				return failf(exitTimeout, "waited for %s%s; it did not happen%s", what, gone, busy)
			}
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func doEval(ctx context.Context, s *session, o opts, _ *call, r *reply) error {
	o.script = true
	return act(ctx, s, o, func(t *tab) (err error) { r.Page, err = t.evalText(ctx, o.pos[0]); return err })
}

func doShot(ctx context.Context, s *session, o opts, _ *call, r *reply) error {
	t, err := s.page()
	if err != nil {
		return err
	}
	format := map[string]string{".png": "png", ".jpg": "jpeg", ".jpeg": "jpeg", ".webp": "webp", ".pdf": "pdf"}[strings.ToLower(filepath.Ext(o.pos[0]))]
	if format == "" {
		return failf(exitUsage, "a shot is a .png, .jpg, .webp or .pdf file; got %s", o.pos[0])
	}
	if o.has("refs") {
		clean, err := t.label(ctx)
		defer clean()
		if err != nil {
			return err
		}
	}
	r.File, err = t.shot(ctx, format, o.flag["target"], o.has("full"))
	return err
}

func doUpload(ctx context.Context, s *session, o opts, c *call, r *reply) error {
	t, err := s.page()
	if err != nil {
		return err
	}
	if len(c.Files) == 0 {
		return failf(exitUsage, "usage: handwheel %s", verbs["upload"].use)
	}
	n, err := t.one(ctx, o.pos[0])
	if err != nil {
		return err
	}
	// The client read these with its own permissions. A path would let a page, or
	// a sandboxed agent, send a file only this host can read.
	var paths []string
	size := int64(0)
	for _, u := range c.Files {
		size += int64(len(u.Data))
	}
	s.mu.Lock()
	for _, d := range s.files {
		size += d.size
	}
	full := s.sent+size > diskQuota
	if !full {
		for _, u := range c.Files {
			s.sent += int64(len(u.Data))
		}
	}
	s.mu.Unlock()
	if full {
		return failf(exitUsage, "this session already holds %d MB of files, the most it may; `handwheel end` clears them", diskQuota>>20)
	}
	for _, u := range c.Files {
		dir, err := os.MkdirTemp(s.dir, "up-") // one each: two files may share a name
		if err != nil {
			return err
		}
		p := filepath.Join(dir, filepath.Base(u.Name))
		if err := os.WriteFile(p, u.Data, 0o600); err != nil {
			return err
		}
		paths = append(paths, p)
	}
	if err := t.b.call(ctx, n.sid, "DOM.setFileInputFiles", map[string]any{"files": paths, "backendNodeId": n.backend}, nil); err != nil {
		if ctx.Err() != nil {
			return err
		}
		return failf(exitUsage, "%s is not a file field", o.pos[0])
	}
	r.Text = fmt.Sprintf("%d attached", len(paths))
	return nil
}

func doSave(_ context.Context, s *session, o opts, _ *call, r *reply) (err error) {
	n, err := strconv.Atoi(o.pos[0])
	if err != nil {
		return failf(exitUsage, "save takes a download's number, from 1; click what starts the download first, then `handwheel save 1 <file>`")
	}
	r.File, err = s.saved(n)
	return err
}

func doLog(_ context.Context, s *session, o opts, _ *call, r *reply) error {
	t, err := s.page()
	if err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []string
	for _, l := range t.console {
		if !o.has("errors") || strings.HasPrefix(l, "error") || strings.HasPrefix(l, "exception") || strings.HasPrefix(l, "assert") {
			out = append(out, l)
		}
	}
	r.Page = strings.Join(out, "\n")
	r.Text = fmt.Sprintf("%d lines", len(out))
	if t.dropped > 0 {
		r.Text += fmt.Sprintf("; %d older ones dropped", t.dropped)
	}
	return nil
}

func doNet(ctx context.Context, s *session, o opts, _ *call, r *reply) error {
	t, err := s.page()
	if err != nil {
		return err
	}
	t.mu.Lock()
	reqs, gone := append([]*netReq{}, t.net...), t.netGone
	t.mu.Unlock()
	if len(o.pos) == 1 {
		n, err := strconv.Atoi(o.pos[0])
		if n -= gone; err != nil || n < 1 || n > len(reqs) {
			return failf(exitUsage, "there is no request %s; `handwheel net` lists %d to %d", o.pos[0], gone+1, gone+len(reqs))
		}
		q := reqs[n-1]
		t.mu.Lock()
		r.Text = strings.TrimSpace(fmt.Sprintf("%q %s %s", q.method, firstOf(strings.TrimPrefix(q.err, "net::"), strconv.Itoa(q.status)), sealed(q.tls, q.kex)))
		t.mu.Unlock()
		var b struct {
			Body          string
			Base64Encoded bool
		}
		for _, sid := range t.sessions() {
			if err = t.b.call(ctx, sid, "Network.getResponseBody", map[string]any{"requestId": reqs[n-1].id}, &b); err == nil {
				break
			}
		}
		if err != nil {
			r.Text += "; the browser kept no body"
			return nil
		}
		if b.Base64Encoded {
			r.Text += fmt.Sprintf(", a binary body of about %d bytes", len(b.Body)*3/4)
			return nil
		}
		r.Page = b.Body
		return nil
	}
	var out []string
	s.mu.Lock()
	blocked := maps.Clone(s.seen)
	s.mu.Unlock()
	t.mu.Lock()
	for i, q := range reqs {
		bad := (q.err != "" && !q.saved) || q.status >= 400
		if o.has("failed") && !bad {
			continue
		}
		state := firstOf(strings.TrimPrefix(q.err, "net::"), strconv.Itoa(q.status))
		if why := blocked[hostOf(q.url)]; why != "" && q.err != "" {
			state = "blocked (" + why + ")"
		} else if q.saved {
			state = "downloaded"
		} else if q.status == 0 && q.err == "" {
			state = "pending"
		}
		ms := ""
		if q.end > q.start {
			ms = fmt.Sprintf(" %.0fms", (q.end-q.start)*1000)
		}
		out = append(out, fmt.Sprintf("%d %s %s %s %s%s", gone+i+1, q.method, state, strings.ToLower(q.kind), clip(q.url, 200), ms))
	}
	t.mu.Unlock()
	r.Page, r.Text = strings.Join(out, "\n"), fmt.Sprintf("%d requests", len(out))
	if gone > 0 {
		r.Text += fmt.Sprintf("; %d older ones dropped", gone)
	}
	return nil
}

// sealed says how a response was protected on its way, and whether traffic
// recorded today stays secret from a quantum computer built later.
func sealed(tls, kex string) string {
	if tls == "" {
		return "not encrypted, or from a cache"
	}
	if strings.Contains(kex, "MLKEM") {
		return tls + " " + kex + ", quantum safe key exchange"
	}
	return tls + " " + kex + ", key exchange not quantum safe: the server or the browser offers none"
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

func doEmulate(ctx context.Context, s *session, o opts, _ *call, _ *reply) error {
	t, err := s.page()
	if err != nil {
		return err
	}
	t.mu.Lock()
	e := t.emu
	t.mu.Unlock()
	if o.has("reset") {
		e = emulation{}
	} else if len(o.flag) == 0 {
		return failf(exitUsage, "usage: handwheel %s", verbs["emulate"].use)
	}
	if v, ok := o.flag["size"]; ok {
		if n, err := fmt.Sscanf(v+"|", "%dx%d|", &e.W, &e.H); n != 2 || err != nil || e.W < 1 || e.H < 1 || e.W > 10000 || e.H > 10000 {
			return failf(exitUsage, "--size takes <width>x<height>, 1 to 10000 each; got %s", v)
		}
	}
	for _, x := range []struct {
		name  string
		least float64
		to    *float64
	}{{"dpr", 0.5, &e.DPR}, {"cpu", 1, &e.CPU}} { // a page can be slowed, never hurried
		if v, ok := o.flag[x.name]; ok {
			n, err := strconv.ParseFloat(v, 64)
			if err != nil || !(n >= x.least && n <= 20) {
				return failf(exitUsage, "--%s takes a number from %g to 20; got %s", x.name, x.least, v)
			}
			*x.to = n
		}
	}
	if v, ok := o.flag["geo"]; ok {
		if n, err := fmt.Sscanf(v+"|", "%f,%f|", &e.Lat, &e.Lon); n != 2 || err != nil || math.Abs(e.Lat) > 90 || math.Abs(e.Lon) > 180 {
			return failf(exitUsage, "--geo takes <latitude>,<longitude> such as 52.52,13.40; got %s", v)
		}
		e.Geo = true
	}
	if v, ok := o.flag["net"]; ok {
		if _, known := lines[v]; !known {
			return failf(exitUsage, "--net takes 3g or 4g; got %s", v)
		}
		e.Net = v
	}
	e.Locale, e.Zone, e.Agent = firstOf(o.flag["locale"], e.Locale), firstOf(o.flag["timezone"], e.Zone), firstOf(o.flag["agent"], e.Agent)
	if e.Locale != "" || e.Zone != "" { // the browser takes a name that does not exist without a word
		if err := t.apart(ctx, "new Intl.DateTimeFormat("+quoted(firstOf(e.Locale, "en"))+", {timeZone: "+quoted(firstOf(e.Zone, "UTC"))+"}), true", nil); errors.As(err, new(*jsError)) {
			return failf(exitUsage, "there is no such language or timezone; they look like de-DE and Europe/Berlin")
		}
	}
	if o.has("dark") {
		e.Scheme = "dark"
	}
	if o.has("light") {
		e.Scheme = "light"
	}
	e.Mobile = e.Mobile || o.has("mobile")
	e.ReduceMotion = e.ReduceMotion || o.has("reduced-motion")
	e.Offline = e.Offline || o.has("offline")
	return t.emulate(ctx, e)
}

func doTabs(_ context.Context, s *session, _ opts, _ *call, r *reply) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for i, t := range s.tabs {
		t.mu.Lock()
		mark := " "
		if t == s.active {
			mark = "*"
		}
		out = append(out, fmt.Sprintf("%s%d %s %q", mark, i+1, clip(t.url, 200), clip(t.title, 100)))
		t.mu.Unlock()
	}
	r.Page = strings.Join(out, "\n")
	return nil
}

func doTab(_ context.Context, s *session, o opts, _ *call, _ *reply) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, err := strconv.Atoi(o.pos[0])
	if err != nil || n < 1 || n > len(s.tabs) {
		return failf(exitUsage, "there is no tab %s; this session has %d", o.pos[0], len(s.tabs))
	}
	s.active = s.tabs[n-1]
	return nil
}

func doClose(_ context.Context, s *session, _ opts, _ *call, _ *reply) error {
	t, err := s.page()
	if err != nil {
		return err
	}
	s.closeTab(t)
	return nil
}

func (s *session) closeTab(t *tab) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	t.b.call(ctx, "", "Target.closeTarget", map[string]any{"targetId": t.id}, nil) //nolint:errcheck // a crashed tab is dropped below either way
	s.dropTab(t)
}

func doHistory(by int) func(context.Context, *session, opts, *call, *reply) error {
	return func(ctx context.Context, s *session, o opts, _ *call, _ *reply) error {
		return act(ctx, s, o, func(t *tab) error { return t.moved(ctx, func() error { return t.history(ctx, by) }) })
	}
}

// moved runs a command that must change the page, and waits for it to begin to.
func (t *tab) moved(ctx context.Context, do func() error) error {
	t.mu.Lock()
	navs, at := t.navs, t.url
	t.mu.Unlock()
	if err := do(); err != nil {
		return err
	}
	c, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := t.until(c, func() bool { return t.navs != navs || t.url != at }); err != nil && ctx.Err() == nil && c.Err() != nil {
		t.note("the page has not moved yet")
		return nil
	} else if err != nil {
		return err
	}
	t.finish(ctx, t.usable)
	return ctx.Err()
}

func (t *tab) history(ctx context.Context, by int) error {
	var h struct {
		CurrentIndex int
		Entries      []struct{ ID int }
	}
	if err := t.call(ctx, "Page.getNavigationHistory", nil, &h); err != nil {
		return err
	}
	i := h.CurrentIndex + by
	if i < 0 || i >= len(h.Entries) {
		return failf(exitUsage, "there is nothing to go to that way")
	}
	return t.call(ctx, "Page.navigateToHistoryEntry", map[string]any{"entryId": h.Entries[i].ID}, nil)
}

func doReload(ctx context.Context, s *session, o opts, _ *call, _ *reply) error {
	return act(ctx, s, o, func(t *tab) error { return t.moved(ctx, func() error { return t.call(ctx, "Page.reload", nil, nil) }) })
}

func doAsk(ctx context.Context, s *session, o opts, _ *call, r *reply) error {
	what := ""
	if len(o.pos) == 1 {
		what = strings.TrimSpace(o.pos[0])
	}
	if len(what) > 4000 { // refused, not cut: the part left out could be the one that matters
		return failf(exitUsage, "that is %d bytes; say it in 4000 at most", len(what))
	}
	if what == "" {
		s.mu.Lock()
		human := s.human
		s.mu.Unlock()
		if !human {
			return failf(exitUsage, "nobody is driving but you; say what the person should do")
		}
	}
	if err := s.request(ctx, what); err != nil {
		return err
	}
	r.Text = "the person handed it back"
	return nil
}
