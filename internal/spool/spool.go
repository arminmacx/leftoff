// Package spool is the durable hand-off between hooks and the helper
// (SPEC.md §5.3a). Hooks append lines; the helper claims and ingests batches.
package spool

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/arminmacx/leftoff/internal/event"
	"github.com/gofrs/flock"
)

// Folder and file names inside <data>/spool.
const (
	DirName    = "spool"
	activeName = "active.jsonl"
	lockName   = "spool.lock"
	pendingDir = "pending"
	doneDir    = "done"
	batchExt   = ".jsonl"
	stampFmt   = "20060102-150405.000000000"
)

// Limits.
const (
	// LockWait is how long an append waits for the spool lock. The helper
	// holds it only for a rename, so this is generous.
	LockWait = 2 * time.Second
	// MaxLineBytes caps one event line; adapters truncate long text first.
	MaxLineBytes = 256 << 10
	// DefaultMaxBytes caps the whole spool (active + pending).
	DefaultMaxBytes = 256 << 20
	// readBufferBytes is the starting line buffer when reading a batch.
	readBufferBytes = 64 << 10
)

// Spool is the spool folder of one data folder.
type Spool struct{ dir string }

// Open returns the spool under dataDir, creating its folders.
func Open(dataDir string) (*Spool, error) {
	dir := filepath.Join(dataDir, DirName)
	for _, d := range []string{dir, filepath.Join(dir, pendingDir), filepath.Join(dir, doneDir)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	return &Spool{dir: dir}, nil
}

// lock waits for the spool lock in the operating system's queue, so
// writers arriving together take turns. (Retrying a try-lock let one writer
// lose every round on Windows, where each append's disk sync is slow.)
func (s *Spool) lock(ctx context.Context) (*flock.Flock, error) {
	l := flock.New(filepath.Join(s.dir, lockName))
	ctx, cancel := context.WithTimeout(ctx, LockWait)
	defer cancel()
	got := make(chan error, 1)
	go func() { got <- l.Lock() }()
	select {
	case err := <-got:
		if err != nil {
			return nil, err
		}
		return l, nil
	case <-ctx.Done():
		// Gave up; release the lock should the wait still succeed.
		go func() {
			if <-got == nil {
				l.Unlock()
			}
		}()
		return nil, errors.New("spool: lock busy")
	}
}

// Append writes events as lines and syncs them to disk before returning.
func (s *Spool) Append(ctx context.Context, events ...event.Event) error {
	if len(events) == 0 {
		return nil
	}
	var buf bytes.Buffer
	for _, e := range events {
		e.V = event.Version
		line, err := json.Marshal(e)
		if err != nil {
			return err
		}
		if len(line) > MaxLineBytes {
			return fmt.Errorf("spool: event line is %d bytes; the limit is %d", len(line), MaxLineBytes)
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	l, err := s.lock(ctx)
	if err != nil {
		return err
	}
	defer l.Unlock()
	f, err := os.OpenFile(filepath.Join(s.dir, activeName), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Batch is a claimed file of events.
type Batch struct {
	Name string // file name, unique and sortable by time
	path string
}

// Claim moves the active file into pending (if it has content) and
// returns every pending batch, oldest first.
func (s *Spool) Claim(ctx context.Context) ([]Batch, error) {
	l, err := s.lock(ctx)
	if err != nil {
		return nil, err
	}
	active := filepath.Join(s.dir, activeName)
	if info, err := os.Stat(active); err == nil && info.Size() > 0 {
		name := time.Now().UTC().Format(stampFmt) + batchExt
		if err := os.Rename(active, filepath.Join(s.dir, pendingDir, name)); err != nil {
			l.Unlock()
			return nil, err
		}
		syncDir(s.dir)
		syncDir(filepath.Join(s.dir, pendingDir))
	}
	l.Unlock()
	return s.list(pendingDir)
}

// Empty reports whether nothing waits to be ingested or sent: no new
// events and no pending batches.
func (s *Spool) Empty() (bool, error) {
	if info, err := os.Stat(filepath.Join(s.dir, activeName)); err == nil && info.Size() > 0 {
		return false, nil
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	pending, err := s.list(pendingDir)
	return len(pending) == 0, err
}

func (s *Spool) list(sub string) ([]Batch, error) {
	entries, err := os.ReadDir(filepath.Join(s.dir, sub))
	if err != nil {
		return nil, err
	}
	var out []Batch
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), batchExt) {
			continue
		}
		out = append(out, Batch{Name: e.Name(), path: filepath.Join(s.dir, sub, e.Name())})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Read parses a batch. Lines that don't parse (a line torn by a power cut)
// are skipped and counted.
func (b Batch) Read() (events []event.Event, skipped int, err error) {
	f, err := os.Open(b.path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, readBufferBytes), MaxLineBytes+1)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var e event.Event
		if err := json.Unmarshal(line, &e); err != nil || e.Kind == "" {
			skipped++
			continue
		}
		events = append(events, e)
	}
	if err := sc.Err(); err != nil {
		return events, skipped, err
	}
	return events, skipped, nil
}

// Done moves an ingested batch to done/, where it stays for replay.
func (s *Spool) Done(b Batch) error {
	if err := os.Rename(b.path, filepath.Join(s.dir, doneDir, b.Name)); err != nil {
		return err
	}
	return syncDir(filepath.Join(s.dir, doneDir))
}

// Requeue moves done batches for which known returns false back to
// pending, so they are ingested again (after a restore). It returns how
// many were moved.
func (s *Spool) Requeue(known func(name string) (bool, error)) (int, error) {
	done, err := s.list(doneDir)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, b := range done {
		ok, err := known(b.Name)
		if err != nil {
			return n, err
		}
		if ok {
			continue
		}
		if err := os.Rename(b.path, filepath.Join(s.dir, pendingDir, b.Name)); err != nil {
			return n, err
		}
		n++
	}
	if n > 0 {
		syncDir(filepath.Join(s.dir, pendingDir))
	}
	return n, nil
}

// PruneDone deletes done batches older than keep.
func (s *Spool) PruneDone(keep time.Duration) error {
	done, err := s.list(doneDir)
	if err != nil {
		return err
	}
	cutoff := time.Now().UTC().Add(-keep)
	for _, b := range done {
		t, err := time.ParseInLocation(stampFmt, strings.TrimSuffix(b.Name, batchExt), time.UTC)
		if err == nil && t.Before(cutoff) {
			os.Remove(b.path)
		}
	}
	return nil
}

// EnforceCap deletes the oldest pending batches while active + pending is
// over maxBytes. It returns the names deleted.
func (s *Spool) EnforceCap(maxBytes int64) ([]string, error) {
	pending, err := s.list(pendingDir)
	if err != nil {
		return nil, err
	}
	var total int64
	sizes := make([]int64, len(pending))
	for i, b := range pending {
		if info, err := os.Stat(b.path); err == nil {
			sizes[i] = info.Size()
			total += sizes[i]
		}
	}
	if info, err := os.Stat(filepath.Join(s.dir, activeName)); err == nil {
		total += info.Size()
	}
	var dropped []string
	for i := 0; total > maxBytes && i < len(pending); i++ {
		if err := os.Remove(pending[i].path); err != nil {
			return dropped, err
		}
		total -= sizes[i]
		dropped = append(dropped, pending[i].Name)
	}
	return dropped, nil
}

func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
