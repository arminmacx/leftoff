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
	same(t, "callers of DB.Close", callers(t, db, key, one(t, db, key, "DB.Close", "store/store.go")), "app/main.go:10 in main (worked out)") // db is what store.Open gives
	same(t, "callers of app helper", callers(t, db, key, one(t, db, key, "helper", "app/util.go")), "app/util.go:3 in run (written)")
	same(t, "callers of store helper", callers(t, db, key, one(t, db, key, "helper", "store/store.go")), "")
	same(t, "callers of other.Close", callers(t, db, key, one(t, db, key, "Close", "other/other.go")), "")
	same(t, "calls of main", calls(t, db, key, one(t, db, key, "main", "app/main.go")), `
run app/util.go (written)
Open store/store.go (worked out)
DB.Close store/store.go (worked out)
outside: fmt.Println`)
}

// Most called counts only sure callers: a call through a value of unknown type doesn't count.
func TestTopCalled(t *testing.T) {
	db, key := mapOf(t, map[string]string{
		"store/store.go":      "package store\n\ntype DB struct{}\n\nfunc Open() *DB { return &DB{} }\n\nfunc (d *DB) Close() {}\n",
		"app/main.go":         "package main\n\nimport \"example.com/x/store\"\n\nfunc main() {\n\tdb := store.Open()\n\tdb.Close()\n\trun()\n\trun()\n}\n\nfunc run() {}\n\nfunc shut(c interface{ Close() }) { c.Close() }\n",
		"store/store_test.go": "package store\n\nfunc mk() {}\n\nfunc TestA() { mk(); mk(); mk() }\n", // a test helper: left out
		"app/fixture.go":      "package main\n\nfunc fixture() {}\n",                                  // called only from a test: left out
		"app/main_test.go":    "package main\n\nfunc TestM() { fixture(); fixture(); run() }\n",       // and its call to run doesn't count
	})
	top, err := db.TopCalled(context.Background(), key, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range top {
		got = append(got, fmt.Sprintf("%s %d/%d", c.Qname, c.Sure, c.Total))
	}
	if strings.Join(got, ", ") != "run 2/2, DB.Close 1/2, Open 1/1" {
		t.Fatalf("top called: %v", got)
	}
}

// Search finds by part of a name, exact names first, only the kinds asked for;
// with no text it lists them in file order without test files.
func TestSearch(t *testing.T) {
	db, key := mapOf(t, map[string]string{
		"a/a.go":      "package a\n\nconst Max = 1\n\nfunc MaxOf() {}\n\nfunc Max2() {}\n",
		"a/a_test.go": "package a\n\nconst MaxT = 2\n",
	})
	ctx := context.Background()
	names := func(text string, kinds []string) string {
		syms, err := db.Search(ctx, key, text, kinds, 10)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, s := range syms {
			out = append(out, s.Qname)
		}
		return strings.Join(out, " ")
	}
	same(t, "search max", names("max", nil), "Max Max2 MaxT MaxOf")
	same(t, "search Max, exact first", names("Max", nil), "Max Max2 MaxT MaxOf")
	same(t, "functions only", names("max", []string{"function"}), "Max2 MaxOf")
	same(t, "constants, no text", names("", []string{"const", "var"}), "Max")
}

// The file-order list leaves out the same files IsTestPath does.
func TestSearchTestFiles(t *testing.T) {
	files := map[string]string{}
	for _, p := range []string{"a_test.go", "x/test_a.py", "x/a_test.py", "tests/a.py", "x/test/a.go", "test_b.py",
		"a.go", "testing/a.go", "x/contest.py", "y/Tests/a.py", "z/Test/a.go", "test_x/a.py", "x/A_TEST.go",
		"web/a.test.ts", "web/b.spec.jsx", "web/__tests__/c.js", "web/latest.js", "web/test-utils.js"} { // own folders for mixed case: Windows and macOS ignore case
		body := "def f():\n    pass\n"
		if strings.HasSuffix(p, ".go") {
			body = "package p\n\nfunc f() {}\n"
		} else if !strings.HasSuffix(p, ".py") {
			body = "function f() {}\n"
		}
		files[p] = body
	}
	db, key := mapOf(t, files)
	syms, err := db.Search(context.Background(), key, "", []string{"function"}, 100)
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, s := range syms {
		listed[s.Path] = true
	}
	for p := range files {
		if listed[p] == codemap.IsTestPath(p) {
			t.Errorf("%s: listed %v, IsTestPath %v", p, listed[p], codemap.IsTestPath(p))
		}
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
		"a.go": false, "testing/a.go": false, "x/contest.py": false, "latest/a.go": false,
		"a.test.ts": true, "x/a.spec.js": true, "x/__tests__/a.tsx": true, "x/latest.js": false, "x/test-utils.js": false} {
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

// A call through a value whose type is known reaches that type's method:
// through a parameter, a field, a function's result, a variable. Through a
// library's type it stays unclear (the type may be an interface a project
// type meets), as through a value of unknown type.
func TestQueriesGoTypes(t *testing.T) {
	db, key := mapOf(t, map[string]string{
		"go.mod":         "module example.com/x\n\ngo 1.22\n",
		"store/store.go": "package store\n\ntype DB struct{}\n\nfunc Open() *DB { return &DB{} }\n\nfunc (d *DB) Close() {}\n\nfunc (d *DB) Tx() *Tx { return nil }\n\ntype Tx struct{}\n\nfunc (t *Tx) Close() {}\n",
		"app/app.go": "package app\n\nimport (\n\t\"database/sql\"\n\t\"example.com/x/store\"\n)\n\ntype App struct {\n\tdb *store.DB\n\traw *sql.DB\n}\n\n" +
			"func (a *App) Stop(db *store.DB) {\n\ta.db.Close()\n\tdb.Tx().Close()\n\ta.raw.Close()\n}\n\nfunc vague(c interface{ Close() }) { c.Close() }\n",
	})
	same(t, "callers of DB.Close", callers(t, db, key, one(t, db, key, "DB.Close", "store/store.go")), `
app/app.go:14 in App.Stop (worked out)
app/app.go:16 in App.Stop (unclear)
app/app.go:19 in vague (unclear)`)
	same(t, "callers of Tx.Close", callers(t, db, key, one(t, db, key, "Tx.Close", "store/store.go")), `
app/app.go:15 in App.Stop (worked out)
app/app.go:16 in App.Stop (unclear)
app/app.go:19 in vague (unclear)`)
	same(t, "calls of App.Stop", calls(t, db, key, one(t, db, key, "App.Stop", "app/app.go")), `
DB.Close store/store.go (worked out)
DB.Tx store/store.go (worked out)
Tx.Close store/store.go (worked out)`)
}

func TestQueriesPythonTypes(t *testing.T) {
	db, key := mapOf(t, map[string]string{
		"pkg/__init__.py": "",
		"pkg/repo.py":     "class Repo:\n    def save(self):\n        pass\n\n\nclass Cache:\n    def save(self):\n        pass\n",
		"pkg/svc.py": "import io\nimport requests\nfrom .repo import Repo\n\n\nclass Service:\n    def __init__(self, repo: Repo, out: io.StringIO):\n        self.repo = repo\n        self.http = requests.Session()\n        out.close()\n\n" +
			"    def run(self) -> 'Service':\n        self.repo.save()\n        self.http.close()\n        self.done()\n        return self\n\n    def done(self):\n        pass\n\n    def close(self):\n        pass\n\n\n" +
			"def main(x):\n    Service(Repo()).run().done()\n    x.save()\n",
	})
	same(t, "callers of Repo.save", callers(t, db, key, one(t, db, key, "Repo.save", "pkg/repo.py")), `
pkg/svc.py:13 in Service.run (worked out)
pkg/svc.py:27 in main (unclear)`)
	same(t, "callers of Cache.save", callers(t, db, key, one(t, db, key, "Cache.save", "pkg/repo.py")), "pkg/svc.py:27 in main (unclear)")
	same(t, "callers of Service.done", callers(t, db, key, one(t, db, key, "Service.done", "pkg/svc.py")), `
pkg/svc.py:15 in Service.run (worked out)
pkg/svc.py:26 in main (worked out)`)
	// out is a library's class, self.http what a library's call gave: either
	// may hold a project object (a subclass, what pickle.load gives).
	same(t, "callers of Service.close", callers(t, db, key, one(t, db, key, "Service.close", "pkg/svc.py")), `
pkg/svc.py:10 in Service.__init__ (unclear)
pkg/svc.py:14 in Service.run (unclear)`)
}

// In Python a call through self can reach a subclass's override: those stay listed.
func TestQueriesPythonOverride(t *testing.T) {
	db, key := mapOf(t, map[string]string{
		"m.py": "class Base:\n    def run(self):\n        self.save()\n\n    def save(self):\n        pass\n\n\nclass Item(Base):\n    def save(self):\n        pass\n\n\nclass Deeper(Item):\n    def save(self):\n        pass\n",
	})
	same(t, "callers of Item.save", callers(t, db, key, one(t, db, key, "Item.save", "m.py")), "m.py:3 in Base.run (unclear)")
	same(t, "callers of Deeper.save", callers(t, db, key, one(t, db, key, "Deeper.save", "m.py")), "m.py:3 in Base.run (unclear)")
	same(t, "callers of Base.save", callers(t, db, key, one(t, db, key, "Base.save", "m.py")), "m.py:3 in Base.run (worked out)") // the class's own, as before types
}

// A value of a library's type may hold any project object (a subclass, a
// duck-typed one): its calls stay unclear.
func TestQueriesPythonLibraryType(t *testing.T) {
	db, key := mapOf(t, map[string]string{
		"m.py": "import io\n\n\nclass Buf(io.StringIO):\n    def close(self):\n        pass\n\n\nclass Other:\n    def close(self):\n        pass\n\n\ndef shut(out: io.StringIO):\n    out.close()\n",
	})
	same(t, "callers of Buf.close", callers(t, db, key, one(t, db, key, "Buf.close", "m.py")), "m.py:15 in shut (unclear)")
	same(t, "callers of Other.close", callers(t, db, key, one(t, db, key, "Other.close", "m.py")), "m.py:15 in shut (unclear)")
}

// Cases where the type can't decide a Python call, which must stay as
// without types: a module in a folder without __init__.py, typing's Any
// and Self, a Protocol (any class with the method stands for it).
func TestQueriesPythonTypesUndecided(t *testing.T) {
	db, key := mapOf(t, map[string]string{
		"pkg/repo.py": "def save_all():\n    pass\n",
		"app.py":      "from pkg import repo\nimport pkg.repo\n\n\ndef main():\n    repo.save_all()\n    pkg.repo.save_all()\n",
		"m.py": "from typing import Any, Protocol, Self\n\n\nclass Repo:\n    def save(self):\n        pass\n\n    def me(self) -> Self:\n        return self\n\n\n" +
			"def f(x: Any, r: Repo):\n    x.save()\n    r.me().save()\n\n\nclass Closer(Protocol):\n    def close(self): ...\n\n\nclass File:\n    def close(self):\n        pass\n\n\ndef shut(c: Closer):\n    c.close()\n",
	})
	same(t, "callers of save_all", callers(t, db, key, one(t, db, key, "save_all", "pkg/repo.py")), `
app.py:6 in main (worked out)
app.py:7 in main (worked out)`)
	same(t, "callers of Repo.save", callers(t, db, key, one(t, db, key, "Repo.save", "m.py")), `
m.py:13 in f (unclear)
m.py:14 in f (unclear)`)
	same(t, "callers of File.close", callers(t, db, key, one(t, db, key, "File.close", "m.py")), "m.py:27 in shut (unclear)")
	same(t, "callers of Closer.close", callers(t, db, key, one(t, db, key, "Closer.close", "m.py")), "m.py:27 in shut (unclear)")
}

// A call back into the function itself (recursion, also a maybe one
// through a value) is neither one of its calls nor outside the project;
// a library call still is outside.
func TestCallsRecursion(t *testing.T) {
	db, key := mapOf(t, map[string]string{
		"go.mod":  "module example.com/x\n",
		"walk.go": "package x\n\nimport \"fmt\"\n\nfunc walk(n int) {\n\tfmt.Println(n)\n\twalk(n - 1)\n}\n",
		"walk.py": "def walk(n):\n    print(n)\n    walk(n - 1)\n",
		"tree.js": "export class Node {\n  visit(other) {\n    other.visit(this);\n    this.visit(null);\n    console.log(1);\n  }\n}\n",
	})
	for _, c := range []struct{ name, path string }{{"walk", "walk.go"}, {"walk", "walk.py"}, {"Node.visit", "tree.js"}} {
		got := calls(t, db, key, one(t, db, key, c.name, c.path))
		want := "outside: fmt.Println"
		switch c.path {
		case "walk.py":
			want = "" // print is a builtin: not recorded
		case "tree.js":
			want = "outside: console.log"
		}
		same(t, c.path, got, want)
	}
}
