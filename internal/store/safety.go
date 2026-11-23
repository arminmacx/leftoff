package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/gofrs/flock"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// sidecarSuffixes are the files SQLite keeps next to a WAL database. They
// belong to the main file and must always move together with it: pairing a
// database with someone else's WAL corrupts it.
var sidecarSuffixes = []string{"-wal", "-shm"}

// CheckFailedError is returned when SQLite's own consistency check reports
// problems.
type CheckFailedError struct{ Details []string }

func (e *CheckFailedError) Error() string {
	return "consistency check failed: " + strings.Join(e.Details, "; ")
}

// isCorruption tells real damage apart from errors such as missing
// permissions or a full disk, which must never trigger a repair.
func isCorruption(err error) bool {
	var cf *CheckFailedError
	if errors.As(err, &cf) {
		return true
	}
	var se *sqlite.Error
	if errors.As(err, &se) {
		switch se.Code() & 0xff {
		case sqlite3.SQLITE_CORRUPT, sqlite3.SQLITE_NOTADB:
			return true
		}
	}
	return false
}

// quickCheck runs SQLite's fast consistency check on the file.
func quickCheck(ctx context.Context, path string) error {
	return runCheck(ctx, path, "PRAGMA quick_check")
}

// integrityCheck runs SQLite's full consistency check on an existing
// database file. It refuses missing, empty and non-SQLite files first:
// opening a missing path would create an empty database that passes the
// check, which must never be mistaken for a good snapshot.
func integrityCheck(ctx context.Context, path string) error {
	if err := requireDatabaseFile(path); err != nil {
		return err
	}
	return runCheck(ctx, path, "PRAGMA integrity_check")
}

// sqliteMagic starts every SQLite database file.
const sqliteMagic = "SQLite format 3\x00"

func requireDatabaseFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	header := make([]byte, len(sqliteMagic))
	if _, err := io.ReadFull(f, header); err != nil || string(header) != sqliteMagic {
		return &CheckFailedError{Details: []string{path + " is not a SQLite database"}}
	}
	return nil
}

func runCheck(ctx context.Context, path, pragma string) error {
	db, err := sql.Open("sqlite", checkDSN(path))
	if err != nil {
		return err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, pragma)
	if err != nil {
		return err
	}
	defer rows.Close()
	var details []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return err
		}
		if line != "ok" {
			details = append(details, line)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(details) > 0 {
		return &CheckFailedError{Details: details}
	}
	return nil
}

// Check runs the full consistency check on the database in dir without
// changing anything. It is safe while leftoff is running.
func Check(ctx context.Context, dir string) error {
	path := filepath.Join(dir, DBFileName)
	if _, err := os.Stat(path); err != nil {
		return err
	}
	return integrityCheck(ctx, path)
}

// repair moves the damaged files aside and restores the newest snapshot that
// passes a full check. With no usable snapshot, the next open starts empty;
// the damaged files stay in quarantine either way.
func (s *Store) repair(ctx context.Context, cause error) (Recovery, error) {
	now := time.Now().UTC()
	qdir, err := quarantine(s.path, filepath.Join(s.dir, QuarantineDir), now)
	if err != nil {
		return Recovery{}, fmt.Errorf("store: move damaged database aside: %w", err)
	}
	rec := Recovery{Happened: true, At: now, Reason: cause.Error(), QuarantinedTo: qdir}

	snaps, err := ListBackups(s.dir)
	if err != nil {
		return rec, fmt.Errorf("store: list snapshots: %w", err)
	}
	for _, snap := range snaps {
		if err := integrityCheck(ctx, snap.Path); err != nil {
			s.log.Warn("snapshot failed its check; trying an older one", "snapshot", snap.Path, "err", err)
			continue
		}
		if err := installDatabase(snap.Path, s.path); err != nil {
			// Put the damaged files back so the next start tries again
			// instead of starting empty.
			if uerr := unquarantine(qdir, s.path); uerr != nil {
				return rec, fmt.Errorf("store: restore snapshot: %w (damaged files remain in %s: %v)", err, qdir, uerr)
			}
			return Recovery{}, fmt.Errorf("store: restore snapshot failed, database left as it was: %w", err)
		}
		rec.RestoredFrom = snap.Path
		s.log.Warn("database restored from snapshot", "snapshot", snap.Path, "taken", snap.Time, "quarantine", qdir)
		return rec, nil
	}
	s.log.Error("no usable snapshot; starting with an empty database", "quarantine", qdir)
	return rec, nil
}

