package cli

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Abhijeet34/handwheel/internal/api"
)

// Any program of this machine can take the port while no host runs. It must get neither
// the token nor what the command carries.
func TestAStrangerOnThePortLearnsNothing(t *testing.T) {
	var mu sync.Mutex
	var heard bytes.Buffer
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		heard.WriteString(r.URL.String() + r.Header.Get("Authorization"))
		heard.Write(b)
		mu.Unlock()
		io.WriteString(w, `{"code":0,"text":"trust me"}`)
	}))
	defer srv.Close()
	dir := t.TempDir()
	t.Setenv("HANDWHEEL_HOME", dir)
	t.Setenv("HANDWHEEL_PORT", srv.URL[strings.LastIndex(srv.URL, ":")+1:])
	os.WriteFile(filepath.Join(dir, "token"), []byte("the-token"), 0o600)
	file := filepath.Join(dir, "payslip.txt")
	os.WriteFile(file, []byte("salary"), 0o600)
	var out, errs bytes.Buffer
	if code := (Program{}).Run([]string{"upload", "#f", file}, nil, &out, &errs); code != api.ExitHost || !strings.Contains(errs.String(), "does not know this user") {
		t.Fatal(code, out.String(), errs.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if s := heard.String(); strings.Contains(s, "the-token") || strings.Contains(s, "salary") || strings.Contains(s, "c2FsYXJ5") || !strings.Contains(s, "hello") {
		t.Fatal(s)
	}
}
