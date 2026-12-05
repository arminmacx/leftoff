package extract

import (
	"fmt"
	"strings"
	"testing"
)

// symbols renders a result's definitions as "kind qname lines exported | doc".
func symbols(r *Result) string {
	var b strings.Builder
	for _, s := range r.Symbols {
		parent := "-"
		if s.Parent >= 0 {
			parent = r.Symbols[s.Parent].Qname
		}
		fmt.Fprintf(&b, "%s %s %d-%d parent=%s exported=%v | %s | %s\n", s.Kind, s.Qname, s.StartLine, s.EndLine, parent, s.Exported, s.Signature, s.Doc)
	}
	return b.String()
}

// refs renders uses as "kind qualifier|name|alias line from [type]".
func refs(r *Result) string {
	var b strings.Builder
	for _, x := range r.Refs {
		if x.Kind == "module" {
			continue // TestModule
		}
		from := "-"
		if x.From >= 0 {
			from = r.Symbols[x.From].Qname
		}
		typ := ""
		if x.Recv != "" {
			typ = " type=" + x.Recv
		}
		fmt.Fprintf(&b, "%s %s|%s|%s %d from=%s%s\n", x.Kind, x.Qualifier, x.Name, x.Alias, x.Line, from, typ)
	}
	return b.String()
}

func check(t *testing.T, what, got, want string) {
	t.Helper()
	norm := func(s string) string {
		lines := strings.Split(strings.TrimSpace(s), "\n")
		for i := range lines {
			lines[i] = strings.TrimRight(lines[i], " ")
		}
		return strings.Join(lines, "\n")
	}
	if got, want = norm(got), norm(want); got != want {
		t.Errorf("%s:\ngot:\n%s\nwant:\n%s", what, got, want)
	}
}

func TestGo(t *testing.T) {
	src := `package demo

import (
	"fmt"
	osexec "os/exec"
)

// MaxTries is how often Run tries.
const MaxTries = 3

var counter int

// Server serves things. It is long-lived.
type Server struct {
	name string
}

// Handler handles one request.
type Handler interface {
	Serve() error
}

type ID string

// Start starts the server.
//
// More detail that isn't the first paragraph.
func (s *Server) Start(port int) error {
	fmt.Println("start", port)
	return s.run()
}

func (s Server) run() error { return osexec.Command("true").Run() }

func helper[T any](v T) T {
	local := 1
	_ = local
	return v
}
`
	r, err := File("demo.go", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if r.HasError {
		t.Error("clean source reported a syntax error")
	}
	check(t, "symbols", symbols(r), `
const MaxTries 9-9 parent=- exported=true | MaxTries = 3 | MaxTries is how often Run tries.
var counter 11-11 parent=- exported=false | counter int |
struct Server 14-16 parent=- exported=true | Server struct | Server serves things.
interface Handler 19-21 parent=- exported=true | Handler interface | Handler handles one request.
type ID 23-23 parent=- exported=true | ID string |
method Server.Start 28-31 parent=- exported=true | func (s *Server) Start(port int) error | Start starts the server.
method Server.run 33-33 parent=- exported=false | func (s Server) run() error |
function helper 35-39 parent=- exported=false | func helper[T any](v T) T |
`)
	check(t, "refs", refs(r), `
import |fmt| 4 from=-
import |os/exec|osexec 5 from=-
call fmt|Println| 29 from=Server.Start
call s|run| 30 from=Server.Start type=Server
call osexec|Command| 33 from=Server.run
call osexec.Command("true")|Run| 33 from=Server.run type=()osexec.Command
`)
}

func TestPython(t *testing.T) {
	src := `"""Module doc."""
import os
import numpy as np
from .models import Base, Item as It
from pkg.sub import thing

LIMIT = 10


class Store(Base, abc.ABC):
    """Keeps items. Thread-safe."""

    def add(self, item):
        """Add one item."""
        self._items.append(item)
        return helper(item)

    def _clear(self):
        pass


def helper(x):
    # not a docstring
    return os.path.join(x, np.zeros(1))
`
	r, err := File("store.py", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	check(t, "symbols", symbols(r), `
var LIMIT 7-7 parent=- exported=true | LIMIT = 10 |
class Store 10-19 parent=- exported=true | class Store(Base, abc.ABC) | Keeps items.
method Store.add 13-16 parent=Store exported=true | def add(self, item) | Add one item.
method Store._clear 18-19 parent=Store exported=false | def _clear(self) |
function helper 22-24 parent=- exported=true | def helper(x) |
`)
	check(t, "refs", refs(r), `
import |os| 2 from=-
import |numpy|np 3 from=-
import .models|Base| 4 from=-
import .models|Item|It 4 from=-
import pkg.sub|thing| 5 from=-
inherit |Base| 10 from=Store
inherit abc|ABC| 10 from=Store
call self._items|append| 15 from=Store.add type=#Store>_items
call |helper| 16 from=Store.add
call os.path|join| 24 from=helper type=os.path
call np|zeros| 24 from=helper
`)
}

// A comment line that starts with a quote keeps it; built-in calls aren't uses.
func TestCommentQuotesAndBuiltins(t *testing.T) {
	src := "package p\n\n// kind is a source type (\"directory\",\n// \"github\", ...).\nfunc kind(v any) string { return string(len(fmt.Sprint(v))) }\n"
	r, err := File("p.go", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	check(t, "symbols", symbols(r), `function kind 5-5 parent=- exported=false | func kind(v any) string | kind is a source type ("directory", "github", ...).`)
	check(t, "refs", refs(r), `call fmt|Sprint| 5 from=kind type=fmt`) // no import: fmt reads as a package-level name
}

// Grouped and multi-name package variables; generic calls and calls through
// a map's function, which read alike, aren't recorded.
func TestGoVarsAndGenericCalls(t *testing.T) {
	src := "package p\n\nvar (\n\tX = 1\n\tY = 2\n)\n\nvar P, Q int\n\nconst a, b = 1, 2\n\nfunc f() { G[int](1); pkg.H[string](); handlers[k](w) }\n"
	r, err := File("p.go", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	check(t, "symbols", symbols(r), `
var X 4-4 parent=- exported=true | X = 1 |
var Y 5-5 parent=- exported=true | Y = 2 |
var P 8-8 parent=- exported=true | P, Q int |
var Q 8-8 parent=- exported=true | P, Q int |
const a 10-10 parent=- exported=false | a, b = 1, 2 |
const b 10-10 parent=- exported=false | a, b = 1, 2 |
function f 12-12 parent=- exported=false | func f() |
`)
	check(t, "refs", refs(r), "") // explicit type arguments read like indexing: not recorded
}

func TestUnsupported(t *testing.T) {
	if Language("notes.txt") != "" {
		t.Error("a .txt file has no code map language")
	}
	if _, err := File("x.txt", []byte("hi")); err == nil {
		t.Error("an unsupported file should fail")
	}
}
