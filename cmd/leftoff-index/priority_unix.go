//go:build !windows

package main

import "syscall"

// lowestNice is the lowest scheduling priority a Unix process can take.
const lowestNice = 19

// lowerPriority makes reading code give way to everything else.
func lowerPriority() { _ = syscall.Setpriority(syscall.PRIO_PROCESS, 0, lowestNice) }
