package extract

import (
	"strings"

	gts "github.com/odvcencio/gotreesitter"

	"github.com/arminmacx/leftoff/internal/codemap/typenote"
)

// What the code map knows about the types of values, read from one file
// (SPEC.md, code map: types): a call through a value (s.db.Close())
// records the value's type, a function what calling it gives, a variable
// its type, and a struct or class its fields' types; all in typenote's
// notation, which the queries resolve later, across files.

// span identifies a node by where it is.
type span struct{ start, end uint32 }

func spanOf(n *gts.Node) span { return span{n.StartByte(), n.EndByte()} }

// field is a struct's or class's field with its type.
type field struct {
	node        *gts.Node
	owner, name string // the owner's qualified name
	typ         string
}

// typeInfo is what one file says about types.
type typeInfo struct {
	recv    map[span]string   // a call through a value: the value's type
	results map[defKey]string // a function: what calling it gives; a variable: its type
	fields  []field
}

// scope is a block's local names and their types ("" when not known: a
// known local of unknown type must not be taken for a package-level name).
// A name given two types is not known; None (noValue) gives none.
type scope struct {
	names map[string]string
	up    *scope
	fixed map[string]bool // TypeScript: names whose written type stands, whatever is assigned
}

func (s *scope) child() *scope { return &scope{names: map[string]string{}, up: s} }

func (s *scope) lookup(name string) (string, bool) {
	for at := s; at != nil; at = at.up {
		if t, ok := at.names[name]; ok {
			if t == noValue {
				t = ""
			}
			return t, true
		}
	}
	return "", false
}

func (s *scope) define(name, typ string) {
	if name == "" || name == "_" {
		return
	}
	old, ok := s.names[name]
	switch {
	case !ok || old == noValue:
		s.names[name] = typ
	case typ != old && typ != noValue:
		s.names[name] = "" // it holds one or the other
	}
}

// noValue is the type of Python's None: an assignment of it says nothing
// about what else the name holds (x = None, later x = Repo()).
const noValue = "\x00none"

// typer reads types from one file's tree.
type typer struct {
	gl       *gts.Language
	src      []byte
	info     *typeInfo
	modules  map[string]bool // names an import binds to a package or module (not a value)
	builtins map[string]bool // the language's own types (string, int, str): no project method is reached through them
}

func (t *typer) text(n *gts.Node) string { return n.Text(t.src) }
func (t *typer) kind(n *gts.Node) string { return n.Type(t.gl) }
func (t *typer) field(n *gts.Node, name string) *gts.Node {
	return n.ChildByFieldName(name, t.gl)
}

// named lists a node's named children.
func (t *typer) named(n *gts.Node) []*gts.Node {
	var out []*gts.Node
	for i := 0; i < n.NamedChildCount(); i++ {
		out = append(out, n.NamedChild(i))
	}
	return out
}

// fieldAll lists a node's children under one field name (Go: name: x, name: y).
func (t *typer) fieldAll(n *gts.Node, name string) []*gts.Node {
	var out []*gts.Node
	for i := 0; i < n.ChildCount(); i++ {
		if n.FieldNameForChild(i, t.gl) == name {
			out = append(out, n.Child(i))
		}
	}
	return out
}

func inferTypes(l *lang, root *gts.Node, src []byte) *typeInfo {
	t := &typer{gl: l.gl, src: src, info: &typeInfo{recv: map[span]string{}, results: map[defKey]string{}}, modules: map[string]bool{}, builtins: l.builtins}
	switch l.name {
	case "go":
		t.goFile(root)
	case "python":
		t.pyFile(root)
	case "javascript", "typescript", "tsx":
		t.tsFile(root)
	}
	return t.info
}

// ----- Go -----

func (t *typer) goFile(root *gts.Node) {
	for _, imp := range t.descendants(root, "import_spec") {
		local := ""
		if a := t.field(imp, "name"); a != nil {
			local = t.text(a)
		} else if p := t.field(imp, "path"); p != nil {
			path := strings.Trim(t.text(p), "\"`")
			local = path[strings.LastIndex(path, "/")+1:]
		}
		t.modules[local] = true
	}
	top := &scope{names: map[string]string{}}
	for _, n := range t.named(root) {
		switch t.kind(n) {
		case "function_declaration", "method_declaration":
			name := t.field(n, "name")
			if name == nil {
				continue
			}
			t.info.results[defKey{n.StartByte(), n.EndByte(), t.text(name)}] = t.goResult(n)
			sc := top.child()
			if r := t.field(n, "receiver"); r != nil {
				t.goParams(r, sc)
			}
			t.goParams(t.field(n, "parameters"), sc)
			if res := t.field(n, "result"); res != nil && t.kind(res) == "parameter_list" {
				t.goParams(res, sc) // named results are locals
			}
			if body := t.field(n, "body"); body != nil {
				t.goWalk(body, sc)
			}
		case "type_declaration":
			for _, spec := range t.named(n) {
				if t.kind(spec) == "type_spec" {
					t.goStruct(spec)
				}
			}
		case "var_declaration":
			for _, spec := range t.goVarSpecs(n) {
				for name, typ := range t.goVarSpec(spec, top) {
					t.info.results[defKey{spec.StartByte(), spec.EndByte(), name}] = typ
				}
			}
		}
	}
}

