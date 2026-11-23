// Package current remembers which session of a tool is running in a
// project, so the MCP server (which isn't told the session ID) can tell the
// current session apart from the previous one.
package current

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
)

const dirName = "current"

func file(dataDir, tool, project string) string {
	sum := sha256.Sum256([]byte(tool + "\x00" + project))
	return filepath.Join(dataDir, dirName, hex.EncodeToString(sum[:16]))
}

// Set records session as the running session of tool in project. The last
// session to start wins when several run in the same project.
func Set(dataDir, tool, project, session string) error {
	path := file(dataDir, tool, project)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(session), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Get returns the recorded running session, or "".
func Get(dataDir, tool, project string) string {
	b, err := os.ReadFile(file(dataDir, tool, project))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
