package extract

import (
	"strings"

	gts "github.com/odvcencio/gotreesitter"

	"github.com/arminmacx/leftoff/internal/codemap/typenote"
)

// ----- JavaScript and TypeScript -----
//
// A value's type comes from what is written (TypeScript's annotations, a
// function's return type, a class's fields and constructor parameter
// properties), from new C(), and from this in a class's methods. Where a
// type is written it stands; otherwise a name given two types (let x =
// new A(); x = new B()) isn't known, null and undefined aside. Anything
// else (await, arrays, a library's types) is not known.

// tsCtx is where a JavaScript/TypeScript walk is: the local scope (nil at
// the top of the module, whose names are resolved later), the enclosing
// definitions' names (as the code map's qualified names have them), and
// the class this is an instance of with the fields it declares with a type.
type tsCtx struct {
	sc       *scope
	defs     []string
	this     string // the class's qualified name; "" where this isn't known
	declared map[string]bool
}

func (c tsCtx) qname(name string) string {
	return strings.Join(append(append([]string{}, c.defs...), name), ".")
}

func (c tsCtx) in(name string) []string { return append(append([]string{}, c.defs...), name) }

func (t *typer) tsFile(root *gts.Node) {
	for _, imp := range t.descendants(root, "namespace_import") { // import * as m: a module, not a value
		for _, n := range t.named(imp) {
			if t.kind(n) == "identifier" {
				t.modules[t.text(n)] = true
			}
		}
	}
	for _, d := range t.descendants(root, "variable_declarator") { // const m = require('./m'): as above
		name, v := t.field(d, "name"), t.field(d, "value")
		if name == nil || v == nil || t.kind(name) != "identifier" || t.kind(v) != "call_expression" {
			continue
		}
		if f := t.field(v, "function"); f != nil && t.kind(f) == "identifier" && t.text(f) == "require" {
			t.modules[t.text(name)] = true
		}
	}
	// A module-level name assigned anywhere holds what it is assigned too.
	assigned := map[string]bool{}
	for _, kind := range []string{"assignment_expression", "augmented_assignment_expression", "update_expression"} {
		for _, a := range t.descendants(root, kind) {
			if l := t.tsTarget(a); l != nil && t.kind(l) == "identifier" {
				assigned[t.text(l)] = true
			}
		}
	}
	for _, n := range t.named(root) {
		decl := n
		if t.kind(n) == "export_statement" {
			if d := t.field(n, "declaration"); d != nil {
				decl = d
			}
		}
		if k := t.kind(decl); k == "lexical_declaration" || k == "variable_declaration" {
			for _, d := range t.named(decl) {
				name, typ, written := t.tsDeclared(d, tsCtx{})
				if name != "" && (written || !assigned[name]) && typ != noValue {
					t.info.results[defKey{d.StartByte(), d.EndByte(), name}] = typ
				}
			}
		}
	}
	t.tsWalk(root, tsCtx{})
}

// tsTarget is what an assignment or update writes to.
func (t *typer) tsTarget(n *gts.Node) *gts.Node {
	if l := t.field(n, "left"); l != nil {
		return l
	}
	return t.field(n, "argument") // x++
}

// tsDeclared is a variable_declarator's name and type, and whether the
// type is written (x: T); "" for a pattern (const { a } = ...).
func (t *typer) tsDeclared(d *gts.Node, c tsCtx) (name, typ string, written bool) {
	nm := t.field(d, "name")
	if t.kind(d) != "variable_declarator" || nm == nil || t.kind(nm) != "identifier" {
		return "", "", false
	}
	if typ := t.tsAnnot(t.field(d, "type")); typ != "" {
		return t.text(nm), typ, true
	}
	v := t.field(d, "value")
	if v == nil {
		return t.text(nm), "", false
	}
	if t.tsFunction(v) {
		return t.text(nm), "", false // a function, not a value of a type
	}
	return t.text(nm), t.tsValue(v, c), false
}

// tsValue is the type an assignment of e gives: noValue for null and undefined.
func (t *typer) tsValue(e *gts.Node, c tsCtx) string {
	if k := t.kind(e); k == "null" || k == "undefined" || k == "identifier" && t.text(e) == "undefined" {
		return noValue
	}
	return t.tsExpr(e, c)
}

func (t *typer) tsFunction(n *gts.Node) bool {
	switch t.kind(n) {
	case "arrow_function", "function_expression", "function", "generator_function":
		return true
	}
	return false
}

