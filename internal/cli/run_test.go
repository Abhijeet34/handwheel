package cli

import (
	"strings"
	"testing"
)

func TestSplitWords(t *testing.T) {
	for in, want := range map[string]string{`a 'b c' "d\"e" f\ g ''`: `a|b c|d"e|f g|`, `eval '() => "x"'`: `eval|() => "x"`} {
		got, err := splitWords(in)
		if err != nil || strings.Join(got, "|") != want {
			t.Errorf("%s: %q %v", in, got, err)
		}
	}
	if _, err := splitWords("a 'b"); err == nil {
		t.Error("an open quote passed")
	}
}
