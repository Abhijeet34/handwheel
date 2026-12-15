package host

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/Abhijeet34/handwheel/internal/api"
)

// diskQuota is what one session may keep on disk, downloads and uploads together.
const diskQuota = 1 << 30

// maxFiles is how many downloads one session may number.
const maxFiles = 500

type download struct {
	guid, name, state string
	size              int64
}

func (s *session) download(method string, raw json.RawMessage) {
	var p struct {
		FrameID, GUID, SuggestedFilename, State, URL string
		TotalBytes, ReceivedBytes                    float64
	}
	if json.Unmarshal(raw, &p) != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if method == "Browser.downloadWillBegin" {
		if !s.owns(p.FrameID) {
			return
		}
		at := netURL(p.URL)
		for _, t := range s.tabs {
			t.mu.Lock()
			for _, q := range t.net {
				q.saved = q.saved || q.url == at // the page gave it up to the download, which is no failure
			}
			t.mu.Unlock()
		}
		// What the person downloads is theirs, as what they type is.
		if s.human || len(s.files) >= maxFiles {
			if b, id := s.b, s.ctxID; b != nil {
				go b.Call(context.Background(), "", "Browser.cancelDownload", map[string]any{"guid": p.GUID, "browserContextId": id}, nil) //nolint:errcheck // it may have just ended
			}
			s.refused[p.GUID] = true
		} else {
			s.files = append(s.files, &download{guid: p.GUID, name: filepath.Base(p.SuggestedFilename), state: "inProgress"})
		}
		return
	}
	if s.refused[p.GUID] {
		if p.State == "completed" { // it was quicker than the refusal
			os.Remove(filepath.Join(s.dir, p.GUID)) //nolint:errcheck // the folder goes with the session
		}
		if p.State != "inProgress" {
			delete(s.refused, p.GUID)
		}
		return
	}
	if !slices.ContainsFunc(s.files, func(d *download) bool { return d.guid == p.GUID }) {
		return // another session's
	}
	var all int64
	for _, d := range s.files {
		if d.guid == p.GUID {
			d.size = int64(p.ReceivedBytes)
		}
		all += d.size
	}
	if s.sent+all > diskQuota && p.State == "inProgress" && s.b != nil {
		b, id := s.b, s.ctxID
		go b.Call(context.Background(), "", "Browser.cancelDownload", map[string]any{"guid": p.GUID, "browserContextId": id}, nil) //nolint:errcheck // it may have just ended
	}
	for i, d := range s.files {
		if d.guid == p.GUID && d.state != p.State && p.State != "inProgress" {
			d.state = p.State
			if d.state == "completed" && s.sent+all > diskQuota { // a small one can end before it is stopped
				os.Remove(filepath.Join(s.dir, d.guid)) //nolint:errcheck // the folder goes with the session
				d.state = "canceled"
			}
			next := fmt.Sprintf("`handwheel save %d <path>` keeps it", i+1)
			if d.state == "canceled" {
				d.size, next = 0, "there is nothing to save"
			}
			if s.active != nil {
				s.active.note("download %d %s: %q; %s", i+1, d.state, d.name, next)
			}
		}
	}
}

// owns says whether a frame is one of this session's pages, under s.mu.
func (s *session) owns(frame string) bool {
	for _, t := range s.tabs {
		t.mu.Lock()
		_, child := t.frames[frame]
		mine := t.frame == frame || child || t.subs[frame]
		t.mu.Unlock()
		if mine {
			return true
		}
	}
	return false
}

// next says whether n would be the session's next download.
func (s *session) next(n int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return n == len(s.files)+1
}

func (s *session) coming(n int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return n > 0 && n <= len(s.files) && s.files[n-1].state == "inProgress"
}

// saved reads a finished download for the client, which writes it with its own
// permissions: this host may write where a sandboxed agent may not.
func (s *session) saved(n int) ([]byte, error) {
	s.mu.Lock()
	if n < 1 || n > len(s.files) {
		s.mu.Unlock()
		return nil, api.Failf(api.ExitUsage, "there is no download %d; this session has %d", n, len(s.files))
	}
	d := *s.files[n-1]
	s.mu.Unlock()
	if d.state != "completed" {
		return nil, api.Failf(api.ExitTimeout, "download %d is %s", n, d.state)
	}
	if d.size > 200<<20 {
		return nil, api.Failf(api.ExitUsage, "download %d is %d MB; the limit is 200", n, d.size>>20)
	}
	return os.ReadFile(filepath.Join(s.dir, d.guid)) // not under the lock: the browser's events wait for it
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

func doUpload(ctx context.Context, s *session, o api.Options, c *api.Call, r *api.Reply) error {
	if len(c.Files) == 0 {
		return api.Failf(api.ExitUsage, "usage: handwheel %s", api.Commands["upload"].Use)
	}
	return act(ctx, s, o, func(t *tab) error { return t.attach(ctx, o.Pos[0], c.Files, r) })
}

func (t *tab) attach(ctx context.Context, target string, files []api.Upload, r *api.Reply) error {
	s := t.s
	n, err := t.one(ctx, target)
	if err != nil {
		return err
	}
	// The client read these with its own permissions. A path would let a page, or
	// a sandboxed agent, send a file only this host can read.
	var paths []string
	size := int64(0)
	for _, u := range files {
		size += int64(len(u.Data))
	}
	s.mu.Lock()
	for _, d := range s.files {
		size += d.size
	}
	full := s.sent+size > diskQuota
	if !full {
		for _, u := range files {
			s.sent += int64(len(u.Data))
		}
	}
	s.mu.Unlock()
	if full {
		return api.Failf(api.ExitUsage, "this session already holds %d MB of files, the most it may; `handwheel end` clears them", diskQuota>>20)
	}
	for _, u := range files {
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
	if err := t.b.Call(ctx, n.sid, "DOM.setFileInputFiles", map[string]any{"files": paths, "backendNodeId": n.backend}, nil); err != nil {
		if ctx.Err() != nil {
			return err
		}
		return api.Failf(api.ExitUsage, "%s is not a file field", target)
	}
	r.Text = fmt.Sprintf("%d attached", len(paths))
	return nil
}

func doSave(ctx context.Context, s *session, o api.Options, _ *api.Call, r *api.Reply) (err error) {
	n, err := strconv.Atoi(o.Pos[0])
	if err != nil {
		return api.Failf(api.ExitUsage, "save takes a download's number, from 1; click what starts the download first, then `handwheel save 1 <file>`")
	}
	// The next one may be on its way still: a link with a download attribute starts it
	// with nothing on the page to say so, and the browser announces it a moment later.
	for next := time.Now().Add(5 * time.Second); s.next(n) && time.Now().Before(next); {
		select {
		case <-ctx.Done():
			return api.Failf(api.ExitTimeout, "no download %d began", n)
		case <-time.After(20 * time.Millisecond):
		}
	}
	for s.coming(n) {
		select {
		case <-ctx.Done():
			return api.Failf(api.ExitTimeout, "download %d is still arriving; run it again", n)
		case <-time.After(50 * time.Millisecond):
		}
	}
	r.File, err = s.saved(n)
	return err
}
