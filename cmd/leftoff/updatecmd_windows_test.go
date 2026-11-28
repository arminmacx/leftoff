package main

import (
	"os"
	"path/filepath"
	"testing"
)

// A failed swap puts the running programs back: leftoff is never missing.
func TestSwapProgramsPutsBackOnFailure(t *testing.T) {
	home, staged := t.TempDir(), t.TempDir()
	for _, n := range []string{"leftoff.exe", windowlessName} {
		os.WriteFile(filepath.Join(home, n), []byte("old "+n), 0o755)
	}
	os.WriteFile(filepath.Join(staged, "leftoff.exe"), []byte("new"), 0o755)
	got := map[string]string{"leftoff.exe": filepath.Join(staged, "leftoff.exe"), windowlessName: filepath.Join(staged, "missing.exe")}
	if err := swapPrograms(home, got, []string{"leftoff.exe", windowlessName}); err == nil {
		t.Fatal("a missing new program must fail the swap")
	}
	for _, n := range []string{"leftoff.exe", windowlessName} {
		if data, _ := os.ReadFile(filepath.Join(home, n)); string(data) != "old "+n {
			t.Fatalf("%s holds %q after a failed swap", n, data)
		}
	}
}
