// Package filedesc describes a source file in one line, from the comment
// its author wrote at the top (SPEC.md §9.2). No model is involved.
package filedesc

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"

	"github.com/arminmacx/leftoff-mem/internal/summary"
)

// Limits.
const (
	MaxDescRunes = 70      // one map line stays short
	headBytes    = 8 << 10 // only the top of a file is read
	headLines    = 60
)

// comment styles by extension or file name.
var (
	slashStyle = set(".go", ".js", ".jsx", ".ts", ".tsx", ".mjs", ".cjs", ".java", ".kt", ".kts", ".swift",
		".c", ".h", ".cc", ".cpp", ".hpp", ".cs", ".rs", ".php", ".scala", ".dart", ".zig", ".vue", ".svelte")
	hashStyle = set(".sh", ".bash", ".zsh", ".rb", ".pl", ".yaml", ".yml", ".toml", ".py", ".r", ".ex", ".exs", ".nix", ".tf", ".conf")
	hashNames = set("Dockerfile", "Makefile", "makefile", "Justfile", ".gitignore", ".dockerignore", ".env.example")
	mdStyle   = set(".md", ".mdx", ".rst") // not .txt: its first line is usually data, not a description
)

func set(items ...string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, i := range items {
		m[i] = true
	}
	return m
}

// skipWords mark comments that are not a description.
var skipWords = []string{"copyright", "license", "spdx", "code generated", "do not edit", "eslint", "prettier", "@ts-", "nolint", "go:build", "+build", "-*-", "vim:"}

// Describe returns a one-line description of the file at path, and whether
// the file exists. The description is "" when the file has no usable
// leading comment.
func Describe(path string) (string, bool) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return "", false
	}
	f, err := os.Open(path)
	if err != nil {
		return "", true
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, headBytes), headBytes)
	for sc.Scan() && len(lines) < headLines {
		lines = append(lines, sc.Text())
	}

	base := filepath.Base(path)
	ext := strings.ToLower(filepath.Ext(base))
	var text string
	switch {
	case ext == ".py":
		text = pythonDoc(lines)
		if text == "" {
			text = leadingComment(lines, "#")
		}
	case slashStyle[ext]:
		text = slashComment(lines)
	case hashStyle[ext] || hashNames[base]:
		text = leadingComment(lines, "#")
	case mdStyle[ext]:
		text = markdownLead(lines)
	}
	if text == "" {
		return "", true
	}
	return summary.Shorten(firstSentence(text), MaxDescRunes), true
}

func usable(s string) bool {
	l := strings.ToLower(s)
	if strings.TrimSpace(l) == "" {
		return false
	}
	for _, w := range skipWords {
		if strings.Contains(l, w) {
			return false
		}
	}
	return true
}

// slashComment reads the first //, /* */ or //! comment block at the top of
// a file (Go package comments, JSDoc file headers, Rust module docs).
func slashComment(lines []string) string {
	var block []string
	inBlock := false
	flush := func() string {
		t := strings.Join(block, " ")
		block = nil
		if usable(t) {
			return t
		}
		return ""
	}
	for _, raw := range lines {
		l := strings.TrimSpace(raw)
		switch {
		case inBlock:
			end := strings.Contains(l, "*/")
			l = strings.TrimSpace(strings.TrimPrefix(strings.SplitN(l, "*/", 2)[0], "*"))
			if l != "" {
				block = append(block, l)
			}
			if end {
				inBlock = false
				if t := flush(); t != "" {
					return t
				}
			}
		case strings.HasPrefix(l, "/*"):
			body := strings.TrimSpace(strings.TrimLeft(strings.TrimPrefix(l, "/*"), "*!"))
			if strings.Contains(body, "*/") {
				block = append(block, strings.TrimSpace(strings.SplitN(body, "*/", 2)[0]))
				if t := flush(); t != "" {
					return t
				}
				continue
			}
			if body != "" {
				block = append(block, body)
			}
			inBlock = true
		case strings.HasPrefix(l, "//"):
			block = append(block, strings.TrimSpace(strings.TrimLeft(l, "/!")))
		case l == "":
			if t := flush(); t != "" {
				return t
			}
		default:
			// Code reached: the comment directly above it is the description.
			return flush()
		}
	}
	return flush()
}

// leadingComment reads the first block of comment lines, skipping a
// shebang.
func leadingComment(lines []string, marker string) string {
	var block []string
	for i, raw := range lines {
		l := strings.TrimSpace(raw)
		if i == 0 && strings.HasPrefix(l, "#!") {
			continue
		}
		if strings.HasPrefix(l, marker) {
			c := strings.TrimSpace(strings.TrimLeft(l, marker))
			if usable(c) {
				block = append(block, c)
			} else if len(block) > 0 {
				break
			}
			continue
		}
		if l == "" && len(block) == 0 {
			continue
		}
		break
	}
	return strings.Join(block, " ")
}

// pythonDoc reads a module docstring.
func pythonDoc(lines []string) string {
	for i, raw := range lines {
		l := strings.TrimSpace(raw)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		for _, q := range []string{`"""`, `'''`} {
			if !strings.HasPrefix(l, q) {
				continue
			}
			rest := strings.TrimPrefix(l, q)
			if strings.Contains(rest, q) {
				return strings.TrimSpace(strings.SplitN(rest, q, 2)[0])
			}
			parts := []string{strings.TrimSpace(rest)}
			for _, next := range lines[i+1:] {
				n := strings.TrimSpace(next)
				if strings.Contains(n, q) {
					parts = append(parts, strings.TrimSpace(strings.SplitN(n, q, 2)[0]))
					break
				}
				if n == "" && len(strings.Join(parts, "")) > 0 {
					break // first paragraph is enough
				}
				parts = append(parts, n)
			}
			return strings.TrimSpace(strings.Join(parts, " "))
		}
		return ""
	}
	return ""
}

// markdownLead returns the first heading, or the first paragraph line.
func markdownLead(lines []string) string {
	for _, raw := range lines {
		l := strings.TrimSpace(raw)
		if l == "" || strings.HasPrefix(l, "<") || strings.HasPrefix(l, "![") || strings.HasPrefix(l, "[!") || strings.HasPrefix(l, "---") {
			continue
		}
		return strings.TrimSpace(strings.TrimLeft(l, "#>*- "))
	}
	return ""
}

func firstSentence(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	for i := 0; i < len(s)-1; i++ {
		if (s[i] == '.' || s[i] == '!' || s[i] == '?') && s[i+1] == ' ' {
			return s[:i+1]
		}
	}
	return s
}
