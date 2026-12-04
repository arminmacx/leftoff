package codemap

import "strings"

// A call through super (Python's super().m(), JavaScript's super.m())
// reaches m in the classes the caller's class comes from: the nearest one
// along each line of bases that defines m, as both languages look it up.
// Never the caller's own class, nor a class it doesn't come from.

// isSuperCall: use r is a call through super.
func isSuperCall(r ref) bool {
	if r.kind != "call" {
		return false
	}
	if isJS(r.lang) {
		return r.qual == "super"
	}
	return r.lang == "python" && strings.HasPrefix(r.qual, "super(") && strings.HasSuffix(r.qual, ")")
}

// pySuperClass is X in Python's super(X, self); false for super().
func pySuperClass(r ref) (string, bool) {
	if isJS(r.lang) {
		return "", false
	}
	x, _, _ := strings.Cut(strings.TrimSuffix(strings.TrimPrefix(r.qual, "super("), ")"), ",")
	x = strings.TrimSpace(x)
	return x, x != ""
}

// superCertainty decides super call r for method s.
func (rv *resolver) superCertainty(s Sym, r ref) string {
	if !isMethodKind(s.Kind) {
		return ""
	}
	var in *Sym // the innermost class around the call
	syms := rv.symsOf(r.fileID)
	for i := range syms {
		c := &syms[i]
		if c.Kind == "class" && c.Start <= r.line && r.line <= c.End && (in == nil || c.Start >= in.Start) {
			in = c
		}
	}
	if in == nil {
		return ""
	}
	// Python's super(X, self) looks after X: the caller's class, or one in
	// its file; another X isn't worked out.
	if x, ok := pySuperClass(r); ok && x != in.Name {
		in = nil
		for i := range syms {
			if c := &syms[i]; c.Kind == "class" && c.Name == x && c.Qname == x {
				in = c
			}
		}
		if in == nil {
			return Unclear
		}
	}
	found := map[int64]string{} // the methods reached, with how surely
	rv.superFrom(*in, s.Name, WorkedOut, 0, map[int64]bool{}, found)
	how, ok := found[s.ID]
	switch {
	case !ok:
		return ""
	case len(found) > 1:
		return Unclear // several bases define it: which one comes first isn't worked out
	}
	return how
}

// superFrom adds to found the methods named name that class c's bases
// define, or theirs, reached as surely as how allows. A base the project
// doesn't define (a library's) may define name too: bases looked in after
// one are reached as a maybe at most. open says c's bases have one.
func (rv *resolver) superFrom(c Sym, name, how string, depth int, seen map[int64]bool, found map[int64]string) (open bool) {
	if depth > typeDepth || seen[c.ID] || rv.err != nil {
		return false
	}
	seen[c.ID] = true
	for _, b := range rv.basesOf(c) {
		if open {
			how = weaker(how, Unclear)
		}
		var same []Sym // the project's classes named like the base
		for _, t := range rv.named(b.name) {
			if t.Kind == "class" && family(t.Lang) == family(c.Lang) {
				same = append(same, t)
			}
		}
		imps, err := rv.importsOf(b.fileID)
		if err != nil {
			return open
		}
		linked := false
		for _, base := range same {
			link := rv.certainty(base, same, b, imps, nil)
			if link == "" {
				continue // another class of that name
			}
			linked = true
			at := weaker(how, link)
			if m, ok := rv.methodOf(base, name); ok {
				if old, had := found[m.ID]; !had || weaker(old, at) == old {
					found[m.ID] = at
				}
				continue
			}
			if rv.superFrom(base, name, at, depth+1, seen, found) {
				open = true
			}
		}
		if !linked {
			open = true
		}
	}
	return open
}

// methodOf is class c's own method named name.
func (rv *resolver) methodOf(c Sym, name string) (Sym, bool) {
	for _, m := range rv.named(name) {
		if owns(c, m) {
			return m, true
		}
	}
	return Sym{}, false
}

// basesOf are class c's bases as written (its inherit uses).
func (rv *resolver) basesOf(c Sym) []ref {
	syms := rv.symsOf(c.FileID)
	var out []ref
	for _, b := range rv.inheritsIn(c.FileID) {
		// The innermost definition the base is written in: c for c's own
		// header, not for a class written in one of its methods (class
		// extends X {} there has no name, so no definition of its own).
		var in *Sym
		for i := range syms {
			s := &syms[i]
			if s.Start <= b.line && b.line <= s.End && (in == nil || s.Start > in.Start || s.Start == in.Start && s.Kind == "class") {
				in = s
			}
		}
		if in != nil && in.ID == c.ID {
			b.path, b.lang = c.Path, c.Lang
			out = append(out, b)
		}
	}
	return out
}

// symsOf are a file's definitions (remembered).
func (rv *resolver) symsOf(fileID int64) []Sym {
	if s, ok := rv.fileSyms[fileID]; ok {
		return s
	}
	m, err := rv.d.fileSyms(rv.ctx, []int64{fileID})
	if err != nil {
		rv.err = err
	}
	rv.fileSyms[fileID] = m[fileID]
	return m[fileID]
}

// inheritsIn are a file's inherit uses (remembered).
func (rv *resolver) inheritsIn(fileID int64) []ref {
	if r, ok := rv.fileInherits[fileID]; ok {
		return r
	}
	var out []ref
	rows, err := rv.d.db.QueryContext(rv.ctx, `SELECT line, name, qualifier FROM refs WHERE file_id = ? AND kind = 'inherit' ORDER BY seq`, fileID)
	if err != nil {
		rv.err = err
		return nil
	}
	defer rows.Close()
	for rows.Next() {
		r := ref{fileID: fileID, kind: "inherit"}
		if err := rows.Scan(&r.line, &r.name, &r.qual); err != nil {
			rv.err = err
			return nil
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		rv.err = err
	}
	rv.fileInherits[fileID] = out
	return out
}

// weaker is the less sure of two certainties.
func weaker(a, b string) string {
	rank := map[string]int{Written: 3, WorkedOut: 2, Unclear: 1}
	if rank[a] <= rank[b] {
		return a
	}
	return b
}
