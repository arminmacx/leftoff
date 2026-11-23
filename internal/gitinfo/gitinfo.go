// Package gitinfo reads small facts about a project's git state.
package gitinfo

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/arminmacx/leftoff-mem/internal/event"
)

// Timeout bounds every git call; a slow or huge repo must not delay a session start.
const Timeout = time.Second

// MaxChanged caps how many changed files are reported at the end of a turn.
const MaxChanged = 100

// Uncommitted lists changed and untracked files in dir (paths relative to
// the repository root), or nil if dir is not a git work tree, git is
// missing, or it takes too long.
func Uncommitted(dir string) []string {
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), Timeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "status", "--porcelain=v1", "--untracked-files=normal").Output()
	if err != nil {
		return nil
	}
	return parsePorcelain(string(out))
}

// Changed returns uncommitted files in dir with absolute paths and their
// modification times. Deleted files are left out (they have no time).
func Changed(dir string) []event.ChangedFile {
	files := Uncommitted(dir)
	if len(files) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), Timeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return nil
	}
	root := strings.TrimSpace(string(out))
	var changed []event.ChangedFile
	for _, f := range files {
		if len(changed) == MaxChanged {
			break
		}
		abs := filepath.Join(root, filepath.FromSlash(f))
		info, err := os.Stat(abs)
		if err != nil || info.IsDir() {
			continue
		}
		changed = append(changed, event.ChangedFile{Path: filepath.ToSlash(abs), ModTime: info.ModTime().UTC()})
	}
	return changed
}

func parsePorcelain(out string) []string {
	var files []string
	for _, line := range strings.Split(out, "\n") {
		if len(line) < 4 {
			continue
		}
		p := strings.TrimSpace(line[3:])
		if i := strings.Index(p, " -> "); i >= 0 { // renames: keep the new name
			p = p[i+4:]
		}
		files = append(files, strings.Trim(p, `"`))
	}
	return files
}
