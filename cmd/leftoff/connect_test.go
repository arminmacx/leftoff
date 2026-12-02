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

	dataDir := t.TempDir()
	for i := 0; i < 2; i++ { // connecting twice must not duplicate anything
		if err := connectCommand(dataDir, true, []string{"claude-code", "-settings", path, "-no-mcp"}); err != nil {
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
	// The older hook in the settings is gone: the plugin's hooks run instead.
	if strings.Contains(string(data), hookMarker) {
		t.Fatalf("old leftoff hook left in the settings: %s", data)
	}
	market, _ := got["extraKnownMarketplaces"].(map[string]any)[marketplaceName].(map[string]any)
	if src, _ := market["source"].(map[string]any); src["source"] != "directory" || src["path"] != filepath.Join(dataDir, pluginDirName) {
		t.Fatalf("marketplace entry: %v", market)
	}
	if on, _ := got["enabledPlugins"].(map[string]any)[pluginID].(bool); !on {
		t.Fatalf("plugin not turned on: %s", data)
	}
	var plugin map[string]any
	pluginHooks, _ := os.ReadFile(filepath.Join(dataDir, pluginDirName, pluginName, "hooks", "hooks.json"))
	if err := json.Unmarshal(pluginHooks, &plugin); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, pluginDirName, pluginName, ".mcp.json")); err == nil {
		t.Fatal("-no-mcp still wrote the MCP server")
	}
	// One leftoff handler per event: exec form on Windows, shell form elsewhere.
	ours := 0
	for _, g := range plugin["hooks"].(map[string]any)["Stop"].([]any) {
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
		t.Fatal("Connected doesn't see the plugin")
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

	if err := disconnectCommand(dataDir, []string{"claude-code", "-settings", path}); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(path)
	if claudecode.Connected(path) || strings.Contains(string(data), hookMarker) || strings.Contains(string(data), pluginID) || strings.Contains(string(data), pluginDirName) {
		t.Fatalf("leftoff still present after disconnect: %s", data)
	}
	if _, err := os.Stat(filepath.Join(dataDir, pluginDirName)); err != nil {
		t.Fatal("disconnecting another settings file removed the shared plugin folder")
	}
	if !strings.Contains(string(data), "notify-send done") || !strings.Contains(string(data), "guard.sh") || !strings.Contains(string(data), `"model": "opus"`) {
		t.Fatalf("disconnect removed the user's settings: %s", data)
	}
}

// A plugin the user turned off in Claude Code stays off when leftoff is
// connected again (an update runs connect too).
func TestConnectLeavesPluginTurnedOff(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	os.WriteFile(path, []byte(`{"enabledPlugins": {"`+pluginID+`": false}}`), 0o600)
	if err := connectCommand(t.TempDir(), true, []string{"claude-code", "-settings", path, "-no-mcp"}); err != nil {
		t.Fatal(err)
	}
	if claudecode.Connected(path) {
		data, _ := os.ReadFile(path)
		t.Fatalf("connect turned the plugin back on: %s", data)
	}
	if !claudecode.HasPlugin(path) {
		t.Fatal("a plugin turned off is still there to remove")
	}
}

// Added from leftoff's GitHub marketplace, the plugin keeps coming from
// there: connecting again (as leftoff update does) mustn't switch it back.
func TestConnectKeepsGitHubMarketplace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	os.WriteFile(path, []byte(`{"extraKnownMarketplaces": {"leftoff": {"source": {"source": "github", "repo": "arminmacx/leftoff"}}}, "enabledPlugins": {"`+pluginID+`": true}}`), 0o600)
	if err := connectCommand(t.TempDir(), true, []string{"claude-code", "-settings", path}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), `"github"`) || strings.Contains(string(data), `"directory"`) {
		t.Fatalf("marketplace source changed: %s", data)
	}
	if !claudecode.Connected(path) {
		t.Fatal("plugin no longer on")
	}
}

