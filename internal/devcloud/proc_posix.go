//go:build unix

package devcloud

import (
	"os"
	"syscall"
)

const supported = true

// interrupt asks the process group of p to stop (SIGINT: inceptiondb-saas
// only closes its collections cleanly on SIGINT).
func interrupt(p *os.Process) error { return syscall.Kill(-p.Pid, syscall.SIGINT) }

// kill kills the process group of p.
func kill(p *os.Process) error { return syscall.Kill(-p.Pid, syscall.SIGKILL) }

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}
