// Package deps finds packages added to dependency manifests, using git to
// see which lines are new (SPEC.md §6.2, rule new-dependency).
package deps

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/arminmacx/leftoff/internal/event"
	"github.com/arminmacx/leftoff/internal/gitinfo"
)

// Limits.
const (
	Timeout         = time.Second // per git call
	MaxDepsPerTurn  = 50          // more than this is a fresh project setup; list is cut
	MaxManifestSize = 1 << 20
	maxNameLen      = 100
)

var validName = regexp.MustCompile(`^[@A-Za-z0-9][A-Za-z0-9_.\-/@+~]*$`)

// kind returns the manifest kind of a file name, or "".
func kind(base string) string {
	switch {
	case base == "go.mod":
		return "go"
	case base == "package.json":
		return "npm"
	case base == "Cargo.toml":
		return "cargo"
	case strings.HasPrefix(base, "requirements") && strings.HasSuffix(base, ".txt"):
		return "pip"
	}
	return ""
}

// IsManifest reports whether a file is a manifest this package reads.
func IsManifest(path string) bool { return kind(filepath.Base(path)) != "" }

// Added returns dependencies added (uncommitted) to the changed manifests.
func Added(changed []event.ChangedFile) []event.Dependency {
	var out []event.Dependency
	for _, c := range changed {
		path := filepath.FromSlash(c.Path)
		k := kind(filepath.Base(path))
		if k == "" {
			continue
		}
		info, err := os.Stat(path)
		if err != nil || info.Size() > MaxManifestSize {
			continue
		}
		content, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		added, removed, tracked := diffLines(path)
		for _, name := range parse(k, string(content), added, removed, tracked) {
			if len(out) == MaxDepsPerTurn {
				return out
			}
			out = append(out, event.Dependency{Manifest: c.Path, Name: name})
		}
	}
	return out
}

// diffLines returns the lines git shows as added and removed since HEAD,
// and whether the file is tracked at all (an untracked manifest is
// entirely new).
func diffLines(path string) (added, removed []string, tracked bool) {
	dir, base := filepath.Dir(path), filepath.Base(path)
	ctx, cancel := context.WithTimeout(context.Background(), Timeout)
	defer cancel()
	if gitinfo.Git(ctx, dir, "ls-files", "--error-unmatch", "--", base).Run() != nil {
		return nil, nil, false
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), Timeout)
	defer cancel2()
	// --no-ext-diff, --no-textconv: no diff program the repository names.
	// (A clean filter still runs, as in git status: SPEC.md §5.5.)
	out, err := gitinfo.Git(ctx2, dir, "diff", "--no-color", "--no-ext-diff", "--no-textconv", "-U0", "HEAD", "--", base).Output()
	if err != nil {
		return nil, nil, true
	}
	for _, l := range strings.Split(string(out), "\n") {
		switch {
		case strings.HasPrefix(l, "+++"), strings.HasPrefix(l, "---"):
		case strings.HasPrefix(l, "+"):
			added = append(added, l[1:])
		case strings.HasPrefix(l, "-"):
			removed = append(removed, l[1:])
		}
	}
	return added, removed, true
}

// parse picks the names of newly added dependencies. When tracked is false
// every dependency in content counts as added. A name that is also on a
// removed line was changed (a version bump), not added.
func parse(k, content string, added, removed []string, tracked bool) []string {
	if tracked && len(added) == 0 {
		return nil
	}
	if tracked && len(removed) > 0 {
		before := map[string]bool{}
		for _, n := range names(k, content, removed, true, true) {
			before[n] = true
		}
		var out []string
		for _, n := range names(k, content, added, true, false) {
			if !before[n] {
				out = append(out, n)
			}
		}
		return out
	}
	return names(k, content, added, tracked, false)
}

