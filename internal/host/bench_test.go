package host

import (
	"bufio"
	"bytes"
	"encoding/json"
	"image/jpeg"
	"slices"
	"strings"
	"testing"
	"time"
)

// ---------------------------------------------------------------- how much it costs

func BenchmarkCommands(b *testing.B) {
	defer hw("bench", "end")
	for _, args := range [][]string{{"open", site + "/"}, {"eval", "1+1"}, {"snap"}, {"click", "button:Go"}, {"fill", "#name", "Ada"}} {
		b.Run(args[0], func(b *testing.B) {
			if out := hw("bench", "open", site+"/"); out.code != 0 {
				b.Fatal(out)
			}
			for b.Loop() {
				if out := hw("bench", args...); out.code != 0 {
					b.Fatal(out)
				}
			}
		})
	}
}

// picture reads the live view's next frame: its centre's brightness, 0 to 255.
func picture(r *bufio.Reader) (int, error) {
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return 0, err
		}
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		var f struct{ Jpg []byte }
		if err := json.Unmarshal([]byte(data), &f); err != nil {
			return 0, err
		}
		img, err := jpeg.Decode(bytes.NewReader(f.Jpg))
		if err != nil {
			return 0, err
		}
		c := img.Bounds()
		g, _, _, _ := img.At(c.Dx()/2, c.Dy()/2).RGBA()
		return int(g >> 8), nil
	}
}

// What the person at the console feels: how evenly the picture moves, and how long
// a press takes to show.
func BenchmarkLiveView(b *testing.B) {
	defer hw("live", "end")
	if out := hw("live", "open", site+"/flash"); out.code != 0 {
		b.Fatal(out)
	}
	p := enter(b)
	p.do(map[string]any{"session": "live", "do": "take"})
	res, err := p.c.Get(p.u + "/ui/frames?session=" + "live")
	if err != nil {
		b.Fatal(err)
	}
	defer res.Body.Close()
	r := bufio.NewReaderSize(res.Body, 1<<20)
	if _, err := picture(r); err != nil {
		b.Fatal(err)
	}
	b.Run("press", func(b *testing.B) {
		var took []float64
		dark := false
		for b.Loop() {
			at := time.Now()
			p.do(map[string]any{"session": "live", "do": "mouse", "phase": "down", "button": "left", "clicks": 1, "x": 200, "y": 200})
			for {
				v, err := picture(r)
				if err != nil {
					b.Fatal(err)
				}
				if (v < 128) != dark {
					break
				}
			}
			dark = !dark
			took = append(took, float64(time.Since(at).Microseconds())/1000)
			p.do(map[string]any{"session": "live", "do": "mouse", "phase": "up", "button": "left", "clicks": 1, "x": 200, "y": 200})
			time.Sleep(50 * time.Millisecond)
		}
		spread(b, took, "ms")
	})
	b.Run("motion", func(b *testing.B) {
		p.do(map[string]any{"session": "live", "do": "key", "phase": "down", "key": "m", "code": "KeyM", "keyCode": 77, "text": "m"})
		for range 20 {
			picture(r) //nolint:errcheck // warming up; the loop below reports
		}
		var gaps []float64
		last := time.Now()
		for b.Loop() {
			if _, err := picture(r); err != nil {
				b.Fatal(err)
			}
			gaps = append(gaps, float64(time.Since(last).Microseconds())/1000)
			last = time.Now()
		}
		spread(b, gaps, "ms")
	})
}

func spread(b *testing.B, v []float64, unit string) {
	slices.Sort(v)
	b.ReportMetric(v[len(v)/2], "p50-"+unit)
	b.ReportMetric(v[len(v)*95/100], "p95-"+unit)
	b.ReportMetric(v[len(v)-1], "max-"+unit)
}
