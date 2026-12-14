package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// A person may keep a sign-in, so that they type a password once and not once for
// each session. Only the console can keep one; any session may then use it.

const signinKept = 30 * 24 * time.Hour

type signin struct {
	Host    string
	Kept    time.Time
	Cookies []map[string]any
	Storage map[string]map[string]string // origin -> its local storage
}

func signinDir() string { return filepath.Join(stateDir(), "signins") }

// signinKey is the key the files are sealed with. It lives in the login keychain,
// which an agent's sandbox keeps closed, and not beside what it opens. It goes to
// the security tool by standard input: any process may list another's arguments.
var signinKey = func(ctx context.Context, create bool) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second) // a locked keychain may wait for a person
	defer cancel()
	if runtime.GOOS != "darwin" {
		return nil, errors.New("keeping a sign-in needs the macOS keychain")
	}
	read := func() ([]byte, error) {
		out, err := exec.CommandContext(ctx, "/usr/bin/security", "find-generic-password", "-a", "handwheel", "-s", "handwheel sign-ins", "-w").Output()
		if err != nil {
			return nil, errors.New("the keychain did not give the key to the kept sign-ins")
		}
		return hex.DecodeString(strings.TrimSpace(string(out)))
	}
	k, err := read()
	if err == nil || !create {
		return k, err
	}
	fresh := make([]byte, 32)
	rand.Read(fresh) //nolint:errcheck // it never fails
	cmd := exec.CommandContext(ctx, "/usr/bin/security", "-i")
	cmd.Stdin = strings.NewReader(fmt.Sprintf("add-generic-password -a handwheel -s \"handwheel sign-ins\" -w %x\n", fresh))
	cmd.Run() //nolint:errcheck // reading it back is the test
	return read()
}

func sealer(ctx context.Context, create bool) (cipher.AEAD, error) {
	k, err := signinKey(ctx, create)
	if err != nil {
		return nil, err
	}
	b, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(b)
}

// signinFile holds a host's sign-in. The name is hex: a host is not always a safe file name.
func signinFile(host string) string {
	return filepath.Join(signinDir(), fmt.Sprintf("%x", host))
}

type keptState struct {
	Host string `json:"host"`
	Kept int64  `json:"kept"`
}

// kept lists the sign-ins on disk, and removes those past their time.
func kept() []keptState {
	list := []keptState{}
	files, _ := os.ReadDir(signinDir()) //nolint:errcheck // none kept yet
	for _, f := range files {
		host, err := hex.DecodeString(f.Name())
		st, err2 := f.Info()
		if err != nil || err2 != nil {
			continue
		}
		if time.Since(st.ModTime()) > signinKept {
			forget(string(host)) //nolint:errcheck // it is refused when read, too
			continue
		}
		list = append(list, keptState{string(host), st.ModTime().UnixMilli()})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Host < list[j].Host })
	return list
}

// keptFor is the kept sign-in that serves a host: its own, or one of the same family,
// as github.com is for gist.github.com.
func keptFor(host string) string {
	best := ""
	for _, k := range kept() {
		if k.Host == host {
			return host
		}
		if strings.HasSuffix(host, "."+k.Host) || strings.HasSuffix(k.Host, "."+host) {
			best = k.Host
		}
	}
	return best
}

func forget(host string) error { return os.Remove(signinFile(host)) }

// family says whether two hosts are one, or one is a subdomain of the other. What a
// site stores for another family, such as the bank in the next tab, is not its sign-in.
func family(a, b string) bool {
	a, b = cleanHost(strings.TrimPrefix(a, ".")), cleanHost(strings.TrimPrefix(b, "."))
	return a == b || strings.HasSuffix(a, "."+b) || strings.HasSuffix(b, "."+a)
}

// only keeps what belongs to a host's family.
func (in signin) only(host string) signin {
	u := url.URL{Host: host}
	host = u.Hostname()
	out := signin{Host: in.Host, Kept: in.Kept, Storage: map[string]map[string]string{}}
	for _, c := range in.Cookies {
		if d, _ := c["domain"].(string); family(d, host) {
			out.Cookies = append(out.Cookies, c)
		}
	}
	for at, all := range in.Storage {
		if u, err := url.Parse(at); err == nil && family(u.Hostname(), host) {
			out.Storage[at] = all
		}
	}
	return out
}

// carry reads what signs a session in: its cookies, and the local storage of the
// pages it has open. One that does not answer is left out, and named.
func (s *session) carry(ctx context.Context) (signin, []string, error) {
	s.mu.Lock()
	b, id, tabs := s.b, s.ctxID, append([]*tab{}, s.tabs...)
	s.mu.Unlock()
	got := signin{Storage: map[string]map[string]string{}}
	var silent []string
	if b == nil {
		return got, nil, errBrowserGone
	}
	if err := b.call(ctx, "", "Storage.getCookies", map[string]any{"browserContextId": id}, &got); err != nil {
		return got, nil, err
	}
	for _, t := range tabs {
		at := t.origin()
		if at == nil {
			continue
		}
		var all map[string]string
		c, cancel := context.WithTimeout(ctx, time.Second)
		err := t.apart(c, "location.origin === "+quoted(at[0])+" ? {...localStorage} : {}", &all)
		cancel()
		if err != nil {
			silent = append(silent, at[0])
		} else if len(all) > 0 {
			got.Storage[at[0]] = all
		}
	}
	return got, silent, nil
}

