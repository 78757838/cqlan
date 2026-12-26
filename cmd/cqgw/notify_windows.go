//go:build windows

package main

import "errors"

func notifyDaemon(pid int) error { return errors.New("daemon signal not supported on Windows") }
