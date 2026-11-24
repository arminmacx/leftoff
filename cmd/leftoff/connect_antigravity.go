package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/arminmacx/leftoff-mem/internal/adapter/antigravity"
)

// connectAntigravity adds leftoff's named entry to agy's hooks file
// (keeping every other entry exactly as it was) and registers the MCP
// server with "agy mcp add".
func connectAntigravity(dir string, explicitDir bool, args []string) error {
	fs := flag.NewFlagSet("connect", flag.ContinueOnError)
	hooksFile := fs.String("hooks-file", "", "agy hooks file to change (default ~/.gemini/config/hooks.json)")
	noMCP := fs.Bool("no-mcp", false, "only add hooks; don't register the MCP server")
	if err := fs.Parse(args); err != nil {
		return err
	}
	path, err := antigravityHooksFile(*hooksFile)
	if err != nil {
		return err
	}
	if path, err = filepath.Abs(path); err != nil {
		return err
	}
	exe, err := executable()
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
	ours := map[string]any{}
	for _, ev := range antigravity.Events {
		timeout := otherHookTimeoutSec
		if ev == "SessionStart" {
			timeout = sessionStartTimeoutSec
		}
		handler := map[string]any{"type": "command", "command": prefix + antigravity.HookMarker + ev, "timeout": timeout}
		if antigravity.ToolEvents[ev] {
			ours[ev] = []any{map[string]any{"matcher": "", "hooks": []any{handler}}}
		} else {
			ours[ev] = []any{handler}
		}
	}
	file[antigravity.HookName] = ours
	backup, err := writeSettings(path, file)
	if err != nil {
		return err
	}
	fmt.Println("hooks added to", path)
	if backup != "" {
		fmt.Println("previous hooks file saved as", backup)
	}
	if err := antigravity.RememberHooksFile(dir, path); err != nil {
		return err
	}

	if *noMCP {
		return nil
	}
	mcpArgs := []string{"mcp", "add", mcpName, "--", exe}
	if withDir {
		mcpArgs = append(mcpArgs, "-data-dir", dir)
	}
	mcpArgs = append(mcpArgs, "mcp", "-tool", antigravity.Tool)
	agy, err := exec.LookPath("agy")
	if err != nil {
		fmt.Println("the agy command was not found; register the MCP server yourself with:")
		fmt.Printf("  agy mcp add %s -- %s mcp -tool %s\n", mcpName, prefix, antigravity.Tool)
		return nil
	}
	if out, err := exec.Command(agy, mcpArgs...).CombinedOutput(); err != nil {
		return fmt.Errorf("registering the MCP server failed: %v: %s", err, out)
	}
	fmt.Println("MCP server registered with Antigravity CLI as", mcpName)
	fmt.Println("restart agy to start using leftoff")
	return nil
}

func disconnectAntigravity(dir string, args []string) error {
	fs := flag.NewFlagSet("disconnect", flag.ContinueOnError)
	hooksFile := fs.String("hooks-file", "", "agy hooks file to change (default ~/.gemini/config/hooks.json)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	path := *hooksFile
	if path == "" {
		p, err := antigravity.ConnectedHooksFile(dir)
		if err != nil {
			return err
		}
		path = p
	}
	file, err := readSettings(path)
	if err != nil {
		return err
	}
	if _, ok := file[antigravity.HookName]; ok {
		delete(file, antigravity.HookName)
		if _, err := writeSettings(path, file); err != nil {
			return err
		}
		fmt.Println("hooks removed from", path)
	} else {
		fmt.Println("no leftoff hooks found in", path)
	}
	if err := antigravity.RememberHooksFile(dir, ""); err != nil {
		return err
	}
	if *hooksFile == "" {
		if agy, err := exec.LookPath("agy"); err == nil {
			if exec.Command(agy, "mcp", "remove", mcpName).Run() == nil {
				fmt.Println("MCP server removed from Antigravity CLI")
			}
		}
	}
	return nil
}

func antigravityHooksFile(flagValue string) (string, error) {
	if flagValue != "" {
		return flagValue, nil
	}
	return antigravity.HooksFile()
}
