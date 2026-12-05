// Package index reads a project into the code map: it lists the project's
// source files, reads the ones that changed since last time with the
// language parsers, and stores what they define and use. leftoff-index
// runs it; only that program links the parsers (SPEC.md, code map design).
package index

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/arminmacx/leftoff/internal/codemap"
	"github.com/arminmacx/leftoff/internal/codemap/extract"
	"github.com/arminmacx/leftoff/internal/gitinfo"
	"github.com/arminmacx/leftoff/internal/settings"
	"github.com/arminmacx/leftoff/internal/store"
)

// Limits on what is read.
const (
	MaxFileBytes = 1 << 20 // larger source files are nearly always generated
	BatchFiles   = 200     // files stored per transaction
	ListTimeout  = time.Minute
)

// skipDirs are folders a project's code doesn't live in (used when the
// project isn't a git repository; in one, .gitignore decides).
var skipDirs = map[string]bool{
	"node_modules": true, "vendor": true, "dist": true, "build": true, "target": true, "out": true,
	"bin": true, "obj": true, "venv": true, "__pycache__": true, "site-packages": true,
}

// ErrPrivate: the user chose not to record this folder.
var ErrPrivate = codemap.ErrPrivate

// Options say what to read.
type Options struct {
	DataDir string
	Root    string   // the project folder
	Files   []string // only these (an edit); nil reads the whole project
	By      codemap.Attribution
	Workers int // files read at once; 0 means half the processors
	// Progress, when set, is told how many files of how many are done.
	Progress func(done, total int)
}

// Stats say what a run did.
type Stats struct {
	Listed, Read, Unchanged, Removed, Skipped int
	Took                                      time.Duration
}

