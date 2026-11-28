// Package adapter defines what every AI-tool adapter provides to the hook
// command: one hook call turned into common events, and the tool's own way
// of returning the resume card and the saved line.
package adapter

import (
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/arminmacx/leftoff/internal/event"
)

// Call is one hook invocation, translated.
type Call struct {
	Events  []event.Event
	Session string // the tool's session ID
	Cwd     string // where the hook says the tool runs (checked against private folders)

	Start         bool   // a session began: the hook returns the resume card
	ResumeExclude string // session the card must not treat as "the last session"
	Prompt        bool   // the user sent a prompt
	TurnEnd       bool   // the agent finished a turn
	Reply         string // the agent's reply at TurnEnd, if known
	// ReplyLater, at TurnEnd: the tool writes its reply only after the
	// hook, so the line shown says the turn was noted, without a title.
	ReplyLater bool
}

// Adapter translates one AI tool's hooks.
type Adapter interface {
	// ID is the tool ID stored with every event, e.g. "claude-code".
	ID() string
	// Read parses one hook call. hookEvent is the event name leftoff
	// registered the hook under; getenv reads the hook's environment.
	Read(hookEvent string, stdin io.Reader, getenv func(string) string, now time.Time) (Call, error)
	// StartOutput is what the hook prints so the tool adds card to the
	// model's context at session start. With show, tools that can also
	// show the user a short gist of it (CardGist).
	StartOutput(card string, show bool) ([]byte, error)
	// SavedOutput is what the hook prints at the end of a turn to show the
	// user that a note was saved under title. nil means the tool has no way
	// to show it. An empty title (Call.ReplyLater) says only that the turn
	// was noted.
	SavedOutput(title string) ([]byte, error)
}

// RememberPath stores value under name in leftoff's data folder ("" forgets
// it). Connect commands use it to record where they wrote a tool's hooks,
// so the helper (whose environment may differ from the user's shell) checks
// the same place.
func RememberPath(dataDir, name, value string) error {
	path := filepath.Join(dataDir, name)
	if value == "" {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(value), 0o600)
}

// RememberedPath returns what RememberPath stored under name, or "".
func RememberedPath(dataDir, name string) string {
	b, err := os.ReadFile(filepath.Join(dataDir, name))
	if err != nil {
		return ""
	}
	return string(b)
}
