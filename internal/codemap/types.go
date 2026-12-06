package codemap

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/arminmacx/leftoff/internal/codemap/typenote"
)

// What a recorded type (typenote's notation: T, pkg.T, #Q, ()X, >f, >()m)
// means: one of the project's types, or nil when it isn't known. A
// library's type counts as not known: in Go it may be an interface a
// project type meets (io.Reader), in Python an annotation (Any, Iterable,
// a Protocol) or a library class a project value is passed as.
type typeOf struct {
	sym *Sym
}

// pyProtocol is the base that makes a Python class structural
// (typing.Protocol): classes that don't inherit from it can stand for it.
const pyProtocol = "Protocol"

// typeDepth bounds the steps one type follows across definitions (a
// function that returns what it calls, a field of its own type).
const typeDepth = 8

// where is a file a recorded type is read in.
type where struct {
	fileID     int64
	path, lang string
}

func whereOf(s Sym) where { return where{s.FileID, s.Path, s.Lang} }

// resolver works out recorded types for one question, remembering what it
// read. The first error stops it; later answers are "not known".
type resolver struct {
	d            *DB
	ctx          context.Context
	key          string
	goMod        string
	imports      map[int64][]ref
	byName       map[string][]Sym
	cache        map[string]typeOf
	pyBases      map[pyClass][]string // loadPyBases
	pyByName     map[string][]pyClass
	inherit      map[string]bool // inherits' answers
	override     map[string]bool // overridden's answers
	jsMods       map[string][]jsFile
	jsExports    map[int64][]string     // jsDefaults
	jsPkgs       []JSPackage            // jsPackages
	jsReachMemo  map[string]*jsReached  // jsReachable
	fileSyms     map[int64][]Sym        // symsOf
	fileInherits map[int64][]ref        // inheritsIn
	jsModules    map[int64]bool         // jsIsModule
	jsAliases    map[int64][]ref        // jsRenamed
	jsExportedAs map[string][]Sym       // jsExportedUnder
	jsNearest    map[string][]JSPackage // jsScopeMaps
	jsNames      map[string][]Sym       // jsImported
	jsSubs       map[string][]Sym       // jsSubclasses
	err          error
}

func (d *DB) resolver(ctx context.Context, key, goMod string) *resolver {
	return &resolver{d: d, ctx: ctx, key: key, goMod: goMod, imports: map[int64][]ref{}, byName: map[string][]Sym{}, cache: map[string]typeOf{}, inherit: map[string]bool{}, override: map[string]bool{}, jsMods: map[string][]jsFile{}, jsExports: map[int64][]string{}, fileSyms: map[int64][]Sym{}, jsReachMemo: map[string]*jsReached{}, fileInherits: map[int64][]ref{}, jsModules: map[int64]bool{}, jsAliases: map[int64][]ref{}, jsExportedAs: map[string][]Sym{}, jsNearest: map[string][]JSPackage{}, jsNames: map[string][]Sym{}, jsSubs: map[string][]Sym{}}
}

// certainty is certainty() with types: a call through a value whose type
// is one of the project's reaches that type's method (worked out) and no
// other. When the type has no method of that name (inherited, embedded, an
// interface's), or isn't known, the call is decided as before. In Python a
// subclass may override the method and any class may stand for a
// Protocol, so then every one of them stays as before (unclear).
func (rv *resolver) certainty(s Sym, same []Sym, r ref, imps []ref, in *Sym) string {
	if family(r.lang) != family(s.Lang) {
		return "" // a name alike in another language
	}
	if isSuperCall(r) {
		rv.imports[r.fileID] = imps
		return rv.superCertainty(s, r)
	}
	rv.imports[r.fileID] = imps
	if isJS(s.Lang) {
		// Imports settle most calls; a type only one through a value
		// (a maybe), which it makes sure or not s.
		c := rv.jsCertainty(s, r, imps, in)
		if c == Unclear {
			if t, ok := rv.typed(s, same, r); ok {
				return t
			}
		}
		return c
	}
	if c, ok := rv.typed(s, same, r); ok {
		return c
	}
	return certainty(s, same, r, imps, in, rv.goMod)
}

