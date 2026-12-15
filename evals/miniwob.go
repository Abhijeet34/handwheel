package main

import (
	"bytes"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// hard is the part of MiniWoB++ that asks most of the hand: drawing, dragging, selecting,
// things that move, and widgets that no form control stands behind. The rest is forms.
var hard = strings.Fields(`bisect-angle book-flight buy-ticket choose-date choose-list circle-center click-button-sequence
	click-checkboxes-transfer click-collapsible-2 click-color click-menu-2 click-pie click-scroll-list click-shades
	click-tab-2-hard copy-paste-2 count-shape daily-calendar drag-box drag-circle drag-cube drag-items-grid drag-shapes-2
	drag-sort-numbers draw-circle draw-line email-inbox-forward-nl enter-time find-midpoint form-sequence-3 highlight-text-2
	hot-cold moving-items navigate-tree number-checkboxes order-food resize-textarea right-angle scroll-text-2 sign-agreement
	social-media-some stock-market terminal text-editor tic-tac-toe use-autocomplete use-colorwheel-2 use-slider-2
	use-spinner visual-addition`)

// scoring is put in each page: the same puzzle every time, ten minutes for it, and the
// reward the page itself gives, sent here.
const scoring = `<script>Math.seedrandom('hw-%[1]s'); (() => {
  const go = core.startEpisodeReal, end = core.endEpisode
  core.startEpisodeReal = function () { core.EPISODE_MAX_TIME = 600000; return go.apply(this, arguments) }
  core.endEpisode = function (reward) {
    if (!WOB_DONE_GLOBAL) navigator.sendBeacon('/score?task=%[1]s&reward=' + reward)
    return end.apply(this, arguments)
  }
})()</script></body>`

// miniwob serves a copy of MiniWoB++ and scores the first attempt at each task.
func miniwob(folder string) error {
	root := filepath.Join(folder, "miniwob", "html")
	if _, err := os.Stat(filepath.Join(root, "core", "core.js")); err != nil {
		return fmt.Errorf("%s is not a copy of github.com/Farama-Foundation/miniwob-plusplus", folder)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	var mu sync.Mutex
	done, passed, over := map[string]bool{}, 0, make(chan struct{})
	files := http.FileServer(http.Dir(root))
	m := http.NewServeMux()
	m.Handle("/", files)
	m.HandleFunc("/miniwob/{page}", func(w http.ResponseWriter, r *http.Request) {
		task, is := strings.CutSuffix(r.PathValue("page"), ".html")
		b, err := os.ReadFile(filepath.Join(root, "miniwob", filepath.Base(task)+".html"))
		if !is || err != nil {
			files.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(bytes.Replace(b, []byte("</body>"), fmt.Appendf(nil, scoring, url.QueryEscape(task)), 1)) //nolint:errcheck // the page left
	})
	m.HandleFunc("POST /score", func(_ http.ResponseWriter, r *http.Request) {
		task := r.URL.Query().Get("task")
		reward, _ := strconv.ParseFloat(r.URL.Query().Get("reward"), 64)
		mu.Lock()
		defer mu.Unlock()
		if done[task] {
			return
		}
		done[task] = true
		word := "fail"
		if reward >= 0.9 { // a point placed by eye is never exact
			word, passed = "pass", passed+1
		}
		fmt.Printf("%s  %-28s %.2f   (%d of %d)\n", word, task, reward, passed, len(done))
		if len(done) == len(hard) {
			close(over)
		}
	})
	fmt.Printf(`Give a fresh agent this brief, then wait for the score. A task it skips has no line.

--- brief
Use only the handwheel command for the web; run "handwheel help" first.
For each task below, in order: open http://%s/miniwob/<task>.html, click "text:START", read the instruction on the page, and do it.
The page scores you, and only the first attempt counts, so look before you act. "Last reward" shows 1.00 for a full score.
Do not use eval or ask. Give up on a task after about 12 commands and go on to the next.
Tasks: %s
Report anything the tool could not do, or said that misled you.
---

`, ln.Addr(), strings.Join(hard, " "))
	go func() {
		if err := http.Serve(ln, m); err != nil {
			fmt.Fprintln(os.Stderr, "evals:", err)
			os.Exit(1)
		}
	}()
	<-over
	return nil
}
