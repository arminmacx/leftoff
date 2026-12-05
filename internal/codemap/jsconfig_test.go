package codemap

import (
	"fmt"
	"testing"
)

// A config's path maps: JSON with comments and trailing commas, a baseUrl
// or paths from the config extended (each relative to the config setting
// it), "*" alone and targets outside the project left out; a config
// without paths still marks its folder.
func TestParseConfig(t *testing.T) {
	files := map[string]string{
		"configs/tsconfig.base.json": `{
			// shared
			"compilerOptions": { "baseUrl": "../src", /* the source */ },
		}`,
		"app/tsconfig.json": `{"extends": "../configs/tsconfig.base", "compilerOptions": {"paths": {
			"@/*": ["./*", "../gen/*"], "~utils": ["lib/utils.ts"], "*": ["types/*"], "far/*": ["../../../x/*"], "bad/*": ["no-star"],
		}}}`,
		"web/jsconfig.json":       `{"compilerOptions": {"paths": {"@/*": ["./src/*"]}}, "extends": "@tsconfig/node20/tsconfig.json"}`,
		"loop/tsconfig.json":      `{"extends": "./tsconfig.json"}`,
		"bom/tsconfig.json":       "\xEF\xBB\xBF{\"compilerOptions\": {\"paths\": {\"@/*\": [\"./src/*\"]}}}",
		"arr/a.json":              `{"compilerOptions": {"paths": {"@/*": ["./a/*"]}}}`,
		"arr/b.json":              `{"compilerOptions": {"strict": true}}`,
		"arr/tsconfig.json":       `{"extends": ["./a.json", "./b.json"]}`,
		"jc/base.jsonc":           `{"compilerOptions": {"paths": {"@/*": ["${configDir}/src/*"]}}}`,
		"jc/app/tsconfig.json":    `{"extends": "../base.jsonc"}`,
		"vite/tsconfig.json":      `{"files": [], "references": [{"path": "./tsconfig.app.json"}, {"path": "./node"}]}`,
		"vite/tsconfig.app.json":  `{"compilerOptions": {"baseUrl": ".", "paths": {"@/*": ["./src/*"]}}}`,
		"vite/node/tsconfig.json": `{"compilerOptions": {"paths": {"#cfg": ["./cfg.ts"]}}}`,
	}
	read := func(p string) ([]byte, bool) {
		s, ok := files[p]
		return []byte(s), ok
	}
	show := func(ps []JSPackage) string {
		out := ""
		for _, p := range ps {
			if p.Name != "" || p.Dir != "" || p.Entries != nil {
				t.Errorf("a path map with a package's name or folder (older builds would take it for one): %+v", p)
			}
			out += fmt.Sprintf("%s@%s %v\n", p.Alias, p.Scope, p.Maps)
		}
		return out
	}
	for p, want := range map[string]string{
		// baseUrl from the base (../src from configs), paths from app's own config
		"app/tsconfig.json":  "@@app map[./*:[src/* gen/*]]\n~utils@app map[.:[src/lib/utils.ts]]\n",
		"web/jsconfig.json":  "@@web map[./*:[web/src/*]]\n",
		"loop/tsconfig.json": "@loop map[]\n",
		"bom/tsconfig.json":  "@@bom map[./*:[bom/src/*]]\n",
		// with several, a later one settles only what it sets
		"arr/tsconfig.json": "@@arr map[./*:[arr/a/*]]\n",
		// named as written (.jsonc); ${configDir}: the folder of the config served
		"jc/app/tsconfig.json": "@@jc/app map[./*:[jc/app/src/*]]\n",
		// a solution config: the maps of those it references, for its files
		"vite/tsconfig.json": "#cfg@vite map[.:[vite/node/cfg.ts]]\n@@vite map[./*:[vite/src/*]]\n",
	} {
		if got := show(ParseConfig(p, read)); got != want {
			t.Errorf("%s:\ngot:  %q\nwant: %q", p, got, want)
		}
	}
}
