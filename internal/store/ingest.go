package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/arminmacx/leftoff-mem/internal/event"
	"github.com/arminmacx/leftoff-mem/internal/privacy"
	"github.com/arminmacx/leftoff-mem/internal/summary"
)

// Limits for notes made by rules.
const (
	MaxTurnBodyRunes   = 1200 // agent message kept in a turn note
	MaxErrorLineRunes  = 300  // error text kept in a bugfix note
	MaxCommandTitleLen = 50   // command shown in a bugfix title
)

// IngestResult reports what one batch produced.
type IngestResult struct {
	AlreadyDone bool
	Events      int
	Skipped     int
	Notes       []int64
}

// IsBatchIngested reports whether a spool batch is already in the database.
func (s *Store) IsBatchIngested(ctx context.Context, name string) (bool, error) {
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM ingested_batches WHERE name = ?`, name).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// IngestBatch stores a spool batch and runs the note rules, all in one
// transaction together with the batch name: either all of it lands, or
// none of it and the batch is ingested again later.
func (s *Store) IngestBatch(ctx context.Context, userID int64, name string, events []event.Event, skipped int) (IngestResult, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return IngestResult{}, err
	}
	defer tx.Rollback()

	var one int
	switch err := tx.QueryRowContext(ctx, `SELECT 1 FROM ingested_batches WHERE name = ?`, name).Scan(&one); {
	case err == nil:
		return IngestResult{AlreadyDone: true}, nil
	case !errors.Is(err, sql.ErrNoRows):
		return IngestResult{}, err
	}

	res := IngestResult{Skipped: skipped}
	in := ingestTx{ctx: ctx, tx: tx, userID: userID, sessions: map[string]sessionRef{}}
	for _, e := range events {
		ok, noteIDs, err := in.apply(e)
		if err != nil {
			return IngestResult{}, err
		}
		if !ok {
			res.Skipped++
			continue
		}
		res.Events++
		res.Notes = append(res.Notes, noteIDs...)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO ingested_batches (name, ingested_at, events, skipped) VALUES (?, ?, ?, ?)`,
		name, time.Now().UTC().UnixMilli(), res.Events, res.Skipped); err != nil {
		return IngestResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return IngestResult{}, err
	}
	s.markDirty()
	return res, nil
}

type sessionRef struct {
	id        int64
	projectID int64
	project   string
	tool      string
	session   string
}

type ingestTx struct {
	ctx      context.Context
	tx       *sql.Tx
	userID   int64
	sessions map[string]sessionRef
}

func (in *ingestTx) session(e event.Event, at int64) (sessionRef, error) {
	key := e.Tool + "\x00" + e.Session
	if ref, ok := in.sessions[key]; ok {
		return ref, nil
	}
	project := NormalizeProject(e.Project)
	projectID, err := ensureProject(in.ctx, in.tx, in.userID, project, at)
	if err != nil {
		return sessionRef{}, err
	}
	if _, err := in.tx.ExecContext(in.ctx, `
INSERT INTO sessions (user_id, project_id, tool, tool_session, started_at, last_at) VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (user_id, tool, tool_session) DO NOTHING`, in.userID, projectID, e.Tool, e.Session, at, at); err != nil {
		return sessionRef{}, err
	}
	ref := sessionRef{projectID: projectID, project: project, tool: e.Tool, session: e.Session}
	if err := in.tx.QueryRowContext(in.ctx, `SELECT id, project_id FROM sessions WHERE user_id = ? AND tool = ? AND tool_session = ?`,
		in.userID, e.Tool, e.Session).Scan(&ref.id, &ref.projectID); err != nil {
		return sessionRef{}, err
	}
	in.sessions[key] = ref
	return ref, nil
}