func quoted(s string) string { b, _ := json.Marshal(s); return string(b) }

// apart evaluates in a world of its own, where the page's scripts cannot answer instead.
func (t *tab) apart(ctx context.Context, expr string, out any) error {
	t.mu.Lock()
	frame := t.frame
	t.mu.Unlock()
	var w struct{ ExecutionContextID int }
	if err := t.call(ctx, "Page.createIsolatedWorld", map[string]any{"frameId": frame, "worldName": "handwheel"}, &w); err != nil {
		return err
	}
	var r evalReply
	if err := t.call(ctx, "Runtime.evaluate", map[string]any{"contextId": w.ExecutionContextID, "expression": expr, "returnByValue": true, "awaitPromise": true}, &r); err != nil {
		return err
	}
	if err := r.err(); err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(r.Result.Value, out)
}

// lend gives a session the cookies and storage of another. The storage is written as
// the page being opened starts; the caller ends that once it has, because a site
// empties its storage to sign out, and must not find it filled again.
func (t *tab) lend(ctx context.Context, in signin) (end func(), err error) {
	end = func() {}
	if len(in.Cookies) > 0 {
		t.s.mu.Lock()
		id := t.s.ctxID
		t.s.mu.Unlock()
		if err := t.b.call(ctx, "", "Storage.setCookies", map[string]any{"cookies": in.Cookies, "browserContextId": id}, nil); err != nil {
			return end, err
		}
	}
	if len(in.Storage) == 0 {
		return end, nil
	}
	all, err := json.Marshal(in.Storage)
	if err != nil {
		return end, err
	}
	src := "{ const mine = (" + string(all) + ")[location.origin]; if (mine && !localStorage.length) for (const k in mine) localStorage.setItem(k, mine[k]) }"
	var r struct{ Identifier string }
	err = t.call(ctx, "Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": src, "worldName": "handwheel"}, &r)
	return func() {
		t.b.send(t.sid, "Page.removeScriptToEvaluateOnNewDocument", map[string]any{"identifier": r.Identifier})
	}, err
}

// keep seals the sign-in of one host, if it is still the one on screen: a page could
// move to another as the person presses, and have that one replaced.
func (s *session) keep(ctx context.Context, want string) error {
	s.mu.Lock()
	t, human := s.active, s.human
	s.mu.Unlock()
	if !human {
		return errors.New("take the wheel first")
	}
	host := ""
	if t != nil {
		t.mu.Lock()
		host = siteOf(t.url)
		t.mu.Unlock()
	}
	if host == "" {
		return errors.New("no site is open to keep a sign-in for")
	}
	if host != want {
		return fmt.Errorf("the page has moved to %s; nothing was kept", host)
	}
	in, silent, err := s.carry(ctx)
	if err != nil {
		return err
	}
	in = in.only(host)
	for _, at := range silent {
		if u, err := url.Parse(at); err == nil && family(u.Hostname(), (&url.URL{Host: host}).Hostname()) {
			return fmt.Errorf("%s does not answer, so its sign-in cannot be kept", at)
		}
	}
	if len(in.Cookies) == 0 && len(in.Storage) == 0 {
		return fmt.Errorf("%s has stored nothing here, so there is no sign-in to keep", host)
	}
	in.Host, in.Kept = host, time.Now()
	raw, err := json.Marshal(in)
	if err != nil {
		return err
	}
	box, err := sealer(ctx, true)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(signinDir(), 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(signinDir(), ".new")
	if err := os.WriteFile(tmp, box.Seal(nil, nil, raw, []byte(host)), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, signinFile(host)); err != nil {
		return err
	}
	s.record("human", "You kept the sign-in for "+host+" for 30 days", "", true, 0)
	s.changed()
	return nil
}

// signIn uses a kept sign-in in this session.
func (t *tab) signIn(ctx context.Context, host string) (end func(), err error) {
	end = func() {}
	asked := host
	host = keptFor(asked)
	raw, err := os.ReadFile(signinFile(host))
	if host == "" || err != nil {
		return end, failf(exitUsage, "no sign-in is kept for %s; open it, then `handwheel ask` a person to sign in and press Keep", asked)
	}
	box, err := sealer(ctx, false)
	if err != nil {
		return end, failf(exitHost, "%v", err)
	}
	var in signin
	if raw, err = box.Open(nil, nil, raw, []byte(host)); err == nil {
		err = json.Unmarshal(raw, &in)
	}
	if err != nil {
		return end, failf(exitHost, "the sign-in kept for %s cannot be read; a person can keep it again", host)
	}
	if time.Since(in.Kept) > signinKept {
		forget(host) //nolint:errcheck // refused either way
		return end, failf(exitUsage, "the sign-in kept for %s is over 30 days old; ask a person to sign in again", host)
	}
	if end, err = t.lend(ctx, in.only(asked)); err != nil {
		return end, err
	}
	t.s.record("note", "The agent used the sign-in you kept for "+host, "", true, 0)
	return end, nil
}

func siteOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	return strings.TrimPrefix(strings.ToLower(u.Host), "www.")
}