func (t *typer) tsWalk(n *gts.Node, c tsCtx) {
	switch k := t.kind(n); k {
	case "class_declaration", "abstract_class_declaration", "class":
		t.tsClass(n, c)
		return
	case "function_declaration", "generator_function_declaration":
		name := t.field(n, "name")
		if name == nil {
			break
		}
		t.info.results[defKey{n.StartByte(), n.EndByte(), t.text(name)}] = t.tsAnnot(t.field(n, "return_type"))
		t.tsFunc(n, tsCtx{sc: c.sc, defs: c.in(t.text(name))})
		return
	case "function_expression", "function", "generator_function":
		t.tsFunc(n, tsCtx{sc: c.sc, defs: c.defs}) // its own this
		return
	case "arrow_function":
		t.tsFunc(n, c) // this as around it
		return
	case "method_definition": // in an object literal: this is the object
		t.tsFunc(n, tsCtx{sc: c.sc, defs: c.defs})
		return
	case "variable_declarator":
		name, v := t.field(n, "name"), t.field(n, "value")
		if name != nil && v != nil && t.kind(name) == "identifier" && t.tsFunction(v) {
			// const f = (): T => ...: a function named f
			t.info.results[defKey{n.StartByte(), n.EndByte(), t.text(name)}] = t.tsAnnot(t.field(v, "return_type"))
			inner := c
			inner.defs = c.in(t.text(name))
			if t.kind(v) == "arrow_function" {
				t.tsFunc(v, inner)
			} else {
				inner.this, inner.declared = "", nil
				t.tsFunc(v, inner)
			}
			return
		}
	case "assignment_expression":
		// this.x = ... in a class's method: a field of the class, unless
		// it is declared with a type
		if l, r := t.field(n, "left"), t.field(n, "right"); l != nil && r != nil && t.kind(l) == "member_expression" && c.this != "" {
			obj, prop := t.field(l, "object"), t.field(l, "property")
			if obj != nil && prop != nil && t.kind(obj) == "this" && !c.declared[t.text(prop)] {
				t.info.fields = append(t.info.fields, field{n, c.this, t.text(prop), t.tsValue(r, c)})
			}
		}
	case "statement_block", "for_in_statement", "for_statement", "catch_clause", "switch_body":
		if c.sc == nil { // at the module's top: the names a block binds are its own
			inner := c
			inner.sc = (&scope{}).child()
			t.tsCollect(n, inner, true)
			t.tsCollect(n, inner, false)
			for _, k := range t.named(n) {
				t.tsWalk(k, inner)
			}
			return
		}
	case "call_expression":
		if f := t.field(n, "function"); f != nil && t.kind(f) == "member_expression" {
			if obj := t.field(f, "object"); obj != nil && t.kind(obj) != "super" {
				if typ := t.tsExpr(obj, c); typ != "" {
					t.info.recv[spanOf(n)] = typ
				}
			}
		}
	}
	for _, k := range t.named(n) {
		t.tsWalk(k, c)
	}
}