// names extracts dependency names from lines of a manifest of kind k;
// content is the current file, used to know which section a line is in.
// removedSide: the lines are gone from the file, so their section can't be
// looked up; any line that looks like a dependency counts.
func names(k, content string, added []string, tracked, removedSide bool) []string {
	lines := added
	if !tracked {
		lines = strings.Split(content, "\n")
	}
	var names []string
	seen := map[string]bool{}
	keep := func(n string) {
		n = strings.TrimSpace(n)
		if n != "" && len(n) <= maxNameLen && validName.MatchString(n) && !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	switch k {
	case "go":
		blocks := goModBlocks(content)
		for _, l := range lines {
			t := strings.TrimSpace(l)
			if strings.Contains(t, "// indirect") {
				continue
			}
			inRequire := removedSide || strings.HasPrefix(t, "require ") || blocks[t] == "require"
			f := strings.Fields(strings.TrimPrefix(t, "require"))
			if inRequire && len(f) >= 2 && f[0] != "(" && strings.Contains(f[0], ".") && strings.HasPrefix(f[1], "v") {
				keep(f[0])
			}
		}
	case "npm":
		depSet := npmDeps(content)
		if !tracked { // new file: every dependency it declares is new
			all := make([]string, 0, len(depSet))
			for name := range depSet {
				all = append(all, name)
			}
			sort.Strings(all)
			for _, name := range all {
				keep(name)
			}
			break
		}
		for _, l := range lines {
			if m := jsonKey.FindStringSubmatch(l); m != nil && depSet[m[1]] {
				keep(m[1])
			}
		}
	case "pip":
		for _, l := range lines {
			l = strings.TrimSpace(l)
			if l == "" || strings.HasPrefix(l, "#") || strings.HasPrefix(l, "-") || strings.Contains(l, "://") || strings.HasPrefix(l, "git+") {
				continue // comments, options, and URL/VCS requirements have no plain name
			}
			if m := pipName.FindString(l); m != "" {
				keep(m)
			}
		}
	case "cargo":
		sections := tomlSections(content)
		for _, l := range lines {
			t := strings.TrimSpace(l)
			if m := cargoDepTable.FindStringSubmatch(t); m != nil {
				keep(m[1]) // [dependencies.serde] declares serde
				continue
			}
			if t == "" || strings.HasPrefix(t, "[") || strings.HasPrefix(t, "#") || !strings.Contains(t, "=") {
				continue
			}
			if !removedSide && !cargoDepSection(sections[t]) {
				continue
			}
			keep(strings.Trim(strings.TrimSpace(strings.SplitN(t, "=", 2)[0]), `"`))
		}
	}
	return names
}

var (
	cargoDepTable = regexp.MustCompile(`^\[(?:.+\.)?(?:dev-|build-)?dependencies\.([A-Za-z0-9_\-]+)\]$`)
	jsonKey       = regexp.MustCompile(`^\s*"([^"]+)"\s*:\s*"[^"]*"`)
	pipName       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.\-]*`)
)

// npmDeps lists the names in the dependency sections of package.json.
func npmDeps(content string) map[string]bool {
	var pkg map[string]json.RawMessage
	if json.Unmarshal([]byte(content), &pkg) != nil {
		return nil
	}
	out := map[string]bool{}
	for _, sec := range []string{"dependencies", "devDependencies", "peerDependencies", "optionalDependencies"} {
		var m map[string]any
		if json.Unmarshal(pkg[sec], &m) == nil {
			for name := range m {
				out[name] = true
			}
		}
	}
	return out
}

// goModBlocks maps each trimmed line inside a go.mod block to the block's
// directive (require, replace, exclude, retract).
func goModBlocks(content string) map[string]string {
	out := map[string]string{}
	block := ""
	for _, l := range strings.Split(content, "\n") {
		t := strings.TrimSpace(l)
		switch {
		case strings.HasSuffix(t, "(") && len(strings.Fields(t)) == 2:
			block = strings.Fields(t)[0]
		case t == ")":
			block = ""
		case block != "":
			if _, ok := out[t]; !ok {
				out[t] = block
			}
		}
	}
	return out
}

// tomlSections maps each trimmed line of a TOML file to the section it is in.
func tomlSections(content string) map[string]string {
	out := map[string]string{}
	section := ""
	for _, l := range strings.Split(content, "\n") {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]") {
			section = strings.Trim(t, "[] ")
			continue
		}
		if _, ok := out[t]; !ok {
			out[t] = section
		}
	}
	return out
}

func cargoDepSection(s string) bool {
	return s == "dependencies" || s == "dev-dependencies" || s == "build-dependencies" ||
		strings.HasSuffix(s, ".dependencies") || strings.HasSuffix(s, ".dev-dependencies") || strings.HasSuffix(s, ".build-dependencies")
}
