package codemap

import (
	"fmt"
	"slices"
	"strings"
)

// Types in JavaScript and TypeScript (SPEC.md, code map: types): the
// names a type is written with are found through the file's imports, as
// calls are; a value of a class may be an object of a class that comes
// from it, so a method one of those has too stays as before.

// jsName finds what a name means in JavaScript/TypeScript file w: N (a
// definition at the top of the file, or what an import there brings in)
// or ns.N (N in the module import * as ns or a require names). One
// definition the import surely reaches, or not known.
func (rv *resolver) jsName(w where, q, name string, imps []ref) typeOf {
	if strings.Contains(q, ".") {
		return typeOf{}
	}
	var found []Sym
	add := func(s Sym) {
		if isJS(s.Lang) && s.Qname == s.Name && !slices.ContainsFunc(found, func(f Sym) bool { return f.ID == s.ID }) {
			found = append(found, s)
		}
	}
	if q == "" {
		for _, s := range rv.symsOf(w.fileID) { // the file's definitions, read once
			if s.Name == name {
				add(s)
			}
		}
	}
	for _, im := range imps {
		if len(found) > 0 {
			break // the file's own definition
		}
		local := im.alias
		if local == "" {
			local = im.name
		}
		switch {
		case q != "": // ns.N: import * as ns from './m', const ns = require('./m')
			if local != q || im.qual != "" {
				continue
			}
			found = rv.jsImported(im.name, name, w.path)
		case local != name:
			continue
		case im.name == "default" || im.qual == "": // import X from './m', const X = require('./m')
			spec := im.qual
			if spec == "" {
				spec = im.name
			}
			found = rv.jsImported(spec, "default", w.path)
		default: // import { N } from './m', also N exported under another name
			found = rv.jsImported(im.qual, im.name, w.path)
		}
		break
	}
	found = slices.Clone(found)
	if len(found) > 1 { // class C and interface C (declaration merging): the class
		found = slices.DeleteFunc(found, func(s Sym) bool { return s.Kind == "interface" || s.Kind == "type" })
	}
	if len(found) != 1 {
		return typeOf{}
	}
	return typeOf{sym: &found[0]}
}

// jsImported are the top-level definitions name ("default": the default
// export), imported from spec in file from, surely is: the same wherever
// the module is imported from, so remembered per module.
func (rv *resolver) jsImported(spec, name, from string) []Sym {
	mod, found := rv.jsResolve(spec, from)
	if !found {
		return nil // not followed: never surely the project's
	}
	key := jsStep(mod, name)
	if s, ok := rv.jsNames[key]; ok {
		return s
	}
	var out []Sym
	if name == "default" {
		for _, s := range rv.named(rv.jsDefaultName(spec, from)) {
			if isJS(s.Lang) && rv.jsIsDefault(s) && rv.jsReach(spec, "default", from, s) == reachYes {
				out = append(out, s)
			}
		}
	} else {
		// A definition of that name, or one exported under it (export
		// { _enum as enum }); a module exports a name once.
		for _, cands := range [](func(string) []Sym){rv.named, rv.jsExportedUnder} {
			for _, s := range cands(name) {
				if isJS(s.Lang) && s.Qname == s.Name && rv.jsReach(spec, name, from, s) == reachYes {
					out = append(out, s)
				}
			}
			if len(out) > 0 {
				break
			}
		}
	}
	rv.jsNames[key] = out
	return out
}

// jsOverridden: a class that comes from t (by the names extends and
// implements write) has a method named like s, so a value of type t may
// be one of its objects and a call through it reach that one.
func (rv *resolver) jsOverridden(t, s Sym, same []Sym) bool {
	key := fmt.Sprint("js\x00", t.ID, "\x00", s.ID)
	if v, ok := rv.override[key]; ok {
		return v
	}
	subs := rv.jsSubclasses(t.Name)
	v := slices.ContainsFunc(append([]Sym{s}, same...), func(m Sym) bool {
		return m.Kind == "method" && isJS(m.Lang) && slices.ContainsFunc(subs, func(c Sym) bool { return owns(c, m) })
	})
	rv.override[key] = v
	return v
}

// jsSubclasses are the project's JavaScript/TypeScript types that extend
// or implement a type named name, or one of those, and so on (remembered).
func (rv *resolver) jsSubclasses(name string) []Sym {
	if subs, ok := rv.jsSubs[name]; ok {
		return subs
	}
	rv.jsSubs[name] = nil // a class that comes from itself doesn't
	var subs []Sym
	seen := map[int64]bool{}
	names := []string{name}
	for depth := 0; len(names) > 0 && depth <= typeDepth && rv.err == nil; depth++ {
		var next []string
		for _, n := range names {
			for _, c := range rv.jsExtending(n) {
				if !seen[c.ID] {
					seen[c.ID] = true
					subs = append(subs, c)
					next = append(next, c.Name)
				}
			}
		}
		names = next
	}
	rv.jsSubs[name] = subs
	return subs
}

// jsExtending are the types whose extends or implements writes name, or
// pass it to a mixin (extends M(name)): the innermost definition each use
// is in (as basesOf reads them; for a class without a name, class extends
// X {} in a function, the function, whose methods are that class's; on
// one line with its methods, the outer one).
func (rv *resolver) jsExtending(name string) []Sym {
	rows, err := rv.d.db.QueryContext(rv.ctx, `SELECT r.file_id, r.line, f.lang FROM refs r JOIN files f ON f.id = r.file_id JOIN projects p ON p.id = f.project_id
		WHERE r.name = ? AND r.kind IN ('inherit', 'mixin') AND p.key = ?`, name, rv.key)
	if err != nil {
		rv.err = err
		return nil
	}
	type use struct {
		fileID int64
		line   int
	}
	var uses []use
	for rows.Next() {
		var u use
		var lang string
		if err := rows.Scan(&u.fileID, &u.line, &lang); err != nil {
			rv.err = err
			rows.Close()
			return nil
		}
		if isJS(lang) {
			uses = append(uses, u)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		rv.err = err
		return nil
	}
	var out []Sym
	for _, u := range uses {
		var in *Sym
		syms := rv.symsOf(u.fileID)
		for i := range syms {
			s := &syms[i]
			if s.Start <= u.line && u.line <= s.End && (in == nil || s.Start > in.Start ||
				s.Start == in.Start && (s.Kind == "class" || in.Kind != "class" && len(s.Qname) < len(in.Qname))) {
				in = s
			}
		}
		if in != nil {
			out = append(out, *in)
		}
	}
	return out
}
