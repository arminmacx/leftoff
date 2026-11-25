package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/arminmacx/leftoff/internal/adapter/codex"
)

// codexSessionEndTimeoutSec: Codex allows SessionEnd hooks at most 3 s.
const codexSessionEndTimeoutSec = 3

// connectCodex adds leftoff's hooks to Codex's hooks.json (same layout as
// Claude Code's settings, other hooks kept) and registers the MCP server
// with "codex mcp add".
func connectCodex(dir string, explicitDir bool, args []string) error {
	fs := flag.NewFlagSet("connect", flag.ContinueOnError)
	hooksFile := fs.String("hooks-file", "", "Codex hooks file to change (default $CODEX_HOME/hooks.json or ~/.codex/hooks.json)")
	noMCP := fs.Bool("no-mcp", false, "only add hooks; don't register the MCP server")
	if err := fs.Parse(args); err != nil {
		return err
	}
	path := *hooksFile
	if path == "" {
		p, err := codex.HooksFile()
		if err != nil {
			return err
		}
		path = p
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	exe, err := toolExecutable()
	if err != nil {
		return err
	}
	withDir := explicitDir || os.Getenv("LEFTOFF_DATA_DIR") != ""
	prefix := quoteArg(exe)
	if withDir {
		prefix += " -data-dir " + quoteArg(dir)
	}

	file, err := readSettings(path)
	if err != nil {
		return err
	}
	hooks, _ := file["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
	}
	for _, ev := range codex.Events {
		timeout := otherHookTimeoutSec
		switch ev {
		case "SessionStart":
			timeout = sessionStartTimeoutSec
		case "SessionEnd":
			timeout = codexSessionEndTimeoutSec
		}
		groups := withoutHooks(hooks[ev], codex.HookMarker)
		groups = append(groups, map[string]any{
			"hooks": []any{map[string]any{"type": "command", "command": prefix + codex.HookMarker + ev, "timeout": timeout}},
		})
		hooks[ev] = groups
	}
	file["hooks"] = hooks
	backup, err := writeSettings(path, file)
	if err != nil {
		return err
	}
	fmt.Println("hooks added to", path)
	if backup != "" {
		fmt.Println("previous hooks file saved as", backup)
	}
	if err := codex.RememberHooksFile(dir, path); err != nil {
		return err
	}
	fmt.Println("Codex asks you once to review new hooks: open /hooks in Codex and trust leftoff's")

	if *noMCP {
		return nil
	}
	mcpArgs := []string{"mcp", "add", mcpName, "--", exe}
	if withDir {
		mcpArgs = append(mcpArgs, "-data-dir", dir)
	}
	mcpArgs = append(mcpArgs, "mcp", "-tool", codex.Tool)
	cx, err := exec.LookPath("codex")
	if err != nil {
		fmt.Println("the codex command was not found; register the MCP server yourself with:")
		fmt.Printf("  codex mcp add %s -- %s mcp -tool %s\n", mcpName, prefix, codex.Tool)
		return nil
	}
	_ = exec.Command(cx, "mcp", "remove", mcpName).Run() // fine if it wasn't there
	if out, err := exec.Command(cx, mcpArgs...).CombinedOutput(); err != nil {
		return fmt.Errorf("registering the MCP server failed: %v: %s", err, out)
	}
	fmt.Println("MCP server registered with Codex as", mcpName)
	fmt.Println("restart Codex to start using leftoff")
	return nil
}

func disconnectCodex(dir string, args []string) error {
	fs := flag.NewFlagSet("disconnect", flag.ContinueOnError)
	hooksFile := fs.String("hooks-file", "", "Codex hooks file to change (default: the one connect used)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	path := *hooksFile
	if path == "" {
		p, err := codex.ConnectedHooksFile(dir)
		if err != nil {
			return err
		}
		path = p
	}
	file, err := readSettings(path)
	if err != nil {
		return err
	}
	before, _ := json.Marshal(file)
	if hooks, ok := file["hooks"].(map[string]any); ok {
		for ev, v := range hooks {
			groups := withoutHooks(v, codex.HookMarker)
			if len(groups) == 0 {
				delete(hooks, ev)
			} else {
				hooks[ev] = groups
			}
		}
		if len(hooks) == 0 {
			delete(file, "hooks")
		}
	}
	if after, _ := json.Marshal(file); string(after) != string(before) {
		if _, err := writeSettings(path, file); err != nil {
			return err
		}
		fmt.Println("hooks removed from", path)
	} else {
		fmt.Println("no leftoff hooks found in", path)
	}
	if err := codex.RememberHooksFile(dir, ""); err != nil {
		return err
	}
	if *hooksFile == "" {
		if cx, err := exec.LookPath("codex"); err == nil {
			if exec.Command(cx, "mcp", "remove", mcpName).Run() == nil {
				fmt.Println("MCP server removed from Codex")
			}
		}
	}
	return nil
}
