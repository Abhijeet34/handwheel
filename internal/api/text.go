package api

import (
	"fmt"
	"strings"
)

// Clip shortens a text to n bytes and says how much it left out.
func Clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + fmt.Sprintf("... (%d more bytes)", len(s)-n)
}

// FirstOf is the first of its words that is not empty.
func FirstOf(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}
