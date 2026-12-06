package codemap_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arminmacx/leftoff/internal/codemap"
	"github.com/arminmacx/leftoff/internal/codemap/index"
	"github.com/arminmacx/leftoff/internal/settings"
	"github.com/arminmacx/leftoff/internal/store"
)

// JavaScript and TypeScript: imports decide which definition a call
// reaches, through index files that pass names on; a name the build
// settings map ("@/...") is a maybe; a package's name alike is not the
// project's; another language's name alike is never a caller.
func TestJSCallers(t *testing.T) {
	db, key := mapOf(t, map[string]string{
		"web/lib/math.ts": "export function add(a: number, b: number) { return a + b }\n" +
			"export class Calc {\n  static make() { return new Calc() }\n  run() { return this.step() }\n  step() { return 1 }\n}\n",
		"web/lib/index.ts": "export { add } from './math';\nexport * from './more';\n",
		"web/lib/more.ts":  "export function twice(x: number) { return x * 2 }\n",
		"web/app.tsx": "import { add, twice } from './lib';\nimport * as m from './lib/math.js';\nimport Button from './Button';\n" +
			"import { add as plus } from '@/lib/math';\n" +
			"export function App() {\n  add(1, 2); twice(3); m.add(1, 1); m.Calc.make(); plus(2, 2);\n  return <Button />\n}\n",
		"web/Button.jsx":          "export default function Button() { return null }\n",
		"web/other.js":            "import { add } from 'mathlib';\nadd(1, 2);\n",
		"web/script.js":           "twice(1);\n",
		"web/app.test.ts":         "import { add } from './lib/math';\nadd(0, 0);\n",
		"svc/add.go":              "package svc\n\nfunc add() {}\n\nfunc x() { add() }\n",
		"web/kind.ts":             "export interface Kind { a: number }\nexport function Kind(a: number): Kind { return { a } }\n",
		"web/use-kind.ts":         "import { Kind } from './kind';\nKind(1);\n",
		"web/nested.js":           "function a() { function rows() {} rows(); }\nfunction b() { rows(); }\n",
		"web/nested2.js":          "rows();\n",
		"web/alias.ts":            "import { add as plus } from './lib/math';\nexport function useAlias() { plus(1, 2) }\n",
		"cjs/tag.js":              "const { etag: tag } = require('./utils');\nfunction h() { tag(1) }\n",
		"web/store.ts":            "export class Store { get(k: string) {} }\n",
		"web/api.ts":              "import axios from 'axios';\nexport function load() { axios.get('/x') }\n",
		"web/http.ts":             "export function request() {}\n",
		"web/net.ts":              "import * as http from 'http';\nexport function fetchIt() { http.request() }\n",
		"web/page.jsx":            "import MyButton from './Button';\nexport function Page() { return <MyButton /> }\n",
		"web/cyc/index.ts":        "export * from './a';\nexport * from './b';\n",
		"web/cyc/a.ts":            "export * from '.';\n",
		"web/cyc/b.ts":            "export * from './index';\nexport function deep() {}\n",
		"packages/kit/src/run.ts": "export function runKit() {}\n",
		"web/kit-use.ts":          "import { runKit } from 'kit';\nrunKit();\n",
		"web/ui/Card.tsx":         "export default function Card() { return null }\n",
		"web/deck.tsx":            "import Card from '@/ui/Card';\nexport function Deck() { return <Card /> }\n",
		"web/loop/a.ts":           "export * from './b';\nexport * from './c';\n",
		"web/loop/b.ts":           "export * from './a';\n",
		"web/loop/c.ts":           "export function deep2() {}\n",
		"web/u1.ts":               "import { deep2 } from './loop/a';\ndeep2();\n",
		"web/u2.ts":               "import { deep2 } from './loop/b';\ndeep2();\n",
		"web/mixed.ts":            "export function both() {}\nexport default both;\nexport { both as default };\n",
		"web/um.ts":               "import B from './mixed';\nB();\n",
		"web/ns/utils.ts":         "export function fmt() {}\n",
		"web/ns/index.ts":         "export * as utils from './utils';\n",
		"web/ns-use.ts":           "import { utils } from './ns';\nutils.fmt();\n",
		"web/none.ts":             "export function none() {}\n",
		"web/usecyc.ts":           "import { deep, none } from './cyc';\ndeep(); none();\n",
		"cjs/utils.js":            "exports.etag = function etag(x) {};\n",
		"cjs/res.js":              "var utils = require('./utils');\nres.send = function send(b) { this.json(b); utils.etag(b); };\nres.json = function json(b) {};\n",
	})
	check := func(what, got, want string) {
		t.Helper()
		if got != want {
			t.Errorf("%s:\ngot:\n%s\nwant:\n%s", what, got, want)
		}
	}
	add := one(t, db, key, "add", "web/lib/math.ts")
	check("callers of add", callers(t, db, key, add), `web/alias.ts:2 in useAlias (worked out)
web/app.test.ts:2 in  (worked out)
web/app.tsx:6 in App (worked out)
web/app.tsx:6 in App (worked out)
web/app.tsx:6 in App (unclear)`)
	check("callers of twice (a module's: no page script's)", callers(t, db, key, one(t, db, key, "twice", "web/lib/more.ts")), `web/app.tsx:6 in App (worked out)`)
	check("callers of Calc.step", callers(t, db, key, one(t, db, key, "Calc.step", "web/lib/math.ts")), `web/lib/math.ts:4 in Calc.run (worked out)`)
	check("callers of Button", callers(t, db, key, one(t, db, key, "Button", "web/Button.jsx")), `web/app.tsx:7 in App (worked out)
web/page.jsx:2 in Page (worked out)`)
	check("Go's add", callers(t, db, key, one(t, db, key, "add", "svc/add.go")), `svc/add.go:5 in x (written)`)
	kinds, err := db.Find(context.Background(), key, "Kind", "web/kind.ts", 10)
	if err != nil || len(kinds) != 2 {
		t.Fatalf("Kind: %v %v", kinds, err)
	}
	for _, k := range kinds { // a call reaches the function, not the interface of that name
		want := map[string]string{"interface": "", "function": "web/use-kind.ts:2 in  (worked out)"}[k.Kind]
		check("Kind "+k.Kind, callers(t, db, key, k), want)
	}
	check("a function inside another", callers(t, db, key, one(t, db, key, "a.rows", "web/nested.js")), `web/nested.js:1 in a (written)`)
	check("CommonJS etag", callers(t, db, key, one(t, db, key, "etag", "cjs/utils.js")), `cjs/res.js:2 in res.send (worked out)
cjs/tag.js:2 in h (worked out)`)
	check("CommonJS this.json", callers(t, db, key, one(t, db, key, "res.json", "cjs/res.js")), `cjs/res.js:2 in res.send (worked out)`)
	check("calls through an alias", calls(t, db, key, one(t, db, key, "useAlias", "web/alias.ts")), `add web/lib/math.ts (worked out)`)
	check("calls through a renamed require", calls(t, db, key, one(t, db, key, "h", "cjs/tag.js")), `etag cjs/utils.js (worked out)`)
	check("calls through a renamed default import", calls(t, db, key, one(t, db, key, "Page", "web/page.jsx")), `Button web/Button.jsx (worked out)`)
	check("a package's value", callers(t, db, key, one(t, db, key, "Store.get", "web/store.ts")), ``)
	check("a package named like a file", callers(t, db, key, one(t, db, key, "request", "web/http.ts")), ``)
	check("a workspace package", callers(t, db, key, one(t, db, key, "runKit", "packages/kit/src/run.ts")), `web/kit-use.ts:2 in  (unclear)`)
	check("default import through a mapped path: calls", calls(t, db, key, one(t, db, key, "Deck", "web/deck.tsx")), `Card web/ui/Card.tsx (unclear)`)
	check("default import through a mapped path: callers", callers(t, db, key, one(t, db, key, "Card", "web/ui/Card.tsx")), `web/deck.tsx:2 in Deck (unclear)`)
	for range 5 { // the answer mustn't depend on the order the index files are met in
		check("index files exporting each other", callers(t, db, key, one(t, db, key, "deep2", "web/loop/c.ts")), `web/u1.ts:2 in  (worked out)
web/u2.ts:2 in  (worked out)`)
	}
	check("a default export named twice", callers(t, db, key, one(t, db, key, "both", "web/mixed.ts")), `web/um.ts:2 in  (worked out)`)
	check("a module passed on whole", callers(t, db, key, one(t, db, key, "fmt", "web/ns/utils.ts")), `web/ns-use.ts:2 in  (worked out)`)
	check("index files in a loop", callers(t, db, key, one(t, db, key, "deep", "web/cyc/b.ts")), `web/usecyc.ts:2 in  (worked out)`)
	check("not passed on by the index files", callers(t, db, key, one(t, db, key, "none", "web/none.ts")), ``)
	check("App calls", calls(t, db, key, one(t, db, key, "App", "web/app.tsx")), `add web/lib/math.ts (worked out)
twice web/lib/more.ts (worked out)
Calc.make web/lib/math.ts (worked out)
Button web/Button.jsx (worked out)`)
}

