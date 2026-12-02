package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/arminmacx/leftoff/internal/adapter/claudecode"
	"github.com/arminmacx/leftoff/internal/proc"
	"golang.org/x/term"
)

// leftoff reaches Claude Code as a plugin, so it is listed, and can be
// turned off, in /plugin and in the desktop app (Plugins > Manage
// plugins). The plugin lives in a marketplace in leftoff's data folder;
// Claude Code finds it through two entries in its user settings and
// installs it at its next start, with or without the claude command
// (verified with Claude Code 2.1.332: hooks and MCP run, turning the
// plugin off stops both, a new version is picked up at start).
const (
	pluginDirName   = "claude-plugin" // in the data folder
	marketplaceName = "leftoff"
	pluginName      = "leftoff"
	pluginID        = claudecode.PluginID // pluginName@marketplaceName
	pluginBlurb     = "Memory for your AI coding sessions: each new session picks up where the last one stopped."
	pluginAuthor    = "arminmacx/leftoff" // shown as the plugin's developer
	pluginURL       = "https://github.com/arminmacx/leftoff"
)

// claudeHook is leftoff's handler for one Claude Code hook event.
func claudeHook(exe string, dataArgs []string, ev string) map[string]any {
	timeout := otherHookTimeoutSec
	if ev == "SessionStart" {
		timeout = sessionStartTimeoutSec
	}
	if runtime.GOOS == "windows" {
		// Windows runs a shell-form hook in Git Bash, or PowerShell
		// without it, where a bash-quoted path breaks. The exec form
		// (program and arguments, no shell) avoids that; verified with
		// Claude Code 2.1.332. Elsewhere the shell form, which every
		// version runs, stays (SPEC.md §5.3b).
		args := append(append([]any{}, anys(dataArgs)...), "hook", claudecode.Tool, ev)
		return map[string]any{"type": "command", "command": exe, "args": args, "timeout": timeout}
	}
	prefix := quoteArg(exe)
	for _, a := range dataArgs {
		prefix += " " + quoteArg(a)
	}
	return map[string]any{"type": "command", "command": prefix + hookMarker + ev, "timeout": timeout}
}

func anys(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}

// welcomeFile, in the data folder, marks leftoff as just installed by its
// Claude Code plugin. Until a session starts, the plugin's hooks record
// nothing and tell the user once that recording starts with the next
// session (the plugin was turned on in a session already running).
const welcomeFile = "claude-welcome"

// claudePluginCommand runs `leftoff claude-plugin`: the command that
// leftoff's GitHub marketplace has Claude Code run to install the plugin
// (a "command" plugin source), at install and once per session. It writes
// the plugin and prints its folder, the one line Claude Code reads.
func claudePluginCommand(dir string, explicitDir bool, args []string) error {
	fs := flag.NewFlagSet("claude-plugin", flag.ContinueOnError)
	welcome := fs.Bool("welcome", false, "leftoff was just installed for the plugin: say when recording starts")
	if err := fs.Parse(args); err != nil {
		return err
	}
	exe, err := toolExecutable()
	if err != nil {
		return err
	}
	root, err := writePlugin(dir, exe, claudeDataArgs(dir, explicitDir), true)
	if err != nil {
		return err
	}
	if *welcome {
		if err := os.WriteFile(filepath.Join(dir, welcomeFile), nil, 0o600); err != nil {
			return err
		}
	}
	fmt.Println(filepath.Join(root, pluginName))
	return nil
}

// claudeDataArgs names the data folder in the plugin's commands when it
// isn't the default one.
func claudeDataArgs(dir string, explicitDir bool) []string {
	if explicitDir || os.Getenv("LEFTOFF_DATA_DIR") != "" {
		return []string{"-data-dir", dir}
	}
	return nil
}

// writePlugin writes the marketplace with leftoff's plugin into the data
// folder and returns the marketplace folder. The plugin's version is
// leftoff's, so Claude Code takes the new files after an update.
func writePlugin(dir, exe string, dataArgs []string, withMCP bool) (string, error) {
	root := filepath.Join(dir, pluginDirName)
	plugin := filepath.Join(root, pluginName)
	hooks := map[string]any{}
	for _, ev := range claudecode.Events {
		hooks[ev] = []any{map[string]any{"hooks": []any{claudeHook(exe, dataArgs, ev)}}}
	}
	var mcpConfig map[string]any
	if withMCP {
		mcpConfig = map[string]any{"mcpServers": map[string]any{mcpName: map[string]any{
			"command": exe, "args": append(append([]string{}, dataArgs...), "mcp", "-tool", claudecode.Tool),
		}}}
	}
	// Claude Code keeps a copy per version, so the version also names what
	// the hooks and MCP server run: connecting again with another program
	// path, data folder or MCP choice then reaches Claude Code too.
	content, err := json.Marshal([]any{hooks, mcpConfig})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(content)
	files := map[string]any{
		filepath.Join(root, ".claude-plugin", "marketplace.json"): map[string]any{
			"name":    marketplaceName,
			"owner":   map[string]any{"name": pluginAuthor, "url": pluginURL},
			"plugins": []any{map[string]any{"name": pluginName, "source": "./" + pluginName, "description": pluginBlurb}},
		},
		filepath.Join(plugin, ".claude-plugin", "plugin.json"): map[string]any{
			"name": pluginName, "version": version + "+" + hex.EncodeToString(sum[:4]), "description": pluginBlurb,
			"author": map[string]any{"name": pluginAuthor, "url": pluginURL},
		},
		filepath.Join(plugin, "hooks", "hooks.json"): map[string]any{"hooks": hooks},
	}
	mcp := filepath.Join(plugin, ".mcp.json")
	if withMCP {
		files[mcp] = mcpConfig
	} else if err := os.Remove(mcp); err != nil && !os.IsNotExist(err) {
		return "", err
	}
	for path, v := range files {
		data, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return "", err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
			return "", err
		}
	}
	return root, nil
}

