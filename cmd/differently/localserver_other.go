//go:build !unix

package main

import (
	"os"
	"syscall"
)

func detachedProcess() *syscall.SysProcAttr { return nil }

// terminateProcess ends p. Windows has no signal to ask a process to quit.
func terminateProcess(p *os.Process) error { return p.Kill() }