// A project imports itself by its package's name ('lib', 'lib/hooks'), and
// a monorepo its packages by theirs: followed through package.json's
// exports or main to the source the code map has (a build folder's file to
// src), else a maybe in that package.
func TestJSOwnPackages(t *testing.T) {
	db, key := mapOf(t, map[string]string{
		"package.json": `{"name": "lib", "exports": {
			".": {"types": "./src/index.d.ts", "import": "./dist/lib.mjs"},
			"./hooks": {"my-source": "./hooks/src/index.js", "import": "./hooks/dist/hooks.mjs"},
			"./util/*": {"import": "./dist/util/*.js"},
			"./evil": "../../outside.js"}}`,
		"src/index.js":               "export { make } from './make';\n",
		"src/make.js":                "export function make() {}\n",
		"hooks/src/index.js":         "export function useIt() {}\n",
		"src/util/fmt.js":            "export function fmt() {}\n",
		"test/a.test.js":             "import { make } from 'lib';\nimport { useIt } from 'lib/hooks';\nimport { fmt } from 'lib/util/fmt';\nmake(); useIt(); fmt();\n",
		"test/b.test.js":             "import { make } from '../';\nmake();\n",
		"packages/ui/package.json":   `{"name": "@acme/ui", "main": "./dist/index.js"}`,
		"packages/ui/src/index.ts":   "export function Button() {}\n",
		"packages/gone/package.json": `{"name": "@acme/gone", "main": "./dist/index.js"}`,
		"packages/gone/lib/x.ts":     "export function gx() {}\n",
		"app/x.ts":                   "import { Button } from '@acme/ui';\nimport { gx } from '@acme/gone';\nexport function page() { Button(); gx() }\n",
	})
	check := func(what, got, want string) {
		t.Helper()
		if got != want {
			t.Errorf("%s:\ngot:\n%s\nwant:\n%s", what, got, want)
		}
	}
	check("by the package's name, and its folder", callers(t, db, key, one(t, db, key, "make", "src/make.js")), `test/a.test.js:4 in  (worked out)
test/b.test.js:2 in  (worked out)`)
	check("a subpath", callers(t, db, key, one(t, db, key, "useIt", "hooks/src/index.js")), `test/a.test.js:4 in  (worked out)`)
	check("a subpath pattern, built from src", callers(t, db, key, one(t, db, key, "fmt", "src/util/fmt.js")), `test/a.test.js:4 in  (worked out)`)
	check("a workspace package", calls(t, db, key, one(t, db, key, "page", "app/x.ts")), `Button packages/ui/src/index.ts (worked out)
gx packages/gone/lib/x.ts (unclear)`)
}

