// Package settings keeps the user's leftoff settings in <data>/settings.json.
package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// FileName is the settings file inside the data folder.
const FileName = "settings.json"

// MaxIgnored caps the ignore list.
const MaxIgnored = 200

// Settings are the user's choices. Zero values are the defaults.
type Settings struct {
	// HideSavedLine turns off the short "leftoff · saved: …" line after a task.
	HideSavedLine bool `json:"hide_saved_line"`
	// Ignored are project folders whose sessions are never captured
	// (subfolders included).
	Ignored []string `json:"ignored_projects"`
	// MeaningSearchOff turns off search by meaning: no notes are indexed
	// and searches use keywords only. On by default.
	MeaningSearchOff bool `json:"meaning_search_off"`
	// HelperIdleMinutes, when above 0, is how long the background helper
	// waits, unused, before it quits (the next AI tool use starts it
	// again). 0, the default, or below: it keeps running, so the dashboard
	// always answers (owner, 2026-11-29).
	HelperIdleMinutes int `json:"helper_idle_minutes,omitempty"`
	// UpdateCheckOff stops the once-a-day look at GitHub for a newer
	// leftoff. On by default.
	UpdateCheckOff bool `json:"update_check_off,omitempty"`
}

// HelperIdle is how long the helper stays without use; 0 means it never quits.
func (s Settings) HelperIdle() time.Duration {
	if s.HelperIdleMinutes <= 0 {
		return 0
	}
	return time.Duration(s.HelperIdleMinutes) * time.Minute
}

var mu sync.Mutex // one writer at a time within a process

// Load reads the settings; a missing file means defaults.
func Load(dataDir string) (Settings, error) {
	var s Settings
	data, err := os.ReadFile(filepath.Join(dataDir, FileName))
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return Settings{}, fmt.Errorf("settings: %s is not valid JSON: %w", FileName, err)
	}
	return s, nil
}

// Save validates and writes the settings atomically.
func Save(dataDir string, s Settings) error {
	clean, err := s.normalized()
	if err != nil {
		return err
	}
	mu.Lock()
	defer mu.Unlock()
	data, err := json.MarshalIndent(clean, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(dataDir, FileName)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// ValidationError means the settings were refused; the message says why.
type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return e.Msg }

// cleanPath normalizes a folder for this computer's own system, as project
// keys are normalized there (store.NormalizeProject also respells Windows
// paths on other systems, for a server).
func cleanPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	return filepath.ToSlash(filepath.Clean(filepath.FromSlash(p)))
}

func isAbs(p string) bool {
	return strings.HasPrefix(p, "/") || (len(p) >= 3 && p[1] == ':' && p[2] == '/')
}

func (s Settings) normalized() (Settings, error) {
	if len(s.Ignored) > MaxIgnored {
		return s, &ValidationError{fmt.Sprintf("at most %d ignored folders", MaxIgnored)}
	}
	seen := map[string]bool{}
	var out []string
	for _, raw := range s.Ignored {
		p := cleanPath(raw)
		if p == "" {
			continue
		}
		if !isAbs(p) {
			return s, &ValidationError{fmt.Sprintf("%q is not a full folder path", strings.TrimSpace(raw))}
		}
		if p == "/" || (len(p) == 3 && p[1] == ':') {
			return s, &ValidationError{"ignoring a whole drive would stop all recording; disconnect the tool instead"}
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	s.Ignored = out
	return s, nil
}

// IsIgnored reports whether a folder is an ignored folder or inside one.
// Paths are compared case-insensitively on Windows.
func (s Settings) IsIgnored(dir string) bool {
	d := cleanPath(dir)
	if d == "" {
		return false
	}
	fold := runtime.GOOS == "windows"
	for _, p := range s.Ignored {
		p = cleanPath(p)
		a, b := d, p
		if fold {
			a, b = strings.ToLower(a), strings.ToLower(b)
		}
		if a == b || strings.HasPrefix(a, b+"/") {
			return true
		}
	}
	return false
}

// ServerIgnoredFile holds, on a computer paired with a server, the server's
// private folders as the helper last read them, for the programs that can't
// ask the helper (leftoff's code map reads code on this computer).
const ServerIgnoredFile = "server-private.json"

// SaveServerIgnored keeps the server's private folders for LoadWithServer.
func SaveServerIgnored(dataDir string, dirs []string) error {
	data, err := json.Marshal(dirs)
	if err != nil {
		return err
	}
	tmp := filepath.Join(dataDir, ServerIgnoredFile+".tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dataDir, ServerIgnoredFile))
}

// LoadWithServer is Load with the paired server's private folders (as last
// read) added to Ignored.
func LoadWithServer(dataDir string) (Settings, error) {
	s, err := Load(dataDir)
	if err != nil {
		return s, err
	}
	data, err := os.ReadFile(filepath.Join(dataDir, ServerIgnoredFile))
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	var server []string
	if err := json.Unmarshal(data, &server); err != nil {
		return s, fmt.Errorf("settings: %s is not valid JSON: %w", ServerIgnoredFile, err)
	}
	s.Ignored = append(append([]string{}, s.Ignored...), server...)
	return s, nil
}
