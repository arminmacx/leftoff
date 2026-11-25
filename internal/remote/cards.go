package remote

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Saved cards (SPEC.md §3b): the last resume card per project and tool,
// shown when the server can't be reached at the start of a session.
const (
	CardsDir = "cards"
	MaxCards = 200 // the oldest saved cards go beyond this
)

type savedCard struct {
	SavedAt time.Time `json:"saved_at"`
	Text    string    `json:"text"`
}

// cardPath is the file for a server, project and tool.
func cardPath(dataDir, server, project, tool string) string {
	sum := sha256.Sum256([]byte(server + "\x00" + project + "\x00" + tool))
	return filepath.Join(dataDir, CardsDir, hex.EncodeToString(sum[:16])+".json")
}

// ClearCards removes every saved card (when pairing changes).
func ClearCards(dataDir string) error { return os.RemoveAll(filepath.Join(dataDir, CardsDir)) }

// DeleteCard removes the saved card for project and tool (the server has
// nothing to show there now, or the folder became private).
func DeleteCard(dataDir, server, project, tool string) {
	os.Remove(cardPath(dataDir, server, project, tool))
}

// SaveCard keeps the card the server just gave for project and tool.
func SaveCard(dataDir, server, project, tool, text string, now time.Time) error {
	dir := filepath.Join(dataDir, CardsDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(savedCard{SavedAt: now.UTC(), Text: text})
	if err != nil {
		return err
	}
	path := cardPath(dataDir, server, project, tool)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return pruneCards(dir)
}

// LoadCard returns the saved card for project and tool, if there is one.
func LoadCard(dataDir, server, project, tool string) (text string, savedAt time.Time, ok bool) {
	data, err := os.ReadFile(cardPath(dataDir, server, project, tool))
	if err != nil {
		return "", time.Time{}, false
	}
	var c savedCard
	if json.Unmarshal(data, &c) != nil || c.Text == "" {
		return "", time.Time{}, false
	}
	return c.Text, c.SavedAt, true
}

func pruneCards(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) <= MaxCards {
		return err
	}
	type file struct {
		name string
		mod  time.Time
	}
	var files []file
	for _, e := range entries {
		if info, err := e.Info(); err == nil && !e.IsDir() {
			files = append(files, file{e.Name(), info.ModTime()})
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod.Before(files[j].mod) })
	for _, f := range files[:max(len(files)-MaxCards, 0)] {
		os.Remove(filepath.Join(dir, f.name))
	}
	return nil
}