// typed decides a call through a value whose type is known and has a
// method of that name: s (worked out) or another (no); false otherwise.
func (rv *resolver) typed(s Sym, same []Sym, r ref) (string, bool) {
	if r.kind != "call" || r.recv == "" || !isMethodKind(s.Kind) && !slices.ContainsFunc(same, func(o Sym) bool { return isMethodKind(o.Kind) }) {
		return "", false // no method of that name for a type to have
	}
	t := rv.resolve(where{r.fileID, r.path, r.lang}, r.recv, 0)
	if t.sym == nil || rv.overridden(*t.sym, s, same) {
		return "", false
	}
	if owns(*t.sym, s) {
		return WorkedOut, true
	}
	for _, o := range same {
		if owns(*t.sym, o) {
			return "", true // it reaches that one
		}
	}
	return "", false
}

// owns: m is a method of type t (in its package, or its file in Python).
func owns(t, m Sym) bool {
	if m.Kind != "method" || m.Qname != t.Qname+"."+m.Name || m.Lang != t.Lang {
		return false
	}
	if t.Lang == "go" {
		return path.Dir(m.Path) == path.Dir(t.Path)
	}
	return m.FileID == t.FileID
}

// isTypeDef: a definition that is a type (methods can be declared on it).
func isTypeDef(kind string) bool { return isTypeKind(kind) || kind == "type" }

func (rv *resolver) resolve(w where, expr string, depth int) typeOf {
	if expr == "" || depth > typeDepth || rv.err != nil {
		return typeOf{}
	}
	key := w.path + "\x00" + expr
	if t, ok := rv.cache[key]; ok {
		return t
	}
	rv.cache[key] = typeOf{} // a type that leads back to itself isn't known
	parts := strings.Split(expr, typenote.Step)
	t := rv.base(w, parts[0], depth)
	for _, step := range parts[1:] {
		if t.sym == nil {
			return typeOf{}
		}
		t = rv.step(*t.sym, step, depth)
	}
	rv.cache[key] = t
	return t
}

func (rv *resolver) base(w where, b string, depth int) typeOf {
	switch {
	case strings.HasPrefix(b, typenote.InFile): // Python's self: a class in this file
		q := strings.TrimPrefix(b, typenote.InFile)
		for _, s := range rv.named(q[strings.LastIndex(q, ".")+1:]) {
			if s.FileID == w.fileID && s.Qname == q && isTypeDef(s.Kind) {
				return typeOf{sym: &s}
			}
		}
		return typeOf{}
	case strings.HasPrefix(b, typenote.Call): // what calling it gives
		t := rv.name(w, strings.TrimPrefix(b, typenote.Call))
		switch {
		case t.sym == nil:
			return typeOf{}
		case isTypeDef(t.sym.Kind):
			return t // a class or a conversion: an instance
		case t.sym.Kind == "function" || t.sym.Kind == "method":
			return rv.resolve(whereOf(*t.sym), t.sym.Result, depth+1)
		}
		return typeOf{}
	}
	t := rv.name(w, b)
	switch {
	case t.sym == nil || isTypeDef(t.sym.Kind):
		return t
	case t.sym.Kind == "var" || t.sym.Kind == "const":
		return rv.resolve(whereOf(*t.sym), t.sym.Result, depth+1)
	}
	return typeOf{} // a function itself
}

// step follows one step from type t: >()m what its method m gives, >f its field f.
func (rv *resolver) step(t Sym, step string, depth int) typeOf {
	if m, ok := strings.CutPrefix(step, typenote.Call); ok {
		for _, s := range rv.named(m) {
			if owns(t, s) {
				return rv.resolve(whereOf(s), s.Result, depth+1)
			}
		}
		return typeOf{}
	}
	typ, ok := rv.fieldOf(t, step)
	if !ok {
		return typeOf{} // no such field recorded, or a read error: not known either way
	}
	if isJS(t.Lang) {
		// A class that comes from t may set the field to another type
		// (this.store = new B() in a subclass): then it isn't known.
		for _, c := range rv.jsSubclasses(t.Name) {
			if other, ok := rv.fieldOf(c, step); ok && other != typ {
				return typeOf{}
			}
		}
	}
	return rv.resolve(whereOf(t), typ, depth+1)
}

// fieldOf is the type recorded for type t's field f; false if none is.
func (rv *resolver) fieldOf(t Sym, f string) (string, bool) {
	var typ string
	err := rv.d.db.QueryRowContext(rv.ctx, `SELECT recv FROM refs WHERE file_id = ? AND kind = 'field' AND qualifier = ? AND name = ? LIMIT 1`,
		t.FileID, t.Qname, f).Scan(&typ)
	return typ, err == nil
}

