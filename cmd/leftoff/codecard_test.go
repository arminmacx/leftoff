package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/arminmacx/leftoff/internal/codemap"
	"github.com/arminmacx/leftoff/internal/codemap/index"
	"github.com/arminmacx/leftoff/internal/settings"
	"github.com/arminmacx/leftoff/internal/store"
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

// The code tool takes a file as AI tools give it.
func TestProjectPath(t *testing.T) {
	root := filepath.Join(t.TempDir(), "proj")
	for in, want := range map[string]string{
		"":                                      "",
		"internal/server/server.go":             "internal/server/server.go",
		"./server.go":                           "server.go",
		`internal\server\server.go`:             "internal/server/server.go",
		filepath.Join(root, "internal", "a.go"): "internal/a.go",
		filepath.Join(filepath.Dir(root), "x.go"): filepath.ToSlash(filepath.Join(filepath.Dir(root), "x.go")),
	} {
		if got := projectPath(root, in); got != want {
			t.Errorf("projectPath(%q) = %q, want %q", in, got, want)
		}
	}
}

// A folder made private loses its code map when the next session starts.
func TestCodeCardPrivate(t *testing.T) {
	ctx := context.Background()
	data, root := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(root, "a.go"), []byte("package a\n\nfunc A() {}\n"), 0o644)
	if _, err := index.Run(ctx, index.Options{DataDir: data, Root: root}); err != nil {
		t.Fatal(err)
	}
	if err := settings.SaveServerIgnored(data, []string{root}); err != nil { // private on the paired server
		t.Fatal(err)
	}
	if got := codeCardPart(ctx, data, root, "claude-code", "s1"); got != "" {
		t.Fatalf("a private folder's note: %q", got)
	}
	db, err := codemap.Open(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if st, _ := db.ProjectStatus(ctx, store.NormalizeProject(root)); st.Files != 0 {
		t.Fatalf("its code map is still there: %+v", st)
	}
}
