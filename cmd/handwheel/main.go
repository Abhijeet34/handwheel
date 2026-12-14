// Handwheel lets coding agents drive a real browser from the shell, and lets a
// person take the wheel. One binary: a thin client, and the host it talks to.
package main

import (
	"os"

	"github.com/Abhijeet34/handwheel/internal/cli"
	"github.com/Abhijeet34/handwheel/internal/host"
)

var version = "dev" // a release build names its own

func main() {
	os.Exit(cli.Program{Version: version, Host: host.Run}.Run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