// tsClass reads a class: its fields' types, its methods with this as an
// instance of it (not in static ones). A class without a name (class
// expressions) has no qualified name to give this.
func (t *typer) tsClass(n *gts.Node, c tsCtx) {
	body := t.field(n, "body")
	if body == nil {
		return
	}
	for _, h := range t.named(n) {
		if t.kind(h) == "class_heritage" {
			t.tsWalk(h, c) // extends mixin(Base)
		}
	}
	q, defs := "", c.defs
	if name := t.field(n, "name"); name != nil && t.kind(n) != "class" {
		q, defs = c.qname(t.text(name)), c.in(t.text(name))
	}
	// Fields declared with a type: what is written stands.
	declared := map[string]bool{}
	for _, m := range t.named(body) {
		switch t.kind(m) {
		case "public_field_definition", "field_definition":
			if nm := t.tsMemberName(m); nm != nil && t.tsAnnot(t.field(m, "type")) != "" {
				declared[t.text(nm)] = true
			}
		case "method_definition":
			if nm := t.field(m, "name"); nm != nil && t.text(nm) == "constructor" {
				for _, p := range t.tsParamProps(m) {
					declared[p[0]] = true
				}
			}
		}
	}
	for _, m := range t.named(body) {
		static := t.tsStatic(m)
		inner := tsCtx{sc: c.sc, defs: defs} // a class written in a function sees its names
		if q != "" && !static {
			inner.this, inner.declared = q, declared
		}
		switch t.kind(m) {
		case "public_field_definition", "field_definition":
			nm, v := t.tsMemberName(m), t.field(m, "value")
			if nm == nil {
				continue
			}
			if v != nil && t.tsFunction(v) { // handle = (): T => ...: a method
				t.info.results[defKey{m.StartByte(), m.EndByte(), t.text(nm)}] = t.tsAnnot(t.field(v, "return_type"))
				inner.defs = append(defs, t.text(nm))
				t.tsWalk(v, inner)
				continue
			}
			if q != "" && !static {
				typ := t.tsAnnot(t.field(m, "type"))
				if typ == "" && v != nil {
					typ = t.tsValue(v, inner)
				}
				if typ != "" || v != nil {
					t.info.fields = append(t.info.fields, field{m, q, t.text(nm), typ})
				}
			}
			if v != nil {
				inner.sc = t.tsChild(c.sc)
				t.tsWalk(v, inner)
			}
		case "method_definition":
			nm := t.field(m, "name")
			if nm == nil {
				continue
			}
			t.info.results[defKey{m.StartByte(), m.EndByte(), t.text(nm)}] = t.tsAnnot(t.field(m, "return_type"))
			if t.text(nm) == "constructor" && q != "" {
				for _, p := range t.tsParamProps(m) {
					t.info.fields = append(t.info.fields, field{m, q, p[0], p[1]})
				}
			}
			inner.defs = append(defs, t.text(nm))
			t.tsFunc(m, inner)
		default:
			t.tsWalk(m, tsCtx{defs: defs, sc: t.tsChild(c.sc)})
		}
	}
}

// tsMemberName is a class field's name (TypeScript's name:, JavaScript's property:).
func (t *typer) tsMemberName(m *gts.Node) *gts.Node {
	if nm := t.field(m, "name"); nm != nil {
		return nm
	}
	return t.field(m, "property")
}

// tsStatic: a class member marked static.
func (t *typer) tsStatic(m *gts.Node) bool {
	for i := 0; i < m.ChildCount(); i++ {
		if k := m.Child(i); t.kind(k) == "static" || !k.IsNamed() && t.text(k) == "static" {
			return true
		}
	}
	return false
}

// tsParamProps are a constructor's parameter properties (constructor(
// private db: Db)): their names and written types.
func (t *typer) tsParamProps(ctor *gts.Node) [][2]string {
	params := t.field(ctor, "parameters")
	if params == nil {
		return nil
	}
	var out [][2]string
	for _, p := range t.named(params) {
		prop := false
		for i := 0; i < p.ChildCount(); i++ {
			if k := p.Child(i); t.kind(k) == "accessibility_modifier" || t.kind(k) == "override_modifier" || t.text(k) == "readonly" {
				prop = true
			}
		}
		if pat := t.field(p, "pattern"); prop && pat != nil && t.kind(pat) == "identifier" {
			out = append(out, [2]string{t.text(pat), t.tsAnnot(t.field(p, "type"))})
		}
	}
	return out
}

// tsFunc reads a function: its parameters and names first (a name's type
// holds wherever it's used), then its body.
func (t *typer) tsFunc(fn *gts.Node, c tsCtx) {
	sc := t.tsChild(c.sc) // a closure sees the function around it
	c.sc = sc
	if p := t.field(fn, "parameters"); p != nil {
		for _, prm := range t.named(p) {
			t.tsParam(prm, sc)
		}
	} else if p := t.field(fn, "parameter"); p != nil { // x => ...
		t.tsBind(p, sc)
	}
	body := t.field(fn, "body")
	if body == nil {
		return
	}
	t.tsCollect(body, c, true)
	t.tsCollect(body, c, false)
	t.tsWalk(body, c)
}

// tsChild is a new scope inside sc (nil: the module's top).
func (t *typer) tsChild(sc *scope) *scope {
	if sc == nil {
		return (&scope{}).child()
	}
	return sc.child()
}

// tsParam defines a parameter (with its written type).
func (t *typer) tsParam(p *gts.Node, sc *scope) {
	switch t.kind(p) {
	case "required_parameter", "optional_parameter":
		pat := t.field(p, "pattern")
		if pat == nil {
			return
		}
		if t.kind(pat) == "identifier" {
			if typ := t.tsAnnot(t.field(p, "type")); typ != "" {
				t.tsFix(sc, t.text(pat), typ)
				return
			}
		}
		t.tsBind(pat, sc)
	default: // JavaScript: identifier, patterns, x = 1, ...rest
		t.tsBind(p, sc)
	}
}

