package main

import (
	"encoding/json"
	"github.com/arminmacx/leftoff-mem/internal/adapter/antigravity"
	"github.com/arminmacx/leftoff-mem/internal/adapter/codex"
	"github.com/arminmacx/leftoff-mem/internal/adapter/copilot"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConnectKeepsOtherSettingsAndIsRepeatable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	original := `{
  "model": "opus",
  "permissions": {"allow": ["Bash(git *)"]},
  "hooks": {
    "Stop": [{"hooks": [{"type": "command", "command": "notify-send done"}]}],
    "PreToolUse": [{"matcher": "Bash", "hooks": [{"type": "command", "command": "guard.sh"}]}]
  }
}`
	os.WriteFile(path, []byte(original), 0o640)

	for i := 0; i < 2; i++ { // connecting twice must not duplicate hooks
		if err := connectCommand(t.TempDir(), true, []string{"claude-code", "-settings", path, "-no-mcp"}); err != nil {
			t.Fatal(err)
		}
	}
	var got map[string]any
	data, _ := os.ReadFile(path)
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got["model"] != "opus" || got["permissions"] == nil {
		t.Fatalf("other settings lost: %s", data)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o640 {
		t.Errorf("file mode changed to %v", info.Mode().Perm())
	}
	if n := strings.Count(string(data), hookMarker+"Stop"); n != 1 {
		t.Fatalf("our Stop hook appears %d times", n)
	}
	for _, keep := range []string{"notify-send done", "guard.sh"} {
		if !strings.Contains(string(data), keep) {
			t.Fatalf("user's own hook %q removed", keep)
		}
	}
	backups, _ := filepath.Glob(path + ".leftoff-backup-*")
	if len(backups) == 0 {
		t.Fatal("no backup written")
	}

	if err := disconnectCommand(t.TempDir(), []string{"claude-code", "-settings", path}); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(path)
	if strings.Contains(string(data), hookMarker) {
		t.Fatalf("our hooks still present after disconnect: %s", data)
	}
	if !strings.Contains(string(data), "notify-send done") || !strings.Contains(string(data), "guard.sh") || !strings.Contains(string(data), `"model": "opus"`) {
		t.Fatalf("disconnect removed the user's settings: %s", data)
	}
}

func TestConnectRefusesBrokenSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	os.WriteFile(path, []byte(`{"model": "opus",,}`), 0o600)
	if err := connectCommand(t.TempDir(), true, []string{"claude-code", "-settings", path, "-no-mcp"}); err == nil {
		t.Fatal("connect accepted invalid JSON")
	}
	if data, _ := os.ReadFile(path); string(data) != `{"model": "opus",,}` {
		t.Fatal("invalid settings file was changed")
	}
}

