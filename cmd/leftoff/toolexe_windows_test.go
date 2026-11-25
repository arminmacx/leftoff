package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestToolExecutablePrefersWindowless(t *testing.T) {
	exe, err := executable()
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := toolExecutable(); got != exe {
		t.Fatalf("without %s: got %s, want %s", windowlessName, got, exe)
	}
	w := filepath.Join(filepath.Dir(exe), windowlessName)
	if err := os.WriteFile(w, []byte("x"), 0o755); err != nil {
		t.Skip("can't write next to the test program:", err)
	}
	defer os.Remove(w)
	if got, _ := toolExecutable(); got != w {
		t.Fatalf("with %s: got %s", windowlessName, got)
	}
}