// A test fixture's package.json borrowing a dependency's name isn't one of
// the project's packages.
func TestJSFixturePackage(t *testing.T) {
	db, key := mapOf(t, map[string]string{
		"fixtures/react/package.json": `{"name": "react", "main": "index.js"}`,
		"fixtures/react/index.js":     "export function createElement() {}\n",
		"app.js":                      "import { createElement } from 'react';\ncreateElement();\n",
	})
	if got := callers(t, db, key, one(t, db, key, "createElement", "fixtures/react/index.js")); got != "" {
		t.Fatalf("the fixture's callers: %s", got)
	}
}

// Most called by kind: calls through default imports under another name
// count only for definitions of the kinds asked for.
func TestTopCalledDefaultsByKind(t *testing.T) {
	files := map[string]string{"k.js": "export class K {}\nnew K();\n"}
	for _, f := range []string{"f1", "f2", "f3"} {
		files[f+".js"] = "export default function " + f + "() {}\n"
		files["use-"+f+".js"] = "import X from './" + f + "';\nX(); X();\n"
	}
	db, key := mapOf(t, files)
	top, err := db.TopCalled(context.Background(), key, []string{"class"}, 1)
	if err != nil || len(top) != 1 || top[0].Qname != "K" {
		t.Fatalf("most called classes: %+v %v", top, err)
	}
}

// A package.json's exports outside its package are not followed.
func TestParsePackage(t *testing.T) {
	p, ok := codemap.ParsePackage("pkg", []byte(`{"name": "p", "exports": {".": "./a.js", "./x": "../b.js", "./y": "/etc/c.js"}, "main": "z.js"}`))
	if !ok || len(p.Entries) != 1 || len(p.Entries["."]) != 1 || p.Entries["."][0] != "pkg/a.js" {
		t.Fatalf("%v %+v", ok, p)
	}
	if _, ok := codemap.ParsePackage(".", []byte(`{"private": true}`)); ok {
		t.Fatal("a package.json without a name is no package")
	}
	if p, ok := codemap.ParsePackage(".", []byte("\xEF\xBB\xBF{\"name\": \"bom\"}")); !ok || p.Name != "bom" {
		t.Fatal("a package.json saved with a byte order mark is read")
	}
}

