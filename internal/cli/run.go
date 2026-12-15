package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/Abhijeet34/handwheel/internal/api"
)

// fills is a script's {{name}} given as name=value after the file.
var fills = regexp.MustCompile(`\{\{([A-Za-z0-9_-]+)\}\}`)

func (c *client) batch(args []string, in io.Reader) int {
	given := map[string]string{}
	for len(args) > 0 && strings.Contains(args[len(args)-1], "=") && !strings.HasPrefix(args[len(args)-1], "-") {
		k, v, _ := strings.Cut(args[len(args)-1], "=")
		given[k], args = v, args[:len(args)-1]
	}
	if len(args) > 1 {
		return c.print(args, &api.Reply{Code: api.ExitUsage, Text: "usage: handwheel run [file] [name=value]..."})
	}
	if len(args) == 1 && args[0] != "-" {
		f, err := os.Open(args[0])
		if err != nil {
			return c.print(args, &api.Reply{Code: api.ExitUsage, Text: err.Error()})
		}
		defer f.Close()
		in = f
	}
	sc := bufio.NewScanner(in)
	sc.Buffer(nil, 1<<20)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		words, err := splitWords(line)
		for i := range words { // after the split, so a value is one word whatever it holds
			words[i] = fills.ReplaceAllStringFunc(words[i], func(m string) string {
				v, ok := given[m[2:len(m)-2]]
				if !ok && err == nil {
					err = fmt.Errorf("it needs %s; give %s=<value> after the file", m, m[2:len(m)-2])
				}
				return v
			})
		}
		if err == nil {
			if _, ok := api.Commands[words[0]]; !ok && words[0] != "end" {
				err = fmt.Errorf("there is no command %s", words[0])
			}
		}
		if err != nil {
			return c.print(args, &api.Reply{Code: api.ExitUsage, Text: fmt.Sprintf("line %d: %v", n, err)})
		}
		if code := c.one(words); code != 0 {
			fmt.Fprintf(c.err, "handwheel: stopped at line %d: %s\n", n, api.Clip(line, 200))
			return code
		}
	}
	if err := sc.Err(); err != nil {
		return c.print(args, &api.Reply{Code: api.ExitUsage, Text: err.Error()})
	}
	return 0
}

// splitWords reads one line as a POSIX shell would split it, without expansions.
func splitWords(line string) ([]string, error) {
	var out []string
	var b strings.Builder
	var quote rune
	word, esc := false, false
	for _, r := range line {
		switch {
		case esc:
			if quote == '"' && r != '"' && r != '\\' {
				b.WriteByte('\\')
			}
			b.WriteRune(r)
			esc = false
		case r == '\\' && quote != '\'':
			esc, word = true, true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				b.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote, word = r, true
		case r == ' ' || r == '\t':
			if word {
				out = append(out, b.String())
				b.Reset()
				word = false
			}
		default:
			b.WriteRune(r)
			word = true
		}
	}
	if quote != 0 || esc {
		return nil, errors.New("a quote is not closed")
	}
	if word {
		out = append(out, b.String())
	}
	return out, nil
}
