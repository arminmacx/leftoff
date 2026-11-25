// Package paths decides where leftoff keeps its data on each operating system.
package paths

import (
	"os"
	"path/filepath"
	"runtime"

	"github.com/gofrs/flock"
)

// EnvDataDir overrides the data folder when set.
const EnvDataDir = "LEFTOFF_DATA_DIR"

const appDir = "leftoff"

// legacyAppDir is the folder's name before leftoff-mem was renamed leftoff
// (2026-11-25); an existing one is moved to the new name (see migrate).
const legacyAppDir = "leftoff-mem"

// lockFile is the data folder's lock (store.LockFileName); held while a
// leftoff helper or server uses the folder.
const lockFile = "leftoff.lock"

// DataDir returns the folder that holds the database, snapshots and logs.
func DataDir() (string, error) {
	if d := os.Getenv(EnvDataDir); d != "" {
		return d, nil
	}
	base, err := baseDir()
	if err != nil {
		return "", err
	}
	return migrate(filepath.Join(base, legacyAppDir), filepath.Join(base, appDir)), nil
}

// baseDir is the per-user folder applications keep their data in.
func baseDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	switch runtime.GOOS {
	case "windows":
		if d := os.Getenv("LOCALAPPDATA"); d != "" {
			return d, nil
		}
		return filepath.Join(home, "AppData", "Local"), nil
	case "darwin":
		return filepath.Join(home, "Library", "Application Support"), nil
	default:
		if d := os.Getenv("XDG_DATA_HOME"); d != "" {
			return d, nil
		}
		return filepath.Join(home, ".local", "share"), nil
	}
}

// migrate moves the data folder from its old name to the new one when that
// is safe: the new folder doesn't exist yet and no leftoff uses the old one
// (its lock is free). Otherwise it returns the folder in use, so a running
// leftoff keeps working and a later start moves it.
// settled returns the folder to use after the move didn't happen here:
// the new one if another leftoff moved it meanwhile, else the old one.
func settled(legacy, dir string) string {
	if _, err := os.Stat(dir); err == nil {
		if _, err := os.Stat(legacy); os.IsNotExist(err) {
			return dir
		}
	}
	return legacy
}

func migrate(legacy, dir string) string {
	if _, err := os.Stat(dir); err == nil {
		return dir
	}
	if _, err := os.Stat(legacy); err != nil {
		return dir // a new install
	}
	lock := flock.New(filepath.Join(legacy, lockFile))
	ok, err := lock.TryLock()
	if err != nil || !ok {
		return settled(legacy, dir) // in use right now, or another leftoff is moving it
	}
	if runtime.GOOS == "windows" {
		// Windows can't rename a folder with a file open in it. Should a
		// leftoff take the lock in this moment, the rename fails and the
		// old folder simply stays in use.
		lock.Unlock()
	}
	err = os.Rename(legacy, dir)
	lock.Unlock()
	if err != nil {
		return settled(legacy, dir) // e.g. a file still open on Windows, or moved by another leftoff
	}
	// Programs started before the move (a memory-tool process of an open AI
	// session) still use the old path; a link there keeps them on the same
	// folder instead of starting an empty one. Not on Windows, where links
	// need extra rights; best effort elsewhere.
	if runtime.GOOS != "windows" {
		_ = os.Symlink(dir, legacy)
	}
	return dir
}
