// Package signin keeps the sign-ins a person chose to keep, sealed with a key that lives
// in the login keychain.
package signin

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

	"github.com/Abhijeet34/handwheel/internal/api"
	"github.com/Abhijeet34/handwheel/internal/egress"
)

// A person may keep a sign-in, so that they type a password once and not once for
// each session. Only the console can keep one; any session may then use it.

// Lifetime is how long one is kept.
const Lifetime = 30 * 24 * time.Hour

// State is what signs a person in to one site.
type State struct {
	Host    string
	Kept    time.Time
	Cookies []map[string]any
	Storage map[string]map[string]string // origin -> its local storage
}

func dir() string { return filepath.Join(api.StateDir(), "signins") }

// Key is the key the files are sealed with. It lives in the login keychain,
// which an agent's sandbox keeps closed, and not beside what it opens. It goes to
// the security tool by standard input: any process may list another's arguments.
var Key = func(ctx context.Context, create bool) ([]byte, error) {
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

// Sealer opens and closes the files, with that key.
func Sealer(ctx context.Context, create bool) (cipher.AEAD, error) {
	k, err := Key(ctx, create)
	if err != nil {
		return nil, err
	}
	b, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(b)
}

// File holds a host's sign-in. The name is hex: a host is not always a safe file name.
func File(host string) string {
	return filepath.Join(dir(), fmt.Sprintf("%x", host))
}

// Keep seals a sign-in and writes it in place of the one kept for its host before.
func Keep(ctx context.Context, in State) error {
	raw, err := json.Marshal(in)
	if err != nil {
		return err
	}
	box, err := Sealer(ctx, true)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir(), 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(dir(), ".new")
	if err := os.WriteFile(tmp, box.Seal(nil, nil, raw, []byte(in.Host)), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, File(in.Host))
}

// Entry is a kept sign-in as the console lists it.
type Entry struct {
	Host string `json:"host"`
	Kept int64  `json:"kept"`
}

// List lists the sign-ins on disk, and removes those past their time.
func List() []Entry {
	list := []Entry{}
	files, _ := os.ReadDir(dir()) //nolint:errcheck // none kept yet
	for _, f := range files {
		host, err := hex.DecodeString(f.Name())
		st, err2 := f.Info()
		if err != nil || err2 != nil {
			continue
		}
		if time.Since(st.ModTime()) > Lifetime {
			Forget(string(host)) //nolint:errcheck // it is refused when read, too
			continue
		}
		list = append(list, Entry{string(host), st.ModTime().UnixMilli()})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Host < list[j].Host })
	return list
}

// For is the kept sign-in that serves a host: its own, or one of the same family,
// as github.com is for gist.github.com.
func For(host string) string {
	best := ""
	for _, k := range List() {
		if k.Host == host {
			return host
		}
		if strings.HasSuffix(host, "."+k.Host) || strings.HasSuffix(k.Host, "."+host) {
			best = k.Host
		}
	}
	return best
}

// Forget deletes the sign-in kept for a host.
func Forget(host string) error { return os.Remove(File(host)) }

// Family says whether two hosts are one, or one is a subdomain of the other. What a
// site stores for another family, such as the bank in the next tab, is not its sign-in.
func Family(a, b string) bool {
	a, b = egress.CleanHost(strings.TrimPrefix(a, ".")), egress.CleanHost(strings.TrimPrefix(b, "."))
	return a == b || strings.HasSuffix(a, "."+b) || strings.HasSuffix(b, "."+a)
}

// Only keeps what belongs to a host's family.
func (in State) Only(host string) State {
	u := url.URL{Host: host}
	host = u.Hostname()
	out := State{Host: in.Host, Kept: in.Kept, Storage: map[string]map[string]string{}}
	for _, c := range in.Cookies {
		if d, _ := c["domain"].(string); Family(d, host) {
			out.Cookies = append(out.Cookies, c)
		}
	}
	for at, all := range in.Storage {
		if u, err := url.Parse(at); err == nil && Family(u.Hostname(), host) {
			out.Storage[at] = all
		}
	}
	return out
}
