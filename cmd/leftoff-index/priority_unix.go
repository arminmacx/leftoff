//go:build !windows

package main

import "syscall"

// lowerPriority makes reading code give way to everything else.
func lowerPriority() { _ = syscall.Setpriority(syscall.PRIO_PROCESS, 0, 19) }
