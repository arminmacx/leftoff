package paths

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/gofrs/flock"
)

func TestMigrateMovesAnIdleOldFolder(t *testing.T) {
	base := t.TempDir()
	legacy, dir := filepath.Join(base, legacyAppDir), filepath.Join(base, appDir)
	os.MkdirAll(legacy, 0o700)
	os.WriteFile(filepath.Join(legacy, "leftoff.db"), []byte("memory"), 0o600)
	if got := migrate(legacy, dir); got != dir {
		t.Fatalf("got %s", got)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "leftoff.db")); err != nil || string(b) != "memory" {
		t.Fatalf("memory not moved: %q %v", b, err)
	}
	// The old name now leads to the same folder (programs started before the move).
	if b, err := os.ReadFile(filepath.Join(legacy, "leftoff.db")); runtime.GOOS != "windows" && (err != nil || string(b) != "memory") {
		t.Fatalf("old path doesn't lead to the moved folder: %q %v", b, err)
	}
	if info, err := os.Lstat(legacy); runtime.GOOS != "windows" && (err != nil || info.Mode()&os.ModeSymlink == 0) {
		t.Fatal("old name isn't a link")
	}
	// Next run: the new folder exists, nothing more happens.
	if got := migrate(legacy, dir); got != dir {
		t.Fatalf("second run: %s", got)
	}
}

func TestMigrateLeavesAFolderInUse(t *testing.T) {
	base := t.TempDir()
	legacy, dir := filepath.Join(base, legacyAppDir), filepath.Join(base, appDir)
	os.MkdirAll(legacy, 0o700)
	held := flock.New(filepath.Join(legacy, lockFile))
	if ok, err := held.TryLock(); !ok || err != nil {
		t.Fatal("couldn't take the lock")
	}
	defer held.Unlock()
	if got := migrate(legacy, dir); got != legacy {
		t.Fatalf("a folder in use was moved: %s", got)
	}
}

func TestMigrateNewInstallAndAlreadyMoved(t *testing.T) {
	base := t.TempDir()
	legacy, dir := filepath.Join(base, legacyAppDir), filepath.Join(base, appDir)
	if got := migrate(legacy, dir); got != dir {
		t.Fatalf("new install: %s", got)
	}
	os.MkdirAll(dir, 0o700)
	os.MkdirAll(legacy, 0o700) // both exist: the new one wins, the old is left alone
	if got := migrate(legacy, dir); got != dir {
		t.Fatalf("both exist: %s", got)
	}
	if _, err := os.Stat(legacy); err != nil {
		t.Fatal("old folder touched although the new one exists")
	}
}

func TestSettledFollowsAMoveByAnotherLeftoff(t *testing.T) {
	base := t.TempDir()
	legacy, dir := filepath.Join(base, legacyAppDir), filepath.Join(base, appDir)
	os.MkdirAll(dir, 0o700) // another leftoff already moved it
	if got := settled(legacy, dir); got != dir {
		t.Fatalf("got %s", got)
	}
	os.MkdirAll(legacy, 0o700) // still there: keep using it
	os.RemoveAll(dir)
	if got := settled(legacy, dir); got != legacy {
		t.Fatalf("got %s", got)
	}
}