// addPlugin points Claude Code's settings at the marketplace and turns
// the plugin on, unless the user turned it off (then it stays off).
// It reports whether the plugin is on.
func addPlugin(settings map[string]any, root string) bool {
	markets, _ := settings["extraKnownMarketplaces"].(map[string]any)
	if markets == nil {
		markets = map[string]any{}
	}
	// Added from GitHub (or another git source), Claude Code takes the
	// plugin from there: it runs `leftoff claude-plugin`, which writes the
	// same files. Only leftoff's own folder source is set here.
	if kind := marketplaceSourceKind(markets[marketplaceName]); kind == "" || kind == "directory" {
		markets[marketplaceName] = map[string]any{"source": map[string]any{"source": "directory", "path": root}}
	}
	settings["extraKnownMarketplaces"] = markets
	enabled, _ := settings["enabledPlugins"].(map[string]any)
	if enabled == nil {
		enabled = map[string]any{}
	}
	if on, set := enabled[pluginID].(bool); set && !on {
		settings["enabledPlugins"] = enabled
		return false
	}
	enabled[pluginID] = true
	settings["enabledPlugins"] = enabled
	return true
}

// githubMarketplace is where leftoff's plugin is published: added from
// there, the desktop app lists it (a marketplace in a folder it doesn't).
const githubMarketplace = "arminmacx/leftoff"

// addFromGitHub installs leftoff's plugin from GitHub with the claude
// command and reports whether it did. Claude Code shows the command the
// plugin runs (it starts this leftoff) and asks the user to accept it, so
// this needs a person at a terminal outside a Claude Code session (one
// there refuses). Claude Code refuses to add the marketplace from GitHub
// while the settings name it with another source, so leftoff's own folder
// marketplace is removed first. When it doesn't work out, the GitHub
// marketplace is removed again and the caller adds the folder one, as
// before.
func addFromGitHub(settingsPath string) bool {
	claude, err := exec.LookPath("claude")
	if err != nil || !stdinIsTerminal() || !term.IsTerminal(int(os.Stdout.Fd())) || os.Getenv("CLAUDECODE") != "" {
		return false
	}
	exe, err := executable()
	if err != nil {
		return false
	}
	if runtime.GOOS == "windows" { // the plugin's command looks for leftoff only there
		if d, err := installDir("windows"); err != nil || !sameDir(filepath.Dir(exe), d) {
			return false
		}
	}
	settings, err := readSettings(settingsPath)
	if err != nil {
		return false
	}
	markets, _ := settings["extraKnownMarketplaces"].(map[string]any)
	switch marketplaceSourceKind(markets[marketplaceName]) {
	case "github", "git":
		return true // added from GitHub already (the plugin, or the desktop app)
	case "directory":
		// Taken back from the folder; it comes back there if GitHub fails.
		run := func(args ...string) { _ = proc.Hide(exec.Command(claude, args...)).Run() }
		run("plugin", "uninstall", pluginID, "--scope", "user")
		run("plugin", "marketplace", "remove", marketplaceName)
	case "":
	default:
		return false
	}
	// The plugin's command finds leftoff on the PATH: this one first.
	env := append(os.Environ(), "PATH="+filepath.Dir(exe)+string(os.PathListSeparator)+os.Getenv("PATH"))
	add := exec.Command(claude, "plugin", "marketplace", "add", githubMarketplace)
	add.Env = env
	if out, err := proc.Hide(add).CombinedOutput(); err != nil {
		fmt.Printf("Couldn't add leftoff's plugin from GitHub (%v): %s\nAdding it from leftoff's folder instead.\n", err, strings.TrimSpace(string(out)))
		return false
	}
	fmt.Println("Claude Code now shows the command leftoff's plugin runs (it only starts the leftoff you just installed) and asks you to accept it. Answer y so the desktop app lists the plugin too.")
	install := exec.Command(claude, "plugin", "install", pluginID, "--scope", "user")
	install.Env = env
	install.Stdin, install.Stdout, install.Stderr = os.Stdin, os.Stdout, os.Stderr
	if install.Run() != nil {
		_ = proc.Hide(exec.Command(claude, "plugin", "marketplace", "remove", marketplaceName)).Run()
		fmt.Println("Not installed from GitHub; adding leftoff's plugin from its folder instead (it works the same, but the desktop app doesn't list it).")
		return false
	}
	return true
}

