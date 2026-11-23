package deps

import (
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/arminmacx/leftoff-mem/internal/event"
)

func TestParseAddedLines(t *testing.T) {
	gomod := "module x\n\ngo 1.23\n\nrequire (\n\tgithub.com/a/b v1.0.0\n\tgithub.com/c/d v2.1.0 // indirect\n)\n"
	added := []string{"\tgithub.com/a/b v1.0.0", "\tgithub.com/c/d v2.1.0 // indirect", "go 1.24"}
	if got := parse("go", gomod, added, true); strings.Join(got, ",") != "github.com/a/b" {
		t.Errorf("go: %v", got)
	}

	pkg := `{"name":"app","scripts":{"build":"tsc"},"dependencies":{"react":"^19.0.0"},"devDependencies":{"vitest":"^3"}}`
	added = []string{`    "build": "tsc",`, `    "react": "^19.0.0",`, `    "vitest": "^3"`}
	got := parse("npm", pkg, added, true)
	sort.Strings(got)
	if strings.Join(got, ",") != "react,vitest" {
		t.Errorf("npm (scripts must not count): %v", got)
	}

	added = []string{"requests==2.32.0", "# comment", "-r base.txt", "pydantic[email]>=2"}
	if got := parse("pip", "", added, true); strings.Join(got, ",") != "requests,pydantic" {
		t.Errorf("pip: %v", got)
	}

	cargo := "[package]\nname = \"x\"\nedition = \"2021\"\n\n[dependencies]\nserde = { version = \"1\" }\n\n[dev-dependencies]\ninsta = \"1\"\n"
	added = []string{`edition = "2021"`, `serde = { version = "1" }`, `insta = "1"`}
	if got := parse("cargo", cargo, added, true); strings.Join(got, ",") != "serde,insta" {
		t.Errorf("cargo ([package] fields must not count): %v", got)
	}

	// An untracked manifest is new as a whole.
	if got := parse("npm", pkg, nil, false); len(got) != 2 {
		t.Errorf("untracked npm: %v", got)
	}
	// A tracked manifest with no added lines adds nothing.
	if got := parse("go", gomod, nil, true); len(got) != 0 {
		t.Errorf("unchanged go.mod: %v", got)
	}
}

func TestAddedWithGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	run := func(args ...string) {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	run("init", "-q")
	run("config", "user.email", "t@t")
	run("config", "user.name", "t")
	req := filepath.Join(dir, "requirements.txt")
	os.WriteFile(req, []byte("flask==3.0\n"), 0o600)
	run("add", ".")
	run("commit", "-qm", "init")
	os.WriteFile(req, []byte("flask==3.0\nrequests==2.32\n"), 0o600)

	got := Added([]event.ChangedFile{{Path: filepath.ToSlash(req)}, {Path: filepath.ToSlash(filepath.Join(dir, "main.py"))}})
	if len(got) != 1 || got[0].Name != "requests" {
		t.Fatalf("got %+v", got)
	}
}