// CommonJS: what module.exports is set to is the module's default, called
// through the name a require keeps the module in, also when an index file
// passes it on (module.exports = require('./lib/express')).
func TestCommonJSDefaultCallers(t *testing.T) {
	db, key := mapOf(t, map[string]string{
		"lib/express.js": "function createApplication() {}\nexports = module.exports = createApplication;\n",
		"index.js":       "module.exports = require('./lib/express');\n",
		"test/app.js":    "var express = require('../');\nfunction setup() { express() }\n",
		"examples/x.js":  "const app = require('../lib/express');\napp();\n",
		"other.js":       "function helper() {}\nmodule.exports = { helper };\n",
		"use.js":         "const h = require('./other');\nh();\n",
		"web/d.js":       "export default function dflt() {}\n",
		"web/star.js":    "export * from './d';\n",
		"web/use.js":     "import X from './star';\nX();\n",
	})
	check := func(what, got, want string) {
		t.Helper()
		if got != want {
			t.Errorf("%s:\ngot:\n%s\nwant:\n%s", what, got, want)
		}
	}
	check("callers", callers(t, db, key, one(t, db, key, "createApplication", "lib/express.js")), `examples/x.js:2 in  (worked out)
test/app.js:2 in setup (worked out)`)
	check("calls", calls(t, db, key, one(t, db, key, "setup", "test/app.js")), `createApplication lib/express.js (worked out)`)
	check("an object of exports isn't one of them", callers(t, db, key, one(t, db, key, "helper", "other.js")), ``)
	check("export * passes no default on", callers(t, db, key, one(t, db, key, "dflt", "web/d.js")), ``)
	top, err := db.TopCalled(context.Background(), key, nil, 5)
	if err != nil || len(top) == 0 || top[0].Qname != "createApplication" || top[0].Sure != 1 {
		t.Fatalf("most called (calls under the name a require keeps the module in): %+v %v", top, err)
	}
}

// CommonJS: a module.exports the code map doesn't read as one name (a long
// chain, Object.assign) leaves a call through the require's name a maybe.
func TestCommonJSUnreadExports(t *testing.T) {
	db, key := mapOf(t, map[string]string{
		"debug.js": "function createDebug() {}\nmodule.exports = exports = createDebug.debug = createDebug;\n",
		"use.js":   "const createDebug = require('./debug');\ncreateDebug();\n",
		"make.js":  "function make() {}\nmodule.exports = Object.assign(make, {});\n",
		"use2.js":  "const make = require('./make');\nmake();\n",
		"sure.js":  "function sure() {}\nmodule.exports = sure;\n",
		"use3.js":  "const s = require('./sure');\ns();\n",
		"other.js": "function other() {}\nfunction main() {}\nmodule.exports = main;\n",
		"use4.js":  "const o = require('./other');\no();\n",
	})
	same(t, "a long chain", callers(t, db, key, one(t, db, key, "createDebug", "debug.js")), `use.js:2 in  (unclear)`)
	same(t, "Object.assign", callers(t, db, key, one(t, db, key, "make", "make.js")), `use2.js:2 in  (unclear)`)
	same(t, "one name", callers(t, db, key, one(t, db, key, "sure", "sure.js")), `use3.js:2 in  (worked out)`)
	same(t, "not the one", callers(t, db, key, one(t, db, key, "other", "other.js")), ``)
}

// A name passed on under another name isn't the definition in that file
// named like the new name.
func TestJSRenamedPassOn(t *testing.T) {
	db, key := mapOf(t, map[string]string{
		"index.js": "export { make as a } from './make';\n",
		"make.js":  "export function make() {}\nexport function a() {}\n",
		"use.js":   "import { a } from './index';\nfunction go() { a() }\n",
	})
	same(t, "callers", callers(t, db, key, one(t, db, key, "a", "make.js")), ``)
	same(t, "calls", calls(t, db, key, one(t, db, key, "go", "use.js")), `outside: a`)
}

// A default export not read as one name (export default memo(Canvas)),
// passed on by an index file under the name it's imported as, reaches the
// definition of that name.
func TestJSUnreadDefaultPassedOn(t *testing.T) {
	db, key := mapOf(t, map[string]string{
		"canvases/Canvas.tsx": "function Canvas() {}\nfunction helper() {}\nexport default memo(Canvas);\n",
		"canvases/index.ts":   "import Canvas from './Canvas';\nexport { Canvas };\n",
		"app.tsx":             "import { Canvas, helper } from './canvases';\nCanvas(); helper();\n",
	})
	same(t, "the one imported", callers(t, db, key, one(t, db, key, "Canvas", "canvases/Canvas.tsx")), `app.tsx:2 in  (worked out)`)
	same(t, "not another", callers(t, db, key, one(t, db, key, "helper", "canvases/Canvas.tsx")), ``)
}