// goType is a type as written (*pkg.T, T[int]) in the notation.
func (t *typer) goType(n *gts.Node) string {
	if n == nil {
		return ""
	}
	switch t.kind(n) {
	case "type_identifier":
		if t.builtins[t.text(n)] {
			return ""
		}
		return t.text(n)
	case "qualified_type":
		pkg, name := t.field(n, "package"), t.field(n, "name")
		if pkg == nil || name == nil {
			return ""
		}
		return t.text(pkg) + "." + t.text(name)
	case "pointer_type", "parenthesized_type":
		if kids := t.named(n); len(kids) == 1 {
			return t.goType(kids[0])
		}
	case "generic_type":
		return t.goType(t.field(n, "type"))
	}
	return "" // slices, maps, functions, ...: nothing to call a project method on
}

// goResult is what calling a function gives: its (first) result's type.
func (t *typer) goResult(fn *gts.Node) string {
	res := t.field(fn, "result")
	if res == nil {
		return ""
	}
	if t.kind(res) == "parameter_list" {
		for _, p := range t.named(res) {
			if t.kind(p) == "parameter_declaration" {
				return t.goType(t.field(p, "type"))
			}
		}
		return ""
	}
	return t.goType(res)
}

func (t *typer) goParams(list *gts.Node, sc *scope) {
	if list == nil {
		return
	}
	for _, p := range t.named(list) {
		typ := ""
		if t.kind(p) == "parameter_declaration" {
			typ = t.goType(t.field(p, "type"))
		}
		for _, name := range t.fieldAll(p, "name") {
			sc.define(t.text(name), typ)
		}
	}
}

func (t *typer) goStruct(spec *gts.Node) {
	name, st := t.field(spec, "name"), t.field(spec, "type")
	if name == nil || st == nil || t.kind(st) != "struct_type" {
		return
	}
	owner := t.text(name)
	for _, list := range t.named(st) {
		for _, fd := range t.named(list) {
			if t.kind(fd) != "field_declaration" {
				continue
			}
			typ := t.goType(t.field(fd, "type"))
			names := t.fieldAll(fd, "name")
			if len(names) == 0 && typ != "" { // embedded: named after its type
				t.info.fields = append(t.info.fields, field{fd, owner, typ[strings.LastIndex(typ, ".")+1:], typ})
			}
			for _, n := range names {
				t.info.fields = append(t.info.fields, field{fd, owner, t.text(n), typ})
			}
		}
	}
}

// goVarSpecs are a var declaration's specs, grouped or not.
func (t *typer) goVarSpecs(decl *gts.Node) []*gts.Node {
	var out []*gts.Node
	for _, c := range t.named(decl) {
		switch t.kind(c) {
		case "var_spec":
			out = append(out, c)
		case "var_spec_list":
			for _, s := range t.named(c) {
				if t.kind(s) == "var_spec" {
					out = append(out, s)
				}
			}
		}
	}
	return out
}

// goVarSpec is the type of each name one var spec declares.
func (t *typer) goVarSpec(spec *gts.Node, sc *scope) map[string]string {
	out := map[string]string{}
	names := t.fieldAll(spec, "name")
	declared := t.goType(t.field(spec, "type"))
	var values []*gts.Node
	if v := t.field(spec, "value"); v != nil {
		values = t.named(v)
	}
	for i, n := range names {
		typ := declared
		if typ == "" && len(values) == len(names) {
			typ = t.goExpr(values[i], sc)
		} else if typ == "" && len(values) == 1 && i == 0 {
			typ = t.goExpr(values[0], sc) // var a, err = f(): f's first result
		}
		out[t.text(n)] = typ
	}
	return out
}

