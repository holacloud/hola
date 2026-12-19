//go:build !unix

package devcloud

import (
	"os"
	"syscall"
)

// The local cloud needs process groups: only Linux and macOS (unix).
const supported = false

func sysProcAttr() *syscall.SysProcAttr { return nil }
func interrupt(p *os.Process) error     { return p.Kill() }
func kill(p *os.Process) error          { return p.Kill() }
func pidAlive(pid int) bool             { return false }
