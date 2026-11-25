package adapter

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

func TestShellReads(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("written with Unix paths and bash quoting; Windows paths are tested separately")
	}
	dir := t.TempDir()
	for _, f := range []string{"notes.txt", "a.go", "b.go", "my file.md", "script.sed", "in.txt", "sub/b.go"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p := func(names ...string) []string {
		var out []string
		for _, n := range names {
			out = append(out, filepath.Join(dir, n))
		}
		return out
	}
	for _, c := range []struct {
		cmd  string
		want []string
	}{
		{"cat notes.txt", p("notes.txt")},
		{"cat notes.txt missing.txt sub", p("notes.txt")}, // only existing regular files
		{"sed -n '1,200p' a.go", p("a.go")},               // Codex's usual way to read
		{"sed -n -e '1,5p' a.go b.go", p("a.go", "b.go")},
		{"sed -n -f script.sed a.go", p("a.go")},
		{"sed -i 's/x/y/' a.go", nil},   // an edit, not a read
		{"sed -ni 's/x/y/p' a.go", nil}, // in place, combined flags
		{"sed 's/x/y/' a.go", nil},      // prints everything: a filter, not a read
		{"head -n 20 a.go && tail -n5 b.go", p("a.go", "b.go")},
		{"head --lines=20 a.go", p("a.go")},
		{"nl -ba a.go | head -50", p("a.go")},
		{`cat "my file.md"`, p("my file.md")},
		{`cat my\ file.md`, p("my file.md")},
		{"wc -l < in.txt", p("in.txt")},
		{"cat a.go > notes.txt", p("a.go")},       // the write target is not a read
		{"cat a.go 2>notes.txt", p("a.go")},       // nor is a stderr target
		{"cat <<'EOF' > notes.txt\nhi\nEOF", nil}, // a here-document writes
		{"grep -n foo a.go", nil},                 // searching is not reading
		{"rm a.go; ls", nil},
		{"LANG=C sudo cat a.go", p("a.go")},
		{"cd sub && cat ../notes.txt", p("notes.txt")},
		{"(cat a.go; cat b.go) | wc -l", p("a.go", "b.go")},
		{"cat a.go a.go", p("a.go")},
		{"tail +5 a.go", p("a.go")},
		{"echo $(cat a.go)", p("a.go")},
		{"cat a.go <<< x", p("a.go")},
		// Cases from review:
		{"cat > out.sh <<'EOF'\ncat a.go\nEOF\ncat b.go", p("b.go")}, // a here-document's body is text
		{"cat <<-END > x\n\tcat a.go\n\tEND", nil},
		{"head -5 a.go # then b.go", p("a.go")}, // a comment
		{"(cd sub && ls); cat b.go", p("b.go")}, // the cd ended with the subshell
		{"cd sub && cat b.go", p("sub/b.go")},
		{"sed -n -ie 's/x/y/p' a.go", nil}, // -ie is in place
		{"sed -ne '1,5p' a.go", p("a.go")}, // e takes the rest as its value
		{"for f in a.go; do cat b.go; done", p("b.go")},
		{"if true; then cat a.go; fi", p("a.go")},
		{"nice -n 5 cat a.go", p("a.go")},
		{"sudo -u root cat a.go", p("a.go")},
		{"echo `cat a.go`", p("a.go")},
		{"cat {a,b}.go", nil}, // brace words are not expanded: no guess
	} {
		got := ShellReads(c.cmd, dir)
		var want []string
		for _, w := range c.want {
			want = append(want, filepath.Clean(w))
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %v, want %v", c.cmd, got, want)
		}
	}

	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.WriteFile(filepath.Join(home, "h.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ShellReads("cat ~/h.txt '~/h.txt'", dir); len(got) != 1 || got[0] != filepath.Join(home, "h.txt") {
		t.Errorf("home expansion: %v", got)
	}
}

func TestShellReadsCap(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("written with Unix paths and bash quoting; Windows paths are tested separately")
	}
	dir := t.TempDir()
	cmd := "cat"
	for i := 0; i < MaxShellReads+5; i++ {
		name := filepath.Join(dir, string(rune('a'+i))+".txt")
		if err := os.WriteFile(name, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd += " " + name
	}
	if got := ShellReads(cmd, dir); len(got) != MaxShellReads {
		t.Fatalf("%d files, want %d", len(got), MaxShellReads)
	}
}
