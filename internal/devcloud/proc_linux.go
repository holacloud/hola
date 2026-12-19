//go:build linux

package devcloud

import "syscall"

// sysProcAttr puts each service in its own process group (Ctrl+C in the
// terminal reaches hola dev only, which stops the services in order) and
// kills it if hola dev dies without cleaning up.
func sysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
}
