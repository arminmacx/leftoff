// Package extract reads one source file with its language's parser and
// leftoff's own rules (queries/<language>.scm) and returns what the code
// map records: definitions (functions, types, ...) with their lines, and
// uses (calls, imports, inheritance). Only leftoff-index links it; the
// grammars are files next to that program (SPEC.md, code map design).
package extract

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	gts "github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"
)

// Limits on what one definition keeps, in characters.
const (
	MaxSignature = 200 // its first line, up to the body
	MaxDoc       = 200 // the first sentence of its comment or docstring
)

// ParseTimeout bounds one file's parse; a file over it is skipped (a
// broken file can make error recovery slow: 4 s seen in the spike).
const ParseTimeout = 2 * time.Second

// Symbol is one definition.
type Symbol struct {
	Kind      string // function, method, class, struct, interface, type, const, var, ...
	Name      string
	Qname     string // with its parents: Server.Start, Outer.Inner.run
	Parent    int    // index of the enclosing definition in Result.Symbols, -1 at top level
	StartLine int    // 1-based, inclusive
	EndLine   int
	Signature string
	Doc       string
	BodyHash  string // fingerprint of its text: tells whether an edit changed it
	Exported  bool
	Result    string // a function: what calling it gives; a variable: its type (typenote's notation)
}

// Ref is one use of a name, or (kind field) a struct's or class's field.
type Ref struct {
	Kind      string // call, import, inherit, field; export (the default export, or with Alias a definition exported under another name), module (once: the file is a JavaScript module), mixin (JS: class Q extends M(P) comes from P)
	Name      string // what is used: Println, "os/exec", Base; a field's name
	Qualifier string // what it is reached through: fmt in fmt.Println; the module of a from-import; a field's owner (qualified name)
	Alias     string // an import's local name
	Recv      string // a call through a value: the value's type; a field: its type (typenote's notation)
	Line      int
	From      int // index of the enclosing definition, -1 at top level
}

// Result is what one file holds.
type Result struct {
	Symbols  []Symbol
	Refs     []Ref
	HasError bool // the parser had to recover from a syntax error somewhere
}

// defKey identifies a definition: its node and name (one var spec can name several).
type defKey struct {
	start, end uint32
	name       string
}

// lang is one supported language.
type lang struct {
	name     string   // also the grammar's and (without rules) the query file's name
	rules    []string // its query files, when not just its name
	exts     []string
	exported func(name string) bool
	builtins map[string]bool // called without a qualifier, these aren't recorded

	once  sync.Once
	gl    *gts.Language
	query *gts.Query
	err   error
}

var langs = []*lang{
	{name: "go", exts: []string{".go"}, builtins: words(goBuiltins), exported: func(n string) bool {
		r, _ := utf8.DecodeRuneInString(n)
		return unicode.IsUpper(r)
	}},
	{name: "python", exts: []string{".py", ".pyi"}, builtins: words(pythonBuiltins), exported: func(n string) bool { return !strings.HasPrefix(n, "_") }},
	{name: "javascript", rules: []string{"ecma", "javascript", "jsx"}, exts: []string{".js", ".mjs", ".cjs", ".jsx"}, builtins: words(jsBuiltins), exported: jsExported},
	{name: "typescript", rules: []string{"ecma", "typescript"}, exts: []string{".ts", ".mts", ".cts"}, builtins: words(jsBuiltins), exported: jsExported},
	{name: "tsx", rules: []string{"ecma", "typescript", "jsx"}, exts: []string{".tsx"}, builtins: words(jsBuiltins), exported: jsExported},
}

// jsExported: JavaScript marks private names with # (or, by habit, _).
func jsExported(n string) bool { return !strings.HasPrefix(n, "#") && !strings.HasPrefix(n, "_") }

// A language's own functions and conversions: calls to them say nothing
// about how the project's code fits together.
const (
	goBuiltins = `append cap clear close complex copy delete imag len make max min new panic print println real recover
		bool byte complex64 complex128 error float32 float64 int int8 int16 int32 int64 rune string uint uint8 uint16 uint32 uint64 uintptr any`
	pythonBuiltins = `abs aiter all anext any ascii bin bool breakpoint bytearray bytes callable chr classmethod compile complex
		delattr dict dir divmod enumerate eval exec filter float format frozenset getattr globals hasattr hash help hex id input
		int isinstance issubclass iter len list locals map max memoryview min next object oct open ord pow print property range
		repr reversed round set setattr slice sorted staticmethod str sum super tuple type vars zip __import__`
	jsBuiltins = `require parseInt parseFloat isNaN isFinite encodeURI encodeURIComponent decodeURI decodeURIComponent
		String Number Boolean BigInt Symbol Object Array Date RegExp Error TypeError RangeError SyntaxError Promise Map Set WeakMap WeakSet
		Proxy URL URLSearchParams setTimeout setInterval clearTimeout clearInterval queueMicrotask structuredClone fetch alert`
)

