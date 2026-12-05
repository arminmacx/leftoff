package codemap

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"path"
	"slices"
	"strings"
)

// A project's own JavaScript packages (its package.json files): a project
// imports itself by its package's name ('preact', 'preact/hooks'), and a
// monorepo its packages by theirs ('@excalidraw/element'). Such an import
// is followed to the package's file when the code map has it.

// JSPackage is one package.json of the project.
type JSPackage struct {
	Name string `json:"name"`
	Dir  string `json:"dir"` // its folder, relative to the project root ("." for the root)
	// Entries are the files an import of the package may mean, by subpath
	// as package.json's exports writes it ("." the package itself, "./hooks",
	// "./*"), most likely first; relative to the project root.
	Entries map[string][]string `json:"entries"`
	// Scope is set on a config's path map (tsconfig.json's paths, see
	// jsconfig.go): the folder whose files it serves; Alias is the name it
	// maps ("@" for "@/*") and Maps its files, by subpath as Entries has
	// them. Such an entry has no Name, Dir or Entries, so that an older
	// leftoff reading the code map passes it by. A package has none of them.
	Scope string              `json:"scope,omitempty"`
	Alias string              `json:"alias,omitempty"`
	Maps  map[string][]string `json:"maps,omitempty"`
}

// jsBuildDirs are folders a package's build writes to: they aren't in the
// project's files, so a file named in one is looked for in src instead
// (dist/hooks.js is src/hooks).
var jsBuildDirs = []string{"dist", "build", "out"}

// ParsePackage reads a package.json (data) in folder dir; false if it names
// no package.
func ParsePackage(dir string, data []byte) (JSPackage, bool) {
	var pj struct {
		Name    string          `json:"name"`
		Exports json.RawMessage `json:"exports"`
		Source  any             `json:"source"`
		Module  any             `json:"module"`
		Main    any             `json:"main"`
		Types   any             `json:"types"`
		Typings any             `json:"typings"`
	}
	if json.Unmarshal(bytes.TrimPrefix(data, utf8BOM), &pj) != nil || pj.Name == "" {
		return JSPackage{}, false
	}
	p := JSPackage{Name: pj.Name, Dir: dir, Entries: map[string][]string{}}
	var exports any
	json.Unmarshal(pj.Exports, &exports)
	if m, ok := exports.(map[string]any); ok && hasSubpaths(m) {
		for k, v := range m {
			if strings.HasPrefix(k, ".") {
				p.add(k, jsTargets(v))
			}
		}
	} else if exports != nil {
		p.add(".", jsTargets(exports)) // the package itself: a file, or its conditions
	}
	if len(p.Entries["."]) == 0 {
		for _, v := range []any{pj.Source, pj.Module, pj.Main, pj.Types, pj.Typings} {
			p.add(".", jsTargets(v))
		}
	}
	return p, true
}

// hasSubpaths: an exports object keyed by subpath ("./hooks"), not by condition.
func hasSubpaths(m map[string]any) bool {
	for k := range m {
		if strings.HasPrefix(k, ".") {
			return true
		}
	}
	return false
}

// add records targets for subpath key: in the project, inside the package.
func (p *JSPackage) add(key string, targets []string) {
	for _, t := range targets {
		f := path.Clean(path.Join(p.Dir, t))
		inside := strings.HasPrefix(f, p.Dir+"/")
		if p.Dir == "." {
			inside = f != ".." && !strings.HasPrefix(f, "../")
		}
		if path.IsAbs(t) || !inside {
			continue // outside the package
		}
		if !slices.Contains(p.Entries[key], f) {
			p.Entries[key] = append(p.Entries[key], f)
		}
	}
}

// jsTargets are the files an exports value names: a file, a list, or
// conditions (import, require, types, a project's own such as
// "excalidraw-source") each naming one. Conditions naming the source come
// first, types last; the rest in a fixed order (JSON objects have none).
func jsTargets(v any) []string {
	switch v := v.(type) {
	case string:
		return []string{v}
	case []any:
		var out []string
		for _, e := range v {
			out = append(out, jsTargets(e)...)
		}
		return out
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		rank := func(k string) int {
			switch {
			case strings.Contains(k, "source"):
				return 0
			case k == "types" || k == "typings":
				return 2
			}
			return 1
		}
		slices.SortFunc(keys, func(a, b string) int {
			if d := rank(a) - rank(b); d != 0 {
				return d
			}
			return strings.Compare(a, b)
		})
		var out []string
		for _, k := range keys {
			out = append(out, jsTargets(v[k])...)
		}
		return out
	}
	return nil
}

// jsPackages are the project's packages (remembered).
func (rv *resolver) jsPackages() []JSPackage {
	if rv.jsPkgs != nil {
		return rv.jsPkgs
	}
	rv.jsPkgs = []JSPackage{}
	var raw string
	err := rv.d.db.QueryRowContext(rv.ctx, `SELECT js_packages FROM projects WHERE key = ?`, rv.key).Scan(&raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		rv.err = err
	}
	if raw != "" {
		json.Unmarshal([]byte(raw), &rv.jsPkgs)
	}
	return rv.jsPkgs
}

// jsPackage is the project's package an import (spec) names, and the
// subpath after its name ("" for the package itself); false if none does.
func (rv *resolver) jsPackage(spec string) (JSPackage, string, bool) {
	var best JSPackage
	sub, found := "", false
	for _, p := range rv.jsPackages() {
		rest, ok := strings.CutPrefix(spec, p.Name)
		if p.Scope != "" || !ok || rest != "" && !strings.HasPrefix(rest, "/") || found && len(p.Name) <= len(best.Name) {
			continue
		}
		best, sub, found = p, strings.TrimPrefix(rest, "/"), true
	}
	return best, sub, found
}

