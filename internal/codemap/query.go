package codemap

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"
	"time"
)

// How sure the code map is that a use reaches a definition.
const (
	Written   = "written"    // stated in the code: same file, or same Go package
	WorkedOut = "worked out" // through an import, the enclosing class, or the only definition of that name
	Unclear   = "unclear"    // one of several definitions with that name; the type isn't known
)

// Sym is a definition as the code map answers with it.
type Sym struct {
	ID                int64
	FileID            int64
	Path, Lang        string
	Kind, Name, Qname string
	Signature, Doc    string
	Start, End        int
	Exported          bool
	Result            string // what calling it gives, or a variable's type (typenote's notation)
}

// Use is one place a definition is used (a caller), or one definition a
// piece of code uses (a call).
type Use struct {
	Path      string
	Line      int
	In        string // the definition the use is written in; "" at top level
	Certainty string
	Target    *Sym // for a call: the definition it reaches
}

// ref is a stored use, with its file.
type ref struct {
	fileID                  int64
	path, lang              string
	line                    int
	kind, name, qual, alias string
	recv                    string // a call through a value: the value's type (typenote's notation)
}

const symCols = `s.id, s.file_id, f.path, f.lang, s.kind, s.name, s.qname, s.signature, s.doc, s.start_line, s.end_line, s.exported, s.result`

