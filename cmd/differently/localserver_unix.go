//go:build unix

package main

import (
	"os"
	"syscall"
)

func detachedProcess() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

// terminateProcess asks p to quit, as closing its last window would.
func terminateProcess(p *os.Process) error { return p.Signal(syscall.SIGTERM) }
