// Package run starts leftoff-index, the program that reads code into the
// code map: the helper's Runner after a session starts (the whole
// project, only what changed) and after an AI tool edits files (just
// those, credited to that session); the memory tools wait for it to make
// sure an answer comes from the files as they are now (SPEC.md, code map
// design). leftoff-index sits next to leftoff; without it there is no code
// map and nothing here does anything.
package run

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/arminmacx/leftoff/internal/codemap"
	"github.com/arminmacx/leftoff/internal/event"
	"github.com/arminmacx/leftoff/internal/proc"
)

// Timing of the helper's indexing.
const (
	EditSettle   = 2 * time.Second  // edits are read once no new one came for this long
	SweepEvery   = time.Minute      // a project is swept at most this often
	RunTimeout   = 30 * time.Minute // one leftoff-index run, a large first read included
	RefreshLimit = 15 * time.Second // a memory tool waits this long for files to be read
)

// leftoff-index's exit codes beyond 0 (done) and 1 (failed).
const (
	ExitPrivate = 3 // the folder is private
	ExitBusy    = 4 // -no-wait, and another leftoff-index is writing
)

// ErrMissing: leftoff-index isn't installed next to leftoff.
var ErrMissing = errors.New("leftoff-index isn't installed next to leftoff")

// Exe is leftoff-index's path, next to the running leftoff.
func Exe() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return "", err
	}
	name := "leftoff-index"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	p := filepath.Join(filepath.Dir(exe), name)
	if _, err := os.Stat(p); err != nil {
		return "", ErrMissing
	}
	return p, nil
}

// Index runs leftoff-index for the project at root and waits: files (an
// edit, credited to by) or, with none, the whole project.
func Index(ctx context.Context, dataDir, root string, files []string, by codemap.Attribution) error {
	exe, err := Exe()
	if err != nil {
		return err
	}
	return index(ctx, exe, dataDir, root, files, by, false)
}

// ErrBusy: another leftoff-index is writing the code map.
var ErrBusy = errors.New("the code map is being written by another leftoff-index")

// Refresh reads what changed in the project, unless another leftoff-index
// is writing the code map: then it returns ErrBusy at once (a memory tool
// mustn't wait for a long first read).
func Refresh(ctx context.Context, dataDir, root string) error {
	exe, err := Exe()
	if err != nil {
		return err
	}
	return index(ctx, exe, dataDir, root, nil, codemap.Attribution{}, true)
}

func index(ctx context.Context, exe, dataDir, root string, files []string, by codemap.Attribution, noWait bool) error {
	args := []string{"-data-dir", dataDir, "-project", root}
	if noWait {
		args = append(args, "-no-wait")
	}
	if by.Tool != "" {
		args = append(args, "-tool", by.Tool, "-session", by.Session)
	}
	args = append(args, files...)
	cmd := proc.Hide(exec.CommandContext(ctx, exe, args...))
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == ExitPrivate {
		return codemap.ErrPrivate
	}
	if errors.As(err, &exit) && exit.ExitCode() == ExitBusy {
		return ErrBusy
	}
	if err != nil {
		return fmt.Errorf("leftoff-index: %v: %s", err, strings.TrimSpace(out.String()))
	}
	return nil
}

// Runner reads code in the helper's background as sessions start and AI
// tools edit files. One leftoff-index runs at a time.
type Runner struct {
	dataDir string
	exe     string // leftoff-index
	log     *slog.Logger

	mu      sync.Mutex
	work    map[string]*work // by project folder
	swept   map[string]time.Time
	lastAt  time.Time // the newest event noted
	wake    chan struct{}
	enabled bool
}

// work is what waits to be read in one project.
type work struct {
	sweep bool
	files map[string]codemap.Attribution // by path; the latest edit's session
}

// NewRunner returns a Runner for the data folder; without leftoff-index it
// does nothing.
func NewRunner(dataDir string, log *slog.Logger) *Runner {
	exe, err := Exe()
	return newRunner(dataDir, exe, log, err == nil)
}

func newRunner(dataDir, exe string, log *slog.Logger, enabled bool) *Runner {
	return &Runner{dataDir: dataDir, exe: exe, log: log, work: map[string]*work{}, swept: map[string]time.Time{},
		wake: make(chan struct{}, 1), enabled: enabled}
}

// Note takes captured events: a session start asks for a sweep of its
// project, a file edit for that file. It never waits.
func (r *Runner) Note(evs []event.Event) {
	if !r.enabled {
		return
	}
	r.mu.Lock()
	noted := false
	for _, e := range evs {
		if e.Project == "" {
			continue
		}
		switch e.Kind {
		case event.SessionStart:
			r.workFor(e.Project).sweep = true
		case event.FileEdit:
			if e.Path == "" {
				continue
			}
			p := e.Path
			if !filepath.IsAbs(p) {
				p = filepath.Join(e.Project, p)
			}
			r.workFor(e.Project).files[p] = codemap.Attribution{Tool: e.Tool, Session: e.Session}
		default:
			continue
		}
		noted = true
	}
	if noted {
		r.lastAt = time.Now()
	}
	r.mu.Unlock()
	if noted {
		select {
		case r.wake <- struct{}{}:
		default:
		}
	}
}

func (r *Runner) workFor(project string) *work {
	w := r.work[project]
	if w == nil {
		w = &work{files: map[string]codemap.Attribution{}}
		r.work[project] = w
	}
	return w
}

// Run reads what was noted until ctx ends.
func (r *Runner) Run(ctx context.Context) {
	if !r.enabled {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.wake:
		}
		// Let a burst of edits settle.
		for {
			r.mu.Lock()
			wait := EditSettle - time.Since(r.lastAt)
			r.mu.Unlock()
			if wait <= 0 {
				break
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		}
		r.mu.Lock()
		todo := r.work
		r.work = map[string]*work{}
		r.mu.Unlock()
		roots := make([]string, 0, len(todo))
		for root := range todo {
			roots = append(roots, root)
		}
		sort.Strings(roots)
		for _, root := range roots {
			r.runProject(ctx, root, todo[root])
		}
	}
}

func (r *Runner) runProject(ctx context.Context, root string, w *work) {
	ctx, cancel := context.WithTimeout(ctx, RunTimeout)
	defer cancel()
	// Edits first, credited to their sessions, so a sweep doesn't take
	// them as changes from outside.
	bySession := map[codemap.Attribution][]string{}
	for p, by := range w.files {
		bySession[by] = append(bySession[by], p)
	}
	for by, files := range bySession {
		sort.Strings(files)
		if err := index(ctx, r.exe, r.dataDir, root, files, by, false); err != nil && !errors.Is(err, codemap.ErrPrivate) {
			r.log.Warn("code map: reading edited files failed", "project", root, "err", err)
		}
	}
	if !w.sweep {
		return
	}
	r.mu.Lock()
	recent := time.Since(r.swept[root]) < SweepEvery
	if !recent {
		r.swept[root] = time.Now()
	}
	r.mu.Unlock()
	if recent {
		return
	}
	if err := index(ctx, r.exe, r.dataDir, root, nil, codemap.Attribution{}, false); err != nil && !errors.Is(err, codemap.ErrPrivate) {
		r.log.Warn("code map: reading the project failed", "project", root, "err", err)
	}
}