func words(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}

//go:embed queries/*.scm
var queries embed.FS

// Languages are the code map's names of the languages it reads.
func Languages() []string {
	var out []string
	for _, l := range langs {
		out = append(out, l.name)
	}
	return out
}

// Language is the code map's name for path's language, "" when it has none.
func Language(path string) string {
	if l := langFor(path); l != nil {
		return l.name
	}
	return ""
}

func langFor(path string) *lang {
	ext := strings.ToLower(filepath.Ext(path))
	for _, l := range langs {
		for _, e := range l.exts {
			if e == ext {
				return l
			}
		}
	}
	return nil
}

// load reads the language's grammar and compiles its rules, once.
func (l *lang) load() error {
	l.once.Do(func() {
		entry := grammars.DetectLanguageByName(l.name)
		if entry == nil {
			l.err = fmt.Errorf("no %s grammar", l.name)
			return
		}
		l.gl = entry.Language()
		if l.gl == nil {
			l.err = fmt.Errorf("the %s grammar file didn't load", l.name)
			return
		}
		rules := l.rules
		if rules == nil {
			rules = []string{l.name}
		}
		var src []byte
		for _, r := range rules {
			b, err := queries.ReadFile("queries/" + r + ".scm")
			if err != nil {
				l.err = err
				return
			}
			src = append(append(src, b...), '\n')
		}
		var err error
		if l.query, err = gts.NewQuery(string(src), l.gl); err != nil {
			l.err = fmt.Errorf("%s rules: %w", l.name, err)
		}
	})
	return l.err
}

