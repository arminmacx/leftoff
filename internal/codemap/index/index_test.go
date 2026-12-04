package index

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/arminmacx/leftoff/internal/codemap"
	"github.com/arminmacx/leftoff/internal/settings"
	"github.com/arminmacx/leftoff/internal/store"
)

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

func changes(t *testing.T, data, root string) []string {
	t.Helper()
	db, err := codemap.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cs, err := db.RecentChanges(context.Background(), store.NormalizeProject(root), time.Time{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, c := range cs {
		out = append(out, c.Change+" "+c.Path+" "+c.Qname+" by="+c.Tool+"/"+c.Session)
	}
	sort.Strings(out)
	return out
}

func status(t *testing.T, data, root string) codemap.Status {
	t.Helper()
	db, err := codemap.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, err := db.ProjectStatus(context.Background(), store.NormalizeProject(root))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A project is read in full once, then only what changed; an AI session's
// edit is credited to it, and a sweep finds what changed outside sessions.
func TestIndexProject(t *testing.T) {
	ctx := context.Background()
	data, root := t.TempDir(), t.TempDir()
	write(t, root, "a.go", "package a\n\n// A adds.\nfunc A(x int) int { return x + 1 }\n\n// T is a thing.\ntype T struct{}\n\nfunc (T) M() {}\n")
	write(t, root, "lib/b.py", "class C:\n    def run(self):\n        return 1\n")
	write(t, root, "gen.go", "package a\n\nfunc Generated() {}\n")
	write(t, root, ".gitignore", "gen.go\n")
	write(t, root, "notes.txt", "not code\n")
	git(t, root, "init", "-q")
	git(t, root, "add", "a.go", "lib/b.py", ".gitignore", "notes.txt")
	git(t, root, "commit", "-qm", "start")
	write(t, root, "c.go", "package a\n\nfunc New() {}\n") // new, not committed: still part of the project

	st, err := Run(ctx, Options{DataDir: data, Root: root})
	if err != nil {
		t.Fatal(err)
	}
	if st.Listed != 3 || st.Read != 3 {
		t.Fatalf("first run: %+v (want a.go, lib/b.py, c.go; gen.go is ignored)", st)
	}
	s := status(t, data, root)
	if s.State != "ready" || s.Files != 3 || s.Symbols != 6 || s.IndexedAt.IsZero() {
		t.Fatalf("status after the first run: %+v", s)
	}
	if cs := changes(t, data, root); len(cs) != 0 {
		t.Fatalf("the first read isn't a change: %v", cs)
	}

	st, err = Run(ctx, Options{DataDir: data, Root: root})
	if err != nil || st.Read != 0 || st.Unchanged != 3 {
		t.Fatalf("nothing changed, nothing read: %+v %v", st, err)
	}

	// An AI session edits A and adds B.
	write(t, root, "a.go", "package a\n\n// A adds.\nfunc A(x int) int { return x + 2 }\n\n// T is a thing.\ntype T struct{}\n\nfunc (T) M() {}\n\nfunc B() {}\n")
	st, err = Run(ctx, Options{DataDir: data, Root: root, Files: []string{filepath.Join(root, "a.go")}, By: codemap.Attribution{Tool: "claude-code", Session: "s1"}})
	if err != nil || st.Read != 1 {
		t.Fatalf("edit: %+v %v", st, err)
	}
	// Outside a session: c.go deleted, b.py touched without a change.
	os.Remove(filepath.Join(root, "c.go"))
	later := time.Now().Add(time.Minute)
	os.Chtimes(filepath.Join(root, "lib/b.py"), later, later)
	st, err = Run(ctx, Options{DataDir: data, Root: root})
	if err != nil || st.Removed != 1 || st.Read != 0 {
		t.Fatalf("sweep: %+v %v", st, err)
	}
	got := strings.Join(changes(t, data, root), "\n")
	want := strings.Join([]string{
		"added a.go B by=claude-code/s1",
		"changed a.go A by=claude-code/s1",
		"removed c.go New by=/",
	}, "\n")
	if got != want {
		t.Fatalf("changes:\n%s\nwant:\n%s", got, want)
	}
	if st, err := Run(ctx, Options{DataDir: data, Root: root}); err != nil || st.Read != 0 || st.Unchanged != 2 {
		t.Fatalf("a touched file is checked once, then known: %+v %v", st, err)
	}
}

// When a sweep reads a session's edit before the session's own run, the
// session still gets the credit.
func TestIndexClaimsSweptEdit(t *testing.T) {
	ctx := context.Background()
	data, root := t.TempDir(), t.TempDir()
	write(t, root, "a.go", "package a\n\nfunc A() {}\n")
	if _, err := Run(ctx, Options{DataDir: data, Root: root}); err != nil {
		t.Fatal(err)
	}
	write(t, root, "a.go", "package a\n\nfunc A() { println() }\n")
	if _, err := Run(ctx, Options{DataDir: data, Root: root}); err != nil { // a memory tool's check
		t.Fatal(err)
	}
	if _, err := Run(ctx, Options{DataDir: data, Root: root, Files: []string{"a.go"}, By: codemap.Attribution{Tool: "codex", Session: "s9"}}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(changes(t, data, root), "\n"); got != "changed a.go A by=codex/s9" {
		t.Fatalf("changes: %s", got)
	}
}

// A folder outside git is walked, skipping hidden and dependency folders.
func TestIndexWithoutGit(t *testing.T) {
	data, root := t.TempDir(), t.TempDir()
	write(t, root, "main.py", "def main():\n    pass\n")
	write(t, root, "node_modules/x/index.py", "def dep():\n    pass\n")
	write(t, root, ".venv/lib.py", "def hidden():\n    pass\n")
	st, err := Run(context.Background(), Options{DataDir: data, Root: root})
	if err != nil || st.Listed != 1 {
		t.Fatalf("%+v %v", st, err)
	}
}

// A folder made private after it was read loses its code map.
func TestIndexMadePrivate(t *testing.T) {
	data, root := t.TempDir(), t.TempDir()
	write(t, root, "main.py", "def main():\n    pass\n")
	if _, err := Run(context.Background(), Options{DataDir: data, Root: root}); err != nil {
		t.Fatal(err)
	}
	if err := settings.Save(data, settings.Settings{Ignored: []string{root}}); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), Options{DataDir: data, Root: root}); !errors.Is(err, ErrPrivate) {
		t.Fatalf("got %v", err)
	}
	if s := status(t, data, root); s.State != "" || s.Files != 0 {
		t.Fatalf("its code map is still there: %+v", s)
	}
}

// A private folder is never read.
func TestIndexPrivate(t *testing.T) {
	data, root := t.TempDir(), t.TempDir()
	write(t, root, "main.py", "def main():\n    pass\n")
	if err := settings.Save(data, settings.Settings{Ignored: []string{root}}); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), Options{DataDir: data, Root: root}); !errors.Is(err, ErrPrivate) {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(filepath.Join(data, codemap.FileName)); !os.IsNotExist(err) {
		t.Fatal("a private folder left a code map behind")
	}
}

// A minified file is a build's output: listed, not read.
func TestIndexSkipsMinified(t *testing.T) {
	data, root := t.TempDir(), t.TempDir()
	write(t, root, "app.js", "function main() {}\n")
	write(t, root, "lib/jquery.min.js", "function a(b){return b}\n")
	st, err := Run(context.Background(), Options{DataDir: data, Root: root})
	if err != nil || st.Listed != 2 || st.Skipped != 1 {
		t.Fatalf("%+v %v", st, err)
	}
}
