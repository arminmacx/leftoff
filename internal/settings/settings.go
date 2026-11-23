// Package settings keeps the user's leftoff settings in <data>/settings.json.
package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

func (s Settings) normalized() (Settings, error) {
	if len(s.Ignored) > MaxIgnored {
		return s, fmt.Errorf("at most %d ignored folders", MaxIgnored)
	}
	seen := map[string]bool{}
	var out []string
	for _, p := range s.Ignored {
		p = strings.TrimRight(filepath.ToSlash(strings.TrimSpace(p)), "/")
		if p == "" {
			continue
		}
		if !strings.HasPrefix(p, "/") && !(len(p) >= 2 && p[1] == ':') {
			return s, fmt.Errorf("%q is not a full folder path", p)
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	s.Ignored = out
	return s, nil
}

// IsIgnored reports whether project (a normalized key) is inside an
// ignored folder.
func (s Settings) IsIgnored(project string) bool {
	for _, p := range s.Ignored {
		if project == p || strings.HasPrefix(project, p+"/") {
			return true
		}
	}
	return false
}
