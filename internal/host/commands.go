package host

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Abhijeet34/handwheel/internal/api"
)

// runs is what each command does.
var runs map[string]func(ctx context.Context, s *session, o api.Options, c *api.Call, r *api.Reply) error

func init() { // not a literal, because a command may look up its own usage line
	runs = map[string]func(ctx context.Context, s *session, o api.Options, c *api.Call, r *api.Reply) error{
		"open":    doOpen,
		"snap":    doSnap,
		"text":    doText,
		"click":   doClick,
		"fill":    doFill,
		"type":    doType,
		"press":   doPress,
		"drag":    doDrag,
		"hover":   doHover,
		"check":   doCheck(true),
		"uncheck": doCheck(false),
		"scroll":  doScroll,
		"wait":    doWait,
		"eval":    doEval,
		"shot":    doShot,
		"upload":  doUpload,
		"save":    doSave,
		"log":     doLog,
		"net":     doNet,
		"emulate": doEmulate,
		"mock":    doMock,
		"cookies": doCookies,
		"css":     doCSS,
		"script":  doScript,
		"html":    doHTML,
		"data":    doData,
		"perf":    doPerf,
		"audit":   doAudit,
		"tabs":    doTabs,
		"tab":     doTab,
		"close":   doClose,
		"back":    doHistory(-1),
		"forward": doHistory(1),
		"reload":  doReload,
		"ask":     doAsk,
	}
}

