package proc

import (
	"os/exec"
	"testing"
)

func TestHideAsksForNoWindow(t *testing.T) {
	cmd := Hide(exec.Command("git", "--version"))
	if cmd.SysProcAttr == nil || cmd.SysProcAttr.CreationFlags&createNoWindow == 0 || !cmd.SysProcAttr.HideWindow {
		t.Fatalf("SysProcAttr = %+v, want CREATE_NO_WINDOW and HideWindow", cmd.SysProcAttr)
	}
}
