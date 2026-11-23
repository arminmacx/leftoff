package privacy

import (
	"strings"
	"testing"
)

func TestClean(t *testing.T) {
	cases := []struct{ in, mustNotContain, mustContain string }{
		{"keep <private>my secret plan</private> this", "secret plan", "keep [redacted] this"},
		{"before <PRIVATE>never closed and long", "never closed", "before [redacted]"},
		{"key AKIAABCDEFGHIJKLMNOP here", "AKIAABCDEFGHIJKLMNOP", "key [redacted] here"},
		{"tok ghp_" + strings.Repeat("a", 36), "ghp_aaaa", "[redacted]"},
		{"export OPENAI_API_KEY=sk-proj-" + strings.Repeat("x", 30), "sk-proj-xxxx", "[redacted]"},
		{"password = hunter2hunter2", "hunter2hunter2", "password = [redacted]"},
		{`"api_key": "abcdef123456"`, "abcdef123456", "[redacted]"},
		{"git clone https://bob:s3cretpass@example.com/r.git", "s3cretpass", "https://bob:[redacted]@example.com"},
		{"-----BEGIN RSA PRIVATE KEY-----\nMIIE\n-----END RSA PRIVATE KEY-----", "MIIE", "[redacted]"},
		{"bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N", "eyJhbGci", "[redacted]"},
	}
	for _, c := range cases {
		got := Clean(c.in)
		if strings.Contains(got, c.mustNotContain) || !strings.Contains(got, c.mustContain) {
			t.Errorf("Clean(%q) = %q", c.in, got)
		}
	}
	// Ordinary code text is left alone.
	for _, s := range []string{"go test ./...", "token := lexer.Next()", "fix the auth middleware", "skip-worktree"} {
		if got := Clean(s); got != s {
			t.Errorf("Clean(%q) changed harmless text to %q", s, got)
		}
	}
}

func TestTruncateTail(t *testing.T) {
	if got := Truncate("héllo world", 5); got != "héllo…" {
		t.Errorf("Truncate = %q", got)
	}
	if got := Tail("line1\nline2 error here", 10); got != "…error here" {
		t.Errorf("Tail = %q", got)
	}
	if got := Truncate("short", 10); got != "short" {
		t.Errorf("Truncate short = %q", got)
	}
}
