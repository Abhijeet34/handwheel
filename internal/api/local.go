package api

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Secret is 256 bits nobody can guess.
func Secret() string {
	b := make([]byte, 32)
	rand.Read(b) //nolint:errcheck // crypto/rand.Read never fails since Go 1.24
	return base64.RawURLEncoding.EncodeToString(b)
}

// Proof answers a challenge with the token, without telling it: the client asks the host
// for one before it sends a file or a password, because any local program can take the
// port while no host is running.
func Proof(token, challenge string) string {
	m := hmac.New(sha256.New, []byte(token))
	m.Write([]byte("handwheel host " + challenge)) //nolint:errcheck // a hash does not fail
	return hex.EncodeToString(m.Sum(nil))
}

// StateDir is where this user's token, limits and sign-ins are.
func StateDir() string {
	if d := os.Getenv("HANDWHEEL_HOME"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".handwheel")
}

// Port is where the host listens, on 127.0.0.1.
func Port() int {
	if p, err := strconv.Atoi(os.Getenv("HANDWHEEL_PORT")); err == nil && p > 0 && p < 65536 {
		return p
	}
	return 47120
}

// Running says whether something listens there.
func Running() bool {
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", Port()), time.Second)
	if err == nil {
		c.Close()
	}
	return err == nil
}

// SiteOf is the host of an address, as a sign-in is kept under it.
func SiteOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	return strings.TrimPrefix(strings.ToLower(u.Host), "www.")
}
