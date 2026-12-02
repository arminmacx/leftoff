//go:build windows

package main

import "golang.org/x/sys/windows"

// lowerPriority makes reading code give way to everything else.
func lowerPriority() {
	_ = windows.SetPriorityClass(windows.CurrentProcess(), windows.BELOW_NORMAL_PRIORITY_CLASS)
}