func TestQuoteArg(t *testing.T) {
	cases := map[string]string{
		"/usr/bin/leftoff":             "/usr/bin/leftoff",
		"/home/a b/leftoff":            `"/home/a b/leftoff"`,
		`C:\Program Files\leftoff.exe`: `"C:\\Program Files\\leftoff.exe"`,
		"/x/$HOME":                     `"/x/\$HOME"`,
	}
	for in, want := range cases {
		if got := quoteArg(in); got != want {
			t.Errorf("quoteArg(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestConnectKeepsSymlinkedSettings(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "dotfiles", "claude-settings.json")
	os.MkdirAll(filepath.Dir(target), 0o700)
	os.WriteFile(target, []byte(`{"model": "opus"}`), 0o600)
	link := filepath.Join(dir, "settings.json")
	if err := os.Symlink(target, link); err != nil {
		t.Skip("symlinks not available")
	}
	if err := connectCommand(t.TempDir(), true, []string{"claude-code", "-settings", link, "-no-mcp"}); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("settings symlink was replaced by a plain file")
	}
	if data, _ := os.ReadFile(target); !strings.Contains(string(data), hookMarker) {
		t.Fatal("hooks not written to the symlink target")
	}
}

func TestConnectCopilotRemembersItsFolder(t *testing.T) {
	data, hooks := t.TempDir(), filepath.Join(t.TempDir(), "custom-hooks")
	t.Setenv("COPILOT_HOME", "") // the dashboard's environment may not match the user's shell
	if err := connectCommand(data, true, []string{"copilot-cli", "-hooks-dir", hooks, "-no-mcp"}); err != nil {
		t.Fatal(err)
	}
	if !copilot.Connected(hooks) {
		t.Fatal("hooks file not written")
	}
	if got, _ := copilot.ConnectedHooksDir(data); got != hooks {
		t.Fatalf("remembered folder %q, want %q", got, hooks)
	}
	if err := disconnectCommand(data, []string{"copilot-cli"}); err != nil {
		t.Fatal(err)
	}
	if copilot.Connected(hooks) {
		t.Fatal("hooks file still there after disconnect")
	}
	if got, _ := copilot.ConnectedHooksDir(data); got == hooks {
		t.Fatal("folder still remembered after disconnect")
	}
}

func TestConnectAntigravityKeepsOtherHooks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hooks.json")
	if err := os.WriteFile(path, []byte(`{"my-linter":{"PostToolUse":[{"matcher":"run_command","hooks":[{"type":"command","command":"./lint.sh"}]}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := connectCommand(t.TempDir(), true, []string{"antigravity", "-hooks-file", path, "-no-mcp"}); err != nil {
		t.Fatal(err)
	}
	var file map[string]map[string][]map[string]any
	data, _ := os.ReadFile(path)
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	if file["my-linter"] == nil || !antigravity.Connected(path) {
		t.Fatalf("hooks file after connect: %s", data)
	}
	if h := file["leftoff"]["PostToolUse"][0]; h["matcher"] != "" || h["hooks"] == nil {
		t.Fatalf("PostToolUse needs a matcher group: %v", h)
	}
	if h := file["leftoff"]["Stop"][0]; !strings.Contains(h["command"].(string), " hook antigravity Stop") {
		t.Fatalf("Stop handler: %v", h)
	}
	if err := disconnectCommand(t.TempDir(), []string{"antigravity", "-hooks-file", path}); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(path)
	if antigravity.Connected(path) || !strings.Contains(string(data), "my-linter") {
		t.Fatalf("hooks file after disconnect: %s", data)
	}
}

func TestConnectCodexRelativeFileAndSharedGroup(t *testing.T) {
	data, work := t.TempDir(), t.TempDir()
	t.Chdir(work)
	if err := os.WriteFile("hooks.json", []byte(`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"./mine.sh"}]}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := connectCommand(data, true, []string{"codex", "-hooks-file", "hooks.json", "-no-mcp"}); err != nil {
		t.Fatal(err)
	}
	abs := filepath.Join(work, "hooks.json")
	if got, _ := codex.ConnectedHooksFile(data); got != abs {
		t.Fatalf("remembered %q, want the absolute %q", got, abs)
	}
	// The user moves leftoff's Stop handler into the group with their own.
	var file map[string]map[string][]map[string][]any
	raw, _ := os.ReadFile(abs)
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	stop := file["hooks"]["Stop"]
	stop[0]["hooks"] = append(stop[0]["hooks"], stop[1]["hooks"]...)
	file["hooks"]["Stop"] = stop[:1]
	raw, _ = json.Marshal(file)
	os.WriteFile(abs, raw, 0o600)

	t.Chdir(t.TempDir()) // disconnect runs from elsewhere
	if err := disconnectCommand(data, []string{"codex"}); err != nil {
		t.Fatal(err)
	}
	raw, _ = os.ReadFile(abs)
	if codex.Connected(abs) || !strings.Contains(string(raw), "./mine.sh") {
		t.Fatalf("after disconnect: %s", raw)
	}
}
