//go:build !unix

package main

import "syscall"

func sessionProcess() *syscall.SysProcAttr { return nil }