// do runs one command line against a session and reports it.
func (s *session) do(parent context.Context, c *api.Call) (r api.Reply) {
	start := time.Now()
	line := strings.Join(quoteAll(c.Args), " ")
	if len(c.Args) == 0 {
		return api.Reply{Code: api.ExitUsage, Text: "no command"}
	}
	v, ok := api.Commands[c.Args[0]]
	if !ok {
		var with []string
		for name, v := range api.Commands {
			if _, has := v.Flags[c.Args[0]]; has {
				with = append(with, name)
			}
		}
		if slices.Sort(with); with != nil {
			return api.Reply{Code: api.ExitUsage, Text: fmt.Sprintf("there is no command %s; --%s is an option of %s", c.Args[0], c.Args[0], strings.Join(with, ", "))}
		}
		return api.Reply{Code: api.ExitUsage, Text: "there is no command " + c.Args[0] + "; `handwheel help` lists them"}
	}
	o, err := api.Parse(c.Args[1:], v.Flags)
	if err == nil && (len(o.Pos) < v.Min || len(o.Pos) > v.Max) {
		err = api.Failf(api.ExitUsage, "usage: handwheel %s", v.Use)
	}
	limit := v.Limit
	if t := o.Flag["timeout"]; err == nil && t != "" {
		if limit, err = duration(t); err != nil {
			err = api.Failf(api.ExitUsage, "--timeout takes a time such as 5s or 500ms, up to 1h; got %s", t)
		}
	}
	maxOut := 24000
	if m := o.Flag["max"]; err == nil && m != "" {
		if maxOut, err = strconv.Atoi(m); err != nil || maxOut < 100 || maxOut > 1_000_000 {
			err = api.Failf(api.ExitUsage, "--max takes a number of bytes from 100 to 1000000; got %s", m)
		}
	}
	if err != nil {
		return api.Reply{Code: s.asFail(err, nil).Code, Text: err.Error()}
	}
	select {
	case s.op <- struct{}{}:
		defer func() { <-s.op }()
	case <-parent.Done():
		return api.Reply{Code: api.ExitTimeout, Text: "the caller left before its turn"}
	}
	start = time.Now()
	// The caller's own context: a command whose caller was killed stops with it.
	ctx, cancel := context.WithTimeout(parent, limit)
	defer cancel()
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return api.Reply{Code: api.ExitHost, Text: "this session ended; `handwheel open <url>` starts another"}
	}
	if s.human && c.Args[0] != "ask" {
		s.mu.Unlock()
		return api.Reply{Code: api.ExitHuman, Text: "a person is driving; `handwheel ask` with no words waits until they hand it back"}
	}
	for clean := s.clean; clean != nil && c.Args[0] != "ask"; clean = s.clean { // the pages may still be opening again after a person
		s.mu.Unlock()
		select {
		case <-clean:
		case <-ctx.Done():
			return api.Reply{Code: api.ExitTimeout, Text: "the pages are still opening again after a person drove; run it again"}
		}
		s.mu.Lock()
		if s.human {
			s.mu.Unlock()
			return api.Reply{Code: api.ExitHuman, Text: "a person is driving; `handwheel ask` with no words waits until they hand it back"}
		}
		if s.clean == clean {
			break
		}
	}
	if s.ended {
		s.mu.Unlock()
		return api.Reply{Code: api.ExitHost, Text: "this session ended; `handwheel open <url>` starts another"}
	}
	if c.Args[0] != "ask" {
		s.stop = cancel
	}
	s.busy, s.last = true, time.Now()
	before, turns := s.active, s.turns
	var late []string // what pages did since the last command: told, but not this one's outcome
	if before != nil {
		before.mu.Lock()
		late, before.notes = before.notes, nil
		before.mu.Unlock()
	}
	s.mu.Unlock()
	s.changed()
	done := s.step(ctx, c.Args, o)
	if o.Has("changed") && c.Args[0] != "snap" {
		err = s.changing(ctx, &r, func() error { return runs[c.Args[0]](ctx, s, o, c, &r) })
	} else {
		err = runs[c.Args[0]](ctx, s, o, c, &r)
	}
	if err != nil && ctx.Err() != nil && !errors.As(err, new(*api.Fail)) {
		err = ctx.Err()
	}
	s.mu.Lock()
	human := s.human
	taken := (human || s.turns != turns) && c.Args[0] != "ask" // they may have handed it back already
	s.busy, s.stop, s.last = false, nil, time.Now()
	t := s.active
	s.mu.Unlock()
	if taken { // even done: what it read may be what the person was shown
		err = errTaken
	}
	if err != nil {
		x := s.asFail(err, t)
		r.Code, r.Text = x.Code, x.Msg
		if js := (*jsError)(nil); errors.As(err, &js) {
			r.Page = api.Clip(js.text, 4000) // the page's words, so marked as such
		}
		// What the page was saying when a person took over may be what they typed.
		if taken {
			r.Page, r.File = "", nil
		}
	}
	if t != nil && r.Code != api.ExitCrashed && !human {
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
	// Asked again, and held: reading the title took a moment, and where a person is, and
	// what the page says to them, is theirs from the moment they take over.
	s.mu.Lock()
	human = s.human
	for _, x := range []*tab{before, t} {
		if human {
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
	s.mu.Unlock()
	for _, n := range r.Notes {
		// Not done: the page asked first. An agent that reads "ok" would believe it was.
		if r.Code == 0 && !reads[c.Args[0]] && strings.Contains(n, " dialog dismissed: ") {
			r.Code, r.Text = api.ExitBug, "the page asked a question and was told no, so it has not been agreed to; --accept agrees"
		}
	}
	if !human {
		s.mu.Lock()
		r.Notes = append(append(s.comments, late...), r.Notes...)
		s.comments = nil
		s.mu.Unlock()
	}
	if want, ok := o.Flag["find"]; ok && r.Code == 0 {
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
		end := ""
		if (c.Args[0] == "log" || c.Args[0] == "net") && len(o.Pos) == 0 { // the latest is what was asked about
			r.Page, end = strings.ToValidUTF8(r.Page[len(r.Page)-maxOut:], ""), " and the oldest lines left out"
			if i := strings.IndexByte(r.Page, '\n'); i >= 0 && i < maxOut/2 {
				r.Page = r.Page[i+1:]
			}
		} else {
			r.Page = strings.ToValidUTF8(r.Page[:maxOut], "")
			if i := strings.LastIndexByte(r.Page, '\n'); i > maxOut/2 { // half a line would read as a whole one
				r.Page = r.Page[:i]
			}
		}
		narrow := "ask for less"
		if _, ok := v.Flags["find"]; ok {
			narrow = "--find <words> narrows it"
		}
		r.Notes = append(r.Notes, fmt.Sprintf("cut at %d bytes%s; %s, or raise --max", maxOut, end, narrow))
	}
	if !taken {
		done(&r)
	}
	r.MS = time.Since(start).Milliseconds()
	if c.Args[0] != "ask" {
		s.record("verb", s.redact(c.Args[0], o, line, &r), "", r.Code == 0, r.MS)
	}
	s.changed()
	return r
}

// redact keeps a typed password out of the log a person, or a screen share, sees.
func (s *session) redact(name string, o api.Options, line string, r *api.Reply) string {
	if name == "fill" && r.Code != 0 { // nothing said whether it was a password
		return fmt.Sprintf("fill %s (%d characters)", quoteAll(o.Pos[:1])[0], len([]rune(o.Pos[1])))
	}
	if name == "open" {
		at, err := address(o.Pos[0])
		if err != nil {
			return "open (not an address)"
		}
		return strings.Replace(line, quoteAll(o.Pos[:1])[0], quoteAll([]string{bare(at)})[0], 1)
	}
	if name == "type" {
		return fmt.Sprintf("type (%d characters)", len([]rune(o.Pos[0])))
	}
	if name == "fill" {
		return "fill " + strings.Join(s.without(o.Pos, func(v string) string { return fmt.Sprintf("(%d characters)", len([]rune(v))) }), " ")
	}
	return line
}

// without is the words of the last fill, quoted, with something else for each that went into
// a password field.
func (s *session) without(words []string, other func(string) string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := quoteAll(words)
	for i := range out {
		if s.secret[i] {
			out[i] = other(words[i])
		}
	}
	return out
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

func doAsk(ctx context.Context, s *session, o api.Options, _ *api.Call, r *api.Reply) error {
	what := ""
	if len(o.Pos) == 1 {
		what = strings.TrimSpace(o.Pos[0])
	}
	if len(what) > 4000 { // refused, not cut: the part left out could be the one that matters
		return api.Failf(api.ExitUsage, "that is %d bytes; say it in 4000 at most", len(what))
	}
	if what == "" {
		s.mu.Lock()
		human := s.human
		s.mu.Unlock()
		if !human {
			return api.Failf(api.ExitUsage, "nobody is driving but you; say what the person should do")
		}
	}
	if err := s.request(ctx, what); err != nil {
		return err
	}
	r.Text = "the person handed it back"
	return nil
}
