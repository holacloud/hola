package cli

import (
	"os"
	"os/exec"
	"runtime"
)

// openBrowser opens url in the browser of this machine and reports whether it
// could try. Replaced in tests.
var openBrowser = func(url string) bool {
	cmd := browserCommand(runtime.GOOS, os.Getenv, exec.LookPath, url)
	if cmd == nil {
		return false
	}
	c := exec.Command(cmd[0], cmd[1:]...)
	c.SysProcAttr = detached() // Ctrl+C here must not close it
	if err := c.Start(); err != nil {
		return false
	}
	go func() { _ = c.Wait() }()
	return true
}

// browserCommand is the command that opens url, nil when there is no browser
// the person can see: remote sessions (SSH) and machines without a display.
func browserCommand(goos string, getenv func(string) string, look func(string) (string, error), url string) []string {
	for _, v := range []string{"SSH_CONNECTION", "SSH_CLIENT", "SSH_TTY"} {
		if getenv(v) != "" {
			return nil
		}
	}
	switch goos {
	case "darwin":
		return []string{"open", url}
	case "windows":
		return []string{"rundll32", "url.dll,FileProtocolHandler", url}
	}
	if getenv("DISPLAY") == "" && getenv("WAYLAND_DISPLAY") == "" {
		return nil
	}
	for _, name := range []string{"xdg-open", "wslview"} {
		if p, err := look(name); err == nil {
			return []string{p, url}
		}
	}
	return nil
}