// apply stores one event. ok is false for events that are unusable.
func (in *ingestTx) apply(e event.Event) (ok bool, notes []int64, err error) {
	if e.Tool == "" || e.Session == "" || NormalizeProject(e.Project) == "" || e.Kind == "" ||
		len(e.Tool) > MaxToolBytes || len(e.Session) > MaxSessionBytes {
		return false, nil, nil
	}
	at := e.At.UTC().UnixMilli()
	if e.At.IsZero() {
		at = time.Now().UTC().UnixMilli()
	}
	ref, err := in.session(e, at)
	if err != nil {
		return false, nil, err
	}
	var okVal any
	if e.OK != nil {
		okVal = 0
		if *e.OK {
			okVal = 1
		}
	}
	// One path form everywhere, so the same file is never counted twice
	// (Windows tools report backslashes, git reports slashes).
	e.Path = filepath.ToSlash(e.Path)
	res, err := in.tx.ExecContext(in.ctx, `
INSERT INTO events (session_id, kind, at, turn, text, path, command, tool_name, ok) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ref.id, e.Kind, at, e.Turn, e.Text, e.Path, e.Command, e.ToolName, okVal)
	if err != nil {
		return false, nil, err
	}
	eventID, err := res.LastInsertId()
	if err != nil {
		return false, nil, err
	}
	if _, err := in.tx.ExecContext(in.ctx, `UPDATE sessions SET last_at = max(last_at, ?) WHERE id = ?`, at, ref.id); err != nil {
		return false, nil, err
	}

	switch e.Kind {
	case event.SessionEnd:
		_, err = in.tx.ExecContext(in.ctx, `UPDATE sessions SET ended_at = ?, end_reason = ? WHERE id = ?`, at, e.Reason, ref.id)
	case event.TaskUpdate:
		if e.TaskID != "" {
			_, err = in.tx.ExecContext(in.ctx, `
INSERT INTO tasks (session_id, task_id, subject, status, updated_at) VALUES (?, ?, ?, ?, ?)
ON CONFLICT (session_id, task_id) DO UPDATE SET
	subject = CASE WHEN excluded.subject <> '' THEN excluded.subject ELSE tasks.subject END,
	status = CASE WHEN excluded.status <> '' THEN excluded.status ELSE tasks.status END,
	updated_at = excluded.updated_at`,
				ref.id, e.TaskID, e.TaskSubject, e.TaskStatus, at)
		}
	case event.AssistantMessage:
		if eventID, err = in.addChangedFiles(ref, e, eventID); err != nil {
			break
		}
		var id int64
		id, err = in.turnNote(ref, e, eventID, at)
		if id != 0 {
			notes = append(notes, id)
		}
	case event.ToolCall:
		if e.OK != nil && *e.OK && e.Command != "" {
			var id int64
			id, err = in.failThenPass(ref, e, eventID, at)
			if id != 0 {
				notes = append(notes, id)
			}
		}
	}
	if err != nil {
		return false, nil, err
	}
	return true, notes, nil
}

// editedFiles lists files edited in the session between two event IDs
// (exclusive), most recent last, relative to the project where possible.
func (in *ingestTx) editedFiles(ref sessionRef, afterID, beforeID int64, turn string) ([]string, error) {
	q := `SELECT path FROM events WHERE session_id = ? AND kind = ? AND id > ? AND id < ?`
	args := []any{ref.id, event.FileEdit, afterID, beforeID}
	if turn != "" {
		q += ` AND turn = ?`
		args = append(args, turn)
	}
	q += ` GROUP BY path ORDER BY max(id)`
	rows, err := in.tx.QueryContext(in.ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var files []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		if p != "" && len(files) < MaxFiles {
			files = append(files, RelativePath(ref.project, p))
		}
	}
	return files, rows.Err()
}

// RelativePath shows p relative to project when it is inside it.
func RelativePath(project, p string) string {
	pp := filepath.ToSlash(p)
	root := strings.TrimRight(project, "/") + "/"
	if strings.HasPrefix(pp, root) {
		return strings.TrimPrefix(pp, root)
	}
	return pp
}

// addChangedFiles records files that git reported changed at the end of a
// turn and that were modified after the turn began, as file_edit events of
// that turn (unless already recorded). This catches edits made with shell
// commands. They are stored just before the assistant message, whose
// (possibly new) event ID is returned.
func (in *ingestTx) addChangedFiles(ref sessionRef, e event.Event, eventID int64) (int64, error) {
	if len(e.Changed) == 0 {
		return eventID, nil
	}
	q := `SELECT coalesce(max(at), 0) FROM events WHERE session_id = ? AND kind = ? AND id < ?`
	args := []any{ref.id, event.UserPrompt, eventID}
	if e.Turn != "" {
		q += ` AND turn = ?`
		args = append(args, e.Turn)
	}
	var turnStart int64
	if err := in.tx.QueryRowContext(in.ctx, q, args...).Scan(&turnStart); err != nil {
		return eventID, err
	}
	if turnStart == 0 {
		return eventID, nil // no known start of this turn: can't tell old changes from new
	}
	// Without a turn ID, "already recorded in this turn" means after its prompt.
	var promptID int64
	if e.Turn == "" {
		if err := in.tx.QueryRowContext(in.ctx, `SELECT coalesce(max(id), 0) FROM events WHERE session_id = ? AND kind = ? AND id < ?`,
			ref.id, event.UserPrompt, eventID).Scan(&promptID); err != nil {
			return eventID, err
		}
	}
	added := 0
	for _, c := range e.Changed {
		p := filepath.ToSlash(c.Path)
		if c.ModTime.UTC().UnixMilli() < turnStart || p == "" || len(p) > MaxProjectBytes {
			continue
		}
		var exists int
		if err := in.tx.QueryRowContext(in.ctx, `SELECT count(*) FROM events WHERE session_id = ? AND kind = ? AND path = ? AND turn = ? AND id > ? AND id < ?`,
			ref.id, event.FileEdit, p, e.Turn, promptID, eventID).Scan(&exists); err != nil {
			return eventID, err
		}
		if exists > 0 {
			continue
		}
		if _, err := in.tx.ExecContext(in.ctx, `INSERT INTO events (session_id, kind, at, turn, path, tool_name) VALUES (?, ?, ?, ?, ?, 'git')`,
			ref.id, event.FileEdit, c.ModTime.UTC().UnixMilli(), e.Turn, p); err != nil {
			return eventID, err
		}
		added++
	}
	if added == 0 {
		return eventID, nil
	}
	// Keep the message as the last event of its turn.
	var newID int64
	if err := in.tx.QueryRowContext(in.ctx, `SELECT max(id) + 1 FROM events`).Scan(&newID); err != nil {
		return eventID, err
	}
	_, err := in.tx.ExecContext(in.ctx, `UPDATE events SET id = ? WHERE id = ?`, newID, eventID)
	return newID, err
}

// turnNote is rule "turn" (SPEC.md §5.3c).
func (in *ingestTx) turnNote(ref sessionRef, e event.Event, eventID, at int64) (int64, error) {
	var afterID int64
	if e.Turn == "" {
		// No turn ID: the turn started at the last prompt before this message.
		if err := in.tx.QueryRowContext(in.ctx, `SELECT coalesce(max(id), 0) FROM events WHERE session_id = ? AND kind = ? AND id < ?`,
			ref.id, event.UserPrompt, eventID).Scan(&afterID); err != nil {
			return 0, err
		}
	}
	files, err := in.editedFiles(ref, afterID, eventID, e.Turn)
	if err != nil {
		return 0, err
	}
	text := strings.TrimSpace(e.Text)
	if !summary.Worthy(text, len(files)) {
		return 0, nil
	}
	title := summary.Title(text)
	if title == "" {
		if len(files) == 0 {
			return 0, nil // nothing readable and nothing edited
		}
		title = summary.EditedTitle(files)
	}
	typ := "progress"
	if len(files) > 0 {
		typ = "change"
	}
	n := NewNote{
		Tool: ref.tool, Session: ref.session, Type: typ, Title: title,
		Body: privacy.Truncate(text, MaxTurnBodyRunes), Files: files, Source: sourceRuleTag + "turn", Turn: e.Turn,
	}
	if e.Turn != "" {
		// The agent can finish the same turn twice (another Stop hook made it
		// continue). Keep one note per turn, holding the latest summary.
		var existing int64
		err := in.tx.QueryRowContext(in.ctx, `SELECT id FROM notes WHERE user_id = ? AND session = ? AND turn = ? AND source = ? ORDER BY id LIMIT 1`,
			in.userID, ref.session, e.Turn, n.Source).Scan(&existing)
		if err == nil {
			n.Project = ref.project
			if _, verr := validateNewNote(&n); verr != nil {
				return 0, nil
			}
			_, err = in.tx.ExecContext(in.ctx, `UPDATE notes SET type = ?, title = ?, body = ?, files = ?, updated_at = ? WHERE id = ?`,
				n.Type, n.Title, n.Body, encodeFiles(n.Files), at, existing)
			return 0, err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
	}
	return in.addNote(ref, n, at)
}

// failThenPass is rule "fail-then-pass": the same command failed earlier in
// the session, files were edited, and now it succeeds.
func (in *ingestTx) failThenPass(ref sessionRef, e event.Event, eventID, at int64) (int64, error) {
	var lastPass int64
	if err := in.tx.QueryRowContext(in.ctx, `
SELECT coalesce(max(id), 0) FROM events WHERE session_id = ? AND kind = ? AND ok = 1 AND command = ? AND id < ?`,
		ref.id, event.ToolCall, e.Command, eventID).Scan(&lastPass); err != nil {
		return 0, err
	}
	var failID int64
	var failText string
	err := in.tx.QueryRowContext(in.ctx, `
SELECT id, text FROM events WHERE session_id = ? AND kind = ? AND ok = 0 AND command = ? AND id > ? AND id < ?
ORDER BY id LIMIT 1`, ref.id, event.ToolCall, e.Command, lastPass, eventID).Scan(&failID, &failText)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	files, err := in.editedFiles(ref, failID, eventID, "")
	if err != nil {
		return 0, err
	}
	if len(files) == 0 {
		return 0, nil // passed without a change: a flaky command, not a fix
	}
	body := "Error: " + ErrorLine(failText) + "\nFixed by editing: " + strings.Join(files, ", ")
	return in.addNote(ref, NewNote{
		Tool: ref.tool, Session: ref.session, Type: "bugfix",
		Title: summary.Shorten("Fixed failing `"+summary.Shorten(e.Command, MaxCommandTitleLen)+"`", summary.MaxTitleRunes),
		Body:  privacy.Truncate(body, MaxTurnBodyRunes), Files: files, Source: sourceRuleTag + "fail-then-pass",
	}, at)
}

// errorLines is how many non-empty lines of an error are kept.
const errorLines = 2

// ErrorLine picks the informative part of a tool's error text.
func ErrorLine(text string) string {
	var lines []string
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "Exit code ") {
			continue
		}
		lines = append(lines, l)
		if len(lines) == errorLines {
			break
		}
	}
	return privacy.Truncate(strings.Join(lines, " "), MaxErrorLineRunes)
}

func (in *ingestTx) addNote(ref sessionRef, n NewNote, at int64) (int64, error) {
	n.Project = ref.project
	if _, err := validateNewNote(&n); err != nil {
		return 0, nil // a rule produced something unusable; skip the note, keep the events
	}
	return insertNote(in.ctx, in.tx, in.userID, ref.projectID, n, at)
}
