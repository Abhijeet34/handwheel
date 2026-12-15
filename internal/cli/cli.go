// Package cli is the thin client an agent runs. It may run inside the agent's sandbox:
// it reads and writes the agent's files, and asks the host for everything else.
package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/Abhijeet34/handwheel/internal/api"
	"github.com/Abhijeet34/handwheel/internal/service"
	"github.com/Abhijeet34/handwheel/internal/signin"
)

// Program is what the client needs from the binary it is part of. The host is handed in,
// so that the client does not hold the code that drives a browser.
type Program struct {
	Version string
	Host    func(inherited bool, allow string) error
}

type client struct {
	session  string
	json     bool
	out, err io.Writer
}

// Run carries out one command line and returns its exit code.
func (p Program) Run(args []string, in io.Reader, out, errw io.Writer) int {
	c := &client{session: api.FirstOf(os.Getenv("HANDWHEEL_SESSION"), os.Getenv("CLAUDE_CODE_SESSION_ID"), "default"), out: out, err: errw}
	var rest []string
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--json":
			c.json = true
		case args[i] == "--session" && i+1 < len(args):
			i++
			c.session = args[i]
		case args[i] == "--":
			rest = append(rest, args[i:]...)
			i = len(args)
		default:
			rest = append(rest, args[i])
		}
	}
	if len(rest) == 0 {
		fmt.Fprint(out, help)
		return api.ExitUsage
	}
	say := func(err error) int {
		fmt.Fprintln(errw, "handwheel:", err)
		var f *api.Fail
		if errors.As(err, &f) {
			return f.Code
		}
		return api.ExitBug
	}
	if _, ok := api.Commands[rest[0]]; (ok || Hosts[rest[0]] != "") && len(rest) > 1 && (rest[1] == "--help" || rest[1] == "-h") {
		return explain(out, errw, rest[0])
	}
	switch rest[0] {
	case "help", "--help", "-h":
		if len(rest) > 1 {
			return explain(out, errw, rest[1])
		}
		fmt.Fprint(out, help)
		return 0
	case "version", "--version":
		fmt.Fprintln(out, "handwheel", p.Version)
		return 0
	case "host":
		o, err := api.Parse(rest[1:], map[string]bool{"launchd": false, "allow": true})
		if err == nil {
			err = p.Host(o.Has("launchd"), api.FirstOf(o.Flag["allow"], os.Getenv("HANDWHEEL_ALLOW")))
		}
		if err != nil {
			return say(err)
		}
		return 0
	case "install":
		if err := service.Install(out); err != nil {
			return say(err)
		}
		return 0
	case "uninstall":
		if err := service.Uninstall(out); err != nil {
			return say(err)
		}
		return 0
	case "stop":
		return c.stop(len(rest) > 1 && rest[1] == "--force")
	case "status":
		return c.status()
	case "console":
		res, err := request(http.MethodPost, "/v1/console", nil, true)
		if err != nil {
			return say(err)
		}
		defer res.Body.Close()
		if b, _ := io.ReadAll(res.Body); res.StatusCode != http.StatusOK {
			return say(errors.New(strings.TrimSpace(string(b))))
		}
		fmt.Fprintln(out, "ok the console is open in the person's browser")
		return 0
	case "forget":
		if len(rest) != 2 {
			return say(api.Failf(api.ExitUsage, "usage: handwheel forget <site>"))
		}
		if err := signin.Forget(api.SiteOf("https://" + rest[1])); errors.Is(err, fs.ErrNotExist) {
			return say(api.Failf(api.ExitUsage, "no sign-in is kept for %s", rest[1]))
		} else if err != nil {
			return say(api.Failf(api.ExitBug, "the sign-in for %s is still kept: %v", rest[1], err))
		}
		fmt.Fprintln(out, "ok forgotten")
		return 0
	case "run":
		return c.batch(rest[1:], in)
	}
	return c.one(rest)
}

// one sends a command and prints its result.
func (c *client) one(args []string) int {
	req := api.Call{Session: c.session, Args: args}
	var dest string
	var against []byte
	var err error
	// This side touches the caller's files, so a sandboxed agent reads and writes
	// only what its own sandbox allows.
	switch {
	case args[0] == "upload" && len(args) > 2:
		o, err := api.Parse(args[1:], api.Commands["upload"].Flags)
		if err != nil {
			return c.print(args, &api.Reply{Code: api.ExitUsage, Text: err.Error()})
		}
		for _, p := range o.Pos[min(1, len(o.Pos)):] {
			b, err := os.ReadFile(p)
			if err != nil {
				return c.print(args, &api.Reply{Code: api.ExitUsage, Text: err.Error()})
			}
			req.Files = append(req.Files, api.Upload{Name: filepath.Base(p), Data: b})
		}
	case args[0] == "script" && len(args) > 1 && !strings.HasPrefix(args[1], "-"):
		dest = args[1]
		req.Args = []string{"script"}
		if st, err := os.Stat(filepath.Dir(dest)); err != nil || !st.IsDir() {
			return c.print(args, &api.Reply{Code: api.ExitUsage, Text: "there is no folder " + filepath.Dir(dest)})
		}
	case args[0] == "shot" || args[0] == "save":
		if v, ok := api.Commands[args[0]]; ok {
			if o, err := api.Parse(args[1:], v.Flags); err == nil && len(o.Pos) == v.Max {
				dest = o.Pos[v.Max-1]
				if was := o.Flag["against"]; was != "" { // read first, as it may be the file this one replaces
					if filepath.Ext(dest) != ".png" {
						return c.print(args, &api.Reply{Code: api.ExitUsage, Text: "--against compares .png files; give this one that ending"})
					}
					if against, err = os.ReadFile(was); err != nil {
						return c.print(args, &api.Reply{Code: api.ExitUsage, Text: err.Error()})
					}
				}
				if st, err := os.Stat(filepath.Dir(dest)); err != nil || !st.IsDir() {
					return c.print(args, &api.Reply{Code: api.ExitUsage, Text: "there is no folder " + filepath.Dir(dest)})
				}
			}
		}
	}
	body, err := json.Marshal(req)
	if err != nil {
		return c.print(args, &api.Reply{Code: api.ExitBug, Text: err.Error()})
	}
	res, err := request(http.MethodPost, "/v1/run", body, true)
	if err != nil {
		code := api.ExitBug
		var f *api.Fail
		if errors.As(err, &f) {
			code = f.Code
		}
		return c.print(args, &api.Reply{Code: code, Text: err.Error()})
	}
	defer res.Body.Close()
	var r api.Reply
	if err := json.NewDecoder(res.Body).Decode(&r); err != nil {
		return c.print(args, &api.Reply{Code: api.ExitHost, Text: "the host stopped while answering; run the command again"})
	}
	differs := ""
	if r.Code == 0 && against != nil {
		if differs, err = compare(against, r.File); err != nil {
			return c.print(args, &api.Reply{Code: api.ExitUsage, Text: err.Error()})
		}
		differs = "; " + differs
	}
	if r.Code == 0 && dest != "" && args[0] == "script" {
		r.File, r.Text, r.Page = []byte(r.Page+"\n"), dest+" "+r.Text, ""
	}
	if r.Code == 0 && dest != "" {
		if err := writeFile(dest, r.File); err != nil {
			return c.print(args, &api.Reply{Code: api.ExitUsage, Text: err.Error()})
		}
		if args[0] != "script" {
			r.Text = fmt.Sprintf("%s %d bytes%s", dest, len(r.File), differs)
		}
	}
	r.File = nil
	return c.print(args, &r)
}
