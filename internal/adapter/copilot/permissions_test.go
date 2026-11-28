package copilot

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var memoryTools = []string{"resume", "search", "get", "timeline"}

func readJSON(t *testing.T, file string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func approvalsAt(t *testing.T, file, location string) []any {
	t.Helper()
	loc := readJSON(t, file)["locations"].(map[string]any)[location].(map[string]any)
	return loc["tool_approvals"].([]any)
}

func TestApproveAddsOnceAndKeepsTheRest(t *testing.T) {
	file := filepath.Join(t.TempDir(), PermissionsFileName)
	// The user's own approvals and settings, in this folder and another.
	os.WriteFile(file, []byte(`{"locations":{"/p":{"tool_approvals":[{"kind":"commands","commandIdentifiers":["git:*"]}],"allowed_directories":["/data"]},
	"/other":{"tool_approvals":[{"kind":"mcp","serverName":"github","toolName":null}],"allowed_directories":[]}},"future_key":1}`), 0o600)
	changed, err := Approve(file, "/p", "leftoff", memoryTools)
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	if got := approvalsAt(t, file, "/p"); len(got) != 1+len(memoryTools) {
		t.Fatalf("approvals %v", got)
	}
	root := readJSON(t, file)
	if root["future_key"] != float64(1) || len(approvalsAt(t, file, "/other")) != 1 {
		t.Fatalf("other content changed: %v", root)
	}
	if dirs := root["locations"].(map[string]any)["/p"].(map[string]any)["allowed_directories"].([]any); len(dirs) != 1 {
		t.Fatalf("allowed directories changed: %v", dirs)
	}
	if changed, _ := Approve(file, "/p", "leftoff", memoryTools); changed {
		t.Fatal("approved twice")
	}
	// A new folder gets its own entry, with the fields Copilot expects.
	if changed, _ := Approve(file, "/new", "leftoff", memoryTools); !changed || len(approvalsAt(t, file, "/new")) != len(memoryTools) {
		t.Fatal("new folder not approved")
	}
	// Taking them out leaves the user's own approvals.
	if changed, err := RemoveApprovals(file, "leftoff", memoryTools); !changed || err != nil {
		t.Fatalf("remove: %v %v", changed, err)
	}
	if got := approvalsAt(t, file, "/p"); len(got) != 1 {
		t.Fatalf("after remove: %v", got)
	}
	if got := approvalsAt(t, file, "/other"); len(got) != 1 {
		t.Fatalf("other folder after remove: %v", got)
	}
}

func TestApproveLeavesAlone(t *testing.T) {
	dir := t.TempDir()
	// The user approved every leftoff tool already.
	all := filepath.Join(dir, "all.json")
	os.WriteFile(all, []byte(`{"locations":{"/p":{"tool_approvals":[{"kind":"mcp","serverName":"leftoff","toolName":null}],"allowed_directories":[]}}}`), 0o600)
	if changed, err := Approve(all, "/p", "leftoff", memoryTools); changed || err != nil {
		t.Fatalf("server-wide approval: %v %v", changed, err)
	}
	// A file leftoff can't read is never overwritten.
	broken := filepath.Join(dir, "broken.json")
	os.WriteFile(broken, []byte(`{"locations": {`), 0o600)
	if _, err := Approve(broken, "/p", "leftoff", memoryTools); err == nil {
		t.Fatal("broken file accepted")
	}
	if b, _ := os.ReadFile(broken); string(b) != `{"locations": {` {
		t.Fatalf("broken file changed: %q", b)
	}
	// No file: nothing to remove, nothing created.
	missing := filepath.Join(dir, "missing.json")
	if changed, err := RemoveApprovals(missing, "leftoff", memoryTools); changed || err != nil {
		t.Fatalf("remove from missing: %v %v", changed, err)
	}
	if _, err := os.Stat(missing); err == nil {
		t.Fatal("remove created a file")
	}
}

func TestLocation(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	os.MkdirAll(filepath.Join(repo, ".git"), 0o700)
	os.MkdirAll(filepath.Join(repo, "src", "pkg"), 0o700)
	if got := Location(filepath.Join(repo, "src", "pkg")); got != repo {
		t.Fatalf("inside a repo: %q", got)
	}
	// A linked worktree files its approvals under the main repository.
	wt := filepath.Join(root, "wt")
	os.MkdirAll(wt, 0o700)
	os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: "+filepath.ToSlash(filepath.Join(repo, ".git", "worktrees", "wt"))+"\n"), 0o600)
	if got := Location(wt); got != repo {
		t.Fatalf("worktree: %q", got)
	}
	plain := filepath.Join(root, "plain")
	os.MkdirAll(plain, 0o700)
	if got := Location(plain + string(filepath.Separator)); got != plain || strings.HasSuffix(got, string(filepath.Separator)) {
		t.Fatalf("plain folder: %q", got)
	}
}

func TestOwnMCPServer(t *testing.T) {
	home := t.TempDir()
	t.Setenv("COPILOT_HOME", home)
	data := t.TempDir()
	write := func(cfg string) {
		os.WriteFile(filepath.Join(home, MCPConfigFileName), []byte(cfg), 0o600)
	}
	if OwnMCPServer(data, "leftoff") {
		t.Fatal("no config file, yet owned")
	}
	write(`{"mcpServers":{"leftoff":{"type":"local","command":"/home/u/.local/bin/leftoff","args":["-data-dir","/x y","mcp","-tool","copilot-cli"],"tools":["*"]}}}`)
	if !OwnMCPServer(data, "leftoff") {
		t.Fatal("leftoff's own server not recognised")
	}
	write(`{"mcpServers":{"leftoff":{"command":"C:\\Users\\a\\AppData\\Local\\leftoff\\leftoffw.exe","args":["mcp","-tool","copilot-cli"]}}}`)
	if !OwnMCPServer(data, "leftoff") {
		t.Fatal("Windows server not recognised")
	}
	write(`{"mcpServers":{"leftoff":{"command":"npx","args":["-y","some-other-memory"]}}}`)
	if OwnMCPServer(data, "leftoff") {
		t.Fatal("another program under the name counted as leftoff")
	}
}

func TestLocationRelativeWorktree(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	os.MkdirAll(filepath.Join(repo, ".git", "worktrees", "wt"), 0o700)
	wt := filepath.Join(root, "wt")
	os.MkdirAll(wt, 0o700)
	os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: ../repo/.git/worktrees/wt\n"), 0o600)
	if got := Location(wt); got != repo {
		t.Fatalf("relative worktree: %q, want %q", got, repo)
	}
}

func TestApproveKeepsNumbersAndLinks(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "dotfiles", "permissions.json")
	os.MkdirAll(filepath.Dir(real), 0o700)
	os.WriteFile(real, []byte(`{"locations":{},"id":9007199254740993}`), 0o600)
	link := filepath.Join(dir, PermissionsFileName)
	if err := os.Symlink(real, link); err != nil {
		t.Skip("no symlinks here:", err)
	}
	if _, err := Approve(link, "/p", "leftoff", memoryTools); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the link was replaced by a file")
	}
	if b, _ := os.ReadFile(real); !strings.Contains(string(b), "9007199254740993") {
		t.Fatalf("number changed: %s", b)
	}
}

// Sessions starting together each add their folder; none is lost and the
// file stays valid.
func TestApproveTogether(t *testing.T) {
	file := filepath.Join(t.TempDir(), PermissionsFileName)
	const n = 8
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		go func(i int) {
			_, err := Approve(file, "/p"+string(rune('a'+i)), "leftoff", memoryTools)
			errs <- err
		}(i)
	}
	for i := 0; i < n; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if got := len(readJSON(t, file)["locations"].(map[string]any)); got != n {
		t.Fatalf("%d of %d folders kept", got, n)
	}
}
