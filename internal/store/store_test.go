package store

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// testDir returns a fresh data folder whose path contains a space, to prove
// such paths work.
func testDir(t *testing.T) string {
	t.Helper()
	d := filepath.Join(t.TempDir(), "data folder")
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	return d
}

func openTest(t testing.TB, dir string) *Store {
	t.Helper()
	s, err := Open(context.Background(), Options{Dir: dir, Logger: quietLogger()})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return s
}

func mustCreate(t *testing.T, s *Store, title string) Note {
	t.Helper()
	n, err := s.CreateNote(context.Background(), LocalUserID, NewNote{
		Project: "/home/u/proj", Tool: "test", Type: "note", Title: title, Body: "body of " + title, Source: SourceExplicit,
	})
	if err != nil {
		t.Fatalf("CreateNote: %v", err)
	}
	return n
}

func TestDurableSettings(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	ctx := context.Background()
	checks := map[string]string{"journal_mode": "wal", "synchronous": "2", "foreign_keys": "1"}
	for pragma, want := range checks {
		var got string
		if err := s.db.QueryRowContext(ctx, "PRAGMA "+pragma).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("PRAGMA %s = %q, want %q", pragma, got, want)
		}
	}
}

func TestSecondOpenIsRefused(t *testing.T) {
	dir := testDir(t)
	s := openTest(t, dir)
	defer s.Close()
	_, err := Open(context.Background(), Options{Dir: dir, Logger: quietLogger()})
	if !errors.Is(err, ErrLocked) {
		t.Fatalf("second Open error = %v, want ErrLocked", err)
	}
}

func TestDataSurvivesReopen(t *testing.T) {
	dir := testDir(t)
	s := openTest(t, dir)
	n := mustCreate(t, s, "remember me")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTest(t, dir)
	defer s.Close()
	got, err := s.GetNote(context.Background(), LocalUserID, n.ID)
	if err != nil || got.Title != "remember me" {
		t.Fatalf("after reopen got %+v, %v", got, err)
	}
	if s.Recovery().Happened {
		t.Fatal("normal reopen reported a recovery")
	}
}

func TestSnapshotIsVerifiedStandaloneFile(t *testing.T) {
	dir := testDir(t)
	s := openTest(t, dir)
	defer s.Close()
	mustCreate(t, s, "in snapshot")
	snap, err := s.Backup(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, suffix := range sidecarSuffixes {
		if _, err := os.Stat(snap.Path + suffix); err == nil {
			t.Errorf("snapshot has a %s file; it must be standalone", suffix)
		}
	}
	if err := integrityCheck(context.Background(), snap.Path); err != nil {
		t.Fatalf("snapshot check: %v", err)
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, BackupDirName, tempPrefix+"*")); len(matches) > 0 {
		t.Fatalf("temporary files left behind: %v", matches)
	}
}

// corrupt overwrites the start of the database file with junk, the way a
// failing disk or an interrupted copy might.
func corrupt(t *testing.T, path string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	junk := make([]byte, 4096)
	for i := range junk {
		junk[i] = 0xA5
	}
	if _, err := f.WriteAt(junk, 0); err != nil {
		t.Fatal(err)
	}
	f.Close()
}

func TestCorruptDatabaseIsRestoredFromSnapshot(t *testing.T) {
	dir := testDir(t)
	ctx := context.Background()
	s := openTest(t, dir)
	kept := mustCreate(t, s, "before snapshot")
	if _, err := s.Backup(ctx); err != nil {
		t.Fatal(err)
	}
	mustCreate(t, s, "after snapshot")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, DBFileName)
	corrupt(t, dbPath)

	s = openTest(t, dir)
	defer s.Close()
	rec := s.Recovery()
	if !rec.Happened || rec.RestoredFrom == "" {
		t.Fatalf("expected a restore, got %+v", rec)
	}
	if _, err := os.Stat(filepath.Join(rec.QuarantinedTo, DBFileName)); err != nil {
		t.Fatalf("damaged file not kept in quarantine: %v", err)
	}
	if _, err := s.GetNote(ctx, LocalUserID, kept.ID); err != nil {
		t.Fatalf("note from snapshot missing after restore: %v", err)
	}
	if err := Check(ctx, dir); err != nil {
		t.Fatalf("restored database fails its check: %v", err)
	}
	// New writes work and never reuse an ID that existed before the damage.
	n := mustCreate(t, s, "after restore")
	if n.ID <= kept.ID {
		t.Fatalf("new note ID %d not above %d", n.ID, kept.ID)
	}
}

