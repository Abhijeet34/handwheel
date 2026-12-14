// Package ui holds the console's files, which the host serves from inside the binary.
package ui

import "embed"

// Files names what it takes: a stray file of an editor or of macOS stays out, and so does
// anything that starts with a dot.
//
//go:embed *.html *.js *.css hw
var Files embed.FS
