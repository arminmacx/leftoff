// Command leftoff-index reads a project's code into leftoff's code map.
// leftoff's helper starts it when there is something to read and it exits
// when done; it links the language parsers, so leftoff itself doesn't.
// The grammars are in the parsers folder next to it (SPEC.md, code map
// design).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"github.com/gofrs/flock"

	"github.com/arminmacx/leftoff/internal/codemap"
	"github.com/arminmacx/leftoff/internal/codemap/index"
	"github.com/arminmacx/leftoff/internal/paths"
)

var version = "dev"

// MemoryLimit is the heap size the Go runtime collects at, unless GOMEMLIMIT
// says otherwise: big projects measured 150-300 MB without it.
const MemoryLimit = 256 << 20

// LockWait is how long a run waits for another to finish writing.
const LockWait = 2 * time.Minute

// blobDirVar is where the parser library looks for grammar files.
const blobDirVar = "GOTREESITTER_GRAMMAR_BLOB_DIR"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "leftoff-index:", err)
		if errors.Is(err, index.ErrPrivate) {
			os.Exit(3)
		}
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("leftoff-index", flag.ContinueOnError)
	dataDir := fs.String("data-dir", "", "leftoff's data folder (default: the usual one)")
	project := fs.String("project", "", "the project folder to read")
	tool := fs.String("tool", "", "the AI tool whose edit this is")
	session := fs.String("session", "", "the AI session whose edit this is")
	workers := fs.Int("workers", 0, "files read at once (default: half the processors)")
	showVersion := fs.Bool("version", false, "print the version")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: leftoff-index -project <folder> [file ...]\n\nWith no files, reads every changed file of the project; with files, only those.")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *showVersion {
		fmt.Println("leftoff-index", version)
		return nil
	}
	if *project == "" {
		fs.Usage()
		return errors.New("-project is required")
	}
	if *dataDir == "" {
		d, err := paths.DataDir()
		if err != nil {
			return err
		}
		*dataDir = d
	}
	if os.Getenv(blobDirVar) == "" {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		if exe, err = filepath.EvalSymlinks(exe); err != nil {
			return err
		}
		os.Setenv(blobDirVar, filepath.Join(filepath.Dir(exe), "parsers"))
	}
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(MemoryLimit)
	}
	lowerPriority()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	// One writer at a time: an edit's run waits for a running sweep.
	lock := flock.New(filepath.Join(*dataDir, codemap.FileName+".lock"))
	lctx, cancel := context.WithTimeout(ctx, LockWait)
	ok, err := lock.TryLockContext(lctx, 200*time.Millisecond)
	cancel()
	if err != nil || !ok {
		return fmt.Errorf("another leftoff-index is still writing the code map (%v)", err)
	}
	defer lock.Unlock()

	opts := index.Options{
		DataDir: *dataDir,
		Root:    *project,
		Files:   fs.Args(),
		By:      codemap.Attribution{Tool: *tool, Session: *session},
		Workers: *workers,
	}
	if len(opts.Files) == 0 {
		opts.Files = nil // the whole project
	}
	st, err := index.Run(ctx, opts)
	if err != nil {
		return err
	}
	fmt.Printf("%d files: %d read, %d unchanged, %d removed, %d skipped, in %s\n",
		st.Listed, st.Read, st.Unchanged, st.Removed, st.Skipped, strings.TrimSpace(st.Took.Round(time.Millisecond).String()))
	return nil
}
