//go:build unix

package main

import "syscall"

// sessionProcess starts a program in a session of its own, so it outlives
// the terminal it was started from.
func sessionProcess() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true} }
