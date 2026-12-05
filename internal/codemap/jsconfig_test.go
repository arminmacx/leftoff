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
		"web/jsconfig.json":  `{"compilerOptions": {"paths": {"@/*": ["./src/*"]}}, "extends": "@tsconfig/node20/tsconfig.json"}`,
		"loop/tsconfig.json": `{"extends": "./tsconfig.json"}`,
	}
	read := func(p string) ([]byte, bool) {
		s, ok := files[p]
		return []byte(s), ok
	}
	show := func(ps []JSPackage) string {
		out := ""
		for _, p := range ps {
			out += fmt.Sprintf("%s@%s %v\n", p.Name, p.Scope, p.Entries)
		}
		return out
	}
	for p, want := range map[string]string{
		// baseUrl from the base (../src from configs), paths from app's own config
		"app/tsconfig.json":  "@@app map[./*:[src/* gen/*]]\n~utils@app map[.:[src/lib/utils.ts]]\n",
		"web/jsconfig.json":  "@@web map[./*:[web/src/*]]\n",
		"loop/tsconfig.json": "@loop map[]\n",
	} {
		if got := show(ParseConfig(p, read)); got != want {
			t.Errorf("%s:\ngot:  %q\nwant: %q", p, got, want)
		}
	}
}
