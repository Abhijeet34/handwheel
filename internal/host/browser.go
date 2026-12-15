package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/Abhijeet34/handwheel/internal/cdp"
)

// browser is one Chromium-family process, started on demand and stopped when no
// session uses it. Headless and headed sessions each get their own.
type browser struct {
	*cdp.Conn
	cmd     *exec.Cmd
	dir     string
	version string
	agent   string // as it names itself
	mu      sync.Mutex
	owners  map[string]*tab     // CDP session id -> the tab it drives
	byCtx   map[string]*session // browser context id -> session
}

func findBrowser() (string, error) {
	if p := os.Getenv("HANDWHEEL_BROWSER"); p != "" {
		return p, nil
	}
	home, _ := os.UserHomeDir()
	var list []string
	if runtime.GOOS == "darwin" {
		for _, root := range []string{"/Applications", filepath.Join(home, "Applications")} {
			for _, app := range []string{"Google Chrome", "Brave Browser", "Chromium", "Microsoft Edge"} {
				list = append(list, filepath.Join(root, app+".app/Contents/MacOS", app))
			}
		}
	}
	for _, p := range list {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	for _, n := range []string{"google-chrome", "brave-browser", "chromium", "chromium-browser", "microsoft-edge"} {
		if p, err := exec.LookPath(n); err == nil {
			return p, nil
		}
	}
	return "", errors.New("no Chrome, Brave, Chromium or Edge found; set HANDWHEEL_BROWSER to its executable")
}

func startBrowser(ctx context.Context, headed bool) (*browser, error) {
	bin, err := findBrowser()
	if err != nil {
		return nil, err
	}
	if headed && runtime.GOOS == "linux" && os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return nil, errors.New("the host has no display to open a window on; leave out --headed, or start the host from a desktop session or under xvfb-run")
	}
	dir, err := os.MkdirTemp(runDir(), "profile-")
	if err != nil {
		return nil, err
	}
	args := []string{
		"--remote-debugging-pipe", "--user-data-dir=" + dir,
		"--no-first-run", "--no-default-browser-check", "--no-startup-window",
		"--use-mock-keychain", "--password-store=basic",
		"--disable-background-networking", "--disable-component-update", "--disable-sync",
		"--disable-default-apps", "--disable-client-side-phishing-detection",
		"--disable-backgrounding-occluded-windows", "--disable-renderer-backgrounding",
		"--disable-background-timer-throttling",
		// Every session's context has its own proxy. Whatever runs outside one (the
		// browser's own traffic) meets a closed port, and WebRTC, which ignores an
		// HTTP proxy, may not send UDP around it.
		"--proxy-server=http://127.0.0.1:1", "--proxy-bypass-list=<-loopback>",
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
		"--webrtc-ip-handling-policy=disable_non_proxied_udp",
		"--disable-quic",
		// A page left behind is gone, and with it whatever an agent's script did there.
		"--disable-back-forward-cache",
	}
	if !headed {
		args = append(args, "--headless=new", "--hide-scrollbars", "--mute-audio")
	}
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		return nil, err
	}
	cmd.ExtraFiles = []*os.File{inR, outW} // descriptors 3 and 4, the pair the pipe flag reads
	if err := cmd.Start(); err != nil {
		for _, f := range []*os.File{inR, inW, outR, outW} {
			f.Close()
		}
		os.RemoveAll(dir) //nolint:errcheck // the start's own error is the one to report
		return nil, fmt.Errorf("cannot start %s: %w", bin, err)
	}
	inR.Close()
	outW.Close()
	b := &browser{cmd: cmd, dir: dir, owners: map[string]*tab{}, byCtx: map[string]*session{}}
	b.Conn = cdp.New(outR, inW, b.event)
	go func() { cmd.Wait(); inW.Close(); outR.Close(); os.RemoveAll(dir) }() //nolint:errcheck // its exit is the signal
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var v struct{ Product, UserAgent string }
	if err := b.Call(ctx, "", "Browser.getVersion", nil, &v); err != nil {
		b.kill()
		return nil, fmt.Errorf("%s did not answer on its control pipe: %w", filepath.Base(bin), err)
	}
	b.version, b.agent = v.Product, v.UserAgent
	// Attached paused, so a popup is watched and routed before its first request.
	if err := b.Call(ctx, "", "Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true}, nil); err != nil {
		b.kill()
		return nil, err
	}
	return b, nil
}

