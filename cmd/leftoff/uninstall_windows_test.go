package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Uninstall's clean-up waits for leftoff to end, deletes its programs, and
// the folder only when nothing else is in it.
func TestRemoveProgramAfterExit(t *testing.T) {
	own, shared := filepath.Join(t.TempDir(), "leftoff"), t.TempDir()
	for _, d := range []string{own, shared} {
		os.MkdirAll(d, 0o755)
		for _, n := range []string{"leftoff.exe", windowlessName, "leftoff.old-1.exe", "leftoffw.old-2.exe", "leftoff-index.exe", "leftoff-index.old-3.exe"} {
			os.WriteFile(filepath.Join(d, n), []byte("x"), 0o755)
		}
	}
	os.WriteFile(filepath.Join(shared, "other.exe"), []byte("x"), 0o755)

	// Stands in for uninstall: still running when the clean-up starts.
	waitFor := exec.Command("powershell", "-NoProfile", "-Command", "Start-Sleep -Seconds 3")
	if err := waitFor.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan time.Time, 1)
	go func() { waitFor.Wait(); ended <- time.Now() }()
	if out, err := removeProgramCommand(waitFor.Process.Pid, own).CombinedOutput(); err != nil {
		t.Fatalf("clean-up: %v %s", err, out)
	}
	done := time.Now()
	if end := <-ended; done.Before(end) {
		t.Fatal("the clean-up didn't wait for the process to end")
	}
	if _, err := os.Stat(own); !os.IsNotExist(err) {
		entries, _ := os.ReadDir(own)
		t.Fatalf("leftoff's own folder is still there: %v", entries)
	}

	if out, err := removeProgramCommand(waitFor.Process.Pid, shared).CombinedOutput(); err != nil {
		t.Fatalf("clean-up: %v %s", err, out)
	}
	entries, _ := os.ReadDir(shared)
	if len(entries) != 1 || entries[0].Name() != "other.exe" {
		t.Fatalf("a shared folder holds %v; want only other.exe", entries)
	}
}

// Uninstall takes leftoff's folder off the user's Path, which install put
// there. It changes the real user Path, so it runs only on a CI machine.
func TestRemoveFromUserPath(t *testing.T) {
	if os.Getenv("CI") == "" {
		t.Skip("changes the user's Path; runs on CI only")
	}
	dir := filepath.Join(t.TempDir(), "leftoff's bin")
	var out bytes.Buffer
	ins := &installer{out: &out, goos: "windows", run: runCaptured}
	userPath := func() string {
		p, err := runCaptured("powershell", "-NoProfile", "-Command", "[Environment]::GetEnvironmentVariable('Path','User')")
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	ins.addToPath(dir)
	if !strings.Contains(userPath(), dir) {
		t.Fatalf("install didn't add it: %s", out.String())
	}
	ins.removeFromPath(dir + `\`)
	if p := userPath(); strings.Contains(p, dir) {
		t.Fatalf("still on the Path: %s\n%s", p, out.String())
	}
	if !strings.Contains(out.String(), "Took leftoff's folder off your PATH") {
		t.Fatalf("output: %s", out.String())
	}
}
