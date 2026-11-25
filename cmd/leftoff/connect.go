package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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
	prefix := quoteArg(exe)
	if explicitDir || os.Getenv("LEFTOFF_DATA_DIR") != "" {
		prefix += " -data-dir " + quoteArg(dir)
	}

	settings, err := readSettings(path)
	if err != nil {
		return err
	}
	hooks, _ := settings["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
	}
	for _, ev := range claudecode.Events {
		timeout := otherHookTimeoutSec
		if ev == "SessionStart" {
			timeout = sessionStartTimeoutSec
		}
		groups := withoutOurHooks(hooks[ev])
		handler := map[string]any{"type": "command", "command": prefix + hookMarker + ev, "timeout": timeout}
		if runtime.GOOS == "windows" {
			// Windows runs a shell-form hook in Git Bash, or PowerShell
			// without it, where a bash-quoted path breaks. The exec form
			// (program and arguments, no shell) avoids that; verified with
			// Claude Code 2.1.332. Elsewhere the shell form, which every
			// version runs, stays (SPEC.md §5.3b).
			args := []any{}
			if explicitDir || os.Getenv("LEFTOFF_DATA_DIR") != "" {
				args = append(args, "-data-dir", dir)
			}
			handler = map[string]any{"type": "command", "command": exe, "args": append(args, "hook", claudecode.Tool, ev), "timeout": timeout}
		}
		groups = append(groups, map[string]any{"hooks": []any{handler}})
		hooks[ev] = groups
	}
	settings["hooks"] = hooks
	backup, err := writeSettings(path, settings)
	if err != nil {
		return err
	}
	fmt.Println("hooks added to", path)
	if backup != "" {
		fmt.Println("previous settings saved as", backup)
	}

	if *noMCP {
		return nil
	}
	claude, err := exec.LookPath("claude")
	if err != nil {
		fmt.Println("the claude command was not found; register the MCP server yourself with:")
		fmt.Printf("  claude mcp add --scope user %s -- %s mcp -tool %s\n", mcpName, prefix, claudecode.Tool)
		return nil
	}
	_ = exec.Command(claude, "mcp", "remove", "--scope", "user", mcpName).Run() // fine if it wasn't there
	mcpArgs := []string{"mcp", "add", "--scope", "user", mcpName, "--", exe}
	if explicitDir || os.Getenv("LEFTOFF_DATA_DIR") != "" {
		mcpArgs = append(mcpArgs, "-data-dir", dir)
	}
	mcpArgs = append(mcpArgs, "mcp", "-tool", claudecode.Tool)
	if out, err := exec.Command(claude, mcpArgs...).CombinedOutput(); err != nil {
		return fmt.Errorf("registering the MCP server failed: %v: %s", err, out)
	}
	fmt.Println("MCP server registered with Claude Code as", mcpName)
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
	if _, err := writeSettings(path, settings); err != nil {
		return err
	}
	fmt.Println("hooks removed from", path)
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