// refreshGitHubPlugin has Claude Code take the new version of leftoff's
// plugin after an update, when the plugin came from GitHub. Claude Code
// keeps its own copy and refreshes it only when a session starts in a
// terminal; the desktop app never does, so it kept showing the old version
// (owner's Windows test, 2026-12-02: `claude plugin update` took the new
// one without asking). A plugin from leftoff's folder needs nothing here:
// connecting again rewrote it.
func refreshGitHubPlugin(settingsPath, exe string) {
	claude, err := exec.LookPath("claude")
	if err != nil {
		return
	}
	settings, err := readSettings(settingsPath)
	if err != nil {
		return
	}
	plugins, _ := settings["enabledPlugins"].(map[string]any)
	markets, _ := settings["extraKnownMarketplaces"].(map[string]any)
	if _, installed := plugins[pluginID]; !installed { // on or off; removed in /plugin: gone
		return
	}
	if k := marketplaceSourceKind(markets[marketplaceName]); k != "github" && k != "git" {
		return
	}
	byHand := fmt.Sprintf("claude plugin update %s --scope user", pluginID)
	if os.Getenv("CLAUDECODE") != "" { // run from inside a Claude Code session: not from here
		fmt.Printf("To show the new version in the Claude desktop app, run `%s` in a terminal.\n", byHand)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), pluginRefreshTimeout)
	defer cancel()
	update := exec.CommandContext(ctx, claude, "plugin", "update", pluginID, "--scope", "user")
	// The plugin's command finds leftoff on the PATH: the new one first.
	update.Env = append(os.Environ(), "PATH="+filepath.Dir(exe)+string(os.PathListSeparator)+os.Getenv("PATH"))
	if stdinIsTerminal() && term.IsTerminal(int(os.Stdout.Fd())) {
		// Attached, so a question Claude Code asks (a changed command) reaches the person.
		update.Stdin, update.Stdout, update.Stderr = os.Stdin, os.Stdout, os.Stderr
		err = update.Run()
	} else {
		var out []byte
		if out, err = proc.Hide(update).CombinedOutput(); err != nil {
			err = fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
		}
	}
	if err != nil {
		fmt.Printf("Couldn't update leftoff's plugin in Claude Code (%v).\nRun `%s` in a terminal.\n", err, byHand)
		return
	}
	fmt.Println("Updated leftoff's plugin in Claude Code (if the Claude desktop app is open, restart it to see the new version).")
}

// pluginRefreshTimeout bounds `claude plugin update`, which asks GitHub.
const pluginRefreshTimeout = 2 * time.Minute

// marketplaceSourceKind is a marketplace entry's source type ("directory",
// "github", ...), or "" when there is none.
func marketplaceSourceKind(entry any) string {
	m, _ := entry.(map[string]any)
	src, _ := m["source"].(map[string]any)
	kind, _ := src["source"].(string)
	return kind
}

// removePlugin drops the plugin's settings entries.
func removePlugin(settings map[string]any) {
	for _, key := range []string{"extraKnownMarketplaces", "enabledPlugins"} {
		m, _ := settings[key].(map[string]any)
		if m == nil {
			continue
		}
		delete(m, marketplaceName)
		delete(m, pluginID)
		if len(m) == 0 {
			delete(settings, key)
		}
	}
}

// removeOldClaudeSetup drops what leftoff added before it was a plugin:
// its hooks in the settings and its MCP server registered with the claude
// command (each would otherwise run twice). The claude command is only
// asked for the user's own settings.
func removeOldClaudeSetup(settings map[string]any, ownSettings bool) {
	if hooks, ok := settings["hooks"].(map[string]any); ok {
		for ev, v := range hooks {
			if groups := withoutOurHooks(v); len(groups) == 0 {
				delete(hooks, ev)
			} else {
				hooks[ev] = groups
			}
		}
		if len(hooks) == 0 {
			delete(settings, "hooks")
		}
	}
	if !ownSettings {
		return
	}
	if claude, err := exec.LookPath("claude"); err == nil {
		_ = exec.Command(claude, "mcp", "remove", "--scope", "user", mcpName).Run() // fine if it wasn't there
	}
}

// uninstallPlugin asks the claude command, when there is one, to forget
// the plugin and its marketplace, so nothing is left in its own records.
func uninstallPlugin() {
	claude, err := exec.LookPath("claude")
	if err != nil {
		fmt.Println("Claude Code may still list leftoff: remove it in /plugin, or in the desktop app under Plugins > Manage plugins")
		return
	}
	if exec.Command(claude, "plugin", "uninstall", pluginID, "--scope", "user").Run() == nil {
		fmt.Println("plugin removed from Claude Code")
	}
	_ = exec.Command(claude, "plugin", "marketplace", "remove", marketplaceName).Run()
}
