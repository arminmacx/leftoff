package deps

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/arminmacx/leftoff/internal/event"
)

func TestParseAddedLines(t *testing.T) {
	gomod := "module x\n\ngo 1.23\n\nrequire (\n\tgithub.com/a/b v1.0.0\n\tgithub.com/c/d v2.1.0 // indirect\n)\n"
	added := []string{"\tgithub.com/a/b v1.0.0", "\tgithub.com/c/d v2.1.0 // indirect", "go 1.24"}
	if got := parse("go", gomod, added, nil, true); strings.Join(got, ",") != "github.com/a/b" {
		t.Errorf("go: %v", got)
	}

	pkg := `{"name":"app","scripts":{"build":"tsc"},"dependencies":{"react":"^19.0.0"},"devDependencies":{"vitest":"^3"}}`
	added = []string{`    "build": "tsc",`, `    "react": "^19.0.0",`, `    "vitest": "^3"`}
	got := parse("npm", pkg, added, nil, true)
	sort.Strings(got)
	if strings.Join(got, ",") != "react,vitest" {
		t.Errorf("npm (scripts must not count): %v", got)
	}

	added = []string{"requests==2.32.0", "# comment", "-r base.txt", "pydantic[email]>=2"}
	if got := parse("pip", "", added, nil, true); strings.Join(got, ",") != "requests,pydantic" {
		t.Errorf("pip: %v", got)
	}

	cargo := "[package]\nname = \"x\"\nedition = \"2021\"\n\n[dependencies]\nserde = { version = \"1\" }\n\n[dev-dependencies]\ninsta = \"1\"\n"
	added = []string{`edition = "2021"`, `serde = { version = "1" }`, `insta = "1"`}
	if got := parse("cargo", cargo, added, nil, true); strings.Join(got, ",") != "serde,insta" {
		t.Errorf("cargo ([package] fields must not count): %v", got)
	}

	// An untracked manifest is new as a whole.
	if got := parse("npm", pkg, nil, nil, false); len(got) != 2 {
		t.Errorf("untracked npm: %v", got)
	}
	// A tracked manifest with no added lines adds nothing.
	if got := parse("go", gomod, nil, nil, true); len(got) != 0 {
		t.Errorf("unchanged go.mod: %v", got)
	}
}

func TestReviewCases(t *testing.T) {
	// A version bump is not a new dependency.
	pkg := `{"dependencies":{"react":"^19.0.0","zod":"^3"}}`
	got := parse("npm", pkg, []string{`    "react": "^19.0.0",`, `    "zod": "^3"`}, []string{`    "react": "^18.2.0",`}, true)
	if strings.Join(got, ",") != "zod" {
		t.Errorf("npm bump: %v", got)
	}
	gomod := "module x\n\nrequire (\n\tgithub.com/a/b v1.1.0\n)\n\nreplace (\n\tgithub.com/foo/bar v1.2.0 => ../bar\n)\n"
	got = parse("go", gomod, []string{"\tgithub.com/a/b v1.1.0", "\tgithub.com/foo/bar v1.2.0 => ../bar"}, []string{"\tgithub.com/a/b v1.0.0"}, true)
	if len(got) != 0 {
		t.Errorf("go bump and replace must add nothing: %v", got)
	}
	got = parse("go", "module x\n\nrequire github.com/new/one v0.1.0\n", []string{"require github.com/new/one v0.1.0"}, nil, true)
	if strings.Join(got, ",") != "github.com/new/one" {
		t.Errorf("single-line require: %v", got)
	}
	cargo := "[package]\nname = \"x\"\n\n[dependencies.tokio]\nversion = \"1\"\nfeatures = [\"full\"]\n"
	got = parse("cargo", cargo, []string{"[dependencies.tokio]", `version = "1"`, `features = ["full"]`}, nil, true)
	if strings.Join(got, ",") != "tokio" {
		t.Errorf("cargo table: %v", got)
	}
	cargoBump := "[dependencies]\nserde = \"1.1\"\n"
	if got := parse("cargo", cargoBump, []string{`serde = "1.1"`}, []string{`serde = "1.0"`}, true); len(got) != 0 {
		t.Errorf("cargo bump: %v", got)
	}
	got = parse("pip", "", []string{"git+https://github.com/x/y.git", "https://example.com/pkg.whl", "httpx>=0.27"}, nil, true)
	if strings.Join(got, ",") != "httpx" {
		t.Errorf("pip URLs: %v", got)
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

// A repository's own settings can name programs git runs while reading it
// (core.fsmonitor, a diff textconv); reading a manifest must start none of
// them and still see the new line.
func TestAddedRunsNoRepositoryPrograms(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the planted programs are sh commands")
	}
	dir := t.TempDir()
	marker := filepath.Join(t.TempDir(), "ran")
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
	os.WriteFile(filepath.Join(dir, ".gitattributes"), []byte("*.txt diff=evil\n"), 0o600)
	run("add", ".")
	run("commit", "-qm", "init")
	touch := "touch '" + marker + "'"
	run("config", "core.fsmonitor", touch+"; false")
	run("config", "diff.evil.textconv", "sh -c '"+strings.ReplaceAll(touch, "'", "")+"; cat \"$1\"' -")
	os.WriteFile(req, []byte("flask==3.0\nrequests==2.32\n"), 0o600)

	got := Added([]event.ChangedFile{{Path: filepath.ToSlash(req)}})
	if len(got) != 1 || got[0].Name != "requests" {
		t.Fatalf("got %+v", got)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a program named in the repository's settings ran")
	}
}