func TestBadSnapshotIsSkipped(t *testing.T) {
	dir := testDir(t)
	ctx := context.Background()
	s := openTest(t, dir)
	mustCreate(t, s, "good")
	good, err := s.Backup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	bad, err := s.Backup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	corrupt(t, bad.Path)
	corrupt(t, filepath.Join(dir, DBFileName))

	s = openTest(t, dir)
	defer s.Close()
	if got := s.Recovery().RestoredFrom; got != good.Path {
		t.Fatalf("restored from %q, want the older good snapshot %q", got, good.Path)
	}
}

func TestCorruptWithoutSnapshotStartsFreshAndKeepsDamagedFile(t *testing.T) {
	dir := testDir(t)
	s := openTest(t, dir)
	mustCreate(t, s, "x")
	s.Close()
	// Remove the automatic snapshots so none exist.
	os.RemoveAll(filepath.Join(dir, BackupDirName))
	corrupt(t, filepath.Join(dir, DBFileName))

	s = openTest(t, dir)
	defer s.Close()
	rec := s.Recovery()
	if !rec.Happened || rec.RestoredFrom != "" {
		t.Fatalf("expected fresh start, got %+v", rec)
	}
	if _, err := os.Stat(filepath.Join(rec.QuarantinedTo, DBFileName)); err != nil {
		t.Fatalf("damaged file not kept: %v", err)
	}
}

func TestUnreadableDatabaseIsNotTouched(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file permissions")
	}
	if runtime.GOOS == "windows" {
		t.Skip("Windows ignores Unix file permissions (chmod)")
	}
	dir := testDir(t)
	s := openTest(t, dir)
	mustCreate(t, s, "x")
	s.Close()
	dbPath := filepath.Join(dir, DBFileName)
	if err := os.Chmod(dbPath, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dbPath, 0o600)

	if _, err := Open(context.Background(), Options{Dir: dir, Logger: quietLogger()}); err == nil {
		t.Fatal("Open succeeded on an unreadable database")
	}
	if _, err := os.Stat(filepath.Join(dir, QuarantineDir)); err == nil {
		t.Fatal("a permission problem must not move the database to quarantine")
	}
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("database file moved or deleted: %v", err)
	}
}

