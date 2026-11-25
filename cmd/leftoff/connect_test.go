package main

import (
	"encoding/json"
	"github.com/arminmacx/leftoff/internal/adapter/antigravity"
	"github.com/arminmacx/leftoff/internal/adapter/claudecode"
	"github.com/arminmacx/leftoff/internal/adapter/codex"
	"github.com/arminmacx/leftoff/internal/adapter/copilot"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestConnectKeepsOtherSettingsAndIsRepeatable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	original := `{
  "model": "opus",
  "permissions": {"allow": ["Bash(git *)"]},
  "hooks": {
    "Stop": [{"hooks": [{"type": "command", "command": "notify-send done"}]},
             {"hooks": [{"type": "command", "command": "/old/leftoff hook claude-code Stop"}]}],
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
	if info, _ := os.Stat(path); runtime.GOOS != "windows" && info.Mode().Perm() != 0o640 { // Windows has no Unix modes
		t.Errorf("file mode changed to %v", info.Mode().Perm())
	}
	// One leftoff handler per event, in exec form (the older shell-form one replaced).
	ours := 0
	for _, g := range got["hooks"].(map[string]any)["Stop"].([]any) {
		for _, h := range g.(map[string]any)["hooks"].([]any) {
			hm := h.(map[string]any)
			if isOurHandler(hm, hookMarker) {
				ours++
				args, _ := hm["args"].([]any)
				cmd, _ := hm["command"].(string)
				if runtime.GOOS == "windows" { // exec form: program + arguments
					if len(args) < 3 || args[len(args)-1] != "Stop" || args[len(args)-3] != "hook" {
						t.Fatalf("not the exec form: %v", hm)
					}
				} else if !strings.HasSuffix(cmd, hookMarker+"Stop") || args != nil {
					t.Fatalf("not the shell form: %v", hm)
				}
			}
		}
	}
	if ours != 1 {
		t.Fatalf("our Stop hook appears %d times", ours)
	}
	if !claudecode.Connected(path) {
		t.Fatal("Connected doesn't see the exec-form hooks")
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
	if claudecode.Connected(path) || strings.Contains(string(data), hookMarker) {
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
	if !claudecode.Connected(target) {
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
	// Both shells get a command: bash (macOS, Linux) and PowerShell (Windows).
	raw, _ := os.ReadFile(filepath.Join(hooks, copilot.HooksFileName))
	var file struct {
		Hooks map[string][]map[string]any `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	for ev, entries := range file.Hooks {
		ps, _ := entries[0]["powershell"].(string)
		bash, _ := entries[0]["bash"].(string)
		if !strings.HasPrefix(ps, "& '") || !strings.HasSuffix(ps, " hook copilot-cli "+ev) || !strings.HasSuffix(bash, " hook copilot-cli "+ev) {
			t.Fatalf("%s: bash %q, powershell %q", ev, bash, ps)
		}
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

func TestPSQuote(t *testing.T) {
	for in, want := range map[string]string{
		`C:\Users\a b\leftoff.exe`: `'C:\Users\a b\leftoff.exe'`,
		"C:\\O'Brien":              "'C:\\O''Brien'",
		"C:\\O\u2019Brien":         "'C:\\O\u2019\u2019Brien'",
	} {
		if got := psQuote(in); got != want {
			t.Errorf("psQuote(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestConnectedReadsOddSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	// Another tool's oddly shaped entries next to leftoff's exec-form hook.
	os.WriteFile(path, []byte(`{"hooks": {
	  "Notification": "not a list",
	  "PreToolUse": [{"hooks": [{"type": "command", "command": "x", "args": ["--port", 8080]}]}],
	  "Stop": [{"hooks": [{"type": "command", "command": "/opt/leftoff", "args": ["hook", "claude-code", "Stop"]}]}]
	}}`), 0o600)
	if !claudecode.Connected(path) {
		t.Fatal("leftoff's hook not seen next to odd entries")
	}
}
