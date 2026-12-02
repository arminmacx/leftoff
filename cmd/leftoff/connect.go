package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/arminmacx/leftoff/internal/adapter/antigravity"
	"github.com/arminmacx/leftoff/internal/adapter/claudecode"
	"github.com/arminmacx/leftoff/internal/adapter/codex"
	"github.com/arminmacx/leftoff/internal/adapter/copilot"
)

// Hook timeouts written into Claude Code's settings, in seconds (its unit).
const (
	sessionStartTimeoutSec = 10 // may start the helper and build the card
	otherHookTimeoutSec    = 5  // appends one line to the spool
)

// mcpName is the name leftoff's MCP server is registered under.
const mcpName = "leftoff"

// hookMarker identifies leftoff's own hook commands in a settings file.
const hookMarker = claudecode.HookMarker

func defaultClaudeSettings() (string, error) { return claudecode.SettingsPath() }

func quoteArg(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\"'$`\\&|;<>()*?!#~") {
		return s
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "`", "\\`").Replace(s) + `"`
}

// hookPrefix starts a hook command with leftoff's path, and its data
// folder when one was chosen, quoted for the shell the tool runs hooks in.
// On Windows, Antigravity runs them with cmd.exe and Codex with PowerShell
// (cmd.exe when it finds none): words with nothing either shell treats
// specially stay bare, which both read the same way (SPEC.md §5.3).
func hookPrefix(exe, dir string, withDir, powershell bool) string {
	words := []string{exe}
	if withDir {
		words = append(words, "-data-dir", dir)
	}
	quoted := false
	for i, w := range words {
		switch {
		case runtime.GOOS != "windows":
			words[i] = quoteArg(w)
		case plainWord.MatchString(w):
		case powershell:
			words[i], quoted = psQuote(w), true
		default:
			words[i] = `"` + w + `"` // a Windows path holds no double quote
		}
	}
	if quoted {
		return "& " + strings.Join(words, " ") // PowerShell runs a quoted path only after &
	}
	return strings.Join(words, " ")
}

// plainWord matches what cmd.exe and PowerShell both read as one plain
// word (PowerShell 7.4+ expands a leading ~).
var plainWord = regexp.MustCompile(`^[A-Za-z0-9_.:\\/-][A-Za-z0-9_.:~\\/-]*$`)

// pasteLine quotes a command for the terminal people paste it into: sh on
// macOS and Linux, PowerShell on Windows.
func pasteLine(words ...string) string {
	for i, w := range words {
		switch {
		case runtime.GOOS != "windows":
			words[i] = quoteArg(w)
		case !plainWord.MatchString(w):
			words[i] = psQuote(w)
		}
	}
	return strings.Join(words, " ")
}

// psQuote quotes s for PowerShell: single quotes are literal there, and a
// quote inside is doubled.
// PowerShell also ends a single-quoted string at the curly quotes ‘ ’ ‚ ‛.
func psQuote(s string) string {
	for _, q := range []string{"'", "\u2018", "\u2019", "\u201a", "\u201b"} {
		s = strings.ReplaceAll(s, q, q+q)
	}
	return "'" + s + "'"
}

func executable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}

// windowlessName is leftoff built as a Windows GUI program, shipped next
// to leftoff.exe. A console program started by a tool that has no console
// window of its own (hooks, memory tools) gets a window that flashes on
// screen; this copy never opens one. Like pythonw.exe next to python.exe.
const windowlessName = "leftoffw.exe"

