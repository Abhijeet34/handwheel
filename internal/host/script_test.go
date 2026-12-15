package host

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Abhijeet34/handwheel/internal/api"
)

func init() {
	fixtures["/signup"] = `<title>Sign up</title><label>Full name <input id=input-48213></label><input name=email aria-label=Email><label>Password <input type=password id=pw></label>
		<button onclick="out.textContent = [document.querySelector('[id^=input]').value, document.querySelector('[name=email]').value, pw.value.length].join('|')">Create</button><p id=out></p>`
}

// What an agent worked out once runs again with no agent: the same steps, its checks
// fail closed, and no password is written down.
func TestASessionBecomesAScriptThatRunsAgain(t *testing.T) {
	s := open(t, "/signup")
	snap := s.ok("snap")
	s.ok("fill", refOf(t, snap, `textbox "Full name"`), "Ada")
	s.ok("fill", refOf(t, snap, `textbox "Email"`), "a@b.c")
	s.ok("fill", refOf(t, snap, `textbox "Password"`), "hunter2")
	s.ok("snap", "-i") // reads are not steps
	s.ok("click", refOf(t, snap, `button "Create"`))
	s.ok("wait", "#out", "--value", "Ada|a@b.c|7")
	s.fails(api.ExitTimeout, `#out to hold "nobody"`, "wait", "#out", "--value", "nobody", "--timeout", "300ms")
	s.ok("wait", "input", "--count", "3")

	file := filepath.Join(t.TempDir(), "signup.hw")
	s.has("7 steps", "script", file)
	raw, _ := os.ReadFile(file)
	got := string(raw)
	for _, want := range []string{"fill 'textbox:Full name' Ada", "fill textbox:Email a@b.c", "fill textbox:Password '{{password}}'", "click button:Create", "wait '#out' --value 'Ada|a@b.c|7'"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "hunter2") || regexp.MustCompile(`\be\d+\b`).MatchString(got) || strings.Contains(got, "snap") || strings.Contains(got, "nobody") {
		t.Fatalf("a password, a ref, a read or a failed step was kept:\n%s", got)
	}

	other := s.name + "-again"
	defer hw(other, "end")
	if r := hw(other, "run", file); r.code != api.ExitUsage || !strings.Contains(r.err, "needs {{password}}") {
		t.Fatalf("ran without its password: %+v", r)
	}
	if r := hw(other, "run", file, "password=hunter2"); r.code != 0 {
		t.Fatalf("the script did not run again: %+v", r)
	}
	if r := hw(other, "run", file, "password=hunter22"); r.code != api.ExitTimeout || !strings.Contains(r.err, "stopped at line") {
		t.Fatalf("a check that fails let the run go on: %+v", r) // the length is 8 now, not 7
	}
	s.ok("script", "--clear")
	s.has("nothing done yet", "script")
}

func TestARefWithNoLastingNameIsMarked(t *testing.T) {
	s := open(t, "/signup")
	n := refOf(t, s.ok("snap"), `textbox "Full name"`)
	s.ok("eval", "document.querySelector('[id^=input]').removeAttribute('id'); document.querySelector('label').firstChild.remove(); 1")
	s.ok("fill", n, "x")
	if out := s.ok("script"); !strings.Contains(out, "label:nth-of-type(1) > input") && !strings.Contains(out, "named nothing that stays") {
		t.Fatal(out)
	}
}