// goWalk reads a function body: the locals' types, and each call's value.
func (t *typer) goWalk(n *gts.Node, sc *scope) {
	switch t.kind(n) {
	case "block", "if_statement", "for_statement", "expression_switch_statement", "type_switch_statement", "select_statement",
		"expression_case", "type_case", "communication_case", "default_case":
		inner := sc.child()
		if t.kind(n) == "type_switch_statement" { // switch v := x.(type): v's type differs per case
			if a := t.field(n, "alias"); a != nil {
				for _, id := range t.named(a) {
					inner.define(t.text(id), "")
				}
			}
		}
		for _, c := range t.named(n) {
			t.goWalk(c, inner)
		}
		return
	case "func_literal":
		inner := sc.child()
		t.goParams(t.field(n, "parameters"), inner)
		if body := t.field(n, "body"); body != nil {
			t.goWalk(body, inner)
		}
		return
	case "short_var_declaration", "receive_statement": // a, b := x, y; case v := <-ch
		right := t.field(n, "right")
		if right != nil {
			t.goWalk(right, sc)
		}
		left := t.field(n, "left")
		if left == nil {
			return
		}
		lefts := t.named(left)
		var rights []*gts.Node
		if right != nil {
			rights = t.named(right)
		}
		for i, id := range lefts {
			typ := ""
			if t.kind(n) == "short_var_declaration" && (len(rights) == len(lefts) || len(rights) == 1 && i == 0) {
				typ = t.goExpr(rights[min(i, len(rights)-1)], sc)
			}
			if t.kind(id) == "identifier" {
				sc.define(t.text(id), typ)
			}
		}
		return
	case "range_clause":
		if r := t.field(n, "right"); r != nil {
			t.goWalk(r, sc)
		}
		if l := t.field(n, "left"); l != nil {
			for _, id := range t.named(l) {
				sc.define(t.text(id), "")
			}
		}
		return
	case "var_declaration":
		for _, spec := range t.goVarSpecs(n) {
			if v := t.field(spec, "value"); v != nil {
				t.goWalk(v, sc)
			}
			for name, typ := range t.goVarSpec(spec, sc) {
				sc.define(name, typ)
			}
		}
		return
	case "call_expression":
		if f := t.field(n, "function"); f != nil && t.kind(f) == "selector_expression" {
			if op := t.field(f, "operand"); op != nil {
				if typ := t.goExpr(op, sc); typ != "" {
					t.info.recv[spanOf(n)] = typ
				}
			}
		}
	}
	for _, c := range t.named(n) {
		t.goWalk(c, sc)
	}
}

// goExpr is the type of an expression's value.
func (t *typer) goExpr(e *gts.Node, sc *scope) string {
	switch t.kind(e) {
	case "identifier":
		name := t.text(e)
		if typ, ok := sc.lookup(name); ok {
			return typ
		}
		if t.modules[name] {
			return "" // a package, not a value
		}
		return name // a package-level name: resolved later
	case "selector_expression":
		op, f := t.field(e, "operand"), t.field(e, "field")
		if op == nil || f == nil {
			return ""
		}
		if t.kind(op) == "identifier" && t.isModule(op, sc) {
			return t.text(op) + "." + t.text(f) // pkg.Var
		}
		if typ := t.goExpr(op, sc); typ != "" {
			return typ + typenote.Step + t.text(f)
		}
	case "call_expression":
		f := t.field(e, "function")
		if f == nil {
			return ""
		}
		switch t.kind(f) {
		case "identifier":
			name := t.text(f)
			if name == "new" { // new(T)
				if args := t.field(e, "arguments"); args != nil {
					if kids := t.named(args); len(kids) == 1 {
						return t.goType(kids[0])
					}
				}
				return ""
			}
			if _, local := sc.lookup(name); local {
				return "" // a function kept in a variable
			}
			return typenote.Call + name
		case "selector_expression":
			op, m := t.field(f, "operand"), t.field(f, "field")
			if op == nil || m == nil {
				return ""
			}
			if t.kind(op) == "identifier" && t.isModule(op, sc) {
				return typenote.Call + t.text(op) + "." + t.text(m)
			}
			if typ := t.goExpr(op, sc); typ != "" {
				return typ + typenote.Step + typenote.Call + t.text(m)
			}
		}
	case "composite_literal":
		return t.goType(t.field(e, "type"))
	case "unary_expression": // &T{}, *p
		op, txt := t.field(e, "operand"), strings.TrimSpace(t.text(e))
		if op != nil && (strings.HasPrefix(txt, "&") || strings.HasPrefix(txt, "*")) {
			return t.goExpr(op, sc)
		}
	case "parenthesized_expression":
		if kids := t.named(e); len(kids) == 1 {
			return t.goExpr(kids[0], sc)
		}
	case "type_assertion_expression":
		return t.goType(t.field(e, "type"))
	}
	return ""
}

