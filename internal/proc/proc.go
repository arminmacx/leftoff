// Package proc starts helper programs (git) without bothering the user.
package proc

import "os/exec"

// Hide keeps cmd from opening a window. On Windows a console program
// started by a process without a console (the background helper, or a
// hook Claude Code starts hidden) gets a console window of its own, which
// flashes on screen; Hide asks Windows not to create it. Elsewhere it
// does nothing.
func Hide(cmd *exec.Cmd) *exec.Cmd {
	hide(cmd)
	return cmd
}
