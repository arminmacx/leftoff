package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/arminmacx/leftoff/internal/codemap"
	"github.com/arminmacx/leftoff/internal/codemap/index"
)

// The session-start note names what the tool's last session changed and
// what changed after it elsewhere; nothing without a code map.
func TestCodeCardPart(t *testing.T) {
	ctx := context.Background()
	data, root := t.TempDir(), t.TempDir()
	if got := codeCardPart(ctx, data, root, "claude-code", "s3"); got != "" {
		t.Fatalf("without a code map: %q", got)
	}
	if _, err := os.Stat(filepath.Join(data, codemap.FileName)); !os.IsNotExist(err) {
		t.Fatal("the hook created a code map")
	}
	write := func(body string) {
		if err := os.WriteFile(filepath.Join(root, "a.go"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run := func(by codemap.Attribution, files ...string) {
		t.Helper()
		if len(files) == 0 {
			files = nil
		}
		if _, err := index.Run(ctx, index.Options{DataDir: data, Root: root, Files: files, By: by}); err != nil {
			t.Fatal(err)
		}
	}
	write("package a\n\nfunc A() {}\n\nfunc B() {}\n")
	run(codemap.Attribution{})
	write("package a\n\nfunc A() { println() }\n\nfunc B() {}\n\nfunc C() {}\n")
	run(codemap.Attribution{Tool: "claude-code", Session: "s1"}, "a.go")
	write("package a\n\nfunc A() { println() }\n\nfunc B() { println() }\n\nfunc C() {}\n")
	run(codemap.Attribution{Tool: "codex", Session: "x1"}, "a.go")

	want := "Code the last session changed: C (a.go:7), A (a.go:3)\n" +
		"Changed since, outside that session: B (a.go:5) by codex\n" +
		"(Ask leftoff's code tool about any of them.)"
	got := codeCardPart(ctx, data, root, "claude-code", "s2")
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	if got := codeCardPart(ctx, data, root, "copilot-cli", "c1"); got != "" {
		t.Fatalf("a tool with no session that changed code: %q", got)
	}
}
