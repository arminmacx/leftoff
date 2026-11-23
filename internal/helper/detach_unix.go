//go:build !windows

package helper

import "syscall"

// detached puts the helper in its own session so it outlives the hook
// process and the terminal.
func detached() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true} }