// name finds what a name means in file w: N (the file's package or
// module, or what an import there brought in) or q.N (N in the package or
// module q names).
func (rv *resolver) name(w where, n string) typeOf {
	q, name := "", n
	if i := strings.LastIndex(n, "."); i >= 0 {
		q, name = n[:i], n[i+1:]
	}
	imps, err := rv.importsOf(w.fileID)
	if err != nil {
		return typeOf{}
	}
	switch {
	case isJS(w.lang):
		return rv.jsName(w, q, name, imps)
	case w.lang == "go":
		if q == "" {
			for _, s := range rv.named(name) {
				if s.Kind != "method" && path.Dir(s.Path) == path.Dir(w.path) {
					return typeOf{sym: &s}
				}
			}
			return typeOf{}
		}
		for _, im := range imps {
			local := im.alias
			if local == "" {
				local = path.Base(im.name)
			}
			if local != q {
				continue
			}
			for _, s := range rv.named(name) {
				if s.Kind != "method" && goImportReaches(im.name, path.Dir(s.Path), rv.goMod) {
					return typeOf{sym: &s}
				}
			}
			return typeOf{}
		}
	case w.lang == "python":
		module := "" // the module N is looked up in
		if q == "" {
			for _, s := range rv.named(name) {
				if s.FileID == w.fileID && s.Qname == name {
					return typeOf{sym: &s}
				}
			}
			for _, im := range imps { // from m import N [as alias]
				if im.qual != "" && (im.alias == name || im.alias == "" && im.name == name) {
					module, name = im.qual, im.name
					break
				}
			}
		} else {
			first, rest, _ := strings.Cut(q, ".")
			for _, im := range imps {
				switch {
				case im.qual == "" && im.alias == first: // import a.b as first
					module = im.name
				case im.qual == "" && im.alias == "" && strings.SplitN(im.name, ".", 2)[0] == first: // import first[.x]
					module = first
				case im.qual != "" && (im.alias == first || im.alias == "" && im.name == first): // from pkg import first (a module)
					module = im.qual + "." + im.name
				default:
					continue
				}
				if rest != "" {
					module += "." + rest
				}
				break
			}
		}
		if module == "" {
			return typeOf{}
		}
		for _, s := range rv.named(name) {
			if s.Qname == name && pyImportReaches(module, w.path, pyModule(s.Path)) {
				return typeOf{sym: &s}
			}
		}
	}
	return typeOf{}
}

// named lists the project's definitions with this name (remembered).
func (rv *resolver) named(name string) []Sym {
	if s, ok := rv.byName[name]; ok {
		return s
	}
	s, err := rv.d.byName(rv.ctx, rv.key, name)
	if err != nil {
		rv.err = err
	}
	rv.byName[name] = s
	return s
}

func (rv *resolver) importsOf(fileID int64) ([]ref, error) {
	if imps, ok := rv.imports[fileID]; ok {
		return imps, nil
	}
	m, err := rv.d.fileImports(rv.ctx, []int64{fileID})
	if err != nil {
		rv.err = err
		return nil, err
	}
	rv.imports[fileID] = m[fileID]
	return m[fileID], nil
}

// filesOf are files' definitions and imports, each file read once (a
// resolver shared across questions reads a file the next one needs again).
func (rv *resolver) filesOf(ids []int64) (map[int64][]Sym, map[int64][]ref, error) {
	var noSyms, noImps []int64
	for _, id := range ids {
		if _, ok := rv.fileSyms[id]; !ok {
			noSyms = append(noSyms, id)
		}
		if _, ok := rv.imports[id]; !ok {
			noImps = append(noImps, id)
		}
	}
	if len(noSyms) > 0 {
		m, err := rv.d.fileSyms(rv.ctx, noSyms)
		if err != nil {
			return nil, nil, err
		}
		for _, id := range noSyms {
			rv.fileSyms[id] = m[id]
		}
	}
	if len(noImps) > 0 {
		m, err := rv.d.fileImports(rv.ctx, noImps)
		if err != nil {
			return nil, nil, err
		}
		for _, id := range noImps {
			rv.imports[id] = m[id]
		}
	}
	syms, imps := map[int64][]Sym{}, map[int64][]ref{}
	for _, id := range ids {
		syms[id], imps[id] = rv.fileSyms[id], rv.imports[id]
	}
	return syms, imps, nil
}