// Run reads the project into the code map in opts.DataDir.
func Run(ctx context.Context, opts Options) (Stats, error) {
	start := time.Now()
	var st Stats
	root, err := filepath.Abs(opts.Root)
	if err != nil {
		return st, err
	}
	prefs, err := settings.LoadWithServer(opts.DataDir) // with a paired server's private folders
	if err != nil {
		return st, fmt.Errorf("settings unreadable: %w", err)
	}
	if prefs.IsIgnored(root) {
		// Made private after it was read: its code map goes too. One never
		// read gets no code map file.
		if _, err := os.Stat(filepath.Join(opts.DataDir, codemap.FileName)); err == nil {
			if db, err := codemap.OpenToWrite(ctx, opts.DataDir); err == nil {
				err = db.DropProject(ctx, store.NormalizeProject(root))
				db.Close()
				if err != nil {
					return st, err
				}
			}
		}
		return st, ErrPrivate
	}
	db, err := codemap.OpenToWrite(ctx, opts.DataDir)
	if err != nil {
		return st, err
	}
	defer db.Close()
	pid, err := db.Project(ctx, store.NormalizeProject(root), root)
	if err != nil {
		return st, err
	}
	known, err := db.Files(ctx, pid)
	if err != nil {
		return st, err
	}
	record, err := db.Recorded(ctx, pid) // the first full read (of a language) isn't a change
	if err != nil {
		return st, err
	}

	sweep := opts.Files == nil
	var paths []string // relative, with /
	if sweep {
		if paths, err = list(ctx, root); err != nil {
			return st, err
		}
	} else {
		for _, f := range opts.Files {
			if !filepath.IsAbs(f) {
				f = filepath.Join(root, f)
			}
			rel, err := filepath.Rel(root, f)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				continue // not in this project
			}
			paths = append(paths, filepath.ToSlash(rel))
		}
	}

	// Which files to read, which are gone.
	type job struct {
		rel  string
		info fs.FileInfo
	}
	var jobs []job
	var removed []string
	listed := map[string]bool{}
	for _, rel := range paths {
		if extract.Language(rel) == "" {
			continue
		}
		abs := filepath.Join(root, filepath.FromSlash(rel))
		if prefs.IsIgnored(filepath.Dir(abs)) {
			continue
		}
		info, err := os.Stat(abs)
		if err != nil || !info.Mode().IsRegular() || info.Size() > MaxFileBytes {
			if _, had := known[rel]; had {
				removed = append(removed, rel)
			}
			continue
		}
		listed[rel] = true
		if k, had := known[rel]; had && k.Size == info.Size() && k.MtimeNs == info.ModTime().UnixNano() {
			st.Unchanged++
			if opts.By.Tool != "" { // a sweep read this session's edit first
				if err := db.Claim(ctx, pid, rel, opts.By, time.Now()); err != nil {
					return st, err
				}
			}
			continue
		}
		jobs = append(jobs, job{rel, info})
	}
	if sweep {
		gone := map[string]bool{}
		for _, rel := range removed {
			gone[rel] = true
		}
		for rel := range known {
			if !listed[rel] && !gone[rel] {
				removed = append(removed, rel)
			}
		}
	}
	st.Listed = len(listed)
	st.Removed = len(removed)
	total := len(jobs)
	if sweep {
		if err := db.SetProgress(ctx, pid, "indexing", 0, total); err != nil {
			return st, err
		}
	}

	// Read in parallel, store from here in batches.
	workers := opts.Workers
	if workers <= 0 {
		workers = max(1, runtime.NumCPU()/2)
	}
	in := make(chan job)
	out := make(chan result)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range in {
				out <- readFile(root, j.rel, j.info, known)
			}
		}()
	}
	go func() {
		defer close(in)
		for _, j := range jobs {
			select {
			case in <- j:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() { wg.Wait(); close(out) }()

	var batch []codemap.FileUpdate
	flush := func() error {
		if len(batch) == 0 && len(removed) == 0 {
			return nil
		}
		err := db.Apply(ctx, pid, batch, removed, record, opts.By, time.Now())
		batch, removed = batch[:0], nil
		return err
	}
	done := 0
	var firstErr error
	for r := range out {
		done++
		switch {
		case r.err != nil:
			st.Skipped++
		case r.touch:
			st.Unchanged++
			if err := db.Touch(ctx, pid, r.update.Path, r.update.State); err != nil && firstErr == nil {
				firstErr = err
			}
			if opts.By.Tool != "" { // a sweep read this session's edit first
				if err := db.Claim(ctx, pid, r.update.Path, opts.By, time.Now()); err != nil && firstErr == nil {
					firstErr = err
				}
			}
		default:
			st.Read++
			if r.update.Skipped != "" {
				st.Skipped++
			}
			batch = append(batch, r.update)
		}
		if len(batch) >= BatchFiles {
			if err := flush(); err != nil && firstErr == nil {
				firstErr = err
			}
			if sweep {
				db.SetProgress(ctx, pid, "indexing", done, total)
			}
			if opts.Progress != nil {
				opts.Progress(done, total)
			}
		}
	}
	if err := flush(); err != nil && firstErr == nil {
		firstErr = err
	}
	if firstErr == nil {
		firstErr = ctx.Err()
	}
	if firstErr == nil && sweep {
		firstErr = db.Finish(ctx, pid, head(ctx, root), goModule(root), jsPackages(root, paths, prefs), extract.Languages(), time.Now())
	}
	if opts.Progress != nil {
		opts.Progress(done, total)
	}
	st.Took = time.Since(start)
	return st, firstErr
}

// result is one file read.
type result struct {
	update codemap.FileUpdate
	touch  bool // the time changed, the contents didn't
	err    error
}

func readFile(root, rel string, info fs.FileInfo, known map[string]codemap.FileState) result {
	src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return result{err: err}
	}
	sum := sha256.Sum256(src)
	state := codemap.FileState{Size: int64(len(src)), MtimeNs: info.ModTime().UnixNano(), Hash: hex.EncodeToString(sum[:8])}
	u := codemap.FileUpdate{Path: rel, Lang: extract.Language(rel), State: state}
	if k, had := known[rel]; had && k.Hash == state.Hash {
		return result{update: u, touch: true}
	}
	if bytes.IndexByte(src, 0) >= 0 {
		u.Skipped = "binary"
		return result{update: u}
	}
	if strings.Contains(rel[strings.LastIndex(rel, "/")+1:], ".min.") {
		u.Skipped = "minified" // app.min.js: a build's output, its names shortened
		return result{update: u}
	}
	res, err := extract.File(rel, src)
	if err != nil {
		u.Skipped = err.Error()
		return result{update: u}
	}
	u.HasError = res.HasError
	for _, s := range res.Symbols {
		u.Symbols = append(u.Symbols, codemap.Symbol{Kind: s.Kind, Name: s.Name, Qname: s.Qname, Parent: s.Parent,
			StartLine: s.StartLine, EndLine: s.EndLine, Signature: s.Signature, Doc: s.Doc, Hash: s.BodyHash, Exported: s.Exported, Result: s.Result})
	}
	for _, r := range res.Refs {
		u.Refs = append(u.Refs, codemap.Ref{Kind: r.Kind, Name: r.Name, Qualifier: r.Qualifier, Alias: r.Alias, Recv: r.Recv, Line: r.Line})
	}
	return result{update: u}
}

// list returns the project's files, relative with /: in a git repository
// the tracked ones and new ones .gitignore doesn't exclude; elsewhere a
// walk that skips hidden and dependency folders.
func list(ctx context.Context, root string) ([]string, error) {
	lctx, cancel := context.WithTimeout(ctx, ListTimeout)
	defer cancel()
	if out, err := gitinfo.Git(lctx, root, "ls-files", "-z", "--cached", "--others", "--exclude-standard").Output(); err == nil {
		var files []string
		for _, f := range strings.Split(string(out), "\x00") {
			if f != "" {
				files = append(files, f)
			}
		}
		return files, nil
	}
	var files []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable: left out
		}
		if d.IsDir() {
			if p != root && (strings.HasPrefix(d.Name(), ".") || skipDirs[d.Name()]) {
				return filepath.SkipDir
			}
			return nil
		}
		if rel, err := filepath.Rel(root, p); err == nil {
			files = append(files, filepath.ToSlash(rel))
		}
		return lctx.Err()
	})
	return files, err
}

