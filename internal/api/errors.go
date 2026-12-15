package api

import "fmt"

// NeedsInstall is said where a browser cannot be started.
const NeedsInstall = "the host is not running, and this sandbox may not start a browser; a person runs `handwheel install` once, outside the sandbox"

// Fail is an outcome the agent must act on, with its exit code.
type Fail struct {
	Many bool // a target matched more than one element
	N    int  // how many, then
	Code int
	Msg  string
}

func (f *Fail) Error() string { return f.Msg }

// The exit codes are part of what an agent relies on: `handwheel help` lists them.
const (
	ExitBug     = 1 // anything unforeseen
	ExitUsage   = 2
	ExitHost    = 3 // no host, no browser, no page
	ExitCrashed = 4 // the page crashed or does not answer
	ExitTimeout = 5
	ExitBlocked = 6 // the egress policy refused it
	ExitHuman   = 7 // a person is driving
)

// Failf makes a Fail.
func Failf(code int, format string, a ...any) error {
	return &Fail{Code: code, Msg: fmt.Sprintf(format, a...)}
}
