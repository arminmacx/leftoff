package copilot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofrs/flock"
)

// Copilot CLI asks before every MCP tool call and has no setting that
// allows a tool everywhere: approvals are kept per location in
// permissions-config.json in its config folder (docs.github.com, Copilot
// CLI configuration directory reference). Verified with Copilot 1.0.115: an
// approval in that file skips the question, but only for sessions started
// after it was written; tool annotations (readOnlyHint) don't. So the
// session-start hook approves leftoff's read-only memory tools for the
// folder (the owner chose this, 2026-11-28); the next session there asks
// no more.

// PermissionsFileName is Copilot's file of saved approvals.
const PermissionsFileName = "permissions-config.json"

// PermissionsFile is the approvals file next to the hooks folder leftoff
// was connected in (both in Copilot's config folder).
func PermissionsFile(dataDir string) (string, error) {
	hooks, err := ConnectedHooksDir(dataDir)
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(hooks), PermissionsFileName), nil
}

// MCPConfigFileName is Copilot's file of MCP servers.
const MCPConfigFileName = "mcp-config.json"

// OwnMCPServer reports whether Copilot's MCP server called name (in the
// config folder of the hooks leftoff was connected in) is leftoff's own:
// leftoff's program with "mcp -tool copilot-cli", as `copilot mcp add`
// writes it. Only then are its tools approved; a server of another program
// under that name never is.
func OwnMCPServer(dataDir, name string) bool {
	hooks, err := ConnectedHooksDir(dataDir)
	if err != nil {
		return false
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(hooks), MCPConfigFileName))
	if err != nil {
		return false
	}
	var cfg struct {
		Servers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	if json.Unmarshal(data, &cfg) != nil {
		return false
	}
	s, ok := cfg.Servers[name]
	if !ok || len(s.Args) < 3 {
		return false
	}
	base := s.Command[strings.LastIndexAny(s.Command, `/\`)+1:] // either separator, whatever system wrote it
	base = strings.TrimSuffix(strings.ToLower(base), ".exe")
	tail := s.Args[len(s.Args)-3:]
	return (base == "leftoff" || base == "leftoffw") && tail[0] == "mcp" && tail[1] == "-tool" && tail[2] == Tool
}

// Location is the key Copilot files a folder's approvals under: the Git
// root (a linked worktree's main repository), else the folder itself.
func Location(dir string) string {
	dir = filepath.Clean(dir)
	for d := dir; ; {
		git := filepath.Join(d, ".git")
		if info, err := os.Stat(git); err == nil {
			if !info.IsDir() { // a worktree: "gitdir: <main>/.git/worktrees/<name>"
				if b, err := os.ReadFile(git); err == nil {
					target := filepath.FromSlash(strings.TrimSpace(strings.TrimPrefix(string(b), "gitdir:")))
					if !filepath.IsAbs(target) { // git worktree add --relative-paths
						target = filepath.Join(d, target)
					}
					target = filepath.ToSlash(filepath.Clean(target))
					if i := strings.Index(target, "/.git/worktrees/"); i > 0 {
						return filepath.Clean(filepath.FromSlash(target[:i]))
					}
				}
			}
			return d
		}
		parent := filepath.Dir(d)
		if parent == d {
			return dir
		}
		d = parent
	}
}

// Approve adds approvals for server's tools at location to the file, unless
// they (or the whole server) are approved there already. It reports
// whether it changed the file. A file it can't read as JSON is left alone.
func Approve(file, location, server string, tools []string) (bool, error) {
	file, unlock, err := lockPermissions(file)
	if err != nil {
		return false, err
	}
	defer unlock()
	root, mode, err := readPermissions(file)
	if err != nil {
		return false, err
	}
	locations, _ := root["locations"].(map[string]any)
	if locations == nil {
		locations = map[string]any{}
		root["locations"] = locations
	}
	loc, _ := locations[location].(map[string]any)
	if loc == nil {
		loc = map[string]any{"tool_approvals": []any{}, "allowed_directories": []any{}}
		locations[location] = loc
	}
	approvals, _ := loc["tool_approvals"].([]any)
	have := map[string]bool{}
	for _, a := range approvals {
		m, _ := a.(map[string]any)
		if m["kind"] != "mcp" || m["serverName"] != server {
			continue
		}
		if m["toolName"] == nil {
			return false, nil // every tool of the server is approved
		}
		if t, ok := m["toolName"].(string); ok {
			have[t] = true
		}
	}
	changed := false
	for _, t := range tools {
		if !have[t] {
			approvals = append(approvals, map[string]any{"kind": "mcp", "serverName": server, "toolName": t})
			changed = true
		}
	}
	if !changed {
		return false, nil
	}
	loc["tool_approvals"] = approvals
	return true, writePermissions(file, root, mode)
}

// RemoveApprovals takes the approvals Approve added for server's tools out
// of every location. It reports whether it changed the file.
func RemoveApprovals(file, server string, tools []string) (bool, error) {
	file, unlock, err := lockPermissions(file)
	if err != nil {
		return false, err
	}
	defer unlock()
	root, mode, err := readPermissions(file)
	if err != nil || len(root) == 0 {
		return false, err
	}
	ours := map[string]bool{}
	for _, t := range tools {
		ours[t] = true
	}
	changed := false
	locations, _ := root["locations"].(map[string]any)
	for _, l := range locations {
		loc, _ := l.(map[string]any)
		approvals, ok := loc["tool_approvals"].([]any)
		if !ok {
			continue
		}
		kept := approvals[:0:0]
		for _, a := range approvals {
			m, _ := a.(map[string]any)
			if t, ok := m["toolName"].(string); ok && m["kind"] == "mcp" && m["serverName"] == server && ours[t] {
				changed = true
				continue
			}
			kept = append(kept, a)
		}
		loc["tool_approvals"] = kept
	}
	if !changed {
		return false, nil
	}
	return true, writePermissions(file, root, mode)
}

// PermissionsLockWait bounds the wait for another leftoff changing the
// file at the same moment (two sessions starting together).
const PermissionsLockWait = 2 * time.Second

// lockPermissions resolves a linked file to its target (so a dotfiles link
// stays a link) and holds leftoff's lock on it until unlock.
func lockPermissions(file string) (string, func(), error) {
	if real, err := filepath.EvalSymlinks(file); err == nil {
		file = real
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return "", nil, err
	}
	l := flock.New(file + ".leftoff-lock")
	ctx, cancel := context.WithTimeout(context.Background(), PermissionsLockWait)
	defer cancel()
	ok, err := l.TryLockContext(ctx, 50*time.Millisecond)
	if err != nil || !ok {
		return "", nil, errors.Join(errors.New("another leftoff is changing "+file), err)
	}
	return file, func() { l.Unlock() }, nil
}

// readPermissions reads the file; a missing one is empty.
func readPermissions(file string) (map[string]any, os.FileMode, error) {
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]any{}, 0o600, nil
	}
	if err != nil {
		return nil, 0, err
	}
	var root map[string]any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber() // numbers are written back exactly
	if err := dec.Decode(&root); err != nil || root == nil {
		return nil, 0, errors.New(file + " isn't valid JSON; leftoff leaves it alone")
	}
	mode := os.FileMode(0o600)
	if info, err := os.Stat(file); err == nil {
		mode = info.Mode().Perm()
	}
	return root, mode, nil
}

// writePermissions replaces the file in one step.
func writePermissions(file string, root map[string]any, mode os.FileMode) error {
	data, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(file), filepath.Base(file)+".leftoff-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(append(data, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp, mode)
	}
	if err == nil {
		err = os.Rename(tmp, file)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}
