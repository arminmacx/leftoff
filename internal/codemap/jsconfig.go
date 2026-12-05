package codemap

import (
	"bytes"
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

// JSConfigDepth is how deep configs are followed through extends and
// references (a loop stops sooner).
const JSConfigDepth = 8

// jsConfigNames are the files that are a folder's config; with both in a
// folder, tsconfig.json is it (as TypeScript has it).
var jsConfigNames = []string{"tsconfig.json", "jsconfig.json"}

// IsJSConfig: the project file at p is a tsconfig.json or jsconfig.json.
func IsJSConfig(p string) bool { return slices.Contains(jsConfigNames, path.Base(p)) }

// jsConfigDir is TypeScript's ${configDir}: the folder of the config whose
// files are served, in a path set by a config it extends.
const jsConfigDir = "${configDir}"

type jsConfig struct {
	Extends         any                     `json:"extends"`
	References      []struct{ Path string } `json:"references"`
	CompilerOptions struct {
		BaseURL *string             `json:"baseUrl"`
		Paths   map[string][]string `json:"paths"`
	} `json:"compilerOptions"`
}

// ParseConfig reads the config at p (relative to the project root; read
// gives a project file's contents, false if it can't), following extends
// to the project's own files, and with no path map of its own the configs
// it references (a solution config: "files": [] and references to
// tsconfig.app.json). It gives the path maps, one entry per name (Alias
// "@" for "@/*"), or with none an entry without one: the files under its
// folder still have it as their nearest config.
func ParseConfig(p string, read func(string) ([]byte, bool)) []JSPackage {
	scope := path.Dir(p)
	byName := map[string]*JSPackage{}
	configMaps(p, scope, read, byName, 0, map[string]bool{})
	if len(byName) == 0 {
		return []JSPackage{{Scope: scope}}
	}
	var out []JSPackage
	for _, m := range byName {
		out = append(out, *m)
	}
	slices.SortFunc(out, func(a, b JSPackage) int { return strings.Compare(a.Alias, b.Alias) })
	return out
}

// configMaps adds config p's path maps to byName (for the files of scope).
func configMaps(p, scope string, read func(string) ([]byte, bool), byName map[string]*JSPackage, depth int, seen map[string]bool) {
	chain := configChain(p, read, depth, seen)
	if len(chain) == 0 {
		return
	}
	// The nearest config setting each wins; a baseUrl or paths is relative
	// to the config that sets it.
	var paths map[string][]string
	pathsDir, base, haveBase := "", "", false
	for _, c := range chain {
		if paths == nil && c.CompilerOptions.Paths != nil {
			paths, pathsDir = c.CompilerOptions.Paths, path.Dir(c.at)
		}
		if !haveBase && c.CompilerOptions.BaseURL != nil {
			base, haveBase = configPath(path.Dir(c.at), scope, *c.CompilerOptions.BaseURL), true
		}
	}
	if !haveBase {
		base = pathsDir // paths without a baseUrl: relative to their config
	}
	if paths == nil {
		for _, r := range chain[0].References {
			f := path.Clean(path.Join(path.Dir(p), r.Path))
			if path.Ext(f) != ".json" {
				f = path.Join(f, "tsconfig.json") // a folder: its config
			}
			if depth+1 < JSConfigDepth && f != ".." && !strings.HasPrefix(f, "../") {
				configMaps(f, scope, read, byName, depth+1, seen)
			}
		}
		return
	}
	for pattern, targets := range paths {
		name, key := pattern, "."
		if strings.HasSuffix(pattern, "/*") {
			name, key = strings.TrimSuffix(pattern, "/*"), "./*"
		}
		if name == "" || strings.Contains(name, "*") {
			continue // "*" alone, or a star not after a slash
		}
		for _, t := range targets {
			f := configPath(base, scope, t)
			if path.IsAbs(t) || f == ".." || strings.HasPrefix(f, "../") || key == "./*" && !strings.Contains(f, "*") {
				continue // outside the project, or a pattern's target without its star
			}
			m := byName[name]
			if m == nil {
				m = &JSPackage{Scope: scope, Alias: name, Maps: map[string][]string{}}
				byName[name] = m
			}
			if !slices.Contains(m.Maps[key], f) {
				m.Maps[key] = append(m.Maps[key], f)
			}
		}
	}
}

// configPath is path v of a config in folder dir, for the files of scope
// (${configDir}).
func configPath(dir, scope, v string) string {
	if rest, ok := strings.CutPrefix(v, jsConfigDir); ok {
		return path.Clean(path.Join(scope, "./"+rest))
	}
	return path.Clean(path.Join(dir, v))
}

// parsedConfig is a config read, at its project path.
type parsedConfig struct {
	jsConfig
	at string
}

// configChain is config p and those it extends, the one that settles what
// they set first: p, then its extends from last to first, each with what
// it extends.
func configChain(p string, read func(string) ([]byte, bool), depth int, seen map[string]bool) []parsedConfig {
	if depth >= JSConfigDepth || seen[p] {
		return nil
	}
	seen[p] = true
	data, ok := read(p)
	if !ok {
		return nil
	}
	var c jsConfig
	if json.Unmarshal(jsonc(data), &c) != nil {
		return nil
	}
	out := []parsedConfig{{c, p}}
	names := extendsNames(c.Extends)
	for i := len(names) - 1; i >= 0; i-- {
		if f := extendsFile(p, names[i], read); f != "" {
			out = append(out, configChain(f, read, depth+1, seen)...)
		}
	}
	return out
}

// extendsNames are the configs extends names, in order.
func extendsNames(ext any) []string {
	switch e := ext.(type) {
	case string:
		return []string{e}
	case []any:
		var names []string
		for _, v := range e {
			if s, ok := v.(string); ok {
				names = append(names, s)
			}
		}
		return names
	}
	return nil
}

// extendsFile is the project file config p extends by name n: as written,
// or with .json added; "" for a package's config (@tsconfig/node20) or one
// outside the project.
func extendsFile(p, n string, read func(string) ([]byte, bool)) string {
	if !strings.HasPrefix(n, "./") && !strings.HasPrefix(n, "../") {
		return ""
	}
	f := path.Clean(path.Join(path.Dir(p), n))
	if f == ".." || strings.HasPrefix(f, "../") {
		return ""
	}
	if _, ok := read(f); ok || path.Ext(f) == ".json" {
		return f
	}
	return f + ".json"
}

// jsonc makes a config's JSON with comments and trailing commas plain JSON.
func jsonc(data []byte) []byte {
	return jsonScan(jsonScan(bytes.TrimPrefix(data, utf8BOM), true), false)
}

// utf8BOM starts files some Windows editors save.
var utf8BOM = []byte("\xEF\xBB\xBF")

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
