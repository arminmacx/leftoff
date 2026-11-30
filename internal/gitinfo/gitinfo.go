// Package gitinfo reads small facts about a project's git state.
package gitinfo

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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

// Git runs git in dir with the given arguments. A repository's own
// settings and hooks can name programs that git then starts; leftoff reads
// repositories it didn't make, so it keeps git from starting them:
// GIT_OPTIONAL_LOCKS=0 (git's --no-optional-locks, as a variable older
// gits ignore) keeps git from rewriting the index, which runs the
// post-index-change hook, and from holding its lock; an empty core.fsmonitor switches the file
// monitor off (an empty value also means off to gits older than 2.36,
// which would run a program named "false"); GIT_NO_LAZY_FETCH stops a
// partial clone from fetching what's missing, which would run the
// repository's fetch command and reach the network (git 2.45 and later;
// older gits ignore it). Variables that point git at another repository
// (GIT_DIR and the like, set when leftoff was started from git) are
// dropped, so dir is the repository read. One kind is left:
// git status runs the content filters a repository names (clean command)
// on files whose times changed, as every git client does there, including
// the AI tool's own; switching them off would show unchanged files as
// edited (SPEC.md §5.5).
func Git(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.fsmonitor=", "-C", dir}, args...)...)
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); !repoLocators[strings.ToUpper(name)] {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_OPTIONAL_LOCKS=0", "GIT_NO_LAZY_FETCH=1")
	return proc.Hide(cmd)
}

// repoLocators are the variables that make git read another repository,
// index or object store than the one in dir.
var repoLocators = map[string]bool{
	"GIT_DIR": true, "GIT_WORK_TREE": true, "GIT_INDEX_FILE": true, "GIT_COMMON_DIR": true,
	"GIT_OBJECT_DIRECTORY": true, "GIT_ALTERNATE_OBJECT_DIRECTORIES": true, "GIT_NAMESPACE": true,
}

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
	// --ignore-submodules=dirty: a submodule is a repository of its own,
	// with its own settings; git still sees it moved to another commit (by
	// reading its refs) but doesn't look inside its files, so work not yet
	// committed inside a submodule isn't listed.
	cmd := Git(ctx, dir, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignore-submodules=dirty")
	out, err := cmd.Output()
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
	out, err := Git(ctx, dir, "rev-parse", "--show-toplevel").Output()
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
	root, err := Git(ctx, dir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return nil
	}
	// Each commit: RS hash US committer-time US message US, then the
	// changed files, NUL-separated (-z).
	top := strings.TrimSpace(string(root))
	// From the repository root, with settings that would change the output
	// turned off: diff.relative would print paths relative to dir and drop
	// the rest; log.showSignature would mix gpg lines into the file lists.
	args := []string{"-c", "diff.relative=false", "-c", "log.showSignature=false", "log",
		"--max-count=" + strconv.Itoa(max), "--format=%x1e%H%x1f%ct%x1f%B%x1f", "--name-only", "-z", "--no-renames"}
	if !since.IsZero() {
		args = append(args, "--since=@"+strconv.FormatInt(since.Unix(), 10))
	}
	out, err := Git(ctx, top, args...).Output()
	if err != nil && ctx.Err() == nil {
		// A partial clone may lack the trees the file lists need (and
		// leftoff doesn't fetch them): the commits still count, without
		// files. Its own time limit: the first try used some of this one.
		ctx2, cancel2 := context.WithTimeout(context.Background(), Timeout)
		defer cancel2()
		if Git(ctx2, top, "config", "--get-regexp", `^(extensions\.partialclone|remote\..*\.promisor)$`).Run() == nil {
			noFiles := slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == "--name-only" })
			out, err = Git(ctx2, top, noFiles...).Output()
		}
	}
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
