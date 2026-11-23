package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arminmacx/leftoff-mem/internal/settings"
)

// runHookWith feeds payload to the hook as stdin and returns its stdout.
func runHookWith(t *testing.T, dir, event, payload string) string {
	t.Helper()
	// Something must listen at the helper address so the hook doesn't start one.
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	t.Setenv("LEFTOFF_ADDR", strings.TrimPrefix(srv.URL, "http://"))
	t.Setenv("CLAUDE_PROJECT_DIR", "")

	in, _ := os.CreateTemp(t.TempDir(), "in")
	in.WriteString(payload)
	in.Seek(0, 0)
	out, _ := os.CreateTemp(t.TempDir(), "out")
	oldIn, oldOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = in, out
	defer func() { os.Stdin, os.Stdout = oldIn, oldOut }()
	if err := runHook(dir, []string{"claude-code", event}); err != nil {
		t.Fatalf("hook: %v", err)
	}
	data, _ := os.ReadFile(out.Name())
	return string(data)
}

func TestHookSkipsPrivateFolders(t *testing.T) {
	dir := t.TempDir()
	settings.Save(dir, settings.Settings{Ignored: []string{"/home/u/secret"}})
	runHookWith(t, dir, "UserPromptSubmit", `{"session_id":"s","cwd":"/home/u/secret/api","prompt":"top secret plan"}`)
	if data, err := os.ReadFile(filepath.Join(dir, "spool", "active.jsonl")); err == nil && strings.Contains(string(data), "secret plan") {
		t.Fatal("a prompt from a private folder was recorded")
	}
	runHookWith(t, dir, "UserPromptSubmit", `{"session_id":"s","cwd":"/home/u/app","prompt":"normal work"}`)
	if data, _ := os.ReadFile(filepath.Join(dir, "spool", "active.jsonl")); !strings.Contains(string(data), "normal work") {
		t.Fatal("a normal prompt was not recorded")
	}
}

func TestSavedLineCanBeHidden(t *testing.T) {
	dir := t.TempDir()
	stop := `{"session_id":"s","cwd":"/home/u/app","last_assistant_message":"Moved the cache into its own package."}`
	if out := runHookWith(t, dir, "Stop", stop); !strings.Contains(out, "leftoff · saved: Moved the cache") {
		t.Fatalf("saved line missing: %q", out)
	}
	settings.Save(dir, settings.Settings{HideSavedLine: true})
	if out := runHookWith(t, dir, "Stop", stop); out != "" {
		t.Fatalf("saved line shown although hidden: %q", out)
	}
}
