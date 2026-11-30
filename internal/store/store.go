// Package store keeps notes in a single SQLite database and protects it
// against crashes and power loss (see SPEC.md §8.1).
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gofrs/flock"
	_ "modernc.org/sqlite" // registers the "sqlite" driver (pure Go)
)

// File and folder names inside the data folder.
const (
	DBFileName    = "leftoff.db"
	LockFileName  = "leftoff.lock"
	BackupDirName = "backups"
	QuarantineDir = "quarantine"
)

// PrivateFileMode: the database, the files SQLite keeps beside it (which
// take their mode from it) and snapshots are readable by their owner only,
// whatever the data folder's own mode.
const PrivateFileMode = 0o600

// chmodWarned: a refused mode change is logged once per run (a network
// share refuses every one); leftoff keeps trying on each file.
var chmodWarned atomic.Bool

// makePrivate sets PrivateFileMode on the files that exist.
func makePrivate(log *slog.Logger, paths ...string) {
	if runtime.GOOS == "windows" {
		return // the user folder's access list keeps them private; modes there are only read-only or not
	}
	for _, p := range paths {
		// Only when needed: a change of mode, even to the same one, marks
		// the file changed for backup tools that look at ctime.
		info, err := os.Stat(p)
		if err != nil || info.Mode().Perm()&^PrivateFileMode == 0 {
			continue // already private (a stricter mode the user chose stays)
		}
		if err := os.Chmod(p, info.Mode().Perm()&PrivateFileMode); err != nil && !errors.Is(err, os.ErrNotExist) && !chmodWarned.Swap(true) {
			log.Warn("a memory file couldn't be made private (logged once)", "file", p, "err", err)
		}
	}
}

// BusyTimeout is how long a connection waits for a lock held by another
// connection before giving up.
const BusyTimeout = 10 * time.Second

// LocalUserID is the single admin user every v1 install has. Every row
// carries a user ID so more users can be added later without a migration.
const LocalUserID int64 = 1

// ErrLocked means another leftoff process already owns the data folder.
var ErrLocked = errors.New("another leftoff process is already using this data folder")

// Options configures Open.
type Options struct {
	Dir    string       // data folder; created if missing
	Logger *slog.Logger // nil means slog.Default()
	Backup BackupPolicy // zero value means DefaultBackupPolicy
}

// Store is an open database plus its safety machinery.
type Store struct {
	db     *sql.DB
	dir    string
	path   string
	lock   *flock.Flock
	log    *slog.Logger
	policy BackupPolicy

	dirty    atomic.Bool // set after every committed write, cleared by a snapshot
	backupMu sync.Mutex  // one snapshot at a time
	recovery Recovery
	meaning  meaningVectors // search by meaning's vectors, while in use
}

// Recovery describes what Open had to repair, if anything.
type Recovery struct {
	Happened      bool      `json:"happened"`
	At            time.Time `json:"at,omitempty"`
	Reason        string    `json:"reason,omitempty"`
	QuarantinedTo string    `json:"quarantined_to,omitempty"`
	RestoredFrom  string    `json:"restored_from,omitempty"` // empty: no usable snapshot, started fresh
}

// CacheKiB is SQLite's page cache per connection. SQLite's default (2 MB)
// re-read the search index from disk on every search at 100k notes: a
// common word took 61 ms, 14 ms with this (SPEC.md §14). It fills only
// with pages that are read, so it stays below the database's size; at
// most database/sql's two idle connections keep theirs (16 MB, and only
// with a database over 8 MB).
const CacheKiB = 8192

// writeDSN opens the main database with durable settings. A plain path is
// used (not a file: URI) so folders with spaces work on every OS.
func writeDSN(path string) string {
	return path + fmt.Sprintf("?_pragma=busy_timeout(%d)", BusyTimeout.Milliseconds()) +
		"&_pragma=foreign_keys(1)" +
		fmt.Sprintf("&_pragma=cache_size(-%d)", CacheKiB) +
		"&_pragma=journal_mode(WAL)" +
		"&_pragma=synchronous(FULL)" +
		"&_pragma=fullfsync(1)" + // macOS: flush the drive cache too; ignored elsewhere
		"&_pragma=checkpoint_fullfsync(1)" +
		"&_txlock=immediate" // take the write lock at BEGIN, avoiding mid-transaction busy errors
}

