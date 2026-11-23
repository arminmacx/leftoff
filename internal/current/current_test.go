package current

import "testing"

func TestSetGet(t *testing.T) {
	d := t.TempDir()
	if Get(d, "claude-code", "/p") != "" {
		t.Fatal("unset session not empty")
	}
	Set(d, "claude-code", "/p", "s1")
	Set(d, "claude-code", "/p", "s2")
	Set(d, "codex-cli", "/p", "c1")
	if got := Get(d, "claude-code", "/p"); got != "s2" {
		t.Fatalf("got %q", got)
	}
	if got := Get(d, "claude-code", "/other"); got != "" {
		t.Fatalf("other project got %q", got)
	}
}