// toolExecutable is the program the AI tools start: leftoffw.exe on
// Windows when it's next to this one, else this program.
func toolExecutable() (string, error) {
	exe, err := executable()
	if err != nil || runtime.GOOS != "windows" {
		return exe, err
	}
	if w := filepath.Join(filepath.Dir(exe), windowlessName); fileExists(w) {
		return w, nil
	}
	return exe, nil
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func connectCommand(dir string, explicitDir bool, args []string) error {
	fs := flag.NewFlagSet("connect", flag.ContinueOnError)
	settingsPath := fs.String("settings", "", "Claude Code settings file to change (default ~/.claude/settings.json)")
	noMCP := fs.Bool("no-mcp", false, "only add hooks; don't register the MCP server")
	local := fs.Bool("local", false, "add the plugin from leftoff's data folder, not from GitHub (the desktop app then doesn't list it)")
	if len(args) > 0 && args[0] == copilot.Tool {
		return connectCopilot(dir, explicitDir, args[1:])
	}
	if len(args) > 0 && args[0] == antigravity.Tool {
		return connectAntigravity(dir, explicitDir, args[1:])
	}
	if len(args) > 0 && args[0] == codex.Tool {
		return connectCodex(dir, explicitDir, args[1:])
	}
	if len(args) == 0 || args[0] != claudecode.Tool {
		return errors.New("usage: leftoff connect claude-code [-settings file] [-no-mcp]\n       leftoff connect copilot-cli [-hooks-dir dir] [-no-mcp]\n       leftoff connect antigravity [-hooks-file file] [-no-mcp]\n       leftoff connect codex [-hooks-file file] [-no-mcp]")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	path := *settingsPath
	if path == "" {
		p, err := defaultClaudeSettings()
		if err != nil {
			return err
		}
		path = p
	}
	exe, err := toolExecutable()
	if err != nil {
		return err
	}
	dataArgs := claudeDataArgs(dir, explicitDir)
	// The plugin from GitHub runs `leftoff claude-plugin`, which writes
	// the default: all of Claude Code, the default data folder, with MCP.
	fromGitHub := !*local && *settingsPath == "" && dataArgs == nil && !*noMCP && addFromGitHub(path)
	settings, err := readSettings(path)
	if err != nil {
		return err
	}
	root, err := writePlugin(dir, exe, dataArgs, !*noMCP)
	if err != nil {
		return err
	}
	removeOldClaudeSetup(settings, *settingsPath == "")
	on := addPlugin(settings, root)
	backup, err := writeSettings(path, settings)
	if err != nil {
		return err
	}
	if fromGitHub {
		fmt.Println("leftoff added to Claude Code as a plugin from GitHub (settings:", path+")")
	} else {
		fmt.Println("leftoff added to Claude Code as a plugin (settings:", path+")")
	}
	if backup != "" {
		fmt.Println("previous settings saved as", backup)
	}
	if !on {
		fmt.Println("the plugin is turned off in Claude Code; turn it on in /plugin, or in the desktop app under Plugins > Manage plugins")
		return nil
	}
	fmt.Println("restart Claude Code to start using leftoff")
	return nil
}

func disconnectCommand(dir string, args []string) error {
	fs := flag.NewFlagSet("disconnect", flag.ContinueOnError)
	settingsPath := fs.String("settings", "", "Claude Code settings file to change (default ~/.claude/settings.json)")
	if len(args) > 0 && args[0] == copilot.Tool {
		return disconnectCopilot(dir, args[1:])
	}
	if len(args) > 0 && args[0] == antigravity.Tool {
		return disconnectAntigravity(dir, args[1:])
	}
	if len(args) > 0 && args[0] == codex.Tool {
		return disconnectCodex(dir, args[1:])
	}
	if len(args) == 0 || args[0] != claudecode.Tool {
		return errors.New("usage: leftoff disconnect claude-code [-settings file]\n       leftoff disconnect copilot-cli [-hooks-dir dir]\n       leftoff disconnect antigravity [-hooks-file file]\n       leftoff disconnect codex [-hooks-file file]")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	path := *settingsPath
	if path == "" {
		p, err := defaultClaudeSettings()
		if err != nil {
			return err
		}
		path = p
	}
	settings, err := readSettings(path)
	if err != nil {
		return err
	}
	if *settingsPath == "" {
		uninstallPlugin()
		if settings, err = readSettings(path); err != nil { // the claude command rewrote it
			return err
		}
	}
	if hooks, ok := settings["hooks"].(map[string]any); ok {
		for ev, v := range hooks {
			groups := withoutOurHooks(v)
			if len(groups) == 0 {
				delete(hooks, ev)
			} else {
				hooks[ev] = groups
			}
		}
		if len(hooks) == 0 {
			delete(settings, "hooks")
		}
	}
	removePlugin(settings)
	if _, err := writeSettings(path, settings); err != nil {
		return err
	}
	if *settingsPath == "" { // other settings files may still use the plugin
		if err := os.RemoveAll(filepath.Join(dir, pluginDirName)); err != nil {
			return err
		}
	}
	fmt.Println("leftoff removed from", path)
	if *settingsPath == "" {
		if claude, err := exec.LookPath("claude"); err == nil {
			if exec.Command(claude, "mcp", "remove", "--scope", "user", mcpName).Run() == nil {
				fmt.Println("MCP server removed from Claude Code")
			}
		}
	}
	return nil
}

// withoutOurHooks drops leftoff's Claude Code hook entries from one event's
// groups, keeping everything else exactly as it was.
func withoutOurHooks(v any) []any { return withoutHooks(v, hookMarker) }

// withoutHooks drops hook entries whose command contains marker from one
// event's groups (the Claude Code / Codex layout), keeping everything else.
func withoutHooks(v any, marker string) []any {
	groups, _ := v.([]any)
	var out []any
	for _, g := range groups {
		gm, ok := g.(map[string]any)
		if !ok {
			out = append(out, g)
			continue
		}
		handlers, _ := gm["hooks"].([]any)
		var keep []any
		for _, h := range handlers {
			if hm, ok := h.(map[string]any); ok && isOurHandler(hm, marker) {
				continue
			}
			keep = append(keep, h)
		}
		if len(handlers) > 0 && len(keep) == 0 {
			continue // the group held only our hook
		}
		gm["hooks"] = keep
		out = append(out, gm)
	}
	return out
}

// isOurHandler reports whether a hook handler is leftoff's: its shell
// command (older form) or its exec-form arguments carry the marker.
func isOurHandler(h map[string]any, marker string) bool {
	if cmd, _ := h["command"].(string); strings.Contains(cmd, marker) {
		return true
	}
	args, _ := h["args"].([]any)
	words := make([]string, 0, len(args))
	for _, a := range args {
		s, _ := a.(string)
		words = append(words, s)
	}
	return len(words) > 0 && strings.Contains(" "+strings.Join(words, " ")+" ", marker)
}

func readSettings(path string) (map[string]any, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]any{}, nil
	}
	if err != nil {
		return nil, err
	}
	settings := map[string]any{}
	if len(strings.TrimSpace(string(data))) == 0 {
		return settings, nil
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		return nil, fmt.Errorf("%s is not valid JSON, so it was left untouched: %w", path, err)
	}
	return settings, nil
}

// writeSettings backs up the existing file, then replaces it atomically. A
// symlinked settings file (dotfile managers) is updated at its target, so
// the link stays a link.
func writeSettings(path string, settings map[string]any) (backup string, err error) {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return "", err
	}
	data = append(data, '\n')
	mode := os.FileMode(0o600)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
		old, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		backup = path + ".leftoff-backup-" + time.Now().Format("20060102-150405")
		if err := os.WriteFile(backup, old, mode); err != nil {
			return "", err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return backup, err
	}
	tmp := path + ".leftoff-tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return backup, err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return backup, err
	}
	return backup, nil
}