// checkDSN opens a database only to inspect it.
func checkDSN(path string) string {
	return path + fmt.Sprintf("?_pragma=busy_timeout(%d)", BusyTimeout.Milliseconds())
}

// Open locks the data folder, verifies the database, repairs it from the
// newest good snapshot if it is corrupt, and applies schema upgrades.
func Open(ctx context.Context, opts Options) (*Store, error) {
	if opts.Dir == "" {
		return nil, errors.New("store: data folder not set")
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	policy := opts.Backup.withDefaults()
	if err := os.MkdirAll(filepath.Join(opts.Dir, BackupDirName), 0o700); err != nil {
		return nil, fmt.Errorf("store: create data folder: %w", err)
	}

	lock := flock.New(filepath.Join(opts.Dir, LockFileName))
	ok, err := lock.TryLock()
	if err != nil {
		return nil, fmt.Errorf("store: lock data folder: %w", err)
	}
	if !ok {
		return nil, ErrLocked
	}

	s := &Store{
		dir:    opts.Dir,
		path:   filepath.Join(opts.Dir, DBFileName),
		lock:   lock,
		log:    logger,
		policy: policy,
	}
	if err := s.open(ctx); err != nil {
		_ = lock.Unlock()
		return nil, err
	}
	return s, nil
}

func (s *Store) open(ctx context.Context) error {
	removeStaleTemps(filepath.Join(s.dir, BackupDirName))

	if _, err := os.Stat(s.path); err == nil {
		checkErr := quickCheck(ctx, s.path)
		if checkErr != nil {
			if !isCorruption(checkErr) {
				return fmt.Errorf("store: cannot read database (not repaired, files left untouched): %w", checkErr)
			}
			s.log.Error("database is damaged; restoring from snapshot", "err", checkErr)
			rec, err := s.repair(ctx, checkErr)
			if err != nil {
				return err
			}
			s.recovery = rec
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("store: stat database: %w", err)
	}

	if f, err := os.OpenFile(s.path, os.O_CREATE|os.O_RDONLY, PrivateFileMode); err == nil {
		f.Close() // a new database starts private
	}
	makePrivate(s.log, s.path, s.path+"-wal", s.path+"-shm")
	for _, d := range []string{BackupDirName, QuarantineDir} { // copies older versions left at 0644
		_ = filepath.WalkDir(filepath.Join(s.dir, d), func(p string, e fs.DirEntry, err error) error {
			if err == nil && e.Type().IsRegular() {
				makePrivate(s.log, p)
			}
			return nil
		})
	}
	db, err := sql.Open("sqlite", writeDSN(s.path))
	if err != nil {
		return fmt.Errorf("store: open database: %w", err)
	}
	var mode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil {
		db.Close()
		return fmt.Errorf("store: open database: %w", err)
	}
	if mode != "wal" {
		db.Close()
		return fmt.Errorf("store: database refused WAL mode (got %q)", mode)
	}
	s.db = db

	if err := s.migrate(ctx); err != nil {
		db.Close()
		return err
	}
	return nil
}

// Recovery reports what Open repaired. Happened is false on a normal start.
func (s *Store) Recovery() Recovery { return s.recovery }

// Dir returns the data folder.
func (s *Store) Dir() string { return s.dir }

// Close snapshots unsaved changes, writes everything from the WAL into the
// main file, closes the database and releases the folder lock.
func (s *Store) Close() error {
	s.dropMeaningVectors()
	var errs []error
	if s.db != nil {
		// Checkpoint before the snapshot: the checkpoint writes to the
		// database file, and doing it after would make the file look newer
		// than the snapshot, causing a needless snapshot on the next start.
		if _, err := s.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
			errs = append(errs, fmt.Errorf("checkpoint: %w", err))
		}
		if s.dirty.Load() {
			if _, err := s.Backup(context.Background()); err != nil {
				s.log.Error("snapshot at shutdown failed", "err", err)
			}
		}
		if err := s.db.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if err := s.lock.Unlock(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// markDirty records that data changed since the last snapshot.
func (s *Store) markDirty() { s.dirty.Store(true) }