// isModule: an identifier names an imported package (and no local hides it).
func (t *typer) isModule(id *gts.Node, sc *scope) bool {
	name := t.text(id)
	_, local := sc.lookup(name)
	return !local && t.modules[name]
}

// descendants lists the nodes of a kind under n.
func (t *typer) descendants(n *gts.Node, kind string) []*gts.Node {
	var out []*gts.Node
	var walk func(*gts.Node)
	walk = func(n *gts.Node) {
		if t.kind(n) == kind {
			out = append(out, n)
			return
		}
		for _, c := range t.named(n) {
			walk(c)
		}
	}
	walk(n)
	return out
}

// ----- Python -----

// pyCtx is where a Python walk is: the local scope (nil at module level
// and in a class body, whose names methods don't see), the enclosing
// definitions' names, and the class whose body or method this is.
type pyCtx struct {
	sc        *scope
	defs      []string
	class     string // its qualified name
	classBody bool   // directly in the class's body
	self      string // the method's first parameter (self, cls)
}

func (c pyCtx) qname(name string) string {
	return strings.Join(append(append([]string{}, c.defs...), name), ".")
}

func (t *typer) pyFile(root *gts.Node) {
	for _, imp := range t.descendants(root, "import_statement") { // import a.b binds a; import a.b as m binds m
		for _, n := range t.named(imp) {
			switch t.kind(n) {
			case "dotted_name":
				t.modules[strings.SplitN(t.text(n), ".", 2)[0]] = true
			case "aliased_import":
				if a := t.field(n, "alias"); a != nil {
					t.modules[t.text(a)] = true
				}
			}
		}
	}
	t.pyWalk(root, pyCtx{})
}

func (t *typer) pyWalk(n *gts.Node, c pyCtx) {
	switch t.kind(n) {
	case "class_definition":
		name, body := t.field(n, "name"), t.field(n, "body")
		if name == nil || body == nil {
			return
		}
		q := c.qname(t.text(name))
		inner := pyCtx{defs: append(append([]string{}, c.defs...), t.text(name)), class: q, classBody: true}
		for _, s := range t.named(body) {
			t.pyWalk(s, inner)
		}
		return
	case "function_definition":
		name, body := t.field(n, "name"), t.field(n, "body")
		if name == nil || body == nil {
			return
		}
		t.info.results[defKey{n.StartByte(), n.EndByte(), t.text(name)}] = t.pyAnnot(t.field(n, "return_type"))
		sc := (&scope{}).child()
		if c.sc != nil {
			sc = c.sc.child() // a closure sees the function around it
		}
		inner := pyCtx{sc: sc, defs: append(append([]string{}, c.defs...), t.text(name)), class: c.class, self: c.self}
		selfType := ""
		if c.classBody && !t.pyStatic(n) {
			selfType = typenote.InFile + c.class
		}
		if s := t.pyParams(t.field(n, "parameters"), sc, selfType); selfType != "" {
			inner.self = s
		}
		t.pyCollect(body, sc) // every assignment first: a name's type holds wherever it's used (loops, branches)
		for _, s := range t.named(body) {
			t.pyWalk(s, inner)
		}
		return
	case "assignment":
		right := t.field(n, "right")
		if right != nil {
			t.pyWalk(right, c)
		}
		typ := t.pyAssigned(n, c.sc)
		left := t.field(n, "left")
		if left == nil {
			return
		}
		switch t.kind(left) {
		case "identifier":
			name := t.text(left)
			switch {
			case c.sc != nil:
				c.sc.define(name, typ)
			case c.classBody:
				t.info.fields = append(t.info.fields, field{n, c.class, name, typ})
			default: // a module variable
				if typ == noValue {
					typ = ""
				}
				t.info.results[defKey{n.StartByte(), n.EndByte(), name}] = typ
			}
		case "attribute": // self.x = ...: a field of the class
			obj, attr := t.field(left, "object"), t.field(left, "attribute")
			if obj != nil && attr != nil && c.self != "" && t.kind(obj) == "identifier" && t.text(obj) == c.self {
				t.info.fields = append(t.info.fields, field{n, c.class, t.text(attr), typ})
			}
			t.pyWalk(left, c)
		default: // a, b = ...: not followed
			t.pyBind(left, c.sc)
			t.pyWalk(left, c) // calls in it (d[f()] = ...)
		}
		return
	case "for_statement":
		if r := t.field(n, "right"); r != nil {
			t.pyWalk(r, c)
		}
		if l := t.field(n, "left"); l != nil {
			t.pyBind(l, c.sc)
		}
		for _, k := range []string{"body", "alternative"} {
			if b := t.field(n, k); b != nil {
				t.pyWalk(b, c)
			}
		}
		return
	case "list_comprehension", "set_comprehension", "dictionary_comprehension", "generator_expression", "lambda":
		inner := c
		if c.sc != nil {
			inner.sc = c.sc.child()
		} else {
			inner.sc = (&scope{}).child()
		}
		if t.kind(n) == "lambda" {
			if p := t.field(n, "parameters"); p != nil {
				t.pyParams(p, inner.sc, "")
			}
		}
		for _, k := range t.named(n) { // [x.y() for x in xs]: the body comes first but uses the for's names
			if t.kind(k) == "for_in_clause" {
				if l := t.field(k, "left"); l != nil {
					t.pyBind(l, inner.sc)
				}
			}
		}
		for _, k := range t.named(n) {
			t.pyWalk(k, inner)
		}
		return
	case "for_in_clause":
		if r := t.field(n, "right"); r != nil {
			t.pyWalk(r, c)
		}
		if l := t.field(n, "left"); l != nil {
			t.pyBind(l, c.sc)
		}
		return
	case "as_pattern_target": // with x() as v, except E as e: not followed
		t.pyBind(n, c.sc)
		return
	case "named_expression": // (v := x())
		if v := t.field(n, "value"); v != nil {
			t.pyWalk(v, c)
			if name := t.field(n, "name"); name != nil && c.sc != nil {
				c.sc.define(t.text(name), t.pyExpr(v, c.sc))
			}
		}
		return
	case "call":
		if f := t.field(n, "function"); f != nil && t.kind(f) == "attribute" {
			if obj := t.field(f, "object"); obj != nil {
				if typ := t.pyExpr(obj, c.sc); typ != "" {
					t.info.recv[spanOf(n)] = typ
				}
			}
		}
	}
	for _, k := range t.named(n) {
		t.pyWalk(k, c)
	}
}

