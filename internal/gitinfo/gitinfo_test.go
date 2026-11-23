package gitinfo

import (
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"testing"
)

func TestChangedSeesNewFoldersRenamesAndOddNames(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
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
	os.WriteFile(filepath.Join(dir, "résumé \"x\".txt"), []byte("x"), 0o600)
	git("mv", "old.txt", "new.txt")

	var got []string
	for _, c := range Changed(dir) {
		rel, _ := filepath.Rel(dir, filepath.FromSlash(c.Path))
		got = append(got, filepath.ToSlash(rel))
	}
	sort.Strings(got)
	want := []string{"internal/foo/a.go", "new.txt", "résumé \"x\".txt"}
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
