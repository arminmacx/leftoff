package codemap

import (
	"path"
	"slices"
	"strings"
)

// JavaScript and TypeScript: a module is a file, named in an import by a
// path relative to the importing file ("./ui/button", extension optional,
// a folder meaning its index file), or by a name the project's build
// settings map (tsconfig paths such as "@/ui/button") or a package's.

// jsExts are the endings a module's file may have, ".d.ts" first.
var jsExts = []string{".d.ts", ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs"}

// isJS: the language is JavaScript or TypeScript (they import each other).
func isJS(lang string) bool {
	return lang == "javascript" || lang == "typescript" || lang == "tsx"
}

// family is a language's group: languages in one group call each other.
func family(lang string) string {
	if isJS(lang) {
		return "js"
	}
	return lang
}

// jsModule is a file's module: ui/button.tsx is ui/button, ui/index.ts is
// ui, index.js at the root is ".".
func jsModule(p string) string {
	for _, e := range jsExts {
		if strings.HasSuffix(p, e) {
			p = strings.TrimSuffix(p, e)
			break
		}
	}
	if p == "index" {
		return "."
	}
	return strings.TrimSuffix(p, "/index")
}

// jsSpec reads an import's module as written in file from: a relative one
// as the module it names (relative true), any other as written.
func jsSpec(spec, from string) (mod string, relative bool) {
	if spec != "." && spec != ".." && !strings.HasPrefix(spec, "./") && !strings.HasPrefix(spec, "../") {
		return spec, false
	}
	return jsModule(path.Join(path.Dir(from), spec)), true
}

// How surely an import names a module: no, maybe (a mapped name whose end
// matches), yes.
const (
	reachNo = iota
	reachMaybe
	reachYes
)

// jsReach says whether name, imported from spec in file from, is
// definition s: spec names s's module, or a module that passes name on
// from it (export { name } from, export * from, or importing it there).
func (rv *resolver) jsReach(spec, name, from string, s Sym) int {
	target := jsModule(s.Path)
	mod, found := rv.jsResolve(spec, from)
	if !found {
		return rv.jsUnresolved(spec, target)
	}
	r := rv.jsReachable(mod, name)
	top, _, _ := strings.Cut(s.Qname, ".") // s, or the class s is in
	if r.at[jsStep(target, "")] || r.at[jsStep(target, top)] || r.at[jsStep(target, "default")] && slices.Contains(rv.jsDefaults(s.FileID), top) {
		return reachYes
	}
	best := reachNo
	for _, sp := range r.specs {
		best = max(best, rv.jsUnresolved(sp, target))
	}
	return best
}

// jsUnresolved says whether an import the project doesn't resolve (spec,
// not relative) may name module target.
func (rv *resolver) jsUnresolved(spec, target string) int {
	if p, _, own := rv.jsPackage(spec); own {
		// The project's own package, its file not in the code map: maybe
		// any of the package's (not of a package in a folder inside it).
		if rv.jsPackageOf(target) == p.Dir {
			return reachMaybe
		}
		return reachNo
	}
	// A name the build settings map ("@/ui/button", "~/ui", "src/ui"):
	// its path after the alias may be where s is, or a folder above it.
	// One word without a mark (react, http) is a package: the project's
	// own only as a folder of that name (a workspace package such as
	// packages/zod), never a file named alike (src/http.ts).
	rest := spec
	switch {
	case strings.HasPrefix(rest, "node:"):
		return reachNo
	case strings.HasPrefix(rest, "@") || strings.HasPrefix(rest, "~") || strings.HasPrefix(rest, "#"):
		_, rest, _ = strings.Cut(rest, "/")
	case !strings.Contains(rest, "/"):
		if strings.HasPrefix(target, rest+"/") || strings.Contains(target, "/"+rest+"/") {
			return reachMaybe
		}
		return reachNo
	}
	if rest != "" && (target == rest || strings.HasSuffix(target, "/"+rest) || strings.HasPrefix(target, rest+"/") || strings.Contains(target, "/"+rest+"/")) {
		return reachMaybe
	}
	return reachNo
}

// jsReached is where a name imported from a module may lead: the modules
// it passes through, with the name it has there (jsStep; the one defining
// it among them), and the imports on the way the project doesn't resolve,
// as written.
type jsReached struct {
	at    map[string]bool
	specs []string
}

// jsStep is the key of module mod and a name in it in jsReached.at.
func jsStep(mod, name string) string { return mod + "\x00" + name }

// jsReachable is where name, imported from module mod, may lead
// (remembered). It goes out one step at a time, at most typeDepth steps,
// each module and name once: the same answer whatever order the files
// passing it on (index files passing names to each other) are met in.
func (rv *resolver) jsReachable(mod, name string) *jsReached {
	key := mod + "\x00" + name
	if r, ok := rv.jsReachMemo[key]; ok {
		return r
	}
	r := &jsReached{at: map[string]bool{}}
	type step struct{ mod, name string }
	seen := map[step]bool{{mod, name}: true}
	level := []step{{mod, name}}
	for depth := 0; len(level) > 0; depth++ {
		var next []step
		for _, at := range level {
			renamed := false // export { c as name }: c, here or imported here, not a definition here named so
			for _, f := range rv.jsFiles(at.mod) {
				for _, e := range rv.jsRenamed(f.id) {
					if e.alias != at.name || at.name == "" {
						continue
					}
					renamed = true
					if st := (step{at.mod, e.name}); depth < typeDepth && !seen[st] {
						seen[st] = true
						next = append(next, st)
					}
				}
			}
			if !renamed {
				r.at[jsStep(at.mod, at.name)] = true
			}
			if depth >= typeDepth || at.name == "" || renamed {
				continue
			}
			for _, f := range rv.jsFiles(at.mod) {
				imps, err := rv.importsOf(f.id)
				if err != nil {
					return &jsReached{at: map[string]bool{}} // rv.err says so: nothing half-read is used
				}
				for _, im := range imps {
					n := ""
					switch {
					case im.qual == "":
						continue // a module kept in a name
					case im.name == "*" && at.name != "default": // export * passes on all but the default
						n = at.name
					case im.alias == at.name || im.alias == "" && im.name == at.name:
						n = im.name
					default:
						continue
					}
					m, found := rv.jsResolve(im.qual, f.path)
					if !found {
						r.specs = append(r.specs, im.qual)
						continue
					}
					if n == "default" && im.alias != "" && !rv.jsHasDefault(m) {
						// A default not read as one name (export default
						// memo(Canvas)): the definition it's imported as.
						r.at[jsStep(m, im.alias)] = true
					}
					if st := (step{m, n}); !seen[st] {
						seen[st] = true
						next = append(next, st)
					}
				}
			}
		}
		level = next
	}
	rv.jsReachMemo[key] = r
	return r
}

type jsFile struct {
	id   int64
	path string
}

// jsFiles are the project's files of module mod (remembered).
func (rv *resolver) jsFiles(mod string) []jsFile {
	if f, ok := rv.jsMods[mod]; ok {
		return f
	}
	var names []any
	base := mod + "/index"
	if mod == "." {
		base = "index"
	}
	for _, e := range jsExts {
		if mod != "." {
			names = append(names, mod+e)
		}
		names = append(names, base+e)
	}
	var files []jsFile
	rows, err := rv.d.db.QueryContext(rv.ctx, `SELECT f.id, f.path FROM files f JOIN projects p ON p.id = f.project_id
		WHERE p.key = ? AND f.path IN (?`+strings.Repeat(", ?", len(names)-1)+`)`, append([]any{rv.key}, names...)...)
	if err != nil {
		rv.err = err
		return nil
	}
	defer rows.Close()
	for rows.Next() {
		var f jsFile
		if err := rows.Scan(&f.id, &f.path); err != nil {
			rv.err = err
			return nil
		}
		files = append(files, f)
	}
	if err := rows.Err(); err != nil {
		rv.err = err
	}
	rv.jsMods[mod] = files
	return files
}

// jsCertainty is certainty() for JavaScript and TypeScript.
func (rv *resolver) jsCertainty(s Sym, r ref, imps []ref, in *Sym) string {
	if r.kind == "call" && (s.Kind == "interface" || s.Kind == "type" || s.Kind == "enum") {
		return "" // only a type: a call reaches the function or class of that name
	}
	sameFile := r.fileID == s.FileID
	if sameFile && r.name != s.Name {
		return "" // a name s is exported as means nothing in its own file
	}
	top := s.Qname == s.Name // a module's own definition, not one inside another
	method := isMethodKind(s.Kind)
	reached := func(how int) string {
		switch how {
		case reachYes:
			return WorkedOut
		case reachMaybe:
			return Unclear
		}
		return ""
	}
	seg, rest, _ := strings.Cut(r.qual, ".")
	if r.qual == "" {
		if !top && !method {
			// A function inside another is reached only from inside that one.
			outer := strings.TrimSuffix(s.Qname, "."+s.Name)
			if sameFile && in != nil && (in.Qname == outer || strings.HasPrefix(in.Qname, outer+".")) {
				return Written
			}
			return ""
		}
		if sameFile && !method {
			return Written
		}
		for _, im := range imps {
			local := im.alias
			if local == "" {
				local = im.name
			}
			if local != r.name {
				continue
			}
			if !top || method {
				return ""
			}
			// import X from './m'; X(), or const X = require('./m'); X(): the
			// module's default export (CommonJS's module.exports)
			if im.qual == "" && rv.jsDefaultName(im.name, r.path) == "" {
				// module.exports set to what isn't one name read here
				// (Object.assign(f, …), a long chain): maybe any of the module's
				if rv.jsReach(im.name, "", r.path, s) != reachNo {
					return Unclear
				}
				return ""
			}
			if im.name == "default" || im.qual == "" {
				spec := im.qual
				if im.qual == "" {
					spec = im.name
				}
				if !rv.jsIsDefault(s) {
					return ""
				}
				return reached(rv.jsReach(spec, "default", r.path, s))
			}
			if _, found := rv.jsResolve(im.qual, r.path); !found && im.name != s.Name {
				return "" // another name from a module not followed: not s
			}
			return reached(rv.jsReach(im.qual, im.name, r.path, s)) // import { f } from './m'; f(), also f exported as another's name
		}
		if !sameFile && !method && len(imps) == 0 && !rv.jsIsModule(s.FileID) && !rv.jsDefinedAt(r, in) {
			return Unclear // a page script's top-level names are global (a module's are its own)
		}
		return ""
	}
	if seg == "this" && rest == "" && method && sameFile && in != nil && strings.HasPrefix(in.Qname, strings.TrimSuffix(s.Qname, s.Name)) {
		return WorkedOut // a method of the class the caller is in
	}
	for _, im := range imps {
		local := im.alias
		if local == "" {
			local = im.name
		}
		if local != seg {
			continue
		}
		switch {
		case im.qual == "" && rest == "" && top && !method: // import * as ns; ns.f()
			return reached(rv.jsReach(im.name, r.name, r.path, s))
		case im.qual == "" && rest != "" && !strings.Contains(rest, ".") && s.Qname == rest+"."+s.Name: // ns.Foo.make()
			return reached(rv.jsReach(im.name, rest, r.path, s))
		case im.qual != "" && rest == "" && s.Qname == im.name+"."+s.Name: // import { Foo }; Foo.make()
			return reached(rv.jsReach(im.qual, im.name, r.path, s))
		case im.qual != "" && rest == "" && top && !method: // import { ns } from './index' (export * as ns from './x'); ns.f()
			return reached(rv.jsPassedModule(im.qual, im.name, r.name, r.path, s))
		case method:
			spec := im.qual
			if spec == "" {
				spec = im.name
			}
			if _, found := rv.jsResolve(spec, r.path); !found && rv.jsReach(spec, "", r.path, s) == reachNo {
				return "" // a package's value: axios.get()
			}
			return Unclear // an imported value: maybe an object of s's class
		}
		return ""
	}
	if method {
		return Unclear // through a value of unknown type
	}
	return ""
}

// jsIsModule: file fileID is a module (it imports or exports), so its
// top-level names are its own (remembered).
func (rv *resolver) jsIsModule(fileID int64) bool {
	if m, ok := rv.jsModules[fileID]; ok {
		return m
	}
	var m bool
	err := rv.d.db.QueryRowContext(rv.ctx, `SELECT EXISTS (SELECT 1 FROM refs WHERE file_id = ? AND kind IN ('module', 'import', 'export'))`, fileID).Scan(&m)
	if err != nil {
		rv.err = err
	}
	rv.jsModules[fileID] = m
	return m
}

// jsDefinedAt: a value named like call r's name is in its file where the
// call sees it (in a function around the call, or at the top of a module),
// so the call reaches no other file's. A page script's top-level one
// doesn't hide another script's: they share the page's names, and the
// one loaded last is called.
func (rv *resolver) jsDefinedAt(r ref, in *Sym) bool {
	for _, d := range rv.symsOf(r.fileID) {
		if d.Name != r.name || isMethodKind(d.Kind) || d.Kind == "interface" || d.Kind == "type" || d.Kind == "enum" {
			continue
		}
		outer := strings.TrimSuffix(d.Qname, "."+d.Name)
		if d.Qname == d.Name && rv.jsIsModule(r.fileID) || d.Qname != d.Name && in != nil && (in.Qname == outer || strings.HasPrefix(in.Qname, outer+".")) {
			return true
		}
	}
	return false
}

// jsDefaults are the names file fileID exports as its default (remembered).
func (rv *resolver) jsDefaults(fileID int64) []string {
	if names, ok := rv.jsExports[fileID]; ok {
		return names
	}
	var names []string
	rows, err := rv.d.db.QueryContext(rv.ctx, `SELECT name FROM refs WHERE file_id = ? AND kind = 'export' AND alias = ''`, fileID)
	if err != nil {
		rv.err = err
		return nil
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rv.err = err
			return nil
		}
		names = append(names, n)
	}
	if err := rows.Err(); err != nil {
		rv.err = err
	}
	rv.jsExports[fileID] = names
	return names
}

