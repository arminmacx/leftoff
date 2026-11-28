package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/arminmacx/leftoff/internal/adapter/copilot"
)

// connectCopilot writes leftoff's own hooks file into Copilot CLI's hooks
// folder (leaving the user's other hook files alone) and registers the MCP
// server with "copilot mcp add".
func connectCopilot(dir string, explicitDir bool, args []string) error {
	fs := flag.NewFlagSet("connect", flag.ContinueOnError)
	hooksDir := fs.String("hooks-dir", "", "Copilot CLI hooks folder (default $COPILOT_HOME/hooks or ~/.copilot/hooks)")
	noMCP := fs.Bool("no-mcp", false, "only add hooks; don't register the MCP server")
	if err := fs.Parse(args); err != nil {
		return err
	}
	hdir := *hooksDir
	if hdir == "" {
		d, err := copilot.HooksDir()
		if err != nil {
			return err
		}
		hdir = d
	}
	hdir, err := filepath.Abs(hdir)
	if err != nil {
		return err
	}
	exe, err := toolExecutable()
	if err != nil {
		return err
	}
	withDir := explicitDir || os.Getenv("LEFTOFF_DATA_DIR") != ""
	prefix := quoteArg(exe)
	psPrefix := "& " + psQuote(exe) // Windows runs the "powershell" command
	if withDir {
		prefix += " -data-dir " + quoteArg(dir)
		psPrefix += " -data-dir " + psQuote(dir)
	}

	hooks := map[string]any{}
	for _, ev := range copilot.Events {
		timeout := otherHookTimeoutSec
		if ev == "sessionStart" {
			timeout = sessionStartTimeoutSec
		}
		// Copilot CLI runs "bash" on macOS and Linux and "powershell" on
		// Windows (docs.github.com hooks reference, SPEC.md §5.3d).
		hooks[ev] = []any{map[string]any{"type": "command", "bash": prefix + copilot.HookMarker + ev,
			"powershell": psPrefix + copilot.HookMarker + ev, "timeoutSec": timeout}}
	}
	data, err := json.MarshalIndent(map[string]any{"version": 1, "hooks": hooks}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(hdir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(hdir, copilot.HooksFileName)
	tmp := path + ".leftoff-tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	fmt.Println("hooks written to", path)
	if err := copilot.RememberHooksDir(dir, hdir); err != nil {
		return err
	}

	if *noMCP {
		return nil
	}
	mcpArgs := []string{exe}
	if withDir {
		mcpArgs = append(mcpArgs, "-data-dir", dir)
	}
	mcpArgs = append(mcpArgs, "mcp", "-tool", copilot.Tool)
	cp, err := exec.LookPath("copilot")
	if err != nil {
		fmt.Println("the copilot command was not found; register the MCP server yourself with:")
		fmt.Printf("  copilot mcp add %s -- %s mcp -tool %s\n", mcpName, prefix, copilot.Tool)
		return nil
	}
	_ = exec.Command(cp, "mcp", "remove", mcpName).Run() // fine if it wasn't there
	if out, err := exec.Command(cp, append([]string{"mcp", "add", mcpName, "--"}, mcpArgs...)...).CombinedOutput(); err != nil {
		return fmt.Errorf("registering the MCP server failed: %v: %s", err, out)
	}
	fmt.Println("MCP server registered with Copilot CLI as", mcpName)
	fmt.Println("restart Copilot CLI to start using leftoff")
	return nil
}

// approveCopilotTools approves leftoff's read-only memory tools in Copilot
// for folder, so sessions there stop asking (copilot.Approve), when the MCP
// server Copilot knows as leftoff's is really leftoff.
func approveCopilotTools(dataDir, folder string) error {
	if !copilot.OwnMCPServer(dataDir, mcpName) {
		return nil
	}
	file, err := copilot.PermissionsFile(dataDir)
	if err != nil {
		return err
	}
	_, err = copilot.Approve(file, copilot.Location(folder), mcpName, readOnlyMCPTools)
	return err
}

func disconnectCopilot(dir string, args []string) error {
	fs := flag.NewFlagSet("disconnect", flag.ContinueOnError)
	hooksDir := fs.String("hooks-dir", "", "Copilot CLI hooks folder (default $COPILOT_HOME/hooks or ~/.copilot/hooks)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	hdir := *hooksDir
	if hdir == "" {
		d, err := copilot.ConnectedHooksDir(dir)
		if err != nil {
			return err
		}
		hdir = d
	}
	path := filepath.Join(hdir, copilot.HooksFileName)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	perms := filepath.Join(filepath.Dir(hdir), copilot.PermissionsFileName)
	if changed, err := copilot.RemoveApprovals(perms, mcpName, readOnlyMCPTools); err != nil {
		fmt.Println("couldn't take leftoff's approvals out of", perms+":", err)
	} else if changed {
		fmt.Println("leftoff's tool approvals removed from", perms)
	}
	if err := copilot.RememberHooksDir(dir, ""); err != nil {
		return err
	}
	fmt.Println("hooks removed from", hdir)
	if *hooksDir == "" {
		if cp, err := exec.LookPath("copilot"); err == nil {
			if exec.Command(cp, "mcp", "remove", mcpName).Run() == nil {
				fmt.Println("MCP server removed from Copilot CLI")
			}
		}
	}
	return nil
}
