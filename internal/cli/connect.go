package cli

import (
	"bytes"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Abhijeet34/handwheel/internal/api"
)

var httpClient = &http.Client{Transport: &http.Transport{Proxy: nil}}

// The host answers this at once, whatever it is doing; silence is something else.
var helloClient = &http.Client{Transport: httpClient.Transport, Timeout: 3 * time.Second}

// knows says whether what holds the port is this user's host. Nothing of the command is
// sent to it before: a program that took the port would get files and passwords.
func knows(token string) (bool, error) {
	challenge := api.Secret()
	res, err := helloClient.Get(fmt.Sprintf("http://127.0.0.1:%d/v1/hello?challenge=%s", api.Port(), challenge))
	if err != nil {
		return false, err
	}
	defer res.Body.Close()
	said, err := io.ReadAll(io.LimitReader(res.Body, 100))
	return err == nil && token != "" && hmac.Equal(said, []byte(api.Proof(token, challenge))), err
}

// request asks the host, and starts one if none is there and start allows it: to ask
// after a host that is stopping must not bring up the next.
func request(method, path string, body []byte, start bool) (*http.Response, error) {
	started := false
	deadline := time.Now().Add(5 * time.Second)
	for {
		token, _ := os.ReadFile(filepath.Join(api.StateDir(), "token")) //nolint:errcheck // a missing token reads as a wrong one, handled below
		known, err := knows(string(token))
		if err == nil && known {
			req, err := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", api.Port(), path), bytes.NewReader(body))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Authorization", "Bearer "+string(token))
			res, err := httpClient.Do(req)
			if errors.Is(err, syscall.ECONNREFUSED) && time.Now().Before(deadline) {
				continue // it stopped between the two
			}
			if err != nil {
				return nil, api.Failf(api.ExitHost, "the host did not answer: %v", err)
			}
			return res, nil
		}
		if err == nil {
			// launchd starts the host on the first connection, which then writes the token.
			if time.Now().After(deadline) {
				return nil, api.Failf(api.ExitHost, "port %d is held by something that does not know this user's token", api.Port())
			}
		} else if !errors.Is(err, syscall.ECONNREFUSED) {
			return nil, api.Failf(api.ExitHost, "the host did not answer: %v", err)
		} else if !start {
			return nil, api.Failf(api.ExitHost, "the host is not running")
		} else if !started {
			started = true
			if err := spawn(); err != nil {
				return nil, err
			}
		} else if time.Now().After(deadline) {
			log, _ := os.ReadFile(filepath.Join(api.StateDir(), "host.log"))
			lines := strings.Split(strings.TrimSpace(string(log)), "\n")
			return nil, api.Failf(api.ExitHost, "%s", strings.TrimPrefix(api.FirstOf(lines[len(lines)-1], "the host did not start"), "handwheel: "))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// spawn starts a host that outlives this command. Inside an agent's sandbox it
// cannot, and the once-installed host is the way in.
func spawn() error {
	blocked := api.Failf(api.ExitHost, "%s", api.NeedsInstall)
	if err := os.MkdirAll(api.StateDir(), 0o700); err != nil {
		return blocked
	}
	log, err := os.OpenFile(filepath.Join(api.StateDir(), "host.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return blocked
	}
	defer log.Close()
	self, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(self, "host")
	cmd.Dir, cmd.Stdout, cmd.Stderr = "/", log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func (c *client) fetchStatus() (pid int, sessions []api.Session, browsers []string, others int, err error) {
	res, err := request(http.MethodGet, "/v1/status?"+url.Values{"session": {c.session}}.Encode(), nil, false)
	if err != nil {
		return 0, nil, nil, 0, err
	}
	defer res.Body.Close()
	var v struct {
		PID      int
		Sessions []api.Session
		Browsers []string
		Others   int
	}
	err = json.NewDecoder(res.Body).Decode(&v)
	return v.PID, v.Sessions, v.Browsers, v.Others, err
}

func (c *client) status() int {
	if !api.Running() {
		fmt.Fprintln(c.out, "ok the host is not running; `handwheel open <url>` starts it")
		return 0
	}
	pid, sessions, browsers, others, err := c.fetchStatus()
	if err != nil {
		fmt.Fprintln(c.err, "handwheel:", err)
		return api.ExitHost
	}
	for i := range sessions {
		for j := range sessions[i].Tabs {
			t := &sessions[i].Tabs[j]
			t.URL, t.Title = visible(t.URL), visible(t.Title)
		}
	}
	if c.json {
		json.NewEncoder(c.out).Encode(map[string]any{"pid": pid, "sessions": sessions, "others": others, "browsers": browsers}) //nolint:errcheck // as in print
		return 0
	}
	fmt.Fprintf(c.out, "ok host %d, browser %s\n", pid, api.FirstOf(strings.Join(browsers, ", "), "not started"))
	if others > 0 {
		fmt.Fprintf(c.out, "%d other sessions\n", others)
	}
	for _, s := range sessions {
		at := "no page"
		for _, t := range s.Tabs {
			if t.Active {
				at = api.Clip(oneLine(t.URL), 100)
			}
		}
		mine := " "
		if s.Name == c.session {
			mine = "*"
		}
		fmt.Fprintf(c.out, "%s%s %s, %s driving, %d tabs, %s\n", mine, s.Name, s.Mode, map[string]string{"agent": "agent", "human": "person"}[s.Holder], len(s.Tabs), at)
	}
	return 0
}

// stop asks the host to end. It goes through the host, not a signal, because a
// sandbox forbids signalling a process it did not start.
func (c *client) stop(force bool) int {
	if !api.Running() {
		fmt.Fprintln(c.out, "ok the host was not running")
		return 0
	}
	q := url.Values{"session": {c.session}}
	if force {
		q.Set("force", "1")
	}
	res, err := request(http.MethodPost, "/v1/stop?"+q.Encode(), nil, false)
	if err != nil {
		fmt.Fprintln(c.err, "handwheel:", err)
		return api.ExitHost
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		fmt.Fprintln(c.err, "handwheel:", strings.TrimSpace(string(b)))
		return api.ExitHost
	}
	// Done means gone: the next command must not race a host that is closing.
	pid := strings.TrimSpace(string(b))
	for n := range 100 {
		if !api.Running() {
			break
		}
		if now, _, _, _, err := c.fetchStatus(); err != nil || strconv.Itoa(now) != pid {
			break
		}
		time.Sleep(100 * time.Millisecond)
		if n == 99 {
			fmt.Fprintln(c.err, "handwheel: the host is still closing its browsers; `handwheel status` says when it has gone")
			return api.ExitHost
		}
	}
	fmt.Fprintln(c.out, "ok stopped")
	return 0
}
