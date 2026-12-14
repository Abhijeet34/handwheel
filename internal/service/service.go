// Package service has macOS start the host when a command needs it.
package service

import (
	"errors"
	"fmt"
	"html"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Abhijeet34/handwheel/internal/api"
)

const label = "com.handwheel.host"

// plist has launchd own the port: the first command an agent runs starts the
// host outside the agent's sandbox, and an idle host exits and costs nothing.
func plist(bin string) string {
	env := ""
	for _, k := range []string{"HANDWHEEL_HOME", "HANDWHEEL_BROWSER", "HANDWHEEL_ALLOW"} {
		if v := os.Getenv(k); v != "" {
			env += "<key>" + k + "</key><string>" + html.EscapeString(v) + "</string>"
		}
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>%s</string>
<key>ProgramArguments</key><array><string>%s</string><string>host</string><string>--launchd</string></array>
<key>Sockets</key><dict><key>Listener</key><dict><key>SockNodeName</key><string>127.0.0.1</string><key>SockServiceName</key><string>%d</string><key>SockFamily</key><string>IPv4</string></dict></dict>
<key>inetdCompatibility</key><dict><key>Wait</key><true/></dict>
<key>EnvironmentVariables</key><dict>%s</dict>
<key>StandardErrorPath</key><string>%s</string>
</dict></plist>
`, label, html.EscapeString(bin), api.Port(), env, html.EscapeString(filepath.Join(api.StateDir(), "host.log")))
}

func agentPath() (string, error) {
	if runtime.GOOS != "darwin" {
		return "", errors.New("install uses launchd, so it is for macOS; elsewhere run `handwheel host` from your service manager")
	}
	home, err := os.UserHomeDir()
	return filepath.Join(home, "Library/LaunchAgents", label+".plist"), err
}

func launchctl(args ...string) error {
	if out, err := exec.Command("launchctl", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("launchctl %s: %v %s", args[0], err, strings.TrimSpace(string(out)))
	}
	return nil
}

func Install(out io.Writer) error {
	path, err := agentPath()
	if err != nil {
		return err
	}
	bin, err := os.Executable()
	if err == nil {
		bin, err = filepath.EvalSymlinks(bin)
	}
	if err == nil {
		err = os.MkdirAll(api.StateDir(), 0o700)
	}
	if err == nil {
		err = os.MkdirAll(filepath.Dir(path), 0o755)
	}
	if err != nil {
		return err
	}
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	exec.Command("launchctl", "bootout", domain+"/"+label).Run() //nolint:errcheck // not being installed yet is the normal case
	if api.Running() {
		return fmt.Errorf("port %d is in use; run `handwheel stop` first", api.Port())
	}
	if err := os.WriteFile(path, []byte(plist(bin)), 0o644); err != nil {
		return err
	}
	if err := launchctl("bootstrap", domain, path); err != nil {
		return err
	}
	fmt.Fprintf(out, "ok installed %s\nThe host starts when an agent needs it and exits when idle. Undo with `handwheel uninstall`.\n", path)
	return nil
}

func Uninstall(out io.Writer) error {
	path, err := agentPath()
	if err != nil {
		return err
	}
	berr := launchctl("bootout", fmt.Sprintf("gui/%d/%s", os.Getuid(), label))
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if berr != nil && !strings.Contains(berr.Error(), "No such process") {
		return berr
	}
	fmt.Fprintln(out, "ok uninstalled")
	return nil
}