func TestNewerSchemaIsRefused(t *testing.T) {
	dir := testDir(t)
	s := openTest(t, dir)
	if _, err := s.db.Exec("PRAGMA user_version = 999"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := Open(context.Background(), Options{Dir: dir, Logger: quietLogger()}); err == nil {
		t.Fatal("opened a database from a newer version")
	}
}

func TestManualRestore(t *testing.T) {
	dir := testDir(t)
	ctx := context.Background()
	s := openTest(t, dir)
	n := mustCreate(t, s, "keep")
	snap, err := s.Backup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteNote(ctx, LocalUserID, n.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := RestoreSnapshot(ctx, dir, snap.Path); !errors.Is(err, ErrLocked) {
		t.Fatalf("restore while open = %v, want ErrLocked", err)
	}
	s.Close()

	q, err := RestoreSnapshot(ctx, dir, snap.Path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(q, DBFileName)); err != nil {
		t.Fatalf("previous database not kept: %v", err)
	}
	s = openTest(t, dir)
	defer s.Close()
	if _, err := s.GetNote(ctx, LocalUserID, n.ID); err != nil {
		t.Fatalf("note not back after restore: %v", err)
	}
}

func TestRetention(t *testing.T) {
	base := time.Date(2026, 11, 23, 12, 0, 0, 0, time.Local)
	var snaps []Snapshot
	// 4 per local day for 10 days, newest first.
	for d := 0; d < 10; d++ {
		for h := 0; h < 4; h++ {
			ts := base.AddDate(0, 0, -d).Add(-time.Duration(h) * time.Hour).UTC()
			snaps = append(snaps, Snapshot{Path: ts.Format(stampLayout), Time: ts})
		}
	}
	p := BackupPolicy{MinGap: time.Hour, KeepRecent: 6, KeepDays: 7}
	del := snapshotsToDelete(snaps, p)
	kept := len(snaps) - len(del)
	// 6 newest (4 from today + 2 from yesterday) + newest of days 2..6 (5 more).
	if kept != 11 {
		t.Fatalf("kept %d snapshots, want 11", kept)
	}
	for _, d := range del {
		if d.Path == snaps[0].Path {
			t.Fatal("newest snapshot deleted")
		}
	}
}

func TestCloseSnapshotsUnsavedChanges(t *testing.T) {
	dir := testDir(t)
	s := openTest(t, dir)
	n := mustCreate(t, s, "saved at shutdown")
	s.Close()
	snaps, _ := ListBackups(dir)
	if len(snaps) == 0 {
		t.Fatal("no snapshot taken at shutdown")
	}
	// The newest snapshot really contains the note.
	os.RemoveAll(filepath.Join(dir, DBFileName))
	if _, err := RestoreSnapshot(context.Background(), dir, snaps[0].Path); err != nil {
		t.Fatal(err)
	}
	s = openTest(t, dir)
	defer s.Close()
	if _, err := s.GetNote(context.Background(), LocalUserID, n.ID); err != nil {
		t.Fatalf("note missing from shutdown snapshot: %v", err)
	}
}

func TestStartupSnapshotAfterChangesSinceNewest(t *testing.T) {
	dir := testDir(t)
	s := openTest(t, dir)
	if _, err := s.Backup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s.needsStartupSnapshot() {
		t.Fatal("fresh snapshot reported as stale")
	}
	mustCreate(t, s, "written after the snapshot") // like a crash before the next snapshot
	if !s.needsStartupSnapshot() {
		t.Fatal("changes after the newest snapshot not detected")
	}
	s.Close()
}

func TestStaleTempsRemovedOnOpen(t *testing.T) {
	dir := testDir(t)
	bdir := filepath.Join(dir, BackupDirName)
	os.MkdirAll(bdir, 0o700)
	stale := filepath.Join(bdir, tempPrefix+"leftoff-x.db")
	os.WriteFile(stale, []byte("half written"), 0o600)
	s := openTest(t, dir)
	defer s.Close()
	if _, err := os.Stat(stale); err == nil {
		t.Fatal("stale temp snapshot not removed")
	}
}

func TestRestoreRefusesMissingEmptyAndNonDatabaseFiles(t *testing.T) {
	dir := testDir(t)
	ctx := context.Background()
	s := openTest(t, dir)
	n := mustCreate(t, s, "precious")
	s.Close()

	empty := filepath.Join(t.TempDir(), "empty.db")
	os.WriteFile(empty, nil, 0o600)
	text := filepath.Join(t.TempDir(), "notes.txt")
	os.WriteFile(text, []byte("hello, this is not a database at all"), 0o600)
	missing := filepath.Join(t.TempDir(), "typo.db")

	for _, src := range []string{missing, empty, text, filepath.Join(dir, DBFileName)} {
		if _, err := RestoreSnapshot(ctx, dir, src); err == nil {
			t.Errorf("restore from %s succeeded", src)
		}
	}
	if _, err := os.Stat(missing); err == nil {
		t.Error("checking a missing snapshot created a file")
	}
	if _, err := os.Stat(filepath.Join(dir, QuarantineDir)); err == nil {
		t.Error("a refused restore moved the database")
	}
	s = openTest(t, dir)
	defer s.Close()
	if _, err := s.GetNote(ctx, LocalUserID, n.ID); err != nil {
		t.Fatalf("database changed by refused restores: %v", err)
	}
}

func TestCleanRestartTakesNoExtraSnapshot(t *testing.T) {
	dir := testDir(t)
	s := openTest(t, dir)
	mustCreate(t, s, "x")
	s.Close() // checkpoint, then shutdown snapshot
	s = openTest(t, dir)
	defer s.Close()
	if s.needsStartupSnapshot() {
		t.Fatal("clean restart wants a snapshot of data that is already in one")
	}
}

func TestPartialPolicyGetsDefaults(t *testing.T) {
	p := BackupPolicy{KeepRecent: 3}.withDefaults()
	if p.MinGap != DefaultBackupPolicy.MinGap || p.KeepRecent != 3 || p.KeepDays != 0 {
		t.Fatalf("got %+v", p)
	}
	p = BackupPolicy{MinGap: time.Minute}.withDefaults()
	if p.KeepRecent < 1 {
		t.Fatalf("policy would keep no snapshots: %+v", p)
	}
}

// The memory files are the owner's alone, also when the database was made
// by an older leftoff with the usual 0644.
func TestFilesArePrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows keeps files private with the user folder's access list")
	}
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(ctx, Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	snap, err := s.Backup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	db := filepath.Join(dir, DBFileName)
	os.Chmod(db, 0o644)
	os.Chmod(snap.Path, 0o644)
	quarantined := filepath.Join(dir, QuarantineDir, "20260101-000000", DBFileName)
	os.MkdirAll(filepath.Dir(quarantined), 0o700)
	os.WriteFile(quarantined, []byte("old"), 0o644)
	s, err = Open(ctx, Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	snap2, err := s.Backup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Dir(quarantined)); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("quarantine folder: %v %v", info, err) // folders keep their mode
	}
	for _, p := range []string{db, db + "-wal", db + "-shm", snap.Path, snap2.Path, quarantined} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != PrivateFileMode {
			t.Errorf("%s: mode %v", filepath.Base(p), info.Mode().Perm())
		}
	}
}