// tsFix defines a name whose written type stands.
func (t *typer) tsFix(sc *scope, name, typ string) {
	sc.define(name, typ)
	if sc.fixed == nil {
		sc.fixed = map[string]bool{}
	}
	sc.fixed[name] = true
}

// tsBind marks the names a pattern binds as locals of unknown type.
func (t *typer) tsBind(n *gts.Node, sc *scope) {
	switch t.kind(n) {
	case "identifier", "shorthand_property_identifier_pattern":
		sc.define(t.text(n), "")
		return
	case "assignment_pattern", "object_assignment_pattern": // x = 1: the default isn't bound
		if l := t.field(n, "left"); l != nil {
			t.tsBind(l, sc)
		}
		return
	case "pair_pattern": // { key: x }
		if v := t.field(n, "value"); v != nil {
			t.tsBind(v, sc)
		}
		return
	case "member_expression", "subscript_expression", "type_annotation":
		return
	}
	for _, k := range t.named(n) {
		t.tsBind(k, sc)
	}
}

// tsCollect defines the names a function body declares (decls) or then
// the types assignments give its names and the names of the functions
// around it (!decls). Nested functions and classes declare their own;
// assignments in them count (a closure assigns the outer name).
func (t *typer) tsCollect(n *gts.Node, c tsCtx, decls bool) {
	switch t.kind(n) {
	case "function_declaration", "generator_function_declaration", "class_declaration", "abstract_class_declaration":
		if name := t.field(n, "name"); decls && name != nil {
			c.sc.define(t.text(name), "") // a local function or class: not followed
		}
		if !decls {
			t.tsCollectAssigns(n, c)
		}
		return
	case "arrow_function", "function_expression", "function", "generator_function", "class", "method_definition":
		if !decls {
			t.tsCollectAssigns(n, c)
		}
		return
	case "variable_declarator":
		if decls {
			if name, typ, written := t.tsDeclared(n, c); name != "" {
				if written {
					t.tsFix(c.sc, name, typ)
				} else {
					c.sc.define(name, typ)
				}
			} else if nm := t.field(n, "name"); nm != nil {
				t.tsBind(nm, c.sc)
			}
		}
	case "for_in_statement":
		if l := t.field(n, "left"); decls && l != nil {
			t.tsBind(l, c.sc)
		}
	case "catch_clause":
		if p := t.field(n, "parameter"); decls && p != nil {
			t.tsBind(p, c.sc)
		}
	case "assignment_expression", "augmented_assignment_expression", "update_expression":
		if !decls {
			t.tsAssign(n, c, true)
		}
	}
	for _, k := range t.named(n) {
		t.tsCollect(k, c, decls)
	}
}

// tsCollectAssigns reads the assignments inside a nested function or class.
func (t *typer) tsCollectAssigns(n *gts.Node, c tsCtx) {
	for _, kind := range []string{"assignment_expression", "augmented_assignment_expression", "update_expression"} {
		for _, a := range t.descendants(n, kind) {
			t.tsAssign(a, c, false) // its value's names may be the nested function's own: not known
		}
	}
}

// tsAssign gives a local name the type an assignment writes to it (in
// the scope that has the name; a name with a written type keeps it): its
// value's type when known (x = v, read where c is), not known otherwise
// (x += 1, x++, or in a nested function).
func (t *typer) tsAssign(a *gts.Node, c tsCtx, known bool) {
	l := t.tsTarget(a)
	if l == nil || t.kind(l) != "identifier" {
		return
	}
	typ := ""
	if r := t.field(a, "right"); known && r != nil && t.kind(a) == "assignment_expression" {
		typ = t.tsValue(r, c)
	}
	name := t.text(l)
	for at := c.sc; at != nil; at = at.up {
		if _, ok := at.names[name]; ok {
			if !at.fixed[name] {
				at.define(name, typ)
			}
			return
		}
	}
}

