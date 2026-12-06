package extract

import "testing"

func TestJavaScript(t *testing.T) {
	src := `import def, { a, b as c } from './m';
import * as ns from '../lib/x';
import './side';
const r = require('./r');
const { q, w: e } = require('./q');
export default function App() {}
export const K = 1, f = () => 2;
let g = function () {};
/** Foo does things. More here. */
export class Foo extends Base {
  #p = 1;
  h = () => this.#run();
  static make() { return new Foo(); }
  async run(x) { this.run(); ns.f(); a?.b(); new ns.Bar(); parseInt(x); }
}
class G extends ns.Base {}
function* gen() { const inner = () => {}; inner(); }
const el = <Foo.Item><Panel /><div /><motion.div /></Foo.Item>;
`
	r, err := File("a.jsx", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if r.HasError {
		t.Error("clean source reported a syntax error")
	}
	check(t, "symbols", symbols(r), `
function App 6-6 parent=- exported=true | function App() |
const K 7-7 parent=- exported=true | K = 1 |
function f 7-7 parent=- exported=true | f = () => |
function g 8-8 parent=- exported=true | g = function () |
class Foo 10-15 parent=- exported=true | class Foo extends Base | Foo does things.
method Foo.h 12-12 parent=Foo exported=true | h = () => |
method Foo.make 13-13 parent=Foo exported=true | static make() |
method Foo.run 14-14 parent=Foo exported=true | async run(x) |
class G 16-16 parent=- exported=true | class G extends ns.Base |
function gen 17-17 parent=- exported=true | function* gen() |
function gen.inner 17-17 parent=gen exported=true | inner = () => |
const el 18-18 parent=- exported=true | el = <Foo.Item><Panel /><div /><motion.div /></Foo.Item> |
`)
	check(t, "refs", refs(r), `
import ./m|default|def 1 from=-
import ./m|a| 1 from=-
import ./m|b|c 1 from=-
import |../lib/x|ns 2 from=-
import |./r|r 4 from=-
import ./q|q| 5 from=-
import ./q|w|e 5 from=-
export |App| 6 from=-
inherit |Base| 10 from=Foo
call this|#run| 12 from=Foo.h type=#Foo
call |Foo| 13 from=Foo.make
call this|run| 14 from=Foo.run type=#Foo
call ns|f| 14 from=Foo.run
call a|b| 14 from=Foo.run type=a
call ns|Bar| 14 from=Foo.run
inherit ns|Base| 16 from=G
call |inner| 17 from=gen
call Foo|Item| 18 from=el
call |Panel| 18 from=el
`)
}

func TestTypeScript(t *testing.T) {
	src := `import type { T } from './t';
import fs = require('fs');
export { Button, Card as C } from './ui/button';
export * from './util';
export interface I { m(): void; }
export type A = string | number;
export enum E { X }
export abstract class C<T> extends D<T> implements I, ns.J {
  abstract z(): void;
  handle = (e: Event) => this.z();
  public m(): void { this.z(); }
}
declare function over(a: string): void;
function over(a: any) {}
`
	r, err := File("b.ts", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	check(t, "symbols", symbols(r), `
interface I 5-5 parent=- exported=true | interface I |
type A 6-6 parent=- exported=true | type A = string | number; |
enum E 7-7 parent=- exported=true | enum E |
class C 8-12 parent=- exported=true | abstract class C<T> extends D<T> implements I, ns.J |
method C.handle 10-10 parent=C exported=true | handle = (e: Event) => |
method C.m 11-11 parent=C exported=true | public m(): void |
function over 14-14 parent=- exported=true | function over(a: any) |
`)
	check(t, "refs", refs(r), `
import ./t|T| 1 from=-
import |fs|fs 2 from=-
import ./ui/button|Button| 3 from=-
import ./ui/button|Card|C 3 from=-
import ./util|*| 4 from=-
inherit |D| 8 from=C
inherit |I| 8 from=C
inherit ns|J| 8 from=C
call this|z| 10 from=C.handle type=#C
call this|z| 11 from=C.m type=#C
`)
	// .tsx reads JSX too
	r, err = File("c.tsx", []byte("export const App = () => <Layout><Button /></Layout>;\n"))
	if err != nil || r.HasError {
		t.Fatal(err, r)
	}
	check(t, "tsx refs", refs(r), `
call |Layout| 1 from=App
call |Button| 1 from=App
`)
}

// CommonJS: exports.f = function defines the module's f; obj.f = function
// and Foo.prototype.f = function a method of obj or Foo.
func TestCommonJS(t *testing.T) {
	src := `var utils = require('./utils');
var setCharset = require('./utils').setCharset, fmt = require('./f').format;
/** Send a response. */
res.send = function send(body) { this.json(body); utils.etag(body); };
Router.prototype.handle = function (req) {};
exports.etag = function etag(x) {};
module.exports.parse = (s) => s;
module.exports = createApplication;
`
	r, err := File("d.js", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	check(t, "symbols", symbols(r), `
method res.send 4-4 parent=- exported=true | res.send = function send(body) | Send a response.
method Router.handle 5-5 parent=- exported=true | Router.prototype.handle = function (req) |
function etag 6-6 parent=- exported=true | exports.etag = function etag(x) |
function parse 7-7 parent=- exported=true | module.exports.parse = (s) => |
`)
	check(t, "refs", refs(r), `
import |./utils|utils 1 from=-
import ./utils|setCharset| 2 from=-
import ./f|format|fmt 2 from=-
call this|json| 4 from=res.send
call utils|etag| 4 from=res.send
export |createApplication| 8 from=-
`)
}

// CommonJS's default: what module.exports is set to (through a chain, or
// a named function or class written there), or another module's, passed on.
func TestCommonJSDefault(t *testing.T) {
	for _, c := range []struct{ src, symbols, refs string }{
		{"exports = module.exports = app;\n", "", "export |app| 1 from=-"},
		{"module.exports = exports = app;\n", "", "export |app| 1 from=-"},
		{"module.exports = function compile(a) {\n  return a;\n};\n",
			"function compile 1-3 parent=- exported=true | module.exports = function compile(a) |",
			"export |compile| 1 from=compile"},
		{"module.exports = class Store {\n  get() {}\n};\n",
			"class Store 1-3 parent=- exported=true | module.exports = class Store |\nmethod Store.get 2-2 parent=Store exported=true | get() |",
			"export |Store| 1 from=Store"},
		{"module.exports = exports = function make() {};\n",
			"function make 1-1 parent=- exported=true | module.exports = exports = function make() |",
			"export |make| 1 from=make"},
		{"exports = module.exports = class Box {};\n",
			"class Box 1-1 parent=- exported=true | module.exports = class Box |",
			"export |Box| 1 from=Box"},
		{"module.exports = require('./lib/express');\n", "", "import ./lib/express|default| 1 from=-"},
		{"module.exports = function () {};\nmodule.exports = { a: 1 };\n", "", ""},
	} {
		r, err := File("m.js", []byte(c.src))
		if err != nil || r.HasError {
			t.Fatal(c.src, err)
		}
		check(t, c.src+" symbols", symbols(r), c.symbols)
		check(t, c.src+" refs", refs(r), c.refs)
	}
}

func TestCommonJSHandlerIsNoMethod(t *testing.T) {
	r, err := File("e.js", []byte("function setup(button) {\n  button.onclick = () => go();\n  Foo.prototype.bar = function () {};\n}\n"))
	if err != nil {
		t.Fatal(err)
	}
	check(t, "symbols", symbols(r), `
function setup 1-4 parent=- exported=true | function setup(button) |
method Foo.bar 3-3 parent=setup exported=true | Foo.prototype.bar = function () |
`)
}

// The default export, in each way it is written.
func TestDefaultExport(t *testing.T) {
	for src, want := range map[string]string{
		"export default class Box {}\n":               "export |Box| 1 from=-",
		"function f() {}\nexport default f;\n":        "export |f| 2 from=-",
		"function f() {}\nexport { f as default };\n": "export |f| 2 from=-",
		"export { f as default } from './f';\n":       "import ./f|f|default 1 from=-",
		"export default abstract class Base {}\n":     "export |Base| 1 from=-",
	} {
		r, err := File("m.ts", []byte(src))
		if err != nil {
			t.Fatal(err)
		}
		check(t, src, refs(r), want)
	}
	// JavaScript's grammar keeps "default" as a keyword in these.
	for src, want := range map[string]string{
		"function f() {}\nexport { f as default };\n":    "export |f| 2 from=-",
		"function f() {}\nexport { g, f as default };\n": "export |f| 2 from=-",
		"export { default } from './f';\n":               "import ./f|default| 1 from=-",
		"export { default as y } from './f';\n":          "import ./f|default|y 1 from=-",
		"import { default as z } from './f';\n":          "import ./f|default|z 1 from=-",
	} {
		r, err := File("m.js", []byte(src))
		if err != nil {
			t.Fatal(err)
		}
		check(t, "m.js "+src, refs(r), want)
	}
}

// Only a JavaScript function value cuts a name's signature short.
func TestPythonLambdaSignature(t *testing.T) {
	r, err := File("h.py", []byte("handler = lambda req: req.json()\n"))
	if err != nil {
		t.Fatal(err)
	}
	check(t, "symbols", symbols(r), "var handler 1-1 parent=- exported=true | handler = lambda req: req.json() |")
}

// A module (export, CommonJS's exports) is marked once; a page script
// (no export) isn't.
func TestModule(t *testing.T) {
	for src, want := range map[string]int{
		"export function a() {}\nexport function b() {}\n": 1,
		"export default 1;\n":                              1,
		"exports.f = function () {};\n":                    1,
		"module.exports = f;\nfunction f() {}\n":           1,
		"function f() {}\nf();\nimport('./x.js');\n":       0,
		"const exportsCount = 1;\n":                        0,
		"import './setup.js';\nfunction f() {}\n":          1,
	} {
		r, err := File("m.js", []byte(src))
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, x := range r.Refs {
			if x.Kind == "module" {
				n++
			}
		}
		if n != want {
			t.Errorf("%q: %d module refs, want %d", src, n, want)
		}
	}
}

// A definition exported under another name: the export ref has the name it
// goes by as Alias; one exported under its own name records nothing; the
// default export has none.
func TestRenamedExports(t *testing.T) {
	for src, want := range map[string]string{
		"function _enum() {}\nexport { _enum as enum, _enum as default };\n": "export |_enum|enum 2 from=-\nexport |_enum| 2 from=-",
		"function c() {}\nexports.b = c;\nexports.c = c;\n":                  "export |c|b 2 from=-",
		"function c() {}\nmodule.exports.b = c;\n":                           "export |c|b 2 from=-",
		"function c() {}\nfunction a() {}\nmodule.exports = { b: c, a };\n":  "export |c|b 3 from=-",
		"function c() {}\nexports.default = c;\n":                            "export |c|default 2 from=-",
		"function f() { exports.b = c; }\n":                                  "",
	} {
		r, err := File("m.js", []byte(src))
		if err != nil {
			t.Fatal(err)
		}
		check(t, src, refs(r), want)
	}
}
