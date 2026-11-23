// Package paths decides where leftoff keeps its data on each operating system.
package paths

import (
	"os"
	"path/filepath"
	"runtime"
)

// EnvDataDir overrides the data folder when set.
const EnvDataDir = "LEFTOFF_DATA_DIR"

const appDir = "leftoff-mem"

// DataDir returns the folder that holds the database, snapshots and logs.
func DataDir() (string, error) {
	if d := os.Getenv(EnvDataDir); d != "" {
		return d, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	switch runtime.GOOS {
	case "windows":
		if d := os.Getenv("LOCALAPPDATA"); d != "" {
			return filepath.Join(d, appDir), nil
		}
		return filepath.Join(home, "AppData", "Local", appDir), nil
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", appDir), nil
	default:
		if d := os.Getenv("XDG_DATA_HOME"); d != "" {
			return filepath.Join(d, appDir), nil
		}
		return filepath.Join(home, ".local", "share", appDir), nil
	}
}
