// Package gitinfo reads small facts about a project's git state.
package gitinfo

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/arminmacx/leftoff/internal/event"
	"github.com/arminmacx/leftoff/internal/proc"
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
	out, err := proc.Hide(exec.CommandContext(ctx, "git", "-C", dir, "status", "--porcelain=v1", "-z", "--untracked-files=all")).Output()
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
	out, err := proc.Hide(exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--show-toplevel")).Output()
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

// MaxCommitFiles caps the changed files read per commit.
const MaxCommitFiles = 50

// Commits returns up to max commits of dir's repository committed at or
// after since, newest first, with their changed files as absolute paths.
// nil if dir is not a git work tree, git is missing, or it takes too long.
func Commits(dir string, since time.Time, max int) []event.Commit {
	if info, err := os.Stat(dir); err != nil || !info.IsDir() || max <= 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), Timeout)
	defer cancel()
	root, err := proc.Hide(exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--show-toplevel")).Output()
	if err != nil {
		return nil
	}
	// Each commit: RS hash US committer-time US message US, then the
	// changed files, NUL-separated (-z).
	top := strings.TrimSpace(string(root))
	// From the repository root, with settings that would change the output
	// turned off: diff.relative would print paths relative to dir and drop
	// the rest; log.showSignature would mix gpg lines into the file lists.
	args := []string{"-c", "diff.relative=false", "-c", "log.showSignature=false", "-C", top, "log",
		"--max-count=" + strconv.Itoa(max), "--format=%x1e%H%x1f%ct%x1f%B%x1f", "--name-only", "-z", "--no-renames"}
	if !since.IsZero() {
		args = append(args, "--since=@"+strconv.FormatInt(since.Unix(), 10))
	}
	out, err := proc.Hide(exec.CommandContext(ctx, "git", args...)).Output()
	if err != nil {
		return nil
	}
	return parseLog(string(out), top)
}

func parseLog(out, root string) []event.Commit {
	var commits []event.Commit
	for _, rec := range strings.Split(out, "\x1e")[1:] {
		hash, rest, ok := strings.Cut(rec, "\x1f")
		if !ok {
			continue
		}
		ts, rest, ok := strings.Cut(rest, "\x1f")
		if !ok {
			continue
		}
		i := strings.LastIndex(rest, "\x1f")
		if i < 0 {
			continue
		}
		sec, err := strconv.ParseInt(ts, 10, 64)
		if err != nil || len(hash) < 7 {
			continue
		}
		c := event.Commit{Hash: hash, At: time.Unix(sec, 0).UTC(), Message: strings.TrimSpace(rest[:i])}
		for _, f := range strings.Split(rest[i+1:], "\x00") {
			f = strings.TrimPrefix(f, "\n") // the newline git writes after the format
			if f == "" || len(c.Files) == MaxCommitFiles {
				continue
			}
			c.Files = append(c.Files, filepath.ToSlash(filepath.Join(root, filepath.FromSlash(f))))
		}
		commits = append(commits, c)
	}
	return commits
}
