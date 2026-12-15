package host

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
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
	if n, err = t.field(ctx, n, target, len(files)); err != nil {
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

// field is the file field a target is, or the one it leads to: many pages hide theirs, and
// some make it only when their button is pressed.
func (t *tab) field(ctx context.Context, n node, target string, files int) (node, error) {
	var is bool
	if err := t.on(ctx, n, `function () { const e = this.control || this; return e.localName === 'input' && e.type === 'file' }`, &is); err != nil {
		return n, err
	}
	if is {
		return t.via(ctx, n, "function () { return this.control || this }")
	}
	if err := t.click(ctx, target, clicking{button: "left", times: 1}); err != nil {
		return n, err
	}
	c, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var got chooser
	if err := t.until(c, func() bool {
		if t.choosing != nil {
			got, t.choosing = *t.choosing, nil
			return true
		}
		return false
	}); err != nil {
		if ctx.Err() != nil || c.Err() == nil {
			return n, err
		}
		return n, api.Failf(api.ExitUsage, "%s is not a file field, and a click on it asked for no file", target)
	}
	switch {
	case got.node.backend == 0:
		return n, api.Failf(api.ExitUsage, "%s asks for files in a way only a person can answer; use `handwheel ask`", target)
	case files > 1 && !got.many:
		return n, api.Failf(api.ExitUsage, "%s takes one file", target)
	}
	return got.node, nil
}

// whole is the file a page is, or the HTML it came as.
func (t *tab) whole(ctx context.Context) ([]byte, error) {
	t.mu.Lock()
	var doc *netReq
	for _, q := range t.net {
		if q.id == t.loader {
			doc = q
		}
	}
	at, frame := t.source, t.frame
	t.mu.Unlock()
	if doc != nil && t.kind() != "application/pdf" { // of a PDF the browser keeps its viewer's page instead
		if b, _, err := t.body(ctx, doc); err == nil && len(b) > 0 {
			return b, nil
		}
	}
	// The browser hands some kinds to a viewer and keeps no copy, so it is asked again,
	// by the page itself: with its cookies, and within the session's limits.
	var r struct {
		Resource struct {
			Success      bool
			NetErrorName string
			Stream       string
		}
	}
	if err := t.call(ctx, "Network.loadNetworkResource", map[string]any{"frameId": frame, "url": at, "options": map[string]any{"disableCache": false, "includeCredentials": true}}, &r); err != nil {
		return nil, err
	}
	if !r.Resource.Success || r.Resource.Stream == "" {
		return nil, api.Failf(api.ExitHost, "the page could not be fetched again: %s", api.FirstOf(r.Resource.NetErrorName, "its site refused"))
	}
	defer t.b.Send(t.sid, "IO.close", map[string]any{"handle": r.Resource.Stream})
	var out []byte
	for {
		var part struct {
			Data               string
			Base64Encoded, EOF bool
		}
		if err := t.call(ctx, "IO.read", map[string]any{"handle": r.Resource.Stream, "size": 1 << 20}, &part); err != nil {
			return nil, err
		}
		b := []byte(part.Data)
		if part.Base64Encoded {
			var err error
			if b, err = base64.StdEncoding.DecodeString(part.Data); err != nil {
				return nil, err
			}
		}
		if out = append(out, b...); len(out) > 200<<20 {
			return nil, api.Failf(api.ExitUsage, "the page is over 200 MB, the most that is saved")
		}
		if part.EOF {
			return out, nil
		}
	}
}

func doSave(ctx context.Context, s *session, o api.Options, _ *api.Call, r *api.Reply) (err error) {
	if what, num, is := strings.Cut(o.Pos[0], ":"); what == "page" || is && what == "net" {
		t, err := s.page()
		if err != nil {
			return err
		}
		if what == "page" {
			r.File, err = t.whole(ctx)
			return err
		}
		q, err := t.numbered(num)
		if err != nil {
			return err
		}
		if r.File, _, err = t.body(ctx, q); errors.Is(err, errTheirs) {
			return api.Failf(api.ExitHuman, "request %s: %v", num, err)
		} else if err != nil && ctx.Err() == nil {
			return api.Failf(api.ExitUsage, "the browser kept no body for request %s", num)
		}
		return err
	}
	n, err := strconv.Atoi(o.Pos[0])
	if err != nil {
		return api.Failf(api.ExitUsage, "save takes a download's number, from 1, or page, or net:<number>; click what starts a download first, then `handwheel save 1 <file>`")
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
