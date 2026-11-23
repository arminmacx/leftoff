// Package privacy removes text that must never be stored (SPEC.md §5.4).
package privacy

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// Redacted replaces anything removed.
const Redacted = "[redacted]"

var privateBlock = regexp.MustCompile(`(?is)<private>.*?(</private>|\z)`)

// secretPatterns are likely credentials. Each is named so it can be listed
// and tested; values are replaced, surrounding text is kept.
var secretPatterns = []struct {
	Name string
	Re   *regexp.Regexp
}{
	{"private-key-block", regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(-----END [A-Z ]*PRIVATE KEY-----|\z)`)},
	{"aws-access-key", regexp.MustCompile(`\b(AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{"github-token", regexp.MustCompile(`\b(gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{40,})\b`)},
	{"slack-token", regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}\b`)},
	{"api-key-sk", regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{20,}\b`)},
	{"google-api-key", regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`)},
	{"jwt", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`)},
	{"url-credentials", regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://[^\s:/@]+):[^\s@/]+@`)},
	{"assignment", regexp.MustCompile(`(?i)\b((?:password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key|auth)["']?\s*[:=]\s*)["']?[^\s"',;]{6,}["']?`)},
}

// Clean drops <private> blocks (an unclosed tag hides everything after
// it) and redacts likely secrets.
func Clean(s string) string {
	if s == "" {
		return s
	}
	s = privateBlock.ReplaceAllString(s, Redacted)
	for _, p := range secretPatterns {
		switch p.Name {
		case "url-credentials":
			s = p.Re.ReplaceAllString(s, "${1}:"+Redacted+"@")
		case "assignment":
			s = p.Re.ReplaceAllString(s, "${1}"+Redacted)
		default:
			s = p.Re.ReplaceAllString(s, Redacted)
		}
	}
	return s
}

// Truncate keeps at most n characters, cutting at a character boundary.
func Truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n]) + "…"
}

// Tail keeps the last n characters (errors put the useful part last).
func Tail(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return "…" + strings.TrimLeft(string(r[len(r)-n:]), " ")
}