// overridden: in Python, t is a Protocol, or one of the same-named methods
// (s among them) is in a class that inherits from t.
func (rv *resolver) overridden(t, s Sym, same []Sym) bool {
	if isJS(t.Lang) {
		return rv.jsOverridden(t, s, same)
	}
	if t.Lang != "python" {
		return false // Go: a method set is fixed by the type
	}
	key := fmt.Sprint(t.ID, "\x00", s.ID)
	if v, ok := rv.override[key]; ok {
		return v
	}
	v := rv.loadPyBases() == nil && rv.inheritsAt(pyClass{t.FileID, t.Qname}, pyProtocol, 0)
	for _, m := range append([]Sym{s}, same...) {
		if v {
			break
		}
		if m.Kind == "method" && m.Lang == "python" && rv.inherits(m, t.Name, 0) {
			v = true
			break
		}
	}
	rv.override[key] = v
	return v
}

// inherits: method m's class comes from a class named base (by the names
// bases are written with: any base of that name counts).
func (rv *resolver) inherits(m Sym, base string, depth int) bool {
	i := strings.LastIndex(m.Qname, ".")
	if i < 0 || rv.loadPyBases() != nil {
		return false
	}
	return rv.inheritsAt(pyClass{m.FileID, m.Qname[:i]}, base, depth)
}

func (rv *resolver) inheritsAt(c pyClass, base string, depth int) bool {
	if depth > typeDepth {
		return false
	}
	key := fmt.Sprint(c.fileID, "\x00", c.qname, "\x00", base)
	if v, ok := rv.inherit[key]; ok {
		return v
	}
	rv.inherit[key] = false // a class that comes from itself doesn't
	v := false
	for _, b := range rv.pyBases[c] {
		if b == base {
			v = true
			break
		}
		for _, bc := range rv.pyByName[b] {
			if rv.inheritsAt(bc, base, depth+1) {
				v = true
				break
			}
		}
	}
	rv.inherit[key] = v
	return v
}

// pyClass is a Python class: its file and qualified name.
type pyClass struct {
	fileID int64
	qname  string
}

// loadPyBases reads, once, every Python class's bases as written (its
// inherit uses); a class is found under the last part of its name.
func (rv *resolver) loadPyBases() error {
	if rv.pyBases != nil || rv.err != nil {
		return rv.err
	}
	rv.pyBases, rv.pyByName = map[pyClass][]string{}, map[string][]pyClass{}
	type span struct {
		c          pyClass
		start, end int
	}
	classes := map[int64][]span{}
	rows, err := rv.d.db.QueryContext(rv.ctx, `SELECT s.file_id, s.qname, s.name, s.start_line, s.end_line FROM symbols s
		JOIN files f ON f.id = s.file_id JOIN projects p ON p.id = f.project_id
		WHERE p.key = ? AND f.lang = 'python' AND s.kind = 'class'`, rv.key)
	if err != nil {
		rv.err = err
		return err
	}
	for rows.Next() {
		var sp span
		var name string
		if err := rows.Scan(&sp.c.fileID, &sp.c.qname, &name, &sp.start, &sp.end); err != nil {
			rows.Close()
			rv.err = err
			return err
		}
		classes[sp.c.fileID] = append(classes[sp.c.fileID], sp)
		rv.pyByName[name] = append(rv.pyByName[name], sp.c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		rv.err = err
		return err
	}
	rows, err = rv.d.db.QueryContext(rv.ctx, `SELECT r.file_id, r.line, r.name FROM refs r
		JOIN files f ON f.id = r.file_id JOIN projects p ON p.id = f.project_id
		WHERE p.key = ? AND f.lang = 'python' AND r.kind = 'inherit'`, rv.key)
	if err != nil {
		rv.err = err
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var fileID int64
		var line int
		var name string
		if err := rows.Scan(&fileID, &line, &name); err != nil {
			rv.err = err
			return err
		}
		var in *span // the innermost class the base is written in
		for i, sp := range classes[fileID] {
			if sp.start <= line && line <= sp.end && (in == nil || sp.start >= in.start) {
				in = &classes[fileID][i]
			}
		}
		if in != nil {
			rv.pyBases[in.c] = append(rv.pyBases[in.c], name)
		}
	}
	if err := rows.Err(); err != nil {
		rv.err = err
	}
	return rv.err
}
