package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestProfilePathLine(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell startup files are written on macOS and Linux only")
	}
	home := t.TempDir()
	dir := filepath.Join(home, ".local", "bin")
	rc := filepath.Join(home, ".zshrc")
	os.WriteFile(rc, []byte("alias ll='ls -l'"), 0o640) // no newline at the end
	for i := 0; i < 2; i++ {
		file, changed, err := addToProfile("darwin", "/bin/zsh", home, dir)
		if err != nil || file != rc || changed != (i == 0) {
			t.Fatalf("round %d: %s %v %v", i, file, changed, err)
		}
	}
	data, _ := os.ReadFile(rc)
	want := "alias ll='ls -l'\nexport PATH=\"" + dir + ":$PATH\" " + profileMarker + "\n"
	if string(data) != want {
		t.Fatalf("zshrc:\n%s", data)
	}
	if f, _ := shellProfile("darwin", "/bin/bash", home, dir); filepath.Base(f) != ".bash_profile" {
		t.Errorf("macOS bash: %s", f)
	}
	if f, _ := shellProfile("linux", "/bin/bash", home, dir); filepath.Base(f) != ".bashrc" {
		t.Errorf("Linux bash: %s", f)
	}
	if _, l := shellProfile("linux", "/bin/sh", home, `/a "b"/$x`); !strings.Contains(l, `"/a \"b\"/\$x:$PATH"`) {
		t.Errorf("quoting: %s", l)
	}
	addToProfile("linux", "/usr/bin/fish", home, dir)
	if changed := removeFromProfiles(home); len(changed) != 2 {
		t.Fatalf("removed from %v", changed)
	}
	if data, _ := os.ReadFile(rc); string(data) != "alias ll='ls -l'\n" {
		t.Fatalf("after removal: %q", data)
	}
	if info, _ := os.Stat(rc); info.Mode().Perm() != 0o640 {
		t.Errorf("mode changed to %v", info.Mode().Perm())
	}
}

func TestFishPathLine(t *testing.T) {
	_, l := shellProfile("linux", "/usr/bin/fish", "/h", "/h/my`dir's/bin")
	if l != `fish_add_path -g '/h/my`+"`"+`dir\'s/bin' `+profileMarker {
		t.Fatalf("fish line: %s", l)
	}
}