// The root package's file not in the code map: a maybe for its own
// definitions, not for those of a package in a folder inside it. Exports
// into a build folder further down are found in src; a subpath not in the
// code map at its listed file is looked for in its folder.
func TestJSPackageFolders(t *testing.T) {
	db, key := mapOf(t, map[string]string{
		"package.json": `{"name": "lib", "main": "./dist/index.js", "exports": {
			"./extra": {"import": "./extra/dist/extra.mjs"},
			"./plain": "./gone/plain.js",
			"./dbg": {"types": "./dbg/src/index.d.ts", "default": "./dbg/dist/dbg.mjs"}}}`,
		"dbg/src/index.js":            "export { cap } from './cap';\n",
		"dbg/src/cap.js":              "export function cap() {}\n",
		"dbg/src/dbg.js":              "export function other() {}\n",
		"dbg.ts":                      "import { cap } from 'lib/dbg';\ncap();\n",
		"src/make.ts":                 "export function make() {}\n",
		"packages/other/package.json": `{"name": "other"}`,
		"packages/other/make.ts":      "export function make() {}\n",
		"extra/src/index.js":          "export function more() {}\n",
		"plain/index.js":              "export function pl() {}\n",
		"app.ts":                      "import { make } from 'lib';\nimport { more } from 'lib/extra';\nimport { pl } from 'lib/plain';\nmake(); more(); pl();\n",
	})
	same(t, "the root package's", callers(t, db, key, one(t, db, key, "make", "src/make.ts")), `app.ts:4 in  (unclear)`)
	same(t, "a package inside it", callers(t, db, key, one(t, db, key, "make", "packages/other/make.ts")), ``)
	same(t, "a build folder further down", callers(t, db, key, one(t, db, key, "more", "extra/src/index.js")), `app.ts:4 in  (worked out)`)
	same(t, "the subpath's folder", callers(t, db, key, one(t, db, key, "pl", "plain/index.js")), `app.ts:4 in  (worked out)`)
	same(t, "a listed file before a build folder's", callers(t, db, key, one(t, db, key, "cap", "dbg/src/cap.js")), `dbg.ts:2 in  (worked out)`)
}

