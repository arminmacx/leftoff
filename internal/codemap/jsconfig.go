package codemap

import (
	"encoding/json"
	"path"
	"slices"
	"strings"
)

// A tsconfig.json or jsconfig.json maps import names to the project's
// files (compilerOptions.paths: "@/*": ["./src/*"]) for the files under
// its folder; a file follows its nearest config, as TypeScript does, and
// that config's map comes before the project's packages. The maps are kept
// as JSPackage entries with Scope, the config's folder.

// jsConfigDepth is how many configs a chain of extends is followed through.
const jsConfigDepth = 8

// jsConfigNames are the files that are a folder's config.
var jsConfigNames = []string{"tsconfig.json", "jsconfig.json"}

// IsJSConfig: the project file at p is a tsconfig.json or jsconfig.json.
func IsJSConfig(p string) bool { return slices.Contains(jsConfigNames, path.Base(p)) }

// ParseConfig reads the config at p (relative to the project root; read
// gives a project file's contents, false if it can't), following extends
// to the project's own files. It gives the config's path maps, one entry
// per name ("@" for "@/*"), or with none an entry with no name: the files
// under its folder still have it as their nearest config.
func ParseConfig(p string, read func(string) ([]byte, bool)) []JSPackage {
	scope := path.Dir(p)
	var paths map[string][]string
	pathsDir, base, haveBase := "", "", false
	seen := map[string]bool{}
	for cur, depth := p, 0; cur != "" && depth < jsConfigDepth && !seen[cur]; depth++ {
		seen[cur] = true
		data, ok := read(cur)
		if !ok {
			break
		}
		var c struct {
			Extends         any `json:"extends"`
			CompilerOptions struct {
				BaseURL *string             `json:"baseUrl"`
				Paths   map[string][]string `json:"paths"`
			} `json:"compilerOptions"`
		}
		if json.Unmarshal(jsonc(data), &c) != nil {
			break
		}
		// The nearest config setting each wins; a baseUrl or paths is
		// relative to the config that sets it.
		if paths == nil && c.CompilerOptions.Paths != nil {
			paths, pathsDir = c.CompilerOptions.Paths, path.Dir(cur)
		}
		if !haveBase && c.CompilerOptions.BaseURL != nil {
			base, haveBase = path.Join(path.Dir(cur), *c.CompilerOptions.BaseURL), true
		}
		cur = extendsOf(cur, c.Extends)
	}
	if !haveBase {
		base = pathsDir // paths without a baseUrl: relative to their config
	}
	byName := map[string]*JSPackage{}
	for pattern, targets := range paths {
		name, key := pattern, "."
		if strings.HasSuffix(pattern, "/*") {
			name, key = strings.TrimSuffix(pattern, "/*"), "./*"
		}
		if name == "" || strings.Contains(name, "*") {
			continue // "*" alone, or a star not after a slash
		}
		for _, t := range targets {
			f := path.Clean(path.Join(base, t))
			if path.IsAbs(t) || f == ".." || strings.HasPrefix(f, "../") || key == "./*" && !strings.Contains(f, "*") {
				continue // outside the project, or a pattern's target without its star
			}
			p := byName[name]
			if p == nil {
				p = &JSPackage{Name: name, Dir: scope, Scope: scope, Entries: map[string][]string{}}
				byName[name] = p
			}
			if !slices.Contains(p.Entries[key], f) {
				p.Entries[key] = append(p.Entries[key], f)
			}
		}
	}
	if len(byName) == 0 {
		return []JSPackage{{Dir: scope, Scope: scope}}
	}
	var out []JSPackage
	for _, p := range byName {
		out = append(out, *p)
	}
	slices.SortFunc(out, func(a, b JSPackage) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// extendsOf is the project file a config at p extends ("" for none, or a
// package's config): the last one named, which settles what it sets.
func extendsOf(p string, ext any) string {
	var names []string
	switch e := ext.(type) {
	case string:
		names = []string{e}
	case []any:
		for _, v := range e {
			if s, ok := v.(string); ok {
				names = append(names, s)
			}
		}
	}
	for i := len(names) - 1; i >= 0; i-- {
		n := names[i]
		if !strings.HasPrefix(n, "./") && !strings.HasPrefix(n, "../") {
			continue // a package's (@tsconfig/node20): not the project's
		}
		f := path.Clean(path.Join(path.Dir(p), n))
		if path.Ext(f) != ".json" {
			f += ".json"
		}
		if f == ".." || strings.HasPrefix(f, "../") {
			return ""
		}
		return f
	}
	return ""
}

// jsonc makes a config's JSON with comments and trailing commas plain JSON.
func jsonc(data []byte) []byte {
	return jsonScan(jsonScan(data, true), false)
}

// jsonScan copies data outside strings without comments (comments), or
// without commas before a closing } or ] (!comments).
func jsonScan(data []byte, comments bool) []byte {
	out := make([]byte, 0, len(data))
	inString := false
	for i := 0; i < len(data); i++ {
		c := data[i]
		switch {
		case inString:
			out = append(out, c)
			if c == '\\' && i+1 < len(data) {
				i++
				out = append(out, data[i])
			} else if c == '"' {
				inString = false
			}
		case c == '"':
			inString = true
			out = append(out, c)
		case comments && c == '/' && i+1 < len(data) && data[i+1] == '/':
			for i < len(data) && data[i] != '\n' {
				i++
			}
			if i < len(data) {
				out = append(out, '\n')
			}
		case comments && c == '/' && i+1 < len(data) && data[i+1] == '*':
			i += 2
			for i+1 < len(data) && !(data[i] == '*' && data[i+1] == '/') {
				i++
			}
			i++ // past the closing slash
		case !comments && c == ',':
			j := i + 1
			for j < len(data) && strings.ContainsRune(" \t\r\n", rune(data[j])) {
				j++
			}
			if j < len(data) && (data[j] == '}' || data[j] == ']') {
				continue
			}
			out = append(out, c)
		default:
			out = append(out, c)
		}
	}
	return out
}