// Claude Code reads exactly one line from the plugin command: the folder.
func TestClaudePluginPrintsOnlyItsFolder(t *testing.T) {
	dir := t.TempDir()
	out, _ := os.CreateTemp(t.TempDir(), "out")
	defer out.Close()
	old := os.Stdout
	os.Stdout = out
	err := claudePluginCommand(dir, true, []string{"-welcome"})
	os.Stdout = old
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(out.Name())
	want := filepath.Join(dir, pluginDirName, pluginName)
	if string(data) != want+"\n" {
		t.Fatalf("stdout %q, want only %q", data, want)
	}
	for _, f := range []string{filepath.Join(want, ".claude-plugin", "plugin.json"), filepath.Join(want, "hooks", "hooks.json"), filepath.Join(want, ".mcp.json"), filepath.Join(dir, welcomeFile)} {
		if !fileExists(f) {
			t.Fatalf("%s missing", f)
		}
	}
}

// Claude Code keeps a copy per plugin version: what the plugin runs must
// change the version, or Claude Code keeps running the old copy.
func TestPluginVersionFollowsWhatItRuns(t *testing.T) {
	dir := t.TempDir()
	read := func() string {
		var m struct{ Version string }
		data, _ := os.ReadFile(filepath.Join(dir, pluginDirName, pluginName, ".claude-plugin", "plugin.json"))
		json.Unmarshal(data, &m)
		return m.Version
	}
	if _, err := writePlugin(dir, "/opt/leftoff", nil, true); err != nil {
		t.Fatal(err)
	}
	first := read()
	writePlugin(dir, "/opt/leftoff", nil, true)
	if read() != first || !strings.HasPrefix(first, version+"+") {
		t.Fatalf("same plugin, version %q then %q", first, read())
	}
	writePlugin(dir, "/opt/leftoff", nil, false)
	noMCP := read()
	writePlugin(dir, "/usr/local/bin/leftoff", nil, true)
	if noMCP == first || read() == first || read() == noMCP {
		t.Fatalf("versions did not follow the content: %q %q %q", first, noMCP, read())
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
		t.Fatal("plugin not written to the symlink target")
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

// After an update, a plugin from GitHub is refreshed in Claude Code; one
// from leftoff's folder is left alone (connecting again rewrote it).
func TestRefreshGitHubPlugin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in claude is a shell script")
	}
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\necho \"$*\" >> \""+calls+"\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CLAUDECODE", "")
	for _, c := range []struct {
		kind string
		want string
	}{
		{"github", "plugin update leftoff@leftoff --scope user\n"},
		{"git", "plugin update leftoff@leftoff --scope user\n"},
		{"directory", ""},
	} {
		os.Remove(calls)
		settings := filepath.Join(t.TempDir(), "settings.json")
		if err := os.WriteFile(settings, []byte(`{"enabledPlugins":{"leftoff@leftoff":true},"extraKnownMarketplaces":{"leftoff":{"source":{"source":"`+c.kind+`"}}}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		refreshGitHubPlugin(settings, filepath.Join(bin, "leftoff"))
		got, _ := os.ReadFile(calls)
		if string(got) != c.want {
			t.Errorf("%s: claude was run with %q, want %q", c.kind, got, c.want)
		}
	}
	// Not from inside a Claude Code session, and not for a removed plugin.
	for name, setup := range map[string]func(settings string){
		"inside a session": func(string) { t.Setenv("CLAUDECODE", "1") },
		"plugin removed": func(settings string) {
			os.WriteFile(settings, []byte(`{"extraKnownMarketplaces":{"leftoff":{"source":{"source":"github"}}}}`), 0o600)
		},
	} {
		os.Remove(calls)
		t.Setenv("CLAUDECODE", "")
		settings := filepath.Join(t.TempDir(), "settings.json")
		os.WriteFile(settings, []byte(`{"enabledPlugins":{"leftoff@leftoff":true},"extraKnownMarketplaces":{"leftoff":{"source":{"source":"github"}}}}`), 0o600)
		setup(settings)
		refreshGitHubPlugin(settings, filepath.Join(bin, "leftoff"))
		if got, _ := os.ReadFile(calls); len(got) != 0 {
			t.Errorf("%s: claude was run with %q", name, got)
		}
	}
}
