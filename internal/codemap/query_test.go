package codemap_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arminmacx/leftoff/internal/codemap"
	"github.com/arminmacx/leftoff/internal/codemap/index"
	"github.com/arminmacx/leftoff/internal/store"
)

// mapOf indexes a project made of files and opens its code map.
func mapOf(t *testing.T, files map[string]string) (*codemap.DB, string) {
	t.Helper()
	data, root := t.TempDir(), t.TempDir()
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := index.Run(context.Background(), index.Options{DataDir: data, Root: root}); err != nil {
		t.Fatal(err)
	}
	db, err := codemap.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db, store.NormalizeProject(root)
}

func one(t *testing.T, db *codemap.DB, key, qname, path string) codemap.Sym {
	t.Helper()
	syms, err := db.Find(context.Background(), key, qname, "", 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range syms {
		if s.Qname == qname && s.Path == path {
			return s
		}
	}
	t.Fatalf("%s in %s not found among %v", qname, path, syms)
	return codemap.Sym{}
}

func callers(t *testing.T, db *codemap.DB, key string, s codemap.Sym) string {
	t.Helper()
	uses, total, err := db.Callers(context.Background(), key, s, 50)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, u := range uses {
		fmt.Fprintf(&b, "%s:%d in %s (%s)\n", u.Path, u.Line, u.In, u.Certainty)
	}
	if total != len(uses) {
		fmt.Fprintf(&b, "total %d\n", total)
	}
	return strings.TrimSpace(b.String())
}

func calls(t *testing.T, db *codemap.DB, key string, s codemap.Sym) string {
	t.Helper()
	uses, vague, outside, err := db.Calls(context.Background(), key, s)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, u := range uses {
		fmt.Fprintf(&b, "%s %s (%s)\n", u.Target.Qname, u.Target.Path, u.Certainty)
	}
	if len(vague) > 0 {
		fmt.Fprintf(&b, "vague: %s\n", strings.Join(vague, ", "))
	}
	if len(outside) > 0 {
		fmt.Fprintf(&b, "outside: %s\n", strings.Join(outside, ", "))
	}
	return strings.TrimSpace(b.String())
}

func same(t *testing.T, what, got, want string) {
	t.Helper()
	if got != strings.TrimSpace(want) {
		t.Errorf("%s:\ngot:\n%s\nwant:\n%s", what, got, strings.TrimSpace(want))
	}
}

func TestQueriesGo(t *testing.T) {
	db, key := mapOf(t, map[string]string{
		"store/store.go": "package store\n\ntype DB struct{}\n\n// Open opens it.\nfunc Open() *DB { return &DB{} }\n\nfunc (d *DB) Close() {}\n\nfunc helper() {}\n",
		"app/main.go":    "package main\n\nimport (\n\t\"fmt\"\n\t\"example.com/x/store\"\n)\n\nfunc main() {\n\tdb := store.Open()\n\tdefer db.Close()\n\trun()\n\tfmt.Println(\"done\")\n}\n",
		"app/util.go":    "package main\n\nfunc run() { helper() }\n\nfunc helper() {}\n",
		"other/other.go": "package other\n\n// Close is a function, not a method.\nfunc Close() {}\n",
	})
	open := one(t, db, key, "Open", "store/store.go")
	if open.Doc != "Open opens it." || open.Signature != "func Open() *DB" || open.Start != 6 {
		t.Fatalf("find: %+v", open)
	}
	same(t, "callers of store.Open", callers(t, db, key, open), "app/main.go:9 in main (worked out)")
	same(t, "callers of DB.Close", callers(t, db, key, one(t, db, key, "DB.Close", "store/store.go")), "app/main.go:10 in main (unclear)")
	same(t, "callers of app helper", callers(t, db, key, one(t, db, key, "helper", "app/util.go")), "app/util.go:3 in run (written)")
	same(t, "callers of store helper", callers(t, db, key, one(t, db, key, "helper", "store/store.go")), "")
	same(t, "callers of other.Close", callers(t, db, key, one(t, db, key, "Close", "other/other.go")), "")
	same(t, "calls of main", calls(t, db, key, one(t, db, key, "main", "app/main.go")), `
run app/util.go (written)
Open store/store.go (worked out)
DB.Close store/store.go (unclear)
outside: fmt.Println`)
}

// Most called counts only sure callers: a call through a value doesn't count.
func TestTopCalled(t *testing.T) {
	db, key := mapOf(t, map[string]string{
		"store/store.go":      "package store\n\ntype DB struct{}\n\nfunc Open() *DB { return &DB{} }\n\nfunc (d *DB) Close() {}\n",
		"app/main.go":         "package main\n\nimport \"example.com/x/store\"\n\nfunc main() {\n\tdb := store.Open()\n\tdb.Close()\n\trun()\n\trun()\n}\n\nfunc run() {}\n",
		"store/store_test.go": "package store\n\nfunc mk() {}\n\nfunc TestA() { mk(); mk(); mk() }\n", // a test helper: left out
		"app/fixture.go":      "package main\n\nfunc fixture() {}\n",                                  // called only from a test: left out
		"app/main_test.go":    "package main\n\nfunc TestM() { fixture(); fixture(); run() }\n",       // and its call to run doesn't count
	})
	top, err := db.TopCalled(context.Background(), key, 10)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range top {
		got = append(got, fmt.Sprintf("%s %d/%d", c.Qname, c.Sure, c.Total))
	}
	if strings.Join(got, ", ") != "run 2/2, Open 1/1" {
		t.Fatalf("top called: %v", got)
	}
}

// At tells same-named definitions in one file apart by their line.
func TestAt(t *testing.T) {
	db, key := mapOf(t, map[string]string{"app/init.go": "package main\n\nfunc init() {}\n\nfunc init() {}\n"})
	ctx := context.Background()
	for line, want := range map[int]int{5: 5, 0: 3, 9: 3} {
		s, ok, err := db.At(ctx, key, "app/init.go", "init", line)
		if err != nil || !ok || s.Start != want {
			t.Errorf("At line %d: %+v %v %v, want the init at %d", line, s, ok, err, want)
		}
	}
	if _, ok, err := db.At(ctx, key, "init.go", "init", 0); ok || err != nil {
		t.Errorf("a path is matched whole: %v %v", ok, err)
	}
}

func TestIsTestPath(t *testing.T) {
	for p, want := range map[string]bool{"a_test.go": true, "x/test_a.py": true, "x/a_test.py": true, "tests/a.py": true, "x/test/a.go": true,
		"a.go": false, "testing/a.go": false, "x/contest.py": false, "latest/a.go": false} {
		if codemap.IsTestPath(p) != want {
			t.Errorf("IsTestPath(%q) = %v", p, !want)
		}
	}
}

// A package in the repository's top folder is reached through the module path.
func TestQueriesGoRootPackage(t *testing.T) {
	db, key := mapOf(t, map[string]string{
		"go.mod":           "module github.com/x/lib\n\ngo 1.22\n",
		"parse.go":         "package lib\n\nfunc Parse() {}\n",
		"cmd/tool/main.go": "package main\n\nimport \"github.com/x/lib\"\n\nfunc main() { lib.Parse() }\n",
	})
	same(t, "callers of root Parse", callers(t, db, key, one(t, db, key, "Parse", "parse.go")), "cmd/tool/main.go:5 in main (worked out)")
}

func TestQueriesPython(t *testing.T) {
	db, key := mapOf(t, map[string]string{
		"pkg/__init__.py": "",
		"pkg/models.py":   "class Base:\n    def save(self):\n        pass\n\n\nclass Item(Base):\n    def save(self):\n        self.validate()\n\n    def validate(self):\n        pass\n\n\ndef make():\n    return Item()\n",
		"pkg/views.py":    "import os\nimport pkg.models\nfrom .models import Item, make as mk\n\n\ndef show():\n    i = mk()\n    i.save()\n    pkg.models.make()\n    os.path.join('a')\n    Item.validate(None)\n",
		"other.py":        "def save():\n    pass\n\n\ndef join(*a):\n    pass\n",
	})
	make := one(t, db, key, "make", "pkg/models.py")
	same(t, "callers of make", callers(t, db, key, make), `
pkg/views.py:7 in show (worked out)
pkg/views.py:9 in show (worked out)`)
	same(t, "callers of Item.validate", callers(t, db, key, one(t, db, key, "Item.validate", "pkg/models.py")), `
pkg/models.py:8 in Item.save (worked out)
pkg/views.py:11 in show (worked out)`)
	same(t, "callers of Item.save", callers(t, db, key, one(t, db, key, "Item.save", "pkg/models.py")), "pkg/views.py:8 in show (unclear)")
	same(t, "callers of Base", callers(t, db, key, one(t, db, key, "Base", "pkg/models.py")), "pkg/models.py:6 in Item (written)")
	same(t, "callers of Item", callers(t, db, key, one(t, db, key, "Item", "pkg/models.py")), "pkg/models.py:15 in make (written)")
	same(t, "calls of show", calls(t, db, key, one(t, db, key, "show", "pkg/views.py")), `
make pkg/models.py (worked out)
Item.validate pkg/models.py (worked out)
Base.save pkg/models.py (unclear)
Item.save pkg/models.py (unclear)
outside: os.path.join`)
	if syms, _ := db.Find(context.Background(), key, "valid", "", 10); len(syms) != 1 || syms[0].Qname != "Item.validate" {
		t.Errorf("a partial name: %v", syms)
	}
	// A file narrows the search before any limit: the exact path, or one
	// it ends (with the same case); a _ or % in it is a plain character.
	for file, want := range map[string]int{"pkg/models.py": 1, "models.py": 1, "views.py": 0, "": 2, "m_dels.py": 0, "%.py": 0, "Models.py": 0} {
		if syms, _ := db.Find(context.Background(), key, "save", file, 1); len(syms) != min(want, 1) || want == 2 && len(syms) != 1 {
			t.Errorf("save in %q: %v", file, syms)
		}
	}
	if syms, _ := db.Find(context.Background(), key, "save", "other.py", 1); len(syms) != 1 || syms[0].Path != "other.py" {
		t.Errorf("the limit came before the file: %v", syms)
	}
}
