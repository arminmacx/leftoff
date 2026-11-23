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
	// -z: NUL-separated and never quoted, so any file name works.
	// --untracked-files=all: files inside new folders are listed one by one.
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "status", "--porcelain=v1", "-z", "--untracked-files=all").Output()
	if err != nil {
		return nil
	}
	return parsePorcelainZ(string(out))
}

// MaxStatusEntries caps how many entries are read from git status (a repo
// with a huge unignored folder must not flood memory).
const MaxStatusEntries = 2000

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

// parsePorcelainZ reads "XY path\x00" entries; renames and copies are
// followed by the old path, which is skipped.
func parsePorcelainZ(out string) []string {
	var files []string
	fields := strings.Split(out, "\x00")
	for i := 0; i < len(fields) && len(files) < MaxStatusEntries; i++ {
		f := fields[i]
		if len(f) < 4 {
			continue
		}
		files = append(files, f[3:])
		if f[0] == 'R' || f[0] == 'C' {
			i++ // the old name follows
		}
	}
	return files
}