func (b *browser) alive() bool {
	select {
	case <-b.Done:
		return false
	default:
		return true
	}
}

func (b *browser) kill() {
	syscall.Kill(-b.cmd.Process.Pid, syscall.SIGTERM) //nolint:errcheck // already gone is fine
	go func() {
		select {
		case <-b.Done:
		case <-time.After(5 * time.Second):
			syscall.Kill(-b.cmd.Process.Pid, syscall.SIGKILL) //nolint:errcheck // same
		}
	}()
}

type targetInfo struct {
	TargetID         string `json:"targetId"`
	Type             string `json:"type"`
	URL              string `json:"url"`
	Title            string `json:"title"`
	BrowserContextID string `json:"browserContextId"`
	OpenerID         string `json:"openerId"`
}

func (b *browser) event(sid, method string, params json.RawMessage) {
	switch method {
	case "Target.attachedToTarget":
		var p struct {
			SessionID  string     `json:"sessionId"`
			TargetInfo targetInfo `json:"targetInfo"`
		}
		if json.Unmarshal(params, &p) != nil {
			return
		}
		b.mu.Lock()
		parent, s := b.owners[sid], b.byCtx[p.TargetInfo.BrowserContextID]
		b.mu.Unlock()
		var t *tab
		if i := p.TargetInfo; i.Type == "page" && s != nil {
			// Known before the next event is read, which may be that it closed.
			t = &tab{id: i.TargetID, frame: i.TargetID, sid: p.SessionID, s: s, b: b, url: i.URL, title: i.Title, opener: i.OpenerID,
				refs: map[string]node{}, byNode: map[node]string{}, frames: map[string]string{}, subs: map[string]bool{}, within: map[string]bool{}, inflight: map[string]time.Time{}, ready: make(chan struct{}), lens: make(chan struct{}, 1)}
			b.mu.Lock()
			b.owners[p.SessionID] = t
			b.mu.Unlock()
		} else if i.Type == "iframe" && parent != nil {
			b.mu.Lock()
			b.owners[p.SessionID] = parent
			b.mu.Unlock()
			parent.mu.Lock()
			parent.frames[i.TargetID] = p.SessionID // an out-of-process frame's target id is its frame id
			parent.mu.Unlock()
		}
		// On its own goroutine: attaching sends commands, and events must keep flowing.
		go b.attached(p.SessionID, p.TargetInfo, parent, t)
		return
	case "Target.detachedFromTarget":
		var p struct {
			SessionID string `json:"sessionId"`
		}
		json.Unmarshal(params, &p) //nolint:errcheck // an empty id matches nothing
		b.mu.Lock()
		t := b.owners[p.SessionID]
		delete(b.owners, p.SessionID)
		b.mu.Unlock()
		if t != nil {
			t.detached(p.SessionID)
		}
		return
	case "Browser.downloadWillBegin", "Browser.downloadProgress":
		b.mu.Lock()
		all := make([]*session, 0, len(b.byCtx))
		for _, s := range b.byCtx {
			all = append(all, s)
		}
		b.mu.Unlock()
		for _, s := range all {
			s.download(method, params)
		}
		if method == "Browser.downloadWillBegin" {
			var p struct{ FrameID, GUID string }
			json.Unmarshal(params, &p) //nolint:errcheck // an empty frame is owned by nobody
			owned := false
			for _, s := range all {
				s.mu.Lock()
				owned = owned || s.owns(p.FrameID)
				s.mu.Unlock()
			}
			if !owned { // counted nowhere, it would fill the disk unseen
				go b.Call(context.Background(), "", "Browser.cancelDownload", map[string]any{"guid": p.GUID}, nil) //nolint:errcheck // it may have just ended
			}
		}
		return
	}
	b.mu.Lock()
	t := b.owners[sid]
	b.mu.Unlock()
	if t != nil {
		t.event(sid, method, params)
	}
}

func (b *browser) attached(sid string, info targetInfo, parent, t *tab) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	switch {
	case t != nil:
		t.s.addTab(t)
		t.prepare(ctx, sid)
		close(t.ready)
	case info.Type == "iframe" && parent != nil:
		parent.prepare(ctx, sid)
	default:
		b.Call(ctx, sid, "Runtime.runIfWaitingForDebugger", nil, nil)                     //nolint:errcheck // a target that closed needs no resume
		b.Call(ctx, "", "Target.detachFromTarget", map[string]any{"sessionId": sid}, nil) //nolint:errcheck // a worker that ended is already detached
	}
}
