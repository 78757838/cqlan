//go:build !windows

package main

import "syscall"

func notifyDaemon(pid int) error { return syscall.Kill(pid, syscall.SIGHUP) }
