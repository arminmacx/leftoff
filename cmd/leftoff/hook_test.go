package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arminmacx/leftoff/internal/client"
	"github.com/arminmacx/leftoff/internal/settings"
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
	defer in.Close() // Windows can\'t delete an open file
	in.WriteString(payload)
	in.Seek(0, 0)
	out, _ := os.CreateTemp(t.TempDir(), "out")
	defer out.Close()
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
	if out := runHookWith(t, dir, "Stop", stop); !strings.Contains(out, "◆ leftoff · saved: Moved the cache") {
		t.Fatalf("saved line missing: %q", out)
	}
	settings.Save(dir, settings.Settings{HideSavedLine: true})
	if out := runHookWith(t, dir, "Stop", stop); out != "" {
		t.Fatalf("saved line shown although hidden: %q", out)
	}
}

func TestUnreadableSettingsRecordNothing(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, settings.FileName), []byte("{not json"), 0o600)
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	t.Setenv("LEFTOFF_ADDR", strings.TrimPrefix(srv.URL, "http://"))
	in, _ := os.CreateTemp(t.TempDir(), "in")
	defer in.Close() // Windows can\'t delete an open file
	in.WriteString(`{"session_id":"s","cwd":"/home/u/app","prompt":"anything"}`)
	in.Seek(0, 0)
	old := os.Stdin
	os.Stdin = in
	defer func() { os.Stdin = old }()
	if err := runHook(dir, []string{"claude-code", "UserPromptSubmit"}); err == nil {
		t.Fatal("hook ignored unreadable settings")
	}
	if _, err := os.Stat(filepath.Join(dir, "spool", "active.jsonl")); err == nil {
		t.Fatal("events recorded while the private-folder list was unreadable")
	}
}

func TestPrivateSubfolderViaCwd(t *testing.T) {
	dir := t.TempDir()
	settings.Save(dir, settings.Settings{Ignored: []string{"/home/u/mono/client-secret"}})
	t.Setenv("CLAUDE_PROJECT_DIR", "/home/u/mono")
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	t.Setenv("LEFTOFF_ADDR", strings.TrimPrefix(srv.URL, "http://"))
	in, _ := os.CreateTemp(t.TempDir(), "in")
	defer in.Close() // Windows can\'t delete an open file
	in.WriteString(`{"session_id":"s","cwd":"/home/u/mono/client-secret","prompt":"client data"}`)
	in.Seek(0, 0)
	old := os.Stdin
	os.Stdin = in
	defer func() { os.Stdin = old }()
	runHook(dir, []string{"claude-code", "UserPromptSubmit"})
	if data, err := os.ReadFile(filepath.Join(dir, "spool", "active.jsonl")); err == nil && strings.Contains(string(data), "client data") {
		t.Fatal("work inside a private subfolder was recorded")
	}
}

func TestStartProblem(t *testing.T) {
	if got := startProblem(&client.APIError{Status: http.StatusBadGateway, Message: "the leftoff server at https://s:1 can't be reached right now"}); got != "the leftoff server at https://s:1 can't be reached right now" {
		t.Fatalf("helper's words: %q", got)
	}
	// Other answers (a local database error, a bare status) aren't shown.
	for _, e := range []*client.APIError{{Status: http.StatusInternalServerError, Message: "database is locked"}, {Status: http.StatusBadGateway}} {
		if got := startProblem(e); got != cardUnreadable {
			t.Fatalf("%+v shown as %q", e, got)
		}
	}
	if got := startProblem(fmt.Errorf("wrapped: %w", errors.New("dial tcp 127.0.0.1:47474: refused"))); !strings.Contains(got, "hook.log") {
		t.Fatalf("other errors: %q", got)
	}
}