// jsMapped are the path map entries of the nearest config of file from
// (its folder's tsconfig.json or jsconfig.json, or one above) whose names
// match an import (spec), longest first, with the rest after the name.
func (rv *resolver) jsMapped(spec, from string) []jsMapping {
	var out []jsMapping
	for _, p := range rv.jsScopeMaps(path.Dir(from)) {
		rest, ok := strings.CutPrefix(spec, p.Alias)
		if p.Alias != "" && ok && (rest == "" || strings.HasPrefix(rest, "/")) {
			out = append(out, jsMapping{p, strings.TrimPrefix(rest, "/")})
		}
	}
	slices.SortStableFunc(out, func(a, b jsMapping) int { return len(b.p.Alias) - len(a.p.Alias) })
	return out
}

type jsMapping struct {
	p   JSPackage
	sub string
}

// jsScopeMaps are the path maps of the nearest config around folder dir:
// the config folder above it with the most parts (remembered per folder).
func (rv *resolver) jsScopeMaps(dir string) []JSPackage {
	if m, ok := rv.jsNearest[dir]; ok {
		return m
	}
	nearest, depth := "", -1
	for _, p := range rv.jsPackages() {
		if p.Scope == "" || p.Scope != "." && dir != p.Scope && !strings.HasPrefix(dir, p.Scope+"/") {
			continue
		}
		d := 0
		if p.Scope != "." {
			d = strings.Count(p.Scope, "/") + 1
		}
		if d > depth {
			nearest, depth = p.Scope, d
		}
	}
	var maps []JSPackage
	for _, p := range rv.jsPackages() {
		if depth >= 0 && p.Scope == nearest && p.Alias != "" {
			maps = append(maps, p)
		}
	}
	rv.jsNearest[dir] = maps
	return maps
}

// jsPackageOf is the folder of the project's package module mod is in
// (the innermost); "" if none.
func (rv *resolver) jsPackageOf(mod string) string {
	in := ""
	for _, p := range rv.jsPackages() {
		if p.Scope == "" && (p.Dir == "." || mod == p.Dir || strings.HasPrefix(mod, p.Dir+"/")) && (in == "" || in == "." || len(p.Dir) > len(in)) {
			in = p.Dir
		}
	}
	return in
}

// jsResolve is the module an import (spec, in file from) names: a relative
// one's (a package's folder without an index file: its package's), or the
// file of the project's package it names, when the code map has it; false
// otherwise.
func (rv *resolver) jsResolve(spec, from string) (string, bool) {
	if mod, relative := jsSpec(spec, from); relative {
		if len(rv.jsFiles(mod)) == 0 {
			for _, p := range rv.jsPackages() {
				if p.Scope == "" && p.Dir == mod {
					if m, ok := rv.jsEntry(p, ""); ok {
						return m, true
					}
				}
			}
		}
		return mod, true
	}
	// The nearest config's path map first, its longest matching name
	// first; a name it maps to no file the code map has goes on to the
	// next, then to the packages, as TypeScript does.
	for _, m := range rv.jsMapped(spec, from) {
		if mod, ok := rv.jsEntry(m.p, m.sub); ok {
			return mod, true
		}
	}
	p, sub, ok := rv.jsPackage(spec)
	if !ok {
		return "", false
	}
	return rv.jsEntry(p, sub)
}

// jsEntry is the module of package p's subpath sub ("" the package
// itself) that the code map has; false if none.
func (rv *resolver) jsEntry(p JSPackage, sub string) (string, bool) {
	entries := p.Entries
	if p.Scope != "" {
		entries = p.Maps
	}
	var targets []string
	if sub == "" && p.Scope != "" {
		targets = entries["."] // a path map names its files
	} else if sub == "" {
		targets = slices.Concat(entries["."], []string{path.Join(p.Dir, "src/index"), path.Join(p.Dir, "index")})
	} else if t, ok := entries["./"+sub]; ok {
		targets = t
	} else {
		keys := make([]string, 0, len(entries))
		for k := range entries {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			ts := entries[k]
			before, after, wild := strings.Cut(k, "*")
			if !wild || !strings.HasPrefix("./"+sub, before) || !strings.HasSuffix("./"+sub, after) || len("./"+sub) < len(before)+len(after) {
				continue
			}
			matched := strings.TrimSuffix(strings.TrimPrefix("./"+sub, before), after)
			for _, t := range ts {
				if strings.Contains(t, "*") {
					targets = append(targets, strings.Replace(t, "*", matched, 1))
				}
			}
		}
	}
	// The files as listed first, then what a build folder among them is
	// built from, then the subpath's folder.
	var mods []string
	for _, t := range targets {
		mods = append(mods, jsModule(t))
	}
	for _, t := range targets {
		if rel, ok := strings.CutPrefix(t, p.Dir+"/"); ok || p.Dir == "." {
			if p.Dir == "." {
				rel = t
			}
			// Built from src: the file of that name there, or src's index.
			segs := strings.Split(rel, "/")
			for i, seg := range segs[:len(segs)-1] {
				if slices.Contains(jsBuildDirs, seg) {
					segs[i] = "src"
					mods = append(mods, jsModule(path.Join(p.Dir, path.Join(segs...))), path.Join(p.Dir, path.Join(segs[:i+1]...)))
					break
				}
			}
		}
	}
	if sub != "" && p.Scope == "" {
		mods = append(mods, path.Join(p.Dir, sub))
	}
	for _, m := range mods {
		if len(rv.jsFiles(m)) > 0 {
			return m, true
		}
	}
	return "", false
}
