package gitinfo

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestChangedSeesNewFoldersRenamesAndOddNames(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir, _ := filepath.EvalSymlinks(t.TempDir()) // the long name on Windows (git reports it, not C:\\Users\\RUNNER~1)
	git := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	git("init", "-q")
	git("config", "user.email", "t@t")
	git("config", "user.name", "t")
	os.WriteFile(filepath.Join(dir, "old.txt"), []byte("x"), 0o600)
	git("add", ".")
	git("commit", "-qm", "init")

	os.MkdirAll(filepath.Join(dir, "internal", "foo"), 0o700)
	os.WriteFile(filepath.Join(dir, "internal", "foo", "a.go"), []byte("package foo"), 0o600)
	os.WriteFile(filepath.Join(dir, oddName), []byte("x"), 0o600)
	git("mv", "old.txt", "new.txt")

	var got []string
	for _, c := range Changed(dir) {
		rel, _ := filepath.Rel(dir, filepath.FromSlash(c.Path))
		got = append(got, filepath.ToSlash(rel))
	}
	sort.Strings(got)
	want := []string{"internal/foo/a.go", "new.txt", oddName}
	if len(got) != len(want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
}

func TestNotARepo(t *testing.T) {
	if Changed(t.TempDir()) != nil || Uncommitted(filepath.Join(t.TempDir(), "missing")) != nil {
		t.Fatal("expected nil outside a repo")
	}
}

func TestCommits(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	git := func(env []string, args ...string) {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), env...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	git(nil, "init", "-q")
	git(nil, "config", "user.email", "t@t")
	git(nil, "config", "user.name", "t")
	old := []string{"GIT_COMMITTER_DATE=2020-01-01T00:00:00Z", "GIT_AUTHOR_DATE=2020-01-01T00:00:00Z"}
	os.WriteFile(filepath.Join(dir, "old.txt"), []byte("x"), 0o600)
	git(old, "add", ".")
	git(old, "commit", "-qm", "an old commit")

	os.MkdirAll(filepath.Join(dir, "api"), 0o700)
	os.WriteFile(filepath.Join(dir, "api", "limit.go"), []byte("package api"), 0o600)
	os.WriteFile(filepath.Join(dir, "odd name.md"), []byte("x"), 0o600)
	git(nil, "add", ".")
	git(nil, "commit", "-qm", "Add a rate limiter\n\nToken bucket per client.\n\nReviewed-by: x <x@y>")

	got := Commits(filepath.Join(dir, "api"), time.Now().Add(-time.Hour), 10) // a subfolder of the repo
	if len(got) != 1 {
		t.Fatalf("%d commits, want only the recent one: %+v", len(got), got)
	}
	c := got[0]
	root, _ := filepath.EvalSymlinks(dir)
	if len(c.Hash) != 40 || !strings.HasPrefix(c.Message, "Add a rate limiter\n\nToken bucket") || time.Since(c.At) > time.Minute {
		t.Fatalf("commit: %+v", c)
	}
	want := []string{filepath.ToSlash(filepath.Join(root, "api", "limit.go")), filepath.ToSlash(filepath.Join(root, "odd name.md"))}
	if len(c.Files) != 2 || c.Files[0] != want[0] || c.Files[1] != want[1] {
		t.Fatalf("files %v, want %v", c.Files, want)
	}
	if all := Commits(dir, time.Time{}, 10); len(all) != 2 {
		t.Fatalf("all commits: %d", len(all))
	}
	if Commits(t.TempDir(), time.Time{}, 10) != nil {
		t.Fatal("commits outside a repo")
	}
}

func TestCommitsIgnoreOutputSettings(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	git := func(args ...string) {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	git("init", "-q")
	git("config", "user.email", "t@t")
	git("config", "user.name", "t")
	git("config", "diff.relative", "true") // would print paths relative to the subfolder and drop the rest
	os.MkdirAll(filepath.Join(dir, "sub"), 0o700)
	os.WriteFile(filepath.Join(dir, "sub", "b"), []byte("x"), 0o600)
	os.WriteFile(filepath.Join(dir, spacedName), []byte("x"), 0o600)
	git("add", ".")
	git("commit", "-qm", "two files")
	got := Commits(filepath.Join(dir, "sub"), time.Time{}, 5)
	root, _ := filepath.EvalSymlinks(dir)
	if len(got) != 1 || len(got[0].Files) != 2 ||
		got[0].Files[0] != filepath.ToSlash(filepath.Join(root, spacedName)) || got[0].Files[1] != filepath.ToSlash(filepath.Join(root, "sub", "b")) {
		t.Fatalf("files: %+v", got)
	}
}

// Odd but legal file names: Windows allows neither " in a name nor a
// trailing space, so it gets its own.
var oddName, spacedName = func() (string, string) {
	if runtime.GOOS == "windows" {
		return "résumé (x).txt", " spaced name"
	}
	return "résumé \"x\".txt", " spaced name "
}()