func scanSyms(rows *sql.Rows) ([]Sym, error) {
	defer rows.Close()
	var out []Sym
	for rows.Next() {
		var s Sym
		if err := rows.Scan(&s.ID, &s.FileID, &s.Path, &s.Lang, &s.Kind, &s.Name, &s.Qname, &s.Signature, &s.Doc, &s.Start, &s.End, &s.Exported, &s.Result); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// Find looks a name up in the project: exact name or qualified name first,
// then names containing it (any case). With file set (relative to the
// project, with /), only definitions in that file or in a file whose path
// ends with it count.
func (d *DB) Find(ctx context.Context, key, query, file string, limit int) ([]Sym, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	const from = ` FROM symbols s JOIN files f ON f.id = s.file_id JOIN projects p ON p.id = f.project_id
		WHERE p.key = ?1 AND (?2 = '' OR f.path = ?2 OR substr(f.path, -length(?2) - 1) = '/' || ?2)`
	rows, err := d.db.QueryContext(ctx, `SELECT `+symCols+from+` AND (s.name = ?3 OR s.qname = ?3)
		ORDER BY f.path, s.start_line LIMIT ?4`, key, file, query, limit)
	if err != nil {
		return nil, err
	}
	exact, err := scanSyms(rows)
	if err != nil || len(exact) > 0 {
		return exact, err
	}
	rows, err = d.db.QueryContext(ctx, `SELECT `+symCols+from+` AND instr(lower(s.qname), lower(?3)) > 0
		ORDER BY length(s.qname), f.path, s.start_line LIMIT ?4`, key, file, query, limit)
	if err != nil {
		return nil, err
	}
	return scanSyms(rows)
}

// At is the definition named qname in the project file path; with
// several (Go's init functions, a Python property's getter and setter),
// the one that starts at line, or the first when line is 0.
func (d *DB) At(ctx context.Context, key, path, qname string, line int) (Sym, bool, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT `+symCols+` FROM symbols s JOIN files f ON f.id = s.file_id JOIN projects p ON p.id = f.project_id
		WHERE p.key = ? AND f.path = ? AND s.qname = ? ORDER BY s.start_line = ? DESC, s.start_line LIMIT 1`, key, path, qname, line)
	if err != nil {
		return Sym{}, false, err
	}
	syms, err := scanSyms(rows)
	if err != nil || len(syms) == 0 {
		return Sym{}, false, err
	}
	return syms[0], true, nil
}

// Members are the definitions inside s (a class's methods), in order.
func (d *DB) Members(ctx context.Context, s Sym) ([]Sym, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT `+symCols+` FROM symbols s JOIN files f ON f.id = s.file_id
		WHERE s.parent_id = ? ORDER BY s.start_line`, s.ID)
	if err != nil {
		return nil, err
	}
	return scanSyms(rows)
}

// byName lists the project's definitions with this name.
func (d *DB) byName(ctx context.Context, key, name string) ([]Sym, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT `+symCols+` FROM symbols s JOIN files f ON f.id = s.file_id JOIN projects p ON p.id = f.project_id
		WHERE p.key = ? AND s.name = ? ORDER BY f.path, s.start_line`, key, name)
	if err != nil {
		return nil, err
	}
	return scanSyms(rows)
}

// goModule is the project's Go module path ("" when it has none).
func (d *DB) goModule(ctx context.Context, key string) (string, error) {
	var m string
	err := d.db.QueryRowContext(ctx, `SELECT go_module FROM projects WHERE key = ?`, key).Scan(&m)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return m, err
}

// inChunks is how many ids one IN (...) list holds.
const inChunks = 500

// fileSyms loads files' definitions, by file, in source order.
func (d *DB) fileSyms(ctx context.Context, ids []int64) (map[int64][]Sym, error) {
	out := map[int64][]Sym{}
	err := eachChunk(ids, func(list string, args []any) error {
		rows, err := d.db.QueryContext(ctx, `SELECT `+symCols+` FROM symbols s JOIN files f ON f.id = s.file_id
			WHERE s.file_id IN (`+list+`) ORDER BY s.file_id, s.start_line`, args...)
		if err != nil {
			return err
		}
		syms, err := scanSyms(rows)
		for _, s := range syms {
			out[s.FileID] = append(out[s.FileID], s)
		}
		return err
	})
	return out, err
}

// fileImports loads files' imports, by file.
func (d *DB) fileImports(ctx context.Context, ids []int64) (map[int64][]ref, error) {
	out := map[int64][]ref{}
	err := eachChunk(ids, func(list string, args []any) error {
		rows, err := d.db.QueryContext(ctx, `SELECT file_id, line, name, qualifier, alias FROM refs
			WHERE kind = 'import' AND file_id IN (`+list+`)`, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			r := ref{kind: "import"}
			if err := rows.Scan(&r.fileID, &r.line, &r.name, &r.qual, &r.alias); err != nil {
				return err
			}
			out[r.fileID] = append(out[r.fileID], r)
		}
		return rows.Err()
	})
	return out, err
}

func eachChunk(ids []int64, f func(list string, args []any) error) error {
	for len(ids) > 0 {
		n := min(len(ids), inChunks)
		args := make([]any, n)
		for i := range n {
			args[i] = ids[i]
		}
		if err := f(strings.TrimSuffix(strings.Repeat("?,", n), ","), args); err != nil {
			return err
		}
		ids = ids[n:]
	}
	return nil
}

// enclosingIn is the innermost of a file's definitions around a line.
func enclosingIn(syms []Sym, line int) *Sym {
	var best *Sym
	for i := range syms {
		s := &syms[i]
		if s.Start <= line && line <= s.End && (best == nil || s.Start > best.Start || s.Start == best.Start && s.End < best.End) {
			best = s
		}
	}
	return best
}

// Callers lists where s is used (called, or inherited from), surest first,
// at most limit, and how many there are in all.
func (d *DB) Callers(ctx context.Context, key string, s Sym, limit int) ([]Use, int, error) {
	return d.callers(ctx, key, s, limit, nil)
}

// callers is Callers working out types with rv, shared across questions
// (nil: its own).
func (d *DB) callers(ctx context.Context, key string, s Sym, limit int, rv *resolver) ([]Use, int, error) {
	kinds := "'call'"
	if isTypeKind(s.Kind) {
		kinds = "'call', 'inherit'" // a class is used by calling (constructing) it or inheriting from it
	}
	// Uses by its name, and by a local name an import gave it (from m
	// import f as g; g()): two lookups, so both use the name index.
	var cands []ref
	var fileIDs []int64
	seenFile := map[int64]bool{}
	seenRef := map[[2]int64]bool{} // file and seq: a use two lookups find is one
	scan := func(rows *sql.Rows, err error) error {
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r ref
			var seq int64
			if err := rows.Scan(&r.fileID, &r.path, &r.lang, &r.line, &r.kind, &r.name, &r.qual, &r.alias, &r.recv, &seq); err != nil {
				return err
			}
			if k := [2]int64{r.fileID, seq}; seenRef[k] {
				continue
			} else {
				seenRef[k] = true
			}
			cands = append(cands, r)
			if !seenFile[r.fileID] {
				seenFile[r.fileID] = true
				fileIDs = append(fileIDs, r.fileID)
			}
		}
		return rows.Err()
	}
	const cols = `SELECT r.file_id, f.path, f.lang, r.line, r.kind, r.name, r.qualifier, r.alias, r.recv, r.seq
		FROM refs r JOIN files f ON f.id = r.file_id JOIN projects p ON p.id = f.project_id`
	if err := scan(d.db.QueryContext(ctx, cols+` WHERE r.name = ? AND p.key = ? AND r.kind IN (`+kinds+`)`, s.Name, key)); err != nil {
		return nil, 0, err
	}
	if err := scan(d.db.QueryContext(ctx, cols+` JOIN refs i ON i.file_id = r.file_id AND i.kind = 'import' AND i.name = ?1 AND i.alias <> ''
		WHERE r.name = i.alias AND r.qualifier = '' AND p.key = ?2 AND r.kind IN (`+kinds+`)`, s.Name, key)); err != nil {
		return nil, 0, err
	}
	if isJS(s.Lang) && s.Qname == s.Name {
		// s as its file's default export, imported under another name: import Btn from './Button'; Btn(),
		// or the module kept in a name: const express = require('./lib/express'); express()
		if err := scan(d.db.QueryContext(ctx, cols+` JOIN refs i ON i.file_id = r.file_id AND i.kind = 'import' AND (i.name = 'default' OR i.qualifier = '') AND i.alias = r.name
			WHERE r.name <> ?1 AND r.qualifier = '' AND p.key = ?2 AND r.kind IN (`+kinds+`)
			AND EXISTS (SELECT 1 FROM refs e WHERE e.file_id = ?3 AND e.kind = 'export' AND e.name = ?1 AND e.alias = '')`, s.Name, key, s.FileID)); err != nil {
			return nil, 0, err
		}
		// s exported under other names (export { _enum as enum }; z.enum()): uses by those,
		// and by a local name an import of one gave (import { b as q }; q())
		if err := scan(d.db.QueryContext(ctx, cols+` JOIN refs e ON e.file_id = ?3 AND e.kind = 'export' AND e.name = ?1 AND e.alias <> ''
			WHERE r.name = e.alias AND p.key = ?2 AND r.kind IN (`+kinds+`)`, s.Name, key, s.FileID)); err != nil {
			return nil, 0, err
		}
		if err := scan(d.db.QueryContext(ctx, cols+` JOIN refs e ON e.file_id = ?3 AND e.kind = 'export' AND e.name = ?1 AND e.alias <> ''
			JOIN refs i ON i.file_id = r.file_id AND i.kind = 'import' AND i.name = e.alias AND i.alias <> ''
			WHERE r.name = i.alias AND r.qualifier = '' AND p.key = ?2 AND r.kind IN (`+kinds+`)`, s.Name, key, s.FileID)); err != nil {
			return nil, 0, err
		}
	}
	same, err := d.byName(ctx, key, s.Name)
	if err != nil {
		return nil, 0, err
	}
	if rv == nil {
		goMod, err := d.goModule(ctx, key)
		if err != nil {
			return nil, 0, err
		}
		rv = d.resolver(ctx, key, goMod)
	}
	symsOf, importsOf, err := rv.filesOf(fileIDs)
	if err != nil {
		return nil, 0, err
	}
	var uses []Use
	for _, r := range cands {
		in := enclosingIn(symsOf[r.fileID], r.line)
		if in != nil && in.ID == s.ID && r.kind == "call" && r.qual == "" && (s.Lang == "python" || isJS(s.Lang)) {
			continue // a Python function's own name inside it: recursion, not a caller to list
		}
		c := rv.certainty(s, same, r, importsOf[r.fileID], in)
		if c == "" {
			continue // reaches another definition of that name
		}
		u := Use{Path: r.path, Line: r.line, Certainty: c}
		if in != nil {
			u.In = in.Qname
		}
		uses = append(uses, u)
	}
	if rv.err != nil {
		return nil, 0, rv.err // a read failed while working out types
	}
	sortUses(uses)
	total := len(uses)
	if len(uses) > limit {
		uses = uses[:limit]
	}
	return uses, total, nil
}

// MaxCandidates is how many possible targets a call through a value of
// unknown type may list; with more, it is named once with their number.
const MaxCandidates = 3

// Calls lists what s calls: definitions in the project, surest first; the
// calls through a value whose type isn't known with too many possible
// targets ("get (48 possible)"); and the names it calls outside the
// project (libraries), each once.
func (d *DB) Calls(ctx context.Context, key string, s Sym) (uses []Use, vague, outside []string, err error) {
	rows, err := d.db.QueryContext(ctx, `SELECT line, kind, name, qualifier, alias, recv FROM refs
		WHERE file_id = ? AND kind = 'call' AND line BETWEEN ? AND ? ORDER BY seq`, s.FileID, s.Start, s.End)
	if err != nil {
		return nil, nil, nil, err
	}
	var refs []ref
	for rows.Next() {
		r := ref{fileID: s.FileID, path: s.Path, lang: s.Lang}
		if err := rows.Scan(&r.line, &r.kind, &r.name, &r.qual, &r.alias, &r.recv); err != nil {
			rows.Close()
			return nil, nil, nil, err
		}
		refs = append(refs, r)
	}
	rows.Close()
	symsOf, err := d.fileSyms(ctx, []int64{s.FileID})
	if err != nil {
		return nil, nil, nil, err
	}
	importsOf, err := d.fileImports(ctx, []int64{s.FileID})
	if err != nil {
		return nil, nil, nil, err
	}
	imps := importsOf[s.FileID]
	goMod, err := d.goModule(ctx, key)
	if err != nil {
		return nil, nil, nil, err
	}
	rv := d.resolver(ctx, key, goMod)
	byName := map[string][]Sym{}
	seen := map[string]bool{}
	for _, r := range refs {
		in := enclosingIn(symsOf[s.FileID], r.line)
		lookup := r.name
		if r.qual == "" { // a local name an import gave: from m import f as g; g()
			for _, im := range imps {
				if im.alias == r.name && im.qual == "" && isJS(r.lang) {
					// a module kept in a name and called (const express = require('./lib/express'); express()): its default export
					if n := rv.jsDefaultName(im.name, r.path); n != "" {
						lookup = n
					}
				}
				if im.alias == r.name && im.qual != "" {
					lookup = im.name
					if im.name == "default" { // import X from './m': the module's default export
						if lookup = rv.jsDefaultName(im.qual, r.path); lookup == "" {
							lookup = r.name // a mapped path (@/ui/Button): its export is likely named alike
						}
					}
					if !isJS(r.lang) {
						r.name = im.name // JavaScript's rules read the local name
					}
				}
			}
		}
		targets, ok := byName[lookup]
		if !ok {
			if targets, err = d.byName(ctx, key, lookup); err != nil {
				return nil, nil, nil, err
			}
			if isJS(r.lang) {
				targets = append(targets, rv.jsExportedUnder(lookup)...) // export { _enum as enum }; z.enum()
			}
			byName[lookup] = targets
		}
		var reached []Use
		self := false // the call may be s's own (recursion): not listed, and not one outside
		for i := range targets {
			t := targets[i]
			if t.ID == s.ID {
				self = rv.certainty(t, targets, r, imps, in) != ""
				continue
			}
			if c := rv.certainty(t, targets, r, imps, in); c != "" {
				reached = append(reached, Use{Path: r.path, Line: r.line, Certainty: c, Target: &t})
			}
		}
		shown := r.name
		if r.qual != "" && len(r.qual) <= maxShownQualifier {
			shown = r.qual + "." + r.name
		}
		switch {
		case len(reached) == 0 && self:
		case len(reached) == 0:
			if !seen["out:"+shown] {
				seen["out:"+shown] = true
				outside = append(outside, shown)
			}
		case len(reached) > MaxCandidates && reached[0].Certainty == Unclear:
			if !seen["vague:"+r.name] {
				seen["vague:"+r.name] = true
				vague = append(vague, fmt.Sprintf("%s (%d possible)", shown, len(reached)))
			}
		default:
			for _, u := range reached {
				if k := u.Target.Qname + "@" + u.Target.Path; !seen[k] {
					seen[k] = true
					uses = append(uses, u)
				}
			}
		}
	}
	if rv.err != nil {
		return nil, nil, nil, rv.err // a read failed while working out types
	}
	sortUses(uses)
	return uses, vague, outside, nil
}

// maxShownQualifier: a longer one (a chain of calls) isn't worth showing.
const maxShownQualifier = 30

// certainty says how sure it is that use r (in a file with imports imps,
// inside definition in) reaches s, one of the project's definitions named
// alike (same); "" means it reaches something else. A use reached through
// an imported name is decided by that import alone.
func certainty(s Sym, same []Sym, r ref, imps []ref, in *Sym, goMod string) string {
	sameFile := r.fileID == s.FileID
	seg, rest, _ := strings.Cut(r.qual, ".")
	switch s.Lang {
	case "go":
		if r.qual == "" {
			if s.Kind == "method" || path.Dir(r.path) != path.Dir(s.Path) {
				return "" // a bare name is a function of the caller's own package
			}
			return Written
		}
		for _, im := range imps {
			local := im.alias
			if local == "" {
				local = path.Base(im.name)
			}
			if local != seg {
				continue
			}
			reaches := goImportReaches(im.name, path.Dir(s.Path), goMod)
			switch {
			case !reaches:
				return "" // another package's
			case rest == "" && s.Kind != "method":
				return WorkedOut // pkg.Func
			case rest == "":
				return ""
			}
			return unique(s, same) // pkg.Value.Method: the value's type isn't known
		}
		if s.Kind != "method" {
			return "" // only a method is reached through a value
		}
	case "python":
		mod := pyModule(s.Path)
		if r.qual == "" {
			if sameFile && !isMethodKind(s.Kind) {
				return Written
			}
			for _, im := range imps {
				if im.qual != "" && (im.alias == r.name || im.name == r.name) {
					if pyImportReaches(im.qual, r.path, mod) {
						return WorkedOut // from mod import f; f()
					}
					return ""
				}
			}
			if r.kind == "inherit" && !sameFile {
				break // a base class named alike, maybe from a star import
			}
			return ""
		}
		if (seg == "self" || seg == "cls") && rest == "" && in != nil && isMethodKind(s.Kind) {
			if sameFile && strings.HasPrefix(in.Qname, strings.TrimSuffix(s.Qname, s.Name)) {
				return WorkedOut // a method of the class the caller is in
			}
		}
		for _, im := range imps {
			if im.qual != "" { // from pkg import x [as y]: binds y, or x
				local := im.alias
				if local == "" {
					local = im.name
				}
				if local != seg {
					continue
				}
				after := strings.TrimPrefix(r.qual, seg)
				if pyImportReaches(im.qual+"."+im.name+after, r.path, mod) {
					return WorkedOut // x is a module: x.f()
				}
				if after == "" && pyImportReaches(im.qual, r.path, mod) && s.Qname == im.name+"."+s.Name {
					return WorkedOut // x is a class: x.method()
				}
				return ""
			}
			// import a.b [as m]: binds m, or a
			if im.alias != "" && im.alias == seg {
				if pyImportReaches(im.name+strings.TrimPrefix(r.qual, seg), r.path, mod) {
					return WorkedOut
				}
				return ""
			}
			if im.alias == "" && strings.SplitN(im.name, ".", 2)[0] == seg {
				if pyImportReaches(r.qual, r.path, mod) {
					return WorkedOut
				}
				return ""
			}
		}
		if r.kind == "call" && !isMethodKind(s.Kind) {
			return "" // only a method is reached through a value
		}
	}
	return unique(s, same)
}

// unique: reached through a value of unknown type, a definition is never
// sure, even as the project's only one with that name: the value may be a
// library's (update.Run() on an exec.Cmd isn't the project's only Run).
func unique(Sym, []Sym) string { return Unclear }

// isTypeKind reports whether a definition of this kind holds methods.
func isTypeKind(kind string) bool {
	switch kind {
	case "class", "struct", "interface", "trait", "enum":
		return true
	}
	return false
}

func isMethodKind(kind string) bool { return kind == "method" }

// goImportReaches reports whether a Go import path names the package in
// folder dir (relative to the project root): the path ends with it, or is
// the module's own path for the root folder.
func goImportReaches(importPath, dir, goMod string) bool {
	if dir == "." {
		return goMod != "" && importPath == goMod
	}
	return importPath == dir || strings.HasSuffix(importPath, "/"+dir)
}

// pyModule is a Python file's module: pkg/sub/mod.py is pkg.sub.mod,
// pkg/__init__.py is pkg.
func pyModule(p string) string {
	p = strings.TrimSuffix(strings.TrimSuffix(p, ".pyi"), ".py")
	p = strings.TrimSuffix(p, "/__init__")
	return strings.ReplaceAll(p, "/", ".")
}

// pyImportReaches reports whether module name imported (as written, maybe
// relative: .models) in file from names module mod. Modules may sit under
// a source folder (src/pkg/mod is imported as pkg.mod), so the end counts.
func pyImportReaches(imported, from, mod string) bool {
	if strings.HasPrefix(imported, ".") {
		dots := len(imported) - len(strings.TrimLeft(imported, "."))
		base := pyModule(from)
		if !strings.HasSuffix(from, "__init__.py") {
			base = parentModule(base)
		}
		for i := 1; i < dots; i++ {
			base = parentModule(base)
		}
		rest := strings.TrimLeft(imported, ".")
		switch {
		case base == "":
			imported = rest
		case rest == "":
			imported = base
		default:
			imported = base + "." + rest
		}
	}
	return imported != "" && (mod == imported || strings.HasSuffix(mod, "."+imported))
}

func parentModule(m string) string {
	if i := strings.LastIndex(m, "."); i >= 0 {
		return m[:i]
	}
	return ""
}

// sortUses puts the surest first, then by file and line.
func sortUses(uses []Use) {
	rank := map[string]int{Written: 0, WorkedOut: 1, Unclear: 2}
	sort.SliceStable(uses, func(i, j int) bool {
		a, b := uses[i], uses[j]
		if rank[a.Certainty] != rank[b.Certainty] {
			return rank[a.Certainty] < rank[b.Certainty]
		}
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		return a.Line < b.Line
	})
}

// ChangesOf lists the recorded changes to one definition, newest first.
func (d *DB) ChangesOf(ctx context.Context, key, path, qname string, limit int) ([]Change, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT c.path, c.qname, c.kind, c.change, c.tool, c.session, c.at
		FROM changes c JOIN projects p ON p.id = c.project_id
		WHERE p.key = ? AND c.path = ? AND c.qname = ? ORDER BY c.at DESC, c.id DESC LIMIT ?`, key, path, qname, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Change
	for rows.Next() {
		var c Change
		var at int64
		if err := rows.Scan(&c.Path, &c.Qname, &c.Kind, &c.Change, &c.Tool, &c.Session, &at); err != nil {
			return nil, err
		}
		c.At = time.UnixMilli(at)
		out = append(out, c)
	}
	return out, rows.Err()
}

// TopBudget bounds how long TopCalled counts callers; it returns what it
// counted by then.
const TopBudget = 400 * time.Millisecond

// Called is a definition with how many places surely call it.
type Called struct {
	Sym
	Sure, Total int // callers written in the code or worked out; all callers, maybes included
}

// TopCalled lists the project's most called definitions of the given kinds
// (none: functions, methods and types),
// counting only sure callers (a call through a value of unknown type
// doesn't count), and leaving test files out on both sides: definitions
// in them, and calls from them (test helpers, or code only tests call,
// would lead the list without saying how the program fits together).
// Counting every definition takes too long on a big project, so it counts
// the definitions whose names are called most (at most TopPerName of each
// name, so a name many types share can't fill the list), for at most
// TopBudget; it returns what it counted by then.
func (d *DB) TopCalled(ctx context.Context, key string, kinds []string, limit int) ([]Called, error) {
	kindOK, kindArgs := kindFilter(kinds)
	if kinds == nil {
		kindOK, kindArgs = "s.kind NOT IN ('const', 'var')", nil
	}
	rows, err := d.db.QueryContext(ctx, `SELECT r.name, count(*) FROM refs r JOIN files f ON f.id = r.file_id JOIN projects p ON p.id = f.project_id
		WHERE p.key = ? AND r.kind IN ('call', 'inherit') AND r.name IN (SELECT s.name FROM symbols s JOIN files sf ON sf.id = s.file_id
			JOIN projects sp ON sp.id = sf.project_id WHERE sp.key = ? AND `+kindOK+`)
		GROUP BY r.name ORDER BY count(*) DESC, r.name LIMIT ?`, append(append([]any{key, key}, kindArgs...), limit*TopCandidates)...)
	if err != nil {
		return nil, err
	}
	var names []string
	count := map[string]int{}
	for rows.Next() {
		var n string
		var c int
		if err := rows.Scan(&n, &c); err != nil {
			rows.Close()
			return nil, err
		}
		names = append(names, n)
		count[n] = c
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	bctx, cancel := context.WithTimeout(ctx, TopBudget)
	defer cancel()
	late := func(err error) bool { return err != nil && bctx.Err() != nil && ctx.Err() == nil } // the budget ran out: keep what's counted
	goMod, err := d.goModule(ctx, key)
	if err != nil {
		return nil, err
	}
	rv := d.resolver(bctx, key, goMod) // one for all: what it reads about types is read once
	if err := d.countDefaults(key, rv, kinds, count, time.Now().Add(TopDefaultsBudget)); err != nil && !late(err) {
		return nil, err
	}
	var added []any // names only counted through default imports: their own calls fell below the cut
	for n := range count {
		if !slices.Contains(names, n) {
			names = append(names, n)
			added = append(added, n)
		}
	}
	if err := d.countOwn(bctx, key, added, count); err != nil && !late(err) {
		return nil, err
	}
	sort.SliceStable(names, func(i, j int) bool {
		if count[names[i]] != count[names[j]] {
			return count[names[i]] > count[names[j]]
		}
		return names[i] < names[j]
	})
	if len(names) > limit*TopCandidates {
		names = names[:limit*TopCandidates]
	}
	var out []Called
names:
	for _, name := range names {
		defs, err := d.byName(bctx, key, name)
		if late(err) {
			break
		}
		if err != nil {
			return nil, err
		}
		taken := 0
		for _, s := range defs {
			if taken == TopPerName {
				break
			}
			if !kindIn(s.Kind, kinds) || IsTestPath(s.Path) {
				continue
			}
			taken++
			uses, _, err := d.callers(bctx, key, s, maxCount, rv)
			if late(err) {
				break names
			}
			if err != nil {
				return nil, err
			}
			c := Called{Sym: s}
			for _, u := range uses {
				if IsTestPath(u.Path) {
					continue
				}
				c.Total++
				if u.Certainty != Unclear {
					c.Sure++
				}
			}
			if c.Sure > 0 {
				out = append(out, c)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Sure > out[j].Sure })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// countOwn adds to count the calls of names by their own names.
func (d *DB) countOwn(ctx context.Context, key string, names []any, count map[string]int) error {
	if len(names) == 0 {
		return nil
	}
	rows, err := d.db.QueryContext(ctx, `SELECT r.name, count(*) FROM refs r JOIN files f ON f.id = r.file_id JOIN projects p ON p.id = f.project_id
		WHERE p.key = ? AND r.kind IN ('call', 'inherit') AND r.name IN (?`+strings.Repeat(", ?", len(names)-1)+`) GROUP BY r.name`, append([]any{key}, names...)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		var c int
		if err := rows.Scan(&n, &c); err != nil {
			return err
		}
		count[n] += c
	}
	return rows.Err()
}

// TopDefaultsBudget is the part of TopBudget countDefaults may take.
const TopDefaultsBudget = TopBudget / 4

// countDefaults adds to count (calls by name) JavaScript's calls through a
// default import under another name (import Btn from './Button'; Btn(),
// const express = require('./lib/express'); express()), under the name of
// the definition the module exports, when one of that name is of the
// kinds listed (kindIn) and not in a test file. It stops at until, keeping
// what it counted.
func (d *DB) countDefaults(key string, rv *resolver, kinds []string, count map[string]int, until time.Time) error {
	rows, err := d.db.QueryContext(rv.ctx, `SELECT f.path, i.name, i.qualifier, i.alias, count(*) FROM
		(SELECT DISTINCT i.file_id, i.name, i.qualifier, i.alias FROM refs i JOIN files f ON f.id = i.file_id JOIN projects p ON p.id = f.project_id
			WHERE p.key = ? AND i.kind = 'import' AND (i.name = 'default' OR i.qualifier = '') AND i.alias <> ''
			AND f.lang IN ('javascript', 'typescript', 'tsx')) i
		JOIN files f ON f.id = i.file_id
		JOIN refs r ON r.file_id = i.file_id AND r.name = i.alias AND r.qualifier = '' AND r.kind IN ('call', 'inherit')
		GROUP BY i.file_id, i.name, i.qualifier, i.alias`, key)
	if err != nil {
		return err
	}
	type use struct {
		path, spec, alias string
		n                 int
	}
	var uses []use
	for rows.Next() {
		var u use
		var name, qual string
		if err := rows.Scan(&u.path, &name, &qual, &u.alias, &u.n); err != nil {
			rows.Close()
			return err
		}
		if u.spec = qual; name != "default" {
			u.spec = name // a module kept in a name
		}
		uses = append(uses, u)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	listed := map[string]bool{}
	for _, u := range uses {
		if time.Now().After(until) {
			break
		}
		n := rv.jsDefaultName(u.spec, u.path)
		if n == "" || n == u.alias { // under its own name: counted already
			continue
		}
		if _, ok := listed[n]; !ok {
			for _, s := range rv.named(n) {
				if kindIn(s.Kind, kinds) && !IsTestPath(s.Path) {
					listed[n] = true
					break
				}
			}
		}
		if listed[n] {
			count[n] += u.n
		} else {
			listed[n] = false
		}
	}
	return rv.err
}

// kindFilter is an SQL condition on s.kind for these kinds (none: any).
func kindFilter(kinds []string) (string, []any) {
	if len(kinds) == 0 {
		return "1", nil
	}
	args := make([]any, len(kinds))
	for i, k := range kinds {
		args[i] = k
	}
	return "s.kind IN (" + strings.TrimSuffix(strings.Repeat("?,", len(kinds)), ",") + ")", args
}

// kindIn: kind is one of kinds; with none, a callable kind (not a constant or variable).
func kindIn(kind string, kinds []string) bool {
	if kinds == nil {
		return kind != "const" && kind != "var"
	}
	for _, k := range kinds {
		if k == kind {
			return true
		}
	}
	return false
}

// Search lists the project's definitions of the given kinds (none: any)
// whose name holds text, the exact name first, then the shortest names.
// With no text it lists them in file order, test files left out.
func (d *DB) Search(ctx context.Context, key, text string, kinds []string, limit int) ([]Sym, error) {
	kindOK, kindArgs := kindFilter(kinds)
	text = strings.TrimSpace(text)
	order, match, args := "f.path, s.start_line", "NOT ("+testFileSQL+")", []any{key}
	if text != "" {
		order = "(s.name = ? OR s.qname = ?) DESC, length(s.qname), f.path, s.start_line"
		match = "instr(lower(s.qname), lower(?)) > 0"
		args = append(args, text)
	}
	args = append(args, kindArgs...)
	if text != "" {
		args = append(args, text, text)
	}
	rows, err := d.db.QueryContext(ctx, `SELECT `+symCols+` FROM symbols s JOIN files f ON f.id = s.file_id JOIN projects p ON p.id = f.project_id
		WHERE p.key = ? AND `+match+` AND `+kindOK+` ORDER BY `+order+` LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	return scanSyms(rows)
}

// testFileSQL matches f.path of a test file, as IsTestPath does: GLOB
// keeps case (LIKE doesn't), and test_*.py is matched on the file's name
// (the path after its last /).
const testFileSQL = `f.path GLOB '*_test.go' OR f.path GLOB '*_test.py'
	OR substr(f.path, length(rtrim(f.path, replace(f.path, '/', ''))) + 1) GLOB 'test_*.py'
	OR substr(f.path, length(rtrim(f.path, replace(f.path, '/', ''))) + 1) GLOB '*.test.*'
	OR substr(f.path, length(rtrim(f.path, replace(f.path, '/', ''))) + 1) GLOB '*.spec.*'
	OR f.path GLOB 'test/*' OR f.path GLOB '*/test/*' OR f.path GLOB 'tests/*' OR f.path GLOB '*/tests/*'
	OR f.path GLOB '__tests__/*' OR f.path GLOB '*/__tests__/*'`

// IsTestPath reports whether a project path is a test file: Go's
// _test.go, Python's test_*.py and *_test.py, JavaScript's *.test.* and
// *.spec.*, and anything in a test, tests or __tests__ folder.
func IsTestPath(p string) bool {
	base := path.Base(p)
	if strings.HasSuffix(base, "_test.go") || strings.HasSuffix(base, "_test.py") || strings.HasPrefix(base, "test_") && strings.HasSuffix(base, ".py") ||
		strings.Contains(base, ".test.") || strings.Contains(base, ".spec.") {
		return true
	}
	for _, dir := range strings.Split(path.Dir(p), "/") {
		if dir == "test" || dir == "tests" || dir == "__tests__" {
			return true
		}
	}
	return false
}

// TopCandidates: TopCalled looks at the names of this many definitions per one listed.
const TopCandidates = 3

// TopPerName: TopCalled counts at most this many definitions of one name.
const TopPerName = 3

// maxCount bounds the callers TopCalled counts for one definition.
const maxCount = 100000