// A package.json in a private folder isn't recorded: imports of its name
// are decided as any package's.
func TestJSPrivatePackage(t *testing.T) {
	data, root := t.TempDir(), t.TempDir()
	for name, body := range map[string]string{
		"shared/ui/package.json":  `{"name": "ui"}`,
		"shared/ui/tsconfig.json": `{"compilerOptions": {"paths": {"@/*": ["./src/*"]}}}`,
		"shared/ui/index.js":      "export function button() {}\n",
		"src/ui/button.ts":        "export function button() {}\n",
		"app.ts":                  "import { button } from 'ui';\nbutton();\n",
	} {
		p := filepath.Join(root, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := settings.Save(data, settings.Settings{Ignored: []string{filepath.Join(root, "shared", "ui")}}); err != nil {
		t.Fatal(err)
	}
	if _, err := index.Run(context.Background(), index.Options{DataDir: data, Root: root}); err != nil {
		t.Fatal(err)
	}
	db, err := codemap.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	key := store.NormalizeProject(root)
	same(t, "a folder of the package's name", callers(t, db, key, one(t, db, key, "button", "src/ui/button.ts")), `app.ts:2 in  (unclear)`)
	raw, err := sql.Open("sqlite", filepath.Join(data, codemap.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var pkgs string
	if err := raw.QueryRow(`SELECT js_packages FROM projects WHERE key = ?`, key).Scan(&pkgs); err != nil || strings.Contains(pkgs, "shared") {
		t.Fatalf("a private folder in the code map: %q %v", pkgs, err)
	}
}

// Most called: a name counted through default imports under another name
// counts its calls by its own name too.
func TestTopCalledDefaultsAndOwn(t *testing.T) {
	files := map[string]string{
		"Button.js": "export default function Button() {}\nButton(); Button();\n",
		"use.js":    "import Btn from './Button';\nBtn(); Btn(); Btn(); Btn(); Btn();\n",
	}
	for _, f := range []string{"fa", "fb", "fc"} {
		files[f+".js"] = "function " + f + "() {}\n" + strings.Repeat(f+"();\n", 6)
	}
	db, key := mapOf(t, files)
	top, err := db.TopCalled(context.Background(), key, nil, 1)
	if err != nil || len(top) != 1 || top[0].Qname != "Button" || top[0].Sure != 7 {
		t.Fatalf("most called: %+v %v", top, err)
	}
}

// Page scripts (no import or export) share their top-level names: a call
// to another script's function is a maybe, from a module too, and from a
// script defining that name as well (the one loaded last is called). A
// module's names are its own; a definition the call sees in a function
// around it, or at the top of its module, hides every other file's; a type
// hides nothing.
func TestJSPageScripts(t *testing.T) {
	db, key := mapOf(t, map[string]string{
		"site/util.js":  "function fmt() {}\nfunction stat() {}\nfunction draw() {}\n",
		"site/page.js":  "fmt();\n",
		"site/mod.js":   "export function run() { fmt(); }\nfunction later() { draw(); }\nfunction draw() {}\n",
		"site/side.js":  "import './setup.js';\nexport function go() {}\n",
		"site/board.js": "function mount() {\n  function stat() {}\n  function card() { stat(); }\n}\nfunction other() { draw(); go(); }\nfunction draw() {}\n",
		"site/kind.ts":  "type fmt = number;\nfmt();\n",
		"site/kindm.ts": "export type fmt = number;\nfmt();\n",
	})
	same(t, "a page script's", callers(t, db, key, one(t, db, key, "fmt", "site/util.js")), `site/kind.ts:2 in  (unclear)
site/kindm.ts:2 in  (unclear)
site/mod.js:1 in run (unclear)
site/page.js:1 in  (unclear)`)
	same(t, "seen in a function around the call", callers(t, db, key, one(t, db, key, "stat", "site/util.js")), ``)
	same(t, "the one it sees", callers(t, db, key, one(t, db, key, "mount.stat", "site/board.js")), `site/board.js:3 in mount.card (written)`)
	same(t, "another script's of the same name; not a module's own", callers(t, db, key, one(t, db, key, "draw", "site/util.js")), `site/board.js:5 in other (unclear)`)
	same(t, "a module with only a side-effect import", callers(t, db, key, one(t, db, key, "go", "site/side.js")), ``)
}

// A definition exported under another name is reached by that name:
// export { _enum as enum } through export *, a named import, CommonJS's
// exports.b = c and module.exports = { b: c } (through the require's name or
// a destructured require). In its own file that name means nothing.
func TestJSRenamedExports(t *testing.T) {
	db, key := mapOf(t, map[string]string{
		"z/schemas.ts": "function _enum() {}\nexport { _enum as enum };\n",
		"z/index.ts":   "export * from './schemas';\n",
		"z/use.ts":     "import * as z from './index';\nfunction go() { z.enum(); }\n",
		"m.ts":         "function c() {}\nexport { c as b };\n",
		"use-m.ts":     "import { b } from './m';\nb();\n",
		"lib.js":       "function c() {}\nfunction b() {}\nmodule.exports = { b: c };\nb();\n",
		"use-lib.js":   "const lib = require('./lib');\nlib.b();\nconst { b } = require('./lib');\nb();\n",
		"lib2.js":      "function c() {}\nexports.b = c;\n",
		"use-lib2.js":  "const lib2 = require('./lib2');\nlib2.b();\n",
		"both.ts":      "function c() {}\nfunction d() {}\nexport { c as b };\nexport default d;\n",
		"use-both.ts":  "import X from './both';\nfunction go() { X(); }\n",
		"twice.ts":     "export function t() {}\nexport { t as u };\n",
		"use-twice.ts": "import { t as u } from './twice';\nu();\n",
		"use-q.ts":     "import { b as q } from './m';\nfunction go() { q(); }\n",
		"lib/al.ts":    "export function f() {}\nexport function x() {}\n",
		"use-al.ts":    "import { x as f } from '@/lib/al';\nf();\n",
		"n.js":         "function c() {}\nfunction setup() {\n  function c() {}\n  exports.b = c;\n}\n",
		"use-n.js":     "const n = require('./n');\nn.b();\n",
	})
	same(t, "through export *", callers(t, db, key, one(t, db, key, "_enum", "z/schemas.ts")), `z/use.ts:2 in go (worked out)`)
	same(t, "calls", calls(t, db, key, one(t, db, key, "go", "z/use.ts")), `_enum z/schemas.ts (worked out)`)
	same(t, "a named import; one under another local name", callers(t, db, key, one(t, db, key, "c", "m.ts")), `use-m.ts:2 in  (worked out)
use-q.ts:2 in go (worked out)`)
	same(t, "found by two lookups, listed once", callers(t, db, key, one(t, db, key, "t", "twice.ts")), `use-twice.ts:2 in  (worked out)`)
	same(t, "another name from a path not followed", callers(t, db, key, one(t, db, key, "f", "lib/al.ts")), ``)
	same(t, "exports.b = c inside a function", callers(t, db, key, one(t, db, key, "c", "n.js")), ``)
	same(t, "module.exports = { b: c }", callers(t, db, key, one(t, db, key, "c", "lib.js")), `use-lib.js:2 in  (worked out)
use-lib.js:4 in  (worked out)`)
	same(t, "its own b, called in its file", callers(t, db, key, one(t, db, key, "b", "lib.js")), `lib.js:4 in  (written)`)
	same(t, "exports.b = c", callers(t, db, key, one(t, db, key, "c", "lib2.js")), `use-lib2.js:2 in  (worked out)`)
	same(t, "a renamed export isn't the default", callers(t, db, key, one(t, db, key, "c", "both.ts")), ``)
	same(t, "the default", calls(t, db, key, one(t, db, key, "go", "use-both.ts")), `d both.ts (worked out)`)
}

// A tsconfig's paths take an import to the project's file for the files
// under its folder (a config extending it too); a nearer config without
// paths leaves its files' mapped imports a maybe, as before.
func TestJSConfigPaths(t *testing.T) {
	db, key := mapOf(t, map[string]string{
		"tsconfig.json":         "{\n  // the app\n  \"compilerOptions\": {\"baseUrl\": \".\", \"paths\": {\"@/*\": [\"src/*\"], \"@/ui\": [\"src/ui/index.ts\"], \"@/w/*\": [\"src/widgets/*\"], \"~utils\": [\"src/lib/utils.ts\"],},},\n}\n",
		"src/widgets/knob.ts":   "export function knob() {}\n",
		"src/w/knob.ts":         "export function knob() {}\n",
		"app/knob.ts":           "import { knob } from '@/w/knob';\nknob();\n",
		"proj/jsconfig.json":    `{"compilerOptions": {"paths": {"@/*": ["./old/*"]}}}`,
		"proj/tsconfig.json":    `{"compilerOptions": {"paths": {"@/*": ["./src/*"]}}}`,
		"proj/old/ui/button.ts": "export function button() {}\n",
		"proj/src/ui/button.ts": "export function button() {}\n",
		"proj/a.ts":             "import { button } from '@/ui/button';\nbutton();\n",
		"src/ui/button.ts":      "export function button() {}\n",
		"src/lib/utils.ts":      "export function util() {}\n",
		"app/page.ts":           "import { button } from '@/ui/button';\nimport { util } from '~utils';\nbutton(); util();\n",
		"sub/tsconfig.json":     `{"compilerOptions": {"strict": true}}`,
		"sub/x.ts":              "import { button } from '@/ui/button';\nbutton();\n",
		"other/tsconfig.json":   `{"extends": "../tsconfig.json"}`,
		"other/y.ts":            "import { button } from '@/ui/button';\nbutton();\n",
	})
	same(t, "mapped", callers(t, db, key, one(t, db, key, "button", "src/ui/button.ts")), `app/page.ts:3 in  (worked out)
other/y.ts:2 in  (worked out)
sub/x.ts:2 in  (unclear)`)
	same(t, "an exact name", callers(t, db, key, one(t, db, key, "util", "src/lib/utils.ts")), `app/page.ts:3 in  (worked out)`)
	same(t, "the longest name", callers(t, db, key, one(t, db, key, "knob", "src/widgets/knob.ts")), `app/knob.ts:2 in  (worked out)`)
	same(t, "not a shorter one's", callers(t, db, key, one(t, db, key, "knob", "src/w/knob.ts")), ``)
	same(t, "tsconfig.json, not jsconfig.json", callers(t, db, key, one(t, db, key, "button", "proj/src/ui/button.ts")), `proj/a.ts:2 in  (worked out)
sub/x.ts:2 in  (unclear)`)
	same(t, "so not the jsconfig's", callers(t, db, key, one(t, db, key, "button", "proj/old/ui/button.ts")), `sub/x.ts:2 in  (unclear)`)
}

// Types: a call through a value whose class is known (written, new C(),
// this.field, a function's return type, through imports of any kind)
// reaches that class's method and no other; a class that comes from it
// with its own such method, an interface, or a value of unknown type
// leave the call as before.
func TestJSTypes(t *testing.T) {
	db, key := mapOf(t, map[string]string{
		"store.ts": "export class Store { save() {} }\nexport function make(): Store { return new Store(); }\nexport interface Store { extra?: number }\n",
		"alias.ts": "import { Store } from '@/store';\nexport function p(s: Store) { s.save(); }\n",
		"other.ts": "export class Other { save() {} }\n",
		"def.ts":   "export default class Def { save() {} }\n",
		"repo.ts":  "import { Store } from './store';\nexport class Repo {\n  constructor(private store: Store) {}\n  run() { this.store.save(); }\n}\n",
		"use.ts":   "import { Store, make } from './store';\nimport * as m from './store';\nimport { Other } from './other';\nimport Def from './def';\nconst s = new Store();\ns.save();\nfunction f(o: Other) { o.save(); }\nmake().save();\nlet v: m.Store = make();\nv.save();\nnew Def().save();\nfunction g(x) { x.save(); }\n",
		"shape.ts": "interface Saver { save(): void }\nexport function h(s: Saver) { s.save(); }\n",
		"base.ts":  "export class Base { load() {} }\nexport class Kid extends Base { load() {} }\nexport function k(b: Base) { b.load(); }\n",
		"solo.ts":  "export class Solo { run() {} }\nexport function mk() { return class extends Solo { run() {} }; }\nexport function u(s: Solo) { s.run(); }\n",
		"shop.ts":  "class Hidden { save() {} }\nexport { Hidden as Shop };\n",
		"buy.ts":   "import { Shop } from './shop';\nexport function w(s: Shop) { s.save(); }\n",
		"fa.js":    "export class FA { put() {} }\n",
		"fb.js":    "export class FB { put() {} }\n",
		"fbase.js": "import { FA } from './fa';\nexport class FBase {\n  constructor() { this.store = new FA(); }\n  run() { this.store.put(); }\n}\n",
		"fkid.js":  "import { FBase } from './fbase';\nimport { FB } from './fb';\nexport class FKid extends FBase {\n  constructor() { super(); this.store = new FB(); }\n}\n",
		"ca.ts":    "export class CA { ping() {} }\n",
		"cb.ts":    "export class CB { ping() {} }\n",
		"clo.ts":   "import { CA } from './ca';\nimport { CB } from './cb';\nconst s = new CA();\nexport function mk(s: CB) { return class { run() { s.ping(); } }; }\n",
		"ta.ts":    "export class TA { tick() {} }\n",
		"tb.ts":    "export class TB { tick() {} }\n",
		"top.ts":   "import { TA } from './ta';\nimport { TB } from './tb';\nconst x = new TA();\nfor (const x of [new TB()]) { x.tick(); }\n",
		"mix.ts":   "export class MP { spin() {} }\nconst M = (X) => class extends X {};\nexport class MQ extends M(MP) { spin() {} }\nexport function mf(p: MP) { p.spin(); }\n",
		"mixj.js":  "import { JP } from './jp';\nconst M = (X) => class extends X {};\nexport class JQ extends M(JP) { whirl() {} }\nexport function jf() { const p = new JP(); p.whirl(); }\n",
		"jp.js":    "export class JP { whirl() {} }\n",
		"tree.ts":  "export class Top { go() {} }\nexport class Mid extends Top {}\nexport class Leaf extends Mid { go() {} }\nexport function q(t: Top) { t.go(); }\nexport function lone(l: Leaf) { l.go(); }\n",
	})
	same(t, "store", callers(t, db, key, one(t, db, key, "Store.save", "store.ts")), `repo.ts:4 in Repo.run (worked out)
use.ts:6 in  (worked out)
use.ts:8 in  (worked out)
use.ts:10 in  (worked out)
alias.ts:2 in p (unclear)
shape.ts:2 in h (unclear)
use.ts:12 in g (unclear)`)
	same(t, "other", callers(t, db, key, one(t, db, key, "Other.save", "other.ts")), `use.ts:7 in f (worked out)
alias.ts:2 in p (unclear)
shape.ts:2 in h (unclear)
use.ts:12 in g (unclear)`)
	same(t, "default", callers(t, db, key, one(t, db, key, "Def.save", "def.ts")), `use.ts:11 in  (worked out)
alias.ts:2 in p (unclear)
shape.ts:2 in h (unclear)
use.ts:12 in g (unclear)`)
	// b may be a Kid, which has its own load: both stay maybes
	same(t, "a kid's own", callers(t, db, key, one(t, db, key, "Base.load", "base.ts")), `base.ts:3 in k (unclear)`)
	same(t, "the kid's", callers(t, db, key, one(t, db, key, "Kid.load", "base.ts")), `base.ts:3 in k (unclear)`)
	same(t, "a class without a name", callers(t, db, key, one(t, db, key, "Solo.run", "solo.ts")), `solo.ts:3 in u (unclear)`)
	same(t, "exported under another name", callers(t, db, key, one(t, db, key, "Hidden.save", "shop.ts")), `buy.ts:2 in w (worked out)
alias.ts:2 in p (unclear)
shape.ts:2 in h (unclear)
use.ts:12 in g (unclear)`)
	// a subclass sets the field to another class: not known
	same(t, "a subclass's field", callers(t, db, key, one(t, db, key, "FA.put", "fa.js")), `fbase.js:4 in FBase.run (unclear)`)
	same(t, "the subclass's", callers(t, db, key, one(t, db, key, "FB.put", "fb.js")), `fbase.js:4 in FBase.run (unclear)`)
	// a class written in a function sees the function's names
	same(t, "a parameter around a class", callers(t, db, key, one(t, db, key, "CB.ping", "cb.ts")), `clo.ts:4 in mk (worked out)`)
	same(t, "not the module's", callers(t, db, key, one(t, db, key, "CA.ping", "ca.ts")), ``)
	// a loop at the module's top binds its own x
	same(t, "a loop's name", callers(t, db, key, one(t, db, key, "TB.tick", "tb.ts")), `top.ts:4 in  (unclear)`)
	same(t, "not the module's x", callers(t, db, key, one(t, db, key, "TA.tick", "ta.ts")), `top.ts:4 in  (unclear)`)
	// a class from a mixin comes from the class passed
	same(t, "through a mixin", callers(t, db, key, one(t, db, key, "MQ.spin", "mix.ts")), `mix.ts:4 in mf (unclear)`)
	same(t, "through a mixin in JavaScript", callers(t, db, key, one(t, db, key, "JQ.whirl", "mixj.js")), `mixj.js:4 in jf (unclear)`)
	// through a class with no go of its own; a Leaf is only a Leaf
	same(t, "a grandchild's", callers(t, db, key, one(t, db, key, "Top.go", "tree.ts")), `tree.ts:4 in q (unclear)`)
	same(t, "the grandchild's", callers(t, db, key, one(t, db, key, "Leaf.go", "tree.ts")), `tree.ts:5 in lone (worked out)
tree.ts:4 in q (unclear)`)
}
