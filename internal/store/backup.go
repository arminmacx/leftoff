package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// BackupPolicy controls automatic snapshots.
type BackupPolicy struct {
	MinGap     time.Duration // after a change, snapshot once this much time has passed since the last snapshot
	KeepRecent int           // the newest snapshots, always kept
	KeepDays   int           // also keep the newest snapshot of each of this many most recent days
}

// DefaultBackupPolicy: at most 10 minutes of changes outside a snapshot;
// keeps the 6 newest + the newest of each of the last 7 days.
var DefaultBackupPolicy = BackupPolicy{MinGap: 10 * time.Minute, KeepRecent: 6, KeepDays: 7}

// backupCheckEvery is how often RunBackups looks for unsaved changes.
const backupCheckEvery = time.Minute

// Snapshot is one verified copy of the database.
type Snapshot struct {
	Path string    `json:"path"`
	Time time.Time `json:"time"`
	Size int64     `json:"size"`
}

const (
	snapPrefix  = "leftoff-"
	snapSuffix  = ".db"
	tempPrefix  = ".tmp-"
	stampLayout = "20060102-150405.000000000" // UTC, safe in file names on every OS
)

// Backup takes a live snapshot, verifies it and keeps it only if it passes.
func (s *Store) Backup(ctx context.Context) (Snapshot, error) {
	s.backupMu.Lock()
	defer s.backupMu.Unlock()

	bdir := filepath.Join(s.dir, BackupDirName)
	now := time.Now().UTC()
	name := snapPrefix + now.Format(stampLayout) + snapSuffix
	tmp := filepath.Join(bdir, tempPrefix+name)
	final := filepath.Join(bdir, name)

	wasDirty := s.dirty.Swap(false)
	fail := func(err error) (Snapshot, error) {
		if wasDirty {
			s.dirty.Store(true)
		}
		removeWithSidecars(tmp)
		return Snapshot{}, fmt.Errorf("store: snapshot: %w", err)
	}

	if _, err := s.db.ExecContext(ctx, "VACUUM INTO ?", tmp); err != nil {
		return fail(err)
	}
	if err := sealSnapshot(ctx, tmp); err != nil {
		return fail(err)
	}
	if err := os.Rename(tmp, final); err != nil {
		return fail(err)
	}
	if err := syncDir(bdir); err != nil {
		return fail(err)
	}
	info, err := os.Stat(final)
	if err != nil {
		return fail(err)
	}
	s.prune()
	return Snapshot{Path: final, Time: now, Size: info.Size()}, nil
}

// sealSnapshot turns the copy into a standalone single file (no WAL),
// verifies it completely and forces it to disk.
func sealSnapshot(ctx context.Context, path string) error {
	db, err := sql.Open("sqlite", checkDSN(path))
	if err != nil {
		return err
	}
	var mode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode=DELETE").Scan(&mode); err != nil {
		db.Close()
		return err
	}
	if err := db.Close(); err != nil {
		return err
	}
	if mode != "delete" {
		return fmt.Errorf("snapshot kept journal mode %q", mode)
	}
	if err := integrityCheck(ctx, path); err != nil {
		return err
	}
	return syncFile(path)
}

// ListBackups returns the snapshots in dir, newest first.
func ListBackups(dir string) ([]Snapshot, error) {
	bdir := filepath.Join(dir, BackupDirName)
	entries, err := os.ReadDir(bdir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var snaps []Snapshot
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, snapPrefix) || !strings.HasSuffix(name, snapSuffix) {
			continue
		}
		t, err := time.ParseInLocation(stampLayout, strings.TrimSuffix(strings.TrimPrefix(name, snapPrefix), snapSuffix), time.UTC)
		if err != nil {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		snaps = append(snaps, Snapshot{Path: filepath.Join(bdir, name), Time: t, Size: info.Size()})
	}
	sort.Slice(snaps, func(i, j int) bool { return snaps[i].Time.After(snaps[j].Time) })
	return snaps, nil
}

// snapshotsToDelete applies the policy to snaps (newest first).
func snapshotsToDelete(snaps []Snapshot, p BackupPolicy) []Snapshot {
	keep := make(map[string]bool)
	for i, snap := range snaps {
		if i < p.KeepRecent {
			keep[snap.Path] = true
		}
	}
	days := make(map[string]bool)
	for _, snap := range snaps {
		day := snap.Time.Format("2006-01-02")
		if days[day] {
			continue
		}
		if len(days) == p.KeepDays {
			break
		}
		days[day] = true
		keep[snap.Path] = true
	}
	var del []Snapshot
	for _, snap := range snaps {
		if !keep[snap.Path] {
			del = append(del, snap)
		}
	}
	return del
}

func (s *Store) prune() {
	snaps, err := ListBackups(s.dir)
	if err != nil {
		s.log.Warn("could not list snapshots for cleanup", "err", err)
		return
	}
	for _, snap := range snapshotsToDelete(snaps, s.policy) {
		if err := os.Remove(snap.Path); err != nil {
			s.log.Warn("could not remove old snapshot", "snapshot", snap.Path, "err", err)
		}
	}
}

// RunBackups snapshots at start if the database changed after the newest
// snapshot (for example before a crash), then whenever data changed and
// MinGap has passed. It returns when ctx ends.
func (s *Store) RunBackups(ctx context.Context) {
	last := time.Time{}
	if s.needsStartupSnapshot() {
		if snap, ok := s.backupAndLog(ctx); ok {
			last = snap.Time
		}
	} else if snaps, err := ListBackups(s.dir); err == nil && len(snaps) > 0 {
		last = snaps[0].Time
	}
	check := backupCheckEvery
	if s.policy.MinGap < check {
		check = s.policy.MinGap
	}
	t := time.NewTicker(check)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if s.dirty.Load() && time.Since(last) >= s.policy.MinGap {
				if snap, ok := s.backupAndLog(ctx); ok {
					last = snap.Time
				}
			}
		}
	}
}

// needsStartupSnapshot reports whether the database files were modified
// after the newest snapshot, or no snapshot exists.
func (s *Store) needsStartupSnapshot() bool {
	snaps, err := ListBackups(s.dir)
	if err != nil || len(snaps) == 0 {
		return true
	}
	for _, suffix := range []string{"", "-wal"} {
		if info, err := os.Stat(s.path + suffix); err == nil && info.ModTime().After(snaps[0].Time) {
			return true
		}
	}
	return false
}

func (s *Store) backupAndLog(ctx context.Context) (Snapshot, bool) {
	snap, err := s.Backup(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("automatic snapshot failed", "err", err)
		}
		return Snapshot{}, false
	}
	s.log.Info("snapshot saved", "path", snap.Path, "bytes", snap.Size)
	return snap, true
}

// removeStaleTemps deletes leftovers of snapshots interrupted by a crash.
// They were never renamed into place, so they are never needed.
func removeStaleTemps(bdir string) {
	matches, _ := filepath.Glob(filepath.Join(bdir, tempPrefix+"*"))
	for _, m := range matches {
		os.Remove(m)
	}
}

func removeWithSidecars(path string) {
	os.Remove(path)
	for _, suffix := range sidecarSuffixes {
		os.Remove(path + suffix)
	}
}
