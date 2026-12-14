package cli

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"github.com/Abhijeet34/handwheel/internal/api"
)

func writeFile(dest string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(dest), ".handwheel-*")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(f.Name(), 0o644)
	}
	if err == nil {
		err = os.Rename(f.Name(), dest)
	}
	if err != nil {
		os.Remove(f.Name()) //nolint:errcheck // the write's own error is the one to report
	}
	return err
}

func oneLine(s string) string { return strings.Join(strings.Fields(printable(s)), " ") }

// printable drops the control characters a terminal would obey: a page could use
// them to move the cursor over the marks and redraw what the tool said.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

// visible leaves out what a person cannot see and an agent would still read: the
// Unicode tags and extra variation selectors, which can spell out a hidden message, and
// the marks that turn the direction of text, which can make a line read otherwise than
// it says. Of real text only the flags of England, Scotland and Wales lose by it.
func visible(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 0xE0000 && r <= 0xE0FFF || r >= 0x202A && r <= 0x202E || r >= 0x2066 && r <= 0x2069 {
			return -1
		}
		return r
	}, s)
}

func (c *client) print(args []string, r *api.Reply) int {
	r.Text, r.Page, r.Title = visible(r.Text), visible(r.Page), visible(r.Title)
	for i, n := range r.Notes {
		r.Notes[i] = visible(n)
	}
	if c.json {
		json.NewEncoder(c.out).Encode(r) //nolint:errcheck // a closed pipe has no reader to tell
		return r.Code
	}
	if r.Code != 0 {
		fmt.Fprintln(c.err, "handwheel:", oneLine(r.Text))
		writePage(c.err, r.Page)
		for _, n := range r.Notes {
			fmt.Fprintln(c.err, "note:", oneLine(n))
		}
		return r.Code
	}
	head := []string{"ok"}
	if r.Text != "" {
		head = append(head, oneLine(r.Text))
	}
	if r.URL != "" && !r.Same {
		head = append(head, oneLine(r.URL), strconv.Quote(api.Clip(oneLine(r.Title), 120)))
	}
	w := bufio.NewWriter(c.out)
	if len(head) > 1 || r.Page == "" {
		fmt.Fprintln(w, strings.Join(head, " "))
	}
	for _, n := range r.Notes {
		fmt.Fprintln(w, "note:", oneLine(n))
	}
	writePage(w, r.Page)
	w.Flush() //nolint:errcheck // same
	return 0
}

func writePage(w io.Writer, page string) {
	if page == "" {
		return
	}
	// The mark is fresh each time, so a page cannot write its own closing line.
	mark := api.Secret()[:6]
	page = strings.NewReplacer("<<page", "<< page", "page>>", "page >>").Replace(printable(page)) // nor a likeness of one
	fmt.Fprintf(w, "<<page %s\n%s\npage %s>>\n", mark, strings.TrimRight(page, "\n"), mark)
}
