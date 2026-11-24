package store

import (
	"regexp"
	"strings"

	"github.com/arminmacx/leftoff-mem/internal/event"
	"github.com/arminmacx/leftoff-mem/internal/privacy"
	"github.com/arminmacx/leftoff-mem/internal/summary"
)

// Commit notes (SPEC.md §5.3h).
const (
	// TypeCommit is the note type of a captured commit.
	TypeCommit = "commit"
	// CommitStartSlack: commits this long before a session's first event
	// still count as made in it (the first hook can lag the start).
	CommitStartSlack = 60 * 1000 // ms
	// commitTimeResolution: git stores commit times in whole seconds, so a
	// window closes this long after its event, and the next opens after that.
	commitTimeResolution = 1000 // ms
	// MaxCommitBodyRunes caps the message kept below the subject.
	MaxCommitBodyRunes = 600
	// commitShortHash is how many hash characters a note and the card show.
	commitShortHash = 7
)

// trailerLine is a git trailer ("Signed-Off-By: …", "Change-Id: …"):
// a token, a colon and a value. Trailers sit in the message's last
// paragraph, say who or which ticket rather than what, and are left out.
var trailerLine = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*: \S`)

// commitNotes is rule "commit": one note per commit made during the turn
// (or the end of session) that eventID closes — committed after the
// session's previous end-of-turn event, or its start — that the project
// has no note for yet. Each commit is so considered in one window only: a
// commit made in another session's turn isn't credited here, old pulled
// commits are left out, and a deleted note doesn't come back.
func (in *ingestTx) commitNotes(ref sessionRef, e event.Event, eventID, at int64) ([]int64, error) {
	if len(e.Commits) == 0 {
		return nil, nil
	}
	// The window: after the previous end-of-turn event's window (or from
	// the session's start), up to this event. Windows meet but don't overlap.
	var prevEnd, started int64
	if err := in.tx.QueryRowContext(in.ctx, `
SELECT coalesce((SELECT max(at) FROM events WHERE session_id = ? AND kind IN (?, ?) AND id < ?), 0),
	(SELECT started_at FROM sessions WHERE id = ?)`,
		ref.id, event.AssistantMessage, event.SessionEnd, eventID, ref.id).Scan(&prevEnd, &started); err != nil {
		return nil, err
	}
	inWindow := func(made int64) bool {
		if made > at+commitTimeResolution {
			return false
		}
		if prevEnd > 0 {
			return made > prevEnd+commitTimeResolution
		}
		return made >= started-CommitStartSlack
	}
	var ids []int64
	// git lists newest first; notes are made oldest first.
	for i := len(e.Commits) - 1; i >= 0; i-- {
		c := e.Commits[i]
		made := c.At.UTC().UnixMilli()
		if !inWindow(made) || len(c.Hash) < commitShortHash {
			continue
		}
		key := "commit:" + c.Hash
		if exists, err := in.ruleNoteExists(ref, key); err != nil {
			return nil, err
		} else if exists {
			continue
		}
		subject, body := splitCommitMessage(privacy.Clean(c.Message))
		if subject == "" {
			continue
		}
		var files []string
		for _, f := range c.Files {
			if len(files) == MaxFiles {
				break
			}
			files = append(files, RelativePath(ref.project, f))
		}
		text := c.Hash[:commitShortHash]
		if body != "" {
			text += " · " + body
		}
		id, err := in.addNote(ref, NewNote{
			Tool: ref.tool, Session: ref.session, Type: TypeCommit,
			Title: summary.Shorten(subject, MaxTitleRunes), Body: privacy.Truncate(text, MaxCommitBodyRunes),
			Files: files, Source: sourceRuleTag + "commit", RuleKey: key,
		}, made)
		if err != nil {
			return nil, err
		}
		if id != 0 {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// splitCommitMessage returns a commit's subject (first line) and the rest
// of its message as one paragraph, without a closing trailer paragraph.
func splitCommitMessage(msg string) (subject, body string) {
	paras := strings.Split(strings.ReplaceAll(strings.TrimSpace(msg), "\r\n", "\n"), "\n\n")
	first := strings.SplitN(paras[0], "\n", 2)
	subject = strings.TrimSpace(first[0])
	rest := paras[1:]
	if len(first) == 2 {
		rest = append([]string{first[1]}, rest...)
	}
	if n := len(rest); n > 0 && allTrailers(rest[n-1]) {
		rest = rest[:n-1]
	}
	var words []string
	for _, p := range rest {
		if f := strings.Fields(p); len(f) > 0 {
			words = append(words, strings.Join(f, " "))
		}
	}
	return subject, strings.Join(words, " ")
}

func allTrailers(para string) bool {
	for _, l := range strings.Split(para, "\n") {
		if l = strings.TrimSpace(l); l != "" && !trailerLine.MatchString(l) {
			return false
		}
	}
	return strings.TrimSpace(para) != ""
}