// goModule is the module path in the project's go.mod, "" without one.
func goModule(root string) string {
	data, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		if f := strings.Fields(line); len(f) >= 2 && f[0] == "module" {
			return strings.Trim(f[1], `"`)
		}
	}
	return ""
}

// jsPackages are the project's package.json files that name a package
// (paths: the project's files; dependencies' own aren't among them), and
// its configs' path maps.
// Those in private folders (prefs) are left out.
func jsPackages(root string, paths []string, prefs settings.Settings) []codemap.JSPackage {
	var out []codemap.JSPackage
	for _, p := range paths {
		if path.Base(p) != "package.json" || !ownPackage(p) {
			continue
		}
		f := filepath.Join(root, filepath.FromSlash(p))
		if prefs.IsIgnored(filepath.Dir(f)) {
			continue // a private folder: its files aren't read either
		}
		if info, err := os.Stat(f); err != nil || info.Size() > MaxFileBytes {
			continue
		}
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		if pkg, ok := codemap.ParsePackage(path.Dir(p), data); ok {
			out = append(out, pkg)
		}
	}
	// Path maps of tsconfig.json / jsconfig.json files (those in test
	// folders too: they serve the tests), with the configs they extend.
	read := func(rel string) ([]byte, bool) {
		f := filepath.Join(root, filepath.FromSlash(rel))
		if prefs.IsIgnored(filepath.Dir(f)) {
			return nil, false
		}
		if info, err := os.Stat(f); err != nil || info.Size() > MaxFileBytes {
			return nil, false
		}
		data, err := os.ReadFile(f)
		return data, err == nil
	}
	tsconfig := map[string]bool{} // folders with a tsconfig.json: it, not a jsconfig.json there, is their config
	for _, p := range paths {
		if path.Base(p) == "tsconfig.json" {
			tsconfig[path.Dir(p)] = true
		}
	}
	for _, p := range paths {
		if !codemap.IsJSConfig(p) || inDirs(p, notPackageDirs) || path.Base(p) != "tsconfig.json" && tsconfig[path.Dir(p)] {
			continue
		}
		if prefs.IsIgnored(filepath.Join(root, filepath.FromSlash(path.Dir(p)))) {
			continue // a private folder: not even its name is kept
		}
		out = append(out, codemap.ParseConfig(p, read)...)
	}
	return out
}

// inDirs: path p is in a folder named one of dirs.
func inDirs(p string, dirs map[string]bool) bool {
	for _, dir := range strings.Split(path.Dir(p), "/") {
		if dirs[dir] {
			return true
		}
	}
	return false
}

// notPackageDirs hold package.json files that aren't the project's
// packages: dependencies, and test fixtures that may borrow a real
// dependency's name (fixtures/react/package.json).
var notPackageDirs = map[string]bool{"node_modules": true, "fixtures": true, "__fixtures__": true, "__mocks__": true}

// ownPackage: package.json at p is one of the project's packages.
func ownPackage(p string) bool {
	if codemap.IsTestPath(p) {
		return false
	}
	for _, dir := range strings.Split(path.Dir(p), "/") {
		if notPackageDirs[dir] {
			return false
		}
	}
	return true
}

// head is the project's current git commit, "" outside git.
func head(ctx context.Context, root string) string {
	out, err := gitinfo.Git(ctx, root, "rev-parse", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