// pyBind marks names bound by a pattern as locals of unknown type (not
// the names in a.b = or a[i] =, which bind nothing).
func (t *typer) pyBind(n *gts.Node, sc *scope) {
	if sc == nil {
		return
	}
	switch t.kind(n) {
	case "identifier":
		sc.define(t.text(n), "")
		return
	case "attribute", "subscript":
		return
	}
	for _, k := range t.named(n) {
		t.pyBind(k, sc)
	}
}

// pyAssigned is the type an assignment gives: its annotation, or its value's.
func (t *typer) pyAssigned(n *gts.Node, sc *scope) string {
	if typ := t.pyAnnot(t.field(n, "type")); typ != "" {
		return typ
	}
	right := t.field(n, "right")
	switch {
	case right == nil:
		return ""
	case t.kind(right) == "none":
		return noValue
	}
	return t.pyExpr(right, sc)
}

// pyCollect defines the names a function body assigns, before its calls
// are read (not in nested functions, classes, lambdas, comprehensions:
// their own scopes).
func (t *typer) pyCollect(n *gts.Node, sc *scope) {
	switch t.kind(n) {
	case "function_definition", "class_definition", "lambda", "list_comprehension", "set_comprehension", "dictionary_comprehension", "generator_expression":
		return
	case "assignment":
		if left := t.field(n, "left"); left != nil {
			if t.kind(left) == "identifier" {
				sc.define(t.text(left), t.pyAssigned(n, sc))
			} else {
				t.pyBind(left, sc)
			}
		}
	case "for_statement":
		if l := t.field(n, "left"); l != nil {
			t.pyBind(l, sc)
		}
	case "as_pattern_target":
		t.pyBind(n, sc)
	case "named_expression":
		if name, v := t.field(n, "name"), t.field(n, "value"); name != nil && v != nil {
			sc.define(t.text(name), t.pyExpr(v, sc))
		}
	}
	for _, k := range t.named(n) {
		t.pyCollect(k, sc)
	}
}