// jsHasDefault: module mod has a default export read as one name.
func (rv *resolver) jsHasDefault(mod string) bool {
	for _, f := range rv.jsFiles(mod) {
		if len(rv.jsDefaults(f.id)) > 0 {
			return true
		}
	}
	return false
}

// jsRenamed are file fileID's definitions exported under another name
// (export refs with alias) (remembered).
func (rv *resolver) jsRenamed(fileID int64) []ref {
	if r, ok := rv.jsAliases[fileID]; ok {
		return r
	}
	var out []ref
	rows, err := rv.d.db.QueryContext(rv.ctx, `SELECT name, alias FROM refs WHERE file_id = ? AND kind = 'export' AND alias <> ''`, fileID)
	if err != nil {
		rv.err = err
		return nil
	}
	defer rows.Close()
	for rows.Next() {
		r := ref{fileID: fileID, kind: "export"}
		if err := rows.Scan(&r.name, &r.alias); err != nil {
			rv.err = err
			return nil
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		rv.err = err
	}
	rv.jsAliases[fileID] = out
	return out
}

// jsExportedUnder are the project's top-level definitions exported under
// name though named otherwise (export { _enum as enum }) (remembered).
func (rv *resolver) jsExportedUnder(name string) []Sym {
	if s, ok := rv.jsExportedAs[name]; ok {
		return s
	}
	var out []Sym
	rows, err := rv.d.db.QueryContext(rv.ctx, `SELECT DISTINCT e.file_id, e.name FROM refs e JOIN files f ON f.id = e.file_id JOIN projects p ON p.id = f.project_id
		WHERE p.key = ? AND e.kind = 'export' AND e.alias = ?`, rv.key, name)
	if err != nil {
		rv.err = err
		return nil
	}
	type local struct {
		fileID int64
		name   string
	}
	var found []local
	for rows.Next() {
		var l local
		if err := rows.Scan(&l.fileID, &l.name); err != nil {
			rows.Close()
			rv.err = err
			return nil
		}
		found = append(found, l)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		rv.err = err
	}
	for _, l := range found {
		for _, s := range rv.symsOf(l.fileID) {
			if s.Name == l.name && s.Qname == s.Name {
				out = append(out, s)
			}
		}
	}
	rv.jsExportedAs[name] = out
	return out
}

// jsIsDefault: s is its file's default export.
func (rv *resolver) jsIsDefault(s Sym) bool {
	return s.Qname == s.Name && slices.Contains(rv.jsDefaults(s.FileID), s.Name)
}

// jsDefaultName is the name of the definition a default import (from spec,
// in file from) brings in: the module's default export, or the one it
// passes on (module.exports = require('./lib/m')); "" if not found.
func (rv *resolver) jsDefaultName(spec, from string) string {
	return rv.jsDefaultAt(spec, from, 0)
}

func (rv *resolver) jsDefaultAt(spec, from string, depth int) string {
	mod, ok := rv.jsResolve(spec, from)
	if !ok || depth >= typeDepth {
		return ""
	}
	for _, f := range rv.jsFiles(mod) {
		if names := rv.jsDefaults(f.id); len(names) > 0 {
			return names[0]
		}
	}
	for _, f := range rv.jsFiles(mod) {
		imps, err := rv.importsOf(f.id)
		if err != nil {
			return ""
		}
		for _, im := range imps {
			if im.name == "default" && im.alias == "" && im.qual != "" {
				if n := rv.jsDefaultAt(im.qual, f.path, depth+1); n != "" {
					return n
				}
			}
		}
	}
	return ""
}

// jsPassedModule: imported from spec (in file from), ns is a module the
// imported one passes on whole (export * as ns from './x'), and its name
// is definition s.
func (rv *resolver) jsPassedModule(spec, ns, name, from string, s Sym) int {
	mod, found := rv.jsResolve(spec, from)
	if !found {
		return reachNo
	}
	best := reachNo
	for _, f := range rv.jsFiles(mod) {
		imps, err := rv.importsOf(f.id)
		if err != nil {
			return reachNo
		}
		for _, im := range imps {
			if im.qual == "" && im.alias == ns {
				best = max(best, rv.jsReach(im.name, name, f.path, s))
			}
		}
	}
	return best
}
