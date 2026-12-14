package host

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/Abhijeet34/handwheel/internal/api"
)

// limit is a session's list, kept after it ends and after the host does: otherwise
// an agent would shed it by ending either one.
type limit struct {
	Hosts []string
	Until time.Time
}

const limitKept = 24 * time.Hour

func readLimits(dir string) map[string]limit {
	m := map[string]limit{}
	raw, err := os.ReadFile(filepath.Join(dir, "limits.json"))
	if err == nil {
		err = json.Unmarshal(raw, &m)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("the kept limits could not be read: %v", err)
	}
	for n, l := range m {
		if time.Now().After(l.Until) {
			delete(m, n)
		}
	}
	return m
}

func (h *host) remember(s *session) {
	hosts := s.pol.Limit()
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(hosts) == 0 || slices.Equal(hosts, h.allow) {
		return
	}
	h.lists[s.id] = limit{hosts, time.Now().Add(limitKept)}
	for n, l := range h.lists {
		if len(h.lists) > 10000 && n != s.id || time.Now().After(l.Until) {
			delete(h.lists, n)
		}
	}
	raw, err := json.Marshal(h.lists)
	tmp := filepath.Join(api.StateDir(), ".limits.json")
	if err == nil {
		err = os.WriteFile(tmp, raw, 0o600)
	}
	if err == nil {
		err = os.Rename(tmp, filepath.Join(api.StateDir(), "limits.json"))
	}
	if err != nil {
		h.logf("the limits could not be kept: %v", err)
	}
}