// pyStatic: a function decorated @staticmethod takes no self.
func (t *typer) pyStatic(fn *gts.Node) bool {
	p := fn.Parent()
	if p == nil || t.kind(p) != "decorated_definition" {
		return false
	}
	for _, d := range t.named(p) {
		if t.kind(d) == "decorator" && strings.TrimSpace(strings.TrimPrefix(t.text(d), "@")) == "staticmethod" {
			return true
		}
	}
	return false
}

// pyParams defines a function's parameters; with selfType, the first one is
// the class's instance (self, cls), and its name is returned.
func (t *typer) pyParams(list *gts.Node, sc *scope, selfType string) string {
	if list == nil {
		return ""
	}
	self := ""
	for i, p := range t.named(list) {
		name, typ := "", ""
		switch t.kind(p) {
		case "identifier":
			name = t.text(p)
		case "typed_parameter":
			if kids := t.named(p); len(kids) > 0 && t.kind(kids[0]) == "identifier" {
				name = t.text(kids[0])
			}
			typ = t.pyAnnot(t.field(p, "type"))
		case "default_parameter", "typed_default_parameter":
			if nm := t.field(p, "name"); nm != nil {
				name = t.text(nm)
			}
			typ = t.pyAnnot(t.field(p, "type"))
		default: // *args, **kw
			t.pyBind(p, sc)
			continue
		}
		if i == 0 && selfType != "" {
			typ, self = selfType, name
		}
		sc.define(name, typ)
	}
	return self
}

// pyAnnot is a type annotation in the notation: C, mod.C, 'C', Optional[C].
func (t *typer) pyAnnot(n *gts.Node) string {
	if n == nil {
		return ""
	}
	switch t.kind(n) {
	case "type":
		if kids := t.named(n); len(kids) == 1 {
			return t.pyAnnot(kids[0])
		}
	case "identifier":
		if t.builtins[t.text(n)] {
			return ""
		}
		return t.text(n)
	case "attribute":
		return pyDotted(t.text(n))
	case "string": // a forward reference
		for _, k := range t.named(n) {
			if t.kind(k) == "string_content" {
				return pyDotted(strings.TrimSpace(t.text(k)))
			}
		}
	case "generic_type": // Optional[C]
		kids := t.named(n)
		if len(kids) == 2 && t.kind(kids[0]) == "identifier" && t.text(kids[0]) == "Optional" {
			if inner := t.named(kids[1]); len(inner) == 1 {
				return t.pyAnnot(inner[0])
			}
		}
	}
	return ""
}

// pyDotted keeps a dotted name (a.B) and drops anything else.
func pyDotted(s string) string {
	for _, part := range strings.Split(s, ".") {
		if part == "" || strings.IndexFunc(part, func(r rune) bool {
			return !(r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9')
		}) >= 0 {
			return ""
		}
	}
	return s
}

// pyExpr is the type of an expression's value.
func (t *typer) pyExpr(e *gts.Node, sc *scope) string {
	switch t.kind(e) {
	case "identifier":
		name := t.text(e)
		if typ, ok := sc.lookup(name); ok {
			return typ
		}
		if t.modules[name] {
			return "" // a module, not a value
		}
		return name // a module-level name or an imported one: resolved later
	case "attribute":
		obj, a := t.field(e, "object"), t.field(e, "attribute")
		if obj == nil || a == nil {
			return ""
		}
		if t.kind(obj) == "identifier" && t.pyIsModule(obj, sc) {
			return t.text(obj) + "." + t.text(a)
		}
		if typ := t.pyExpr(obj, sc); typ != "" {
			return typ + typenote.Step + t.text(a)
		}
	case "call":
		f := t.field(e, "function")
		if f == nil {
			return ""
		}
		switch t.kind(f) {
		case "identifier":
			if _, local := sc.lookup(t.text(f)); local {
				return ""
			}
			return typenote.Call + t.text(f)
		case "attribute":
			obj, m := t.field(f, "object"), t.field(f, "attribute")
			if obj == nil || m == nil {
				return ""
			}
			if t.kind(obj) == "identifier" && t.pyIsModule(obj, sc) {
				return typenote.Call + t.text(obj) + "." + t.text(m)
			}
			if typ := t.pyExpr(obj, sc); typ != "" {
				return typ + typenote.Step + typenote.Call + t.text(m)
			}
		}
	case "parenthesized_expression", "await":
		if kids := t.named(e); len(kids) == 1 {
			return t.pyExpr(kids[0], sc)
		}
	}
	return ""
}

func (t *typer) pyIsModule(id *gts.Node, sc *scope) bool {
	_, local := sc.lookup(t.text(id))
	return !local && t.modules[t.text(id)]
}