// File reads src, the contents of path.
func File(path string, src []byte) (*Result, error) {
	l := langFor(path)
	if l == nil {
		return nil, fmt.Errorf("no code map support for %s", filepath.Ext(path))
	}
	if err := l.load(); err != nil {
		return nil, err
	}
	p := gts.NewParser(l.gl)
	p.SetTimeoutMicros(uint64(ParseTimeout / time.Microsecond))
	tree, err := p.Parse(src)
	if err != nil {
		return nil, err
	}
	if tree == nil {
		return nil, fmt.Errorf("%s didn't parse within %v", path, ParseTimeout)
	}
	defer tree.Release()
	root := tree.RootNode()
	res := &Result{HasError: root.HasError()}

	type def struct {
		node   *gts.Node
		kind   string
		name   string
		nameAt uint32 // where the name is: orders twins (var P, Q int)
		recv   string
		doc    string
	}
	defs := map[defKey]*def{} // two rules may describe one definition; one spec may name several
	var refs []struct {
		node *gts.Node
		ref  Ref
	}
	module := false // a module ref recorded
	for _, m := range l.query.Execute(tree) {
		var kind, name, qual, alias, recv, doc string
		var nameAt uint32
		var node *gts.Node
		isDef := false
		for _, c := range m.Captures {
			text := c.Node.Text(src)
			switch {
			case strings.HasPrefix(c.Name, "def."):
				kind, node, isDef = strings.TrimPrefix(c.Name, "def."), c.Node, true
			case strings.HasPrefix(c.Name, "ref."):
				kind, node = strings.TrimPrefix(c.Name, "ref."), c.Node
			case c.Name == "name":
				name, nameAt = text, c.Node.StartByte()
			case c.Name == "qualifier":
				qual = text
			case c.Name == "alias":
				alias = text
			case c.Name == "default": // import X from './m': the module's default export, here named X
				name, alias = "default", text
			case c.Name == "passed": // module.exports = require('./m'): m's default, passed on
				name = "default"
			case c.Name == "receiver":
				recv = text
			case c.Name == "doc":
				doc = text
			}
		}
		if node == nil || name == "" || !isDef && kind == "call" && qual == "" && l.builtins[name] {
			continue
		}
		if isDef {
			key := defKey{node.StartByte(), node.EndByte(), name}
			if d := defs[key]; d != nil {
				if d.doc == "" {
					d.doc = doc
				}
				if kind == "function" && (d.kind == "const" || d.kind == "var") {
					d.kind = kind // a name holding a function (JavaScript's const f = () => ...)
				}
				continue
			}
			defs[key] = &def{node: node, kind: kind, name: name, nameAt: nameAt, recv: recv, doc: doc}
			continue
		}
		if kind == "module" {
			if module {
				continue // once per file
			}
			module, name = true, "module"
		}
		if kind == "export" && alias == "default" && node.Type(l.gl) == "export_statement" {
			alias = "" // export { f as default }: the default export (CommonJS's exports.default = f is a renamed one)
		}
		if kind == "export" && alias == name {
			continue // exports.f = f: exported under its own name, nothing to record
		}
		if kind == "import" {
			name = strings.Trim(name, "\"'`")
			if alias == name && qual != "" {
				alias = "" // var f = require('./m').f: the name itself
			}
		}
		refs = append(refs, struct {
			node *gts.Node
			ref  Ref
		}{node, Ref{Kind: kind, Name: name, Qualifier: qual, Alias: alias, Line: int(node.StartPoint().Row) + 1}})
	}

	for _, r := range refs {
		if r.ref.Kind == "import" {
			for k := range defs {
				if k.start == r.node.StartByte() && k.end == r.node.EndByte() {
					delete(defs, k) // a name holding a module: const fs = require("fs")
				}
			}
		}
	}

	types := inferTypes(l, root, src)
	for i := range refs {
		if refs[i].ref.Kind == "call" {
			refs[i].ref.Recv = types.recv[spanOf(refs[i].node)]
		}
	}
	// A field's type: what all its assignments agree on (None aside).
	fieldType, fieldAt := map[[2]string]string{}, map[[2]string]*field{}
	for i, f := range types.fields {
		k := [2]string{f.owner, f.name}
		old, ok := fieldType[k]
		switch {
		case !ok || old == noValue:
			fieldType[k], fieldAt[k] = f.typ, &types.fields[i]
		case f.typ != old && f.typ != noValue:
			fieldType[k] = ""
		}
	}
	for _, f := range types.fields {
		k := [2]string{f.owner, f.name}
		if at := fieldAt[k]; at == nil || at.node != f.node || at.name != f.name {
			continue // once per field, where it's first assigned
		}
		if typ := fieldType[k]; typ != "" && typ != noValue {
			refs = append(refs, struct {
				node *gts.Node
				ref  Ref
			}{f.node, Ref{Kind: "field", Name: f.name, Qualifier: f.owner, Recv: typ, Line: int(f.node.StartPoint().Row) + 1}})
		}
	}

	// Definitions in source order; each one's parent is the innermost
	// definition around it.
	ordered := make([]*def, 0, len(defs))
	for _, d := range defs {
		ordered = append(ordered, d)
	}
	sort.Slice(ordered, func(i, j int) bool {
		a, b := ordered[i].node, ordered[j].node
		if a.StartByte() != b.StartByte() {
			return a.StartByte() < b.StartByte()
		}
		if a.EndByte() != b.EndByte() {
			return a.EndByte() > b.EndByte() // outer first
		}
		return ordered[i].nameAt < ordered[j].nameAt
	})
	ends := make([]uint32, 0, len(ordered)) // each symbol's end byte
	var stack []int
	for _, d := range ordered {
		for len(stack) > 0 && (ends[stack[len(stack)-1]] <= d.node.StartByte() ||
			ordered[stack[len(stack)-1]].node.StartByte() == d.node.StartByte() && ends[stack[len(stack)-1]] == d.node.EndByte()) {
			stack = stack[:len(stack)-1] // ended before d, or d is its twin (var P, Q int)
		}
		parent := -1
		if len(stack) > 0 {
			parent = stack[len(stack)-1]
		}
		s := Symbol{
			Kind:      d.kind,
			Name:      d.name,
			Parent:    parent,
			StartLine: int(d.node.StartPoint().Row) + 1,
			EndLine:   int(d.node.EndPoint().Row) + 1,
			Signature: signature(d.node, l.gl, src),
			Doc:       firstSentence(d.doc),
			BodyHash:  hashOf(src[d.node.StartByte():d.node.EndByte()]),
			Exported:  l.exported(d.name),
			Result:    types.results[defKey{d.node.StartByte(), d.node.EndByte(), d.name}],
		}
		if s.Doc == "" {
			s.Doc = firstSentence(commentBefore(d.node, l.gl, src))
		}
		switch {
		case d.recv != "":
			s.Qname = d.recv + "." + d.name
		case parent >= 0:
			s.Qname = res.Symbols[parent].Qname + "." + d.name
			if s.Kind == "function" && isTypeKind(res.Symbols[parent].Kind) {
				s.Kind = "method"
			}
		default:
			s.Qname = d.name
		}
		res.Symbols = append(res.Symbols, s)
		ends = append(ends, d.node.EndByte())
		stack = append(stack, len(res.Symbols)-1)
	}

	// Each use belongs to the innermost definition around it: one sweep
	// over uses and definitions, both in source order.
	sort.SliceStable(refs, func(i, j int) bool { return refs[i].node.StartByte() < refs[j].node.StartByte() })
	stack, next := stack[:0], 0
	for _, r := range refs {
		at := r.node.StartByte()
		for next < len(ordered) && ordered[next].node.StartByte() <= at {
			for len(stack) > 0 && ends[stack[len(stack)-1]] <= ordered[next].node.StartByte() {
				stack = stack[:len(stack)-1]
			}
			stack = append(stack, next)
			next++
		}
		for len(stack) > 0 && ends[stack[len(stack)-1]] <= at {
			stack = stack[:len(stack)-1]
		}
		r.ref.From = -1
		if len(stack) > 0 {
			r.ref.From = stack[len(stack)-1]
		}
		res.Refs = append(res.Refs, r.ref)
	}
	return res, nil
}

