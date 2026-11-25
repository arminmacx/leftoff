package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBundleFiles(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := staticLinux(exe); err != nil {
		t.Skipf("this test binary isn't static (%v); run with CGO_ENABLED=0", err)
	}
	out := t.TempDir()
	if err := serverBundle([]string{"-binary", exe, out}); err != nil {
		t.Fatal(err)
	}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	df, compose := read("Dockerfile"), read("compose.yaml")
	for _, want := range []string{"FROM scratch", "USER 65532:65532", "COPY --chown=65532:65532 data/ /data/", "EXPOSE 47475", "ENV LEFTOFF_DATA_DIR=/data"} {
		if !strings.Contains(df, want) {
			t.Errorf("Dockerfile lacks %q:\n%s", want, df)
		}
	}
	for _, want := range []string{`"47475:47475"`, "leftoff-data:/data", `["CMD", "/leftoff", "server", "health"]`, "timeout: 6s", "restart: unless-stopped"} {
		if !strings.Contains(compose, want) {
			t.Errorf("compose.yaml lacks %q:\n%s", want, compose)
		}
	}
	if strings.Contains(df+compose, "{{") {
		t.Error("a placeholder was left unfilled")
	}
	if info, err := os.Stat(filepath.Join(out, "leftoff")); err != nil || info.Mode().Perm() != 0o755 {
		t.Errorf("program copy: %v %v", info, err)
	}
	if _, err := os.Stat(filepath.Join(out, "leftoff.tmp")); err == nil {
		t.Error("temporary copy left behind")
	}
}

func TestBundleRefusesWrongPrograms(t *testing.T) {
	notELF := filepath.Join(t.TempDir(), "x")
	os.WriteFile(notELF, []byte("#!/bin/sh\n"), 0o755)
	if _, err := staticLinux(notELF); err == nil || !strings.Contains(err.Error(), "isn't a Linux program") {
		t.Fatalf("not ELF: %v", err)
	}
	if err := serverBundle([]string{"-binary", notELF, t.TempDir()}); err == nil {
		t.Fatal("bundle accepted a non-Linux program")
	}
}

func TestImageTag(t *testing.T) {
	for in, want := range map[string]string{"0.13.0": "0.13.0", "1.2.0+abc": "1.2.0_abc", "dev": "dev", "-x": "x", "": "latest", "ü1": "_1"} {
		if got := imageTag(in); got != want {
			t.Errorf("imageTag(%q) = %q, want %q", in, got, want)
		}
	}
}