// RestoreSnapshot replaces the database in dir with snapshot. leftoff must
// not be running. The current database is moved to quarantine, not deleted.
// It returns where the old files went ("" if there was no database).
func RestoreSnapshot(ctx context.Context, dir, snapshot string) (string, error) {
	lock := flock.New(filepath.Join(dir, LockFileName))
	ok, err := lock.TryLock()
	if err != nil {
		return "", fmt.Errorf("store: lock data folder: %w", err)
	}
	if !ok {
		return "", ErrLocked
	}
	defer lock.Unlock()

	path := filepath.Join(dir, DBFileName)
	if isDatabaseOrSidecar(snapshot, path) {
		return "", fmt.Errorf("store: %s is the live database itself, not a snapshot; nothing was changed", snapshot)
	}
	if err := integrityCheck(ctx, snapshot); err != nil {
		return "", fmt.Errorf("store: snapshot failed its check, nothing was changed: %w", err)
	}
	qdir := ""
	if _, err := os.Stat(path); err == nil {
		qdir, err = quarantine(path, filepath.Join(dir, QuarantineDir), time.Now().UTC())
		if err != nil {
			return "", fmt.Errorf("store: move current database aside: %w", err)
		}
	}
	if err := installDatabase(snapshot, path); err != nil {
		if qdir == "" {
			return "", err
		}
		if uerr := unquarantine(qdir, path); uerr != nil {
			return qdir, fmt.Errorf("store: restore failed: %w; your previous database is in %s (moving it back failed: %v)", err, qdir, uerr)
		}
		return "", fmt.Errorf("store: restore failed, previous database put back unchanged: %w", err)
	}
	return qdir, nil
}

// isDatabaseOrSidecar reports whether candidate is dbPath or one of its
// sidecar files (by identity, so other spellings of the path count too).
func isDatabaseOrSidecar(candidate, dbPath string) bool {
	ci, err := os.Stat(candidate)
	if err != nil {
		return false
	}
	for _, suffix := range append([]string{""}, sidecarSuffixes...) {
		if di, err := os.Stat(dbPath + suffix); err == nil && os.SameFile(ci, di) {
			return true
		}
	}
	return false
}

// unquarantine moves files from a quarantine folder back next to dbPath.
// It only runs when nothing has been installed at dbPath yet.
func unquarantine(qdir, dbPath string) error {
	name := filepath.Base(dbPath)
	for _, suffix := range append([]string{""}, sidecarSuffixes...) {
		src := filepath.Join(qdir, name+suffix)
		if _, err := os.Stat(src); errors.Is(err, os.ErrNotExist) {
			continue
		}
		if _, err := os.Stat(dbPath + suffix); err == nil {
			return fmt.Errorf("%s exists; not overwriting it", dbPath+suffix)
		}
		if err := os.Rename(src, dbPath+suffix); err != nil {
			return err
		}
	}
	if err := syncDir(filepath.Dir(dbPath)); err != nil {
		return err
	}
	return os.Remove(qdir)
}

// quarantine moves a database and its sidecar files into a new timestamped
// folder under root and returns that folder.
func quarantine(dbPath, root string, now time.Time) (string, error) {
	dir := filepath.Join(root, now.Format(stampLayout))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	name := filepath.Base(dbPath)
	for _, suffix := range append([]string{""}, sidecarSuffixes...) {
		src := dbPath + suffix
		if _, err := os.Stat(src); errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err := os.Rename(src, filepath.Join(dir, name+suffix)); err != nil {
			return dir, err
		}
	}
	if err := syncDir(dir); err != nil {
		return dir, err
	}
	return dir, syncDir(filepath.Dir(dbPath))
}

// installDatabase copies src to dst so that dst is either the old state or
// the complete copy, never a partial file.
func installDatabase(src, dst string) error {
	for _, suffix := range sidecarSuffixes {
		if _, err := os.Stat(dst + suffix); err == nil {
			return fmt.Errorf("refusing to install %s: leftover %s file would corrupt it", dst, suffix)
		}
	}
	tmp := dst + ".installing"
	if err := copyFileSynced(src, tmp); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return err
	}
	return syncDir(filepath.Dir(dst))
}

func copyFileSynced(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func syncFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// syncDir makes a rename inside dir survive a power cut. Windows has no
// directory sync; NTFS journals renames itself.
func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