// isTypeKind reports whether a definition of this kind holds methods.
func isTypeKind(kind string) bool {
	switch kind {
	case "class", "struct", "interface", "trait", "enum", "impl":
		return true
	}
	return false
}

// signature is a definition's text up to its body, on one line: the parts
// before the body, without comments written between them.
func signature(n *gts.Node, gl *gts.Language, src []byte) string {
	end := n.EndByte()
	if body := n.ChildByFieldName("body", gl); body != nil && body.StartByte() > n.StartByte() {
		end = n.StartByte()
		for i := 0; i < n.ChildCount(); i++ {
			c := n.Child(i)
			if c.StartByte() >= body.StartByte() {
				break
			}
			if !strings.Contains(c.Type(gl), "comment") {
				end = c.EndByte()
			}
		}
	} else if v := valueOf(n, gl); v != nil && jsFunctions[v.Type(gl)] && v.ChildByFieldName("body", gl) != nil {
		end = v.ChildByFieldName("body", gl).StartByte() // a name holding a function: up to the function's body
	} else if nl := strings.IndexByte(string(src[n.StartByte():end]), '\n'); nl >= 0 {
		end = n.StartByte() + uint32(nl)
	}
	sig := strings.Join(strings.Fields(string(src[n.StartByte():end])), " ")
	sig = strings.TrimRight(sig, " {:")
	return cut(sig, MaxSignature)
}

// jsFunctions are JavaScript's function (and class) values: a name holding
// one has its signature cut where the body starts.
var jsFunctions = map[string]bool{"arrow_function": true, "function_expression": true, "generator_function": true, "class": true}

// valueOf is what a declaration or assignment gives its name (through a
// chain: module.exports = exports = function f).
func valueOf(n *gts.Node, gl *gts.Language) *gts.Node {
	v := n.ChildByFieldName("value", gl)
	if v == nil {
		v = n.ChildByFieldName("right", gl)
	}
	for v != nil && v.Type(gl) == "assignment_expression" {
		v = v.ChildByFieldName("right", gl)
	}
	return v
}

// commentBefore is the comment written right above a definition (or above
// the declaration it is the only part of, like Go's type X struct).
func commentBefore(n *gts.Node, gl *gts.Language, src []byte) string {
	for at := n; at != nil; at = at.Parent() {
		var lines []string
		row := at.StartPoint().Row
		for c := at.PrevSibling(); c != nil && strings.Contains(c.Type(gl), "comment") && c.EndPoint().Row+1 >= row; c = c.PrevSibling() {
			lines = append([]string{c.Text(src)}, lines...)
			row = c.StartPoint().Row
		}
		if len(lines) > 0 {
			return strings.Join(lines, "\n")
		}
		if p := at.Parent(); p == nil || p.StartPoint().Row != at.StartPoint().Row {
			return ""
		}
	}
	return ""
}

// commentMarks are stripped from the start of comment lines, longest first.
var commentMarks = []string{"///", "//!", "//", "/**", "/*", "*/", "#", "*"}

// docQuotes are a docstring's quotes, longest first.
var docQuotes = []string{`"""`, `'''`, `"`, `'`}

// firstSentence cleans a comment or docstring down to its first sentence.
func firstSentence(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	for _, q := range docQuotes {
		if len(text) >= 2*len(q) && strings.HasPrefix(text, q) && strings.HasSuffix(text, q) {
			text = text[len(q) : len(text)-len(q)]
			break
		}
	}
	var words []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		for _, mark := range commentMarks {
			line = strings.TrimPrefix(line, mark)
		}
		line = strings.TrimSpace(strings.TrimSuffix(line, "*/"))
		if line == "" {
			if len(words) > 0 {
				break // a blank line ends the first paragraph
			}
			continue
		}
		words = append(words, strings.Fields(line)...)
	}
	s := strings.Join(words, " ")
	if i := strings.Index(s, ". "); i >= 0 {
		s = s[:i+1]
	}
	return cut(s, MaxDoc)
}

// cut shortens s to at most n characters.
func cut(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

func hashOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}