// tsAnnot is a written type in the notation: C, ns.C, C<T> (C), C | null
// (C); "" for anything else (string, C[], unions of two types).
func (t *typer) tsAnnot(n *gts.Node) string {
	if n == nil {
		return ""
	}
	switch t.kind(n) {
	case "type_annotation", "parenthesized_type":
		if kids := t.named(n); len(kids) == 1 {
			return t.tsAnnot(kids[0])
		}
	case "type_identifier":
		return t.text(n)
	case "nested_type_identifier":
		return pyDotted(t.text(n))
	case "generic_type":
		return t.tsAnnot(t.field(n, "name"))
	case "union_type":
		var one *gts.Node
		for _, m := range t.tsUnion(n) {
			if k := t.kind(m); k == "literal_type" || k == "predefined_type" && (t.text(m) == "undefined" || t.text(m) == "null" || t.text(m) == "void") {
				continue
			}
			if one != nil {
				return ""
			}
			one = m
		}
		return t.tsAnnot(one)
	}
	return ""
}

// tsUnion lists a union's members (A | B | C nests).
func (t *typer) tsUnion(n *gts.Node) []*gts.Node {
	var out []*gts.Node
	for _, m := range t.named(n) {
		if t.kind(m) == "union_type" {
			out = append(out, t.tsUnion(m)...)
		} else {
			out = append(out, m)
		}
	}
	return out
}

// tsExpr is the type of an expression's value.
func (t *typer) tsExpr(e *gts.Node, c tsCtx) string {
	switch t.kind(e) {
	case "identifier":
		name := t.text(e)
		if c.sc != nil {
			if typ, ok := c.sc.lookup(name); ok {
				return typ
			}
		}
		if t.modules[name] {
			return "" // a module, not a value
		}
		return name // a module-level name or an imported one: resolved later
	case "this":
		if c.this != "" {
			return typenote.InFile + c.this
		}
	case "member_expression":
		obj, p := t.field(e, "object"), t.field(e, "property")
		if obj == nil || p == nil || t.kind(p) != "property_identifier" && t.kind(p) != "private_property_identifier" {
			return ""
		}
		if t.tsIsModule(obj, c) {
			return t.text(obj) + "." + t.text(p)
		}
		if typ := t.tsExpr(obj, c); typ != "" {
			return typ + typenote.Step + t.text(p)
		}
	case "call_expression":
		f := t.field(e, "function")
		if f == nil {
			return ""
		}
		switch t.kind(f) {
		case "identifier":
			if c.sc != nil {
				if _, local := c.sc.lookup(t.text(f)); local {
					return ""
				}
			}
			return typenote.Call + t.text(f)
		case "member_expression":
			obj, m := t.field(f, "object"), t.field(f, "property")
			if obj == nil || m == nil || t.kind(m) != "property_identifier" && t.kind(m) != "private_property_identifier" {
				return ""
			}
			if t.tsIsModule(obj, c) {
				return typenote.Call + t.text(obj) + "." + t.text(m)
			}
			if typ := t.tsExpr(obj, c); typ != "" {
				return typ + typenote.Step + typenote.Call + t.text(m)
			}
		}
	case "new_expression":
		ctor := t.field(e, "constructor")
		if ctor == nil {
			return ""
		}
		switch t.kind(ctor) {
		case "identifier":
			if c.sc != nil {
				if _, local := c.sc.lookup(t.text(ctor)); local {
					return ""
				}
			}
			return t.text(ctor)
		case "member_expression":
			if obj, p := t.field(ctor, "object"), t.field(ctor, "property"); obj != nil && p != nil && t.tsIsModule(obj, c) {
				return t.text(obj) + "." + t.text(p)
			}
		}
	case "as_expression", "type_assertion": // x as C, <C>x
		kids := t.named(e)
		if len(kids) != 2 {
			return ""
		}
		typ := kids[1]
		if t.kind(e) == "type_assertion" {
			typ = kids[0]
			if t.kind(typ) == "type_arguments" {
				if args := t.named(typ); len(args) == 1 {
					typ = args[0]
				}
			}
		}
		return t.tsAnnot(typ)
	case "satisfies_expression", "non_null_expression", "parenthesized_expression":
		if kids := t.named(e); len(kids) >= 1 {
			return t.tsExpr(kids[0], c)
		}
	}
	return ""
}

func (t *typer) tsIsModule(n *gts.Node, c tsCtx) bool {
	if t.kind(n) != "identifier" || !t.modules[t.text(n)] {
		return false
	}
	if c.sc != nil {
		if _, local := c.sc.lookup(t.text(n)); local {
			return false
		}
	}
	return true
}
