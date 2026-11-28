package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"

	"github.com/arminmacx/leftoff/internal/event"
	"github.com/arminmacx/leftoff/internal/summary"
)

// smallTalkDir, in the data folder, holds one empty file per session whose
// current turn is small talk so far, so the hook at the end of the turn
// doesn't say "saved" for a note the store won't keep (the store's rule:
// smallTalk in internal/store/ingest.go).
const smallTalkDir = "smalltalk"

func smallTalkFile(dataDir, tool, session string) string {
	sum := sha256.Sum256([]byte(tool + "\x00" + session))
	return filepath.Join(dataDir, smallTalkDir, hex.EncodeToString(sum[:16]))
}

// noteTurn follows a turn through its events: a short prompt marks it,
// anything else that starts a turn or shows work clears the mark, and so
// does the end of the session (or of the turn: endSmallTalk). The reply's
// length is checked at the end of the turn.
func noteTurn(dataDir, tool, session string, events []event.Event) error {
	path := smallTalkFile(dataDir, tool, session)
	for _, e := range events {
		switch e.Kind {
		case event.UserPrompt:
			if summary.SmallTalkPrompt(e.Text) {
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					return err
				}
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					return err
				}
				continue
			}
			fallthrough
		case event.TurnStart, event.ToolCall, event.FileRead, event.FileEdit, event.TaskUpdate, event.UserAnswer, event.SessionEnd:
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	return nil
}

// endSmallTalk removes the session's mark once its turn has ended.
func endSmallTalk(dataDir, tool, session string) {
	os.Remove(smallTalkFile(dataDir, tool, session))
}

// isSmallTalk reports whether the session's current turn is small talk.
func isSmallTalk(dataDir, tool, session string) bool {
	_, err := os.Stat(smallTalkFile(dataDir, tool, session))
	return err == nil
}
