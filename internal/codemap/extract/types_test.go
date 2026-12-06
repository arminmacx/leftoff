package extract

import (
	"fmt"
	"strings"
	"testing"
)

// typed renders what a file says about types: each call through a value
// with the value's type, each function's or variable's result, each field.
func typed(r *Result) string {
	var b strings.Builder
	for _, s := range r.Symbols {
		if s.Result != "" {
			fmt.Fprintf(&b, "result %s = %s\n", s.Qname, s.Result)
		}
	}
	for _, x := range r.Refs {
		switch {
		case x.Kind == "field":
			fmt.Fprintf(&b, "field %s.%s = %s\n", x.Qualifier, x.Name, x.Recv)
		case x.Kind == "call" && x.Recv != "":
			fmt.Fprintf(&b, "call %d %s.%s on %s\n", x.Line, x.Qualifier, x.Name, x.Recv)
		}
	}
	return b.String()
}

func TestGoTypes(t *testing.T) {
	src := `package a

import (
	"os/exec"
	st "example.com/x/store"
)

type Server struct {
	db    *st.DB
	cache Cache
	*Base
	name  string
}

var Default = &Server{}

func New() (*Server, error) { return &Server{}, nil }

func (s *Server) Run(c Cache, w *st.Writer) {
	s.db.Close()
	s.cache.Get()
	c.Get()
	w.Flush()
	srv, err := New()
	srv.Run(nil, nil)
	err.Error()
	db := st.Open()
	db.Query()
	b := &Box{}
	b.Fill()
	n := new(Box)
	n.Fill()
	exec.Command("x").Run()
	Default.Run(nil, nil)
	s.Base.Hello()
	s.db.Tx().Commit()
	for _, it := range items {
		it.Do()
	}
	if s := other(); true {
		s.Shadowed()
	}
	s.After()
	func() { db.Query() }()
	var v Cache = c
	v.Get()
}
`
	r, err := File("a/a.go", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	check(t, "types", typed(r), `
result Default = Server
result New = Server
field Server.db = st.DB
field Server.cache = Cache
field Server.Base = Base
call 20 s.db.Close on Server>db
call 21 s.cache.Get on Server>cache
call 22 c.Get on Cache
call 23 w.Flush on st.Writer
call 25 srv.Run on ()New
call 28 db.Query on ()st.Open
call 30 b.Fill on Box
call 32 n.Fill on Box
call 33 exec.Command("x").Run on ()exec.Command
call 34 Default.Run on Default
call 35 s.Base.Hello on Server>Base
call 36 s.db.Tx on Server>db
call 36 s.db.Tx().Commit on Server>db>()Tx
call 41 s.Shadowed on ()other
call 43 s.After on Server
call 44 db.Query on ()st.Open
call 46 v.Get on Cache
`)
}

func TestPythonTypes(t *testing.T) {
	src := `import os
import app.models as m
from app.repo import Repo

class Service(Base):
    cache: Cache
    limit = 3

    def __init__(self, repo: Repo, opt: Optional[Opt] = None, *args):
        self.repo = repo
        self.store = m.Store()
        self.log = make_log()

    def run(self, other: 'Service') -> 'Result':
        self.repo.save()
        self.store.flush()
        self.cache.get()
        other.run(None)
        r = Repo()
        r.save()
        res = self.run(other)
        res.show()
        for item in self.items():
            item.do()
        [x.y() for x in []]
        os.path.join("a")
        self.helper()

    @staticmethod
    def build(conf):
        conf.load()

def make() -> Service:
    s = Service(None)
    s.run(s)
    return s

default = make()
`
	r, err := File("app/service.py", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	check(t, "types", typed(r), `
result Service.run = Result
result make = Service
result default = ()make
field Service.cache = Cache
field Service.repo = Repo
field Service.store = ()m.Store
field Service.log = ()make_log
call 15 self.repo.save on #Service>repo
call 16 self.store.flush on #Service>store
call 17 self.cache.get on #Service>cache
call 18 other.run on Service
call 20 r.save on ()Repo
call 21 self.run on #Service
call 22 res.show on #Service>()run
call 23 self.items on #Service
call 26 os.path.join on os.path
call 27 self.helper on #Service
call 35 s.run on ()Service
`)
}

// A name or field given two types is not known; None doesn't count; a
// loop's later assignment counts; a[i] = and a.b = bind nothing; a Go
// type switch's variable is its own in every case.
func TestTypesAmbiguous(t *testing.T) {
	py := `class C:
    def __init__(self):
        self.backend = Redis()
        self.cache = None
        self.items = {}

    def swap(self):
        self.backend = Memory()
        self.cache = Cache()

    def run(self, c):
        if c:
            s = A()
        else:
            s = B()
        s.save()
        self.items[c] = 1
        self.go()
        x = None
        x = Repo()
        x.save()
        for _ in range(3):
            y.flush()
            y = Store()
`
	r, err := File("c.py", []byte(py))
	if err != nil {
		t.Fatal(err)
	}
	check(t, "python", typed(r), `
field C.cache = ()Cache
call 18 self.go on #C
call 21 x.save on ()Repo
call 23 y.flush on ()Store
`)
	gosrc := "package p\n\nfunc f(x A, y any) {\n\tswitch x := y.(type) {\n\tcase B:\n\t\tx.Run()\n\t}\n\tx.Run()\n}\n"
	r, err = File("p.go", []byte(gosrc))
	if err != nil {
		t.Fatal(err)
	}
	check(t, "go", typed(r), "call 8 x.Run on A")
}

// TypeScript: what is written (annotations, return types, fields,
// constructor parameter properties), new C(), this in a class's methods;
// a written type stands, a name given two types isn't known, null aside.
func TestTSTypes(t *testing.T) {
	src := `import { Store } from './store';
import * as m from './m';
const lib = require('./lib');
export const shared = new Store();
let swapped = new Store();
let kept: Store = new Store();
class Repo {
  db: m.Db | null;
  cache = new m.Cache();
  later;
  constructor(private store: Store, readonly name: string, plain: Store) {
    this.later = new Store();
    this.store.save();
  }
  get(a: Store[], b?: Map<string, Store>): Store {
    const s = new Store();
    let t = this.find();
    let u = null;
    u = new Store();
    let v = new Store();
    v = make();
    const { w } = s;
    for (const x of a) { x.save(); }
    s.save(); t.save(); u.save(); v.save(); w.save();
    this.db.open(); this.cache.get(); this.later.save(); plain;
    (s as m.Other).run(); lib.go(); m.f(); kept.save(); swapped.save();
    const h = () => this.store.save();
    function inner() { this.store.save(); }
    const o = { k() { this.store.save(); } };
    let z = new Store();
    const reset = () => { z = make(); };
    z.save();
    return s;
  }
  find(): Store | undefined { return undefined; }
  static make() { this.store.save(); }
  handle = (): Repo => this;
}
export function make(): m.Thing { return new m.Thing(); }
swapped = make();
class Box {
  db: Store;
  pair: Store | m.Thing;
  constructor() { this.db = make(); }
  run() {
    let k: Store = new Store();
    k = make();
    let z = new Store();
    [1].forEach(function () { this.db.save(); });
    k.save(); z.save(); this.db.save(); this.pair.save();
    function setz() { z = make(); }
    let y = new Store();
    y.save();
    on(() => { y = make(); });
  }
}
`
	r, err := File("a.ts", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	check(t, "types", typed(r), `
result shared = Store
result kept = Store
result Repo.get = Store
result Repo.find = Store
result Repo.handle = Repo
result make = m.Thing
field Repo.db = m.Db
field Repo.cache = m.Cache
field Repo.store = Store
field Repo.later = Store
call 13 this.store.save on #Repo>store
call 17 this.find on #Repo
call 24 s.save on Store
call 24 t.save on #Repo>()find
call 24 u.save on Store
call 25 this.db.open on #Repo>db
call 25 this.cache.get on #Repo>cache
call 25 this.later.save on #Repo>later
call 26 (s as m.Other).run on m.Other
call 26 kept.save on kept
call 26 swapped.save on swapped
call 27 this.store.save on #Repo>store
field Box.db = Store
call 50 k.save on Store
call 50 this.db.save on #Box>db
call 50 this.pair.save on #Box>pair
`)
}
