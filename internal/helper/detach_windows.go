//go:build windows

package helper

import "syscall"

// Windows process creation flags (from the Win32 API).
const (
	createNewProcessGroup = 0x00000200
	detachedProcess       = 0x00000008
)

// detached starts the helper without a console, outside the hook's
// process group, so it outlives the hook.
func detached() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: createNewProcessGroup | detachedProcess, HideWindow: true}
}
