//go:build unix && !linux

package devcloud

import "syscall"

// sysProcAttr puts each service in its own process group (Ctrl+C in the
// terminal reaches hola dev only, which stops the services in order).
func sysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}
