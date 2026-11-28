package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/arminmacx/leftoff/internal/event"
	"github.com/arminmacx/leftoff/internal/privacy"
	"github.com/arminmacx/leftoff/internal/summary"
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
	e.Path = slashPath(e.Path)
	if e.Kind == event.AssistantMessage {
		// Agents link local files as [name](file:///abs/path#L2): keep the
		// name, drop the address (it costs card tokens and says nothing new).
		e.Text = localFileLink.ReplaceAllString(e.Text, "$1$2")
	}
	sig := ""
	if e.Kind == event.ToolCall && e.OK != nil && !*e.OK {
		sig = ErrorSignature(e.Text)
	}
	text := e.Text
	if e.Kind == event.UserAnswer {
		text = "Asked: " + e.Question + "\nAnswer: " + e.Text // the row keeps its question
	}
	res, err := in.tx.ExecContext(in.ctx, `
INSERT INTO events (session_id, kind, at, turn, text, path, command, tool_name, ok, sig) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ref.id, e.Kind, at, e.Turn, text, e.Path, e.Command, e.ToolName, okVal, sig)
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
		if err == nil {
			var ids []int64
			ids, err = in.commitNotes(ref, e, eventID, at)
			notes = append(notes, ids...)
		}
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
		if err == nil {
			var ids []int64
			ids, err = in.newDependencies(ref, e, eventID, at)
			notes = append(notes, ids...)
		}
		if err == nil {
			var ids []int64
			ids, err = in.commitNotes(ref, e, eventID, at)
			notes = append(notes, ids...)
		}
	case event.UserAnswer:
		var id int64
		id, err = in.answerNote(ref, e, at)
		if id != 0 {
			notes = append(notes, id)
		}
	case event.ToolCall:
		var id int64
		if e.OK != nil && *e.OK && e.Command != "" {
			id, err = in.failThenPass(ref, e, eventID, at)
		} else if sig != "" {
			id, err = in.repeatedError(ref, e, sig, at)
		}
		if id != 0 {
			notes = append(notes, id)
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
	pp := slashPath(p)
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
	turnStart, err := in.turnStart(ref, e, eventID)
	if err != nil {
		return eventID, err
	}
	if turnStart == 0 {
		return eventID, nil // no known start of this turn: can't tell old changes from new
	}
	// Without a turn ID, "already recorded in this turn" means after its prompt.
	var promptID int64
	if e.Turn == "" {
		if err := in.tx.QueryRowContext(in.ctx, `SELECT coalesce(max(id), 0) FROM events WHERE session_id = ? AND kind IN (?, ?) AND id < ?`,
			ref.id, event.UserPrompt, event.TurnStart, eventID).Scan(&promptID); err != nil {
			return eventID, err
		}
	}
	turnEnd := e.At.Add(changedSlack).UTC().UnixMilli()
	added := 0
	for _, c := range e.Changed {
		p := slashPath(c.Path)
		mod := c.ModTime.UTC().UnixMilli()
		if mod < turnStart || mod > turnEnd || p == "" || len(p) > MaxProjectBytes {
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
	_, err = in.tx.ExecContext(in.ctx, `UPDATE events SET id = ? WHERE id = ?`, newID, eventID)
	return newID, err
}

// changedSlack: files changed this long after a turn ended still count for
// it (the agent's last write and the end-of-turn event are not instantaneous).
const changedSlack = 2 * time.Second

// turnStart is the time of the prompt that began the turn ending at
// eventID (0 if unknown).
func (in *ingestTx) turnStart(ref sessionRef, e event.Event, eventID int64) (int64, error) {
	q := `SELECT coalesce(max(at), 0) FROM events WHERE session_id = ? AND kind IN (?, ?) AND id < ?`
	args := []any{ref.id, event.UserPrompt, event.TurnStart, eventID}
	if e.Turn != "" {
		q += ` AND turn = ?`
		args = append(args, e.Turn)
	}
	var t int64
	err := in.tx.QueryRowContext(in.ctx, q, args...).Scan(&t)
	return t, err
}

// turnNote is rule "turn" (SPEC.md §5.3c).
func (in *ingestTx) turnNote(ref sessionRef, e event.Event, eventID, at int64) (int64, error) {
	var afterID int64
	if e.Turn == "" {
		// No turn ID: the turn started at the last prompt before this message.
		if err := in.tx.QueryRowContext(in.ctx, `SELECT coalesce(max(id), 0) FROM events WHERE session_id = ? AND kind IN (?, ?) AND id < ?`,
			ref.id, event.UserPrompt, event.TurnStart, eventID).Scan(&afterID); err != nil {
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
	if len(files) == 0 && summary.SmallTalkReply(text) {
		chat, err := in.smallTalk(ref, e, eventID)
		if err != nil || chat {
			return 0, err
		}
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

// workKinds are the events that show a turn did something.
var workKinds = []any{event.ToolCall, event.FileRead, event.FileEdit, event.TaskUpdate, event.UserAnswer}

// smallTalk reports whether the turn ending at eventID was small talk: the
// user typed a short prompt (summary.SmallTalkPrompt) and the agent used
// no tools (the caller checks the reply). The hook's saved line follows the same rule (smalltalk.go).
func (in *ingestTx) smallTalk(ref sessionRef, e event.Event, eventID int64) (bool, error) {
	q := `SELECT id, kind, text FROM events WHERE session_id = ? AND kind IN (?, ?) AND id < ?`
	args := []any{ref.id, event.UserPrompt, event.TurnStart, eventID}
	if e.Turn != "" {
		q += ` AND turn = ?`
		args = append(args, e.Turn)
	}
	var promptID int64
	var kind, prompt string
	err := in.tx.QueryRowContext(in.ctx, q+` ORDER BY id DESC LIMIT 1`, args...).Scan(&promptID, &kind, &prompt)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil || kind != event.UserPrompt || !summary.SmallTalkPrompt(prompt) {
		return false, err
	}
	q = `SELECT count(*) FROM events WHERE session_id = ? AND id > ? AND id < ? AND kind IN (?, ?, ?, ?, ?)`
	args = append([]any{ref.id, promptID, eventID}, workKinds...)
	if e.Turn != "" {
		q += ` AND turn = ?`
		args = append(args, e.Turn)
	}
	var work int
	err = in.tx.QueryRowContext(in.ctx, q, args...).Scan(&work)
	return work == 0, err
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

// Rule limits.
const (
	// RepeatedErrorSessions: an error seen in this many sessions becomes a gotcha.
	RepeatedErrorSessions = 2
	// MaxDepNotesPerTurn: more new dependencies than this in one manifest
	// make one combined note instead of one each.
	MaxDepNotesPerTurn = 3
	maxSignatureRunes  = 160
)

// localFileLink is a Markdown link to a local file.
// Not an image (![…](…)); one level of brackets in the path is allowed.
var localFileLink = regexp.MustCompile(`(^|[^!])\[([^\]\n]+)\]\(file://(?:[^()\s]|\([^()\s]*\))*\)`)

var (
	sigPath   = regexp.MustCompile(`(?:[A-Za-z]:)?[\\/]?[\w.\-]+(?:[\\/][\w.\-]+)+`)
	sigHex    = regexp.MustCompile(`\b(?:0x)?[0-9a-fA-F]{6,}\b`)
	sigNumber = regexp.MustCompile(`\d+`)
	sigQuoted = regexp.MustCompile(`'[^']*'|"[^"]*"`)
)

// ErrorSignature reduces an error to its shape, so the same error with
// different paths, line numbers or values matches itself.
func ErrorSignature(text string) string {
	line := strings.ToLower(ErrorLine(text))
	if line == "" {
		return ""
	}
	line = sigQuoted.ReplaceAllString(line, "<s>")
	line = sigPath.ReplaceAllString(line, "<path>")
	line = sigHex.ReplaceAllString(line, "<hex>")
	line = sigNumber.ReplaceAllString(line, "#")
	return privacy.Truncate(strings.Join(strings.Fields(line), " "), maxSignatureRunes)
}

// answerNote is rule "answer": the user's answer to a question the agent
// asked is a decision (SPEC.md §5.3b).
func (in *ingestTx) answerNote(ref sessionRef, e event.Event, at int64) (int64, error) {
	if strings.TrimSpace(e.Text) == "" || e.Question == "" || e.AnswerKey == "" {
		return 0, nil
	}
	key := "answer:" + e.AnswerKey
	if exists, err := in.ruleNoteExists(ref, key); err != nil || exists {
		return 0, err
	}
	answer, _, _ := strings.Cut(e.Text, "\n")
	title := answer
	if e.Header != "" {
		title = e.Header + ": " + answer
	}
	return in.addNote(ref, NewNote{
		Tool: ref.tool, Session: ref.session, Type: "decision",
		Title:  summary.Shorten(title, MaxTitleRunes),
		Body:   privacy.Truncate("Asked: "+e.Question+"\nAnswer: "+e.Text, MaxBodyRunes),
		Source: sourceRuleTag + "answer", RuleKey: key,
	}, at)
}

func (in *ingestTx) ruleNoteExists(ref sessionRef, key string) (bool, error) {
	var n int
	err := in.tx.QueryRowContext(in.ctx, `SELECT count(*) FROM notes WHERE user_id = ? AND project_id = ? AND rule_key = ?`,
		in.userID, ref.projectID, key).Scan(&n)
	return n > 0, err
}

// repeatedError is rule "repeated-error": the same error shape in
// RepeatedErrorSessions sessions of this tool in this project.
func (in *ingestTx) repeatedError(ref sessionRef, e event.Event, sig string, at int64) (int64, error) {
	var sessions int
	if err := in.tx.QueryRowContext(in.ctx, `
SELECT count(DISTINCT ev.session_id) FROM events ev JOIN sessions s ON s.id = ev.session_id
WHERE s.user_id = ? AND s.project_id = ? AND s.tool = ? AND ev.sig = ?`, in.userID, ref.projectID, ref.tool, sig).Scan(&sessions); err != nil {
		return 0, err
	}
	if sessions < RepeatedErrorSessions {
		return 0, nil
	}
	key := "err:" + sig
	if exists, err := in.ruleNoteExists(ref, key); err != nil || exists {
		return 0, err
	}
	errLine := ErrorLine(e.Text)
	body := fmt.Sprintf("Seen in %d sessions, last from `%s`.\nError: %s", sessions, summary.Shorten(e.Command, MaxCommandTitleLen), errLine)
	var fixID int64
	var fixTitle string
	err := in.tx.QueryRowContext(in.ctx, `
SELECT id, title FROM notes WHERE user_id = ? AND project_id = ? AND type = 'bugfix' AND instr(body, ?) > 0
ORDER BY created_at DESC LIMIT 1`, in.userID, ref.projectID, errLine).Scan(&fixID, &fixTitle)
	if err == nil {
		body += fmt.Sprintf("\nFixed before: #%d %s", fixID, fixTitle)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	return in.addNote(ref, NewNote{
		Tool: ref.tool, Session: ref.session, Type: "gotcha",
		Title: summary.Shorten("Recurring error: "+errLine, summary.MaxTitleRunes),
		Body:  privacy.Truncate(body, MaxTurnBodyRunes), Source: sourceRuleTag + "repeated-error", RuleKey: key,
	}, at)
}

// newDependencies is rule "new-dependency": packages added to a manifest
// that was modified during this turn, each noted once per project.
func (in *ingestTx) newDependencies(ref sessionRef, e event.Event, eventID, at int64) ([]int64, error) {
	if len(e.Deps) == 0 {
		return nil, nil
	}
	start, err := in.turnStart(ref, e, eventID)
	if err != nil || start == 0 {
		return nil, err
	}
	touched := map[string]bool{}
	for _, c := range e.Changed {
		if c.ModTime.UTC().UnixMilli() >= start {
			touched[slashPath(c.Path)] = true
		}
	}
	byManifest := map[string][]string{}
	known := map[string]map[string]bool{} // manifest -> dependency names already noted
	var order []string
	for _, d := range e.Deps {
		m := slashPath(d.Manifest)
		if !touched[m] {
			continue
		}
		if known[m] == nil {
			k, err := in.notedDeps(ref, RelativePath(ref.project, m))
			if err != nil {
				return nil, err
			}
			known[m] = k
		}
		if known[m][d.Name] {
			continue
		}
		if _, ok := byManifest[m]; !ok {
			order = append(order, m)
		}
		byManifest[m] = append(byManifest[m], d.Name)
	}
	// The reason for a dependency is often in the user's prompt, not the reply.
	var prompt string
	// A turn the tool started itself has no prompt: its start has no text.
	q := `SELECT text FROM events WHERE session_id = ? AND kind IN (?, ?) AND id < ?`
	args := []any{ref.id, event.UserPrompt, event.TurnStart, eventID}
	if e.Turn != "" {
		q += ` AND turn = ?`
		args = append(args, e.Turn)
	}
	if err := in.tx.QueryRowContext(in.ctx, q+` ORDER BY id DESC LIMIT 1`, args...).Scan(&prompt); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	var ids []int64
	for _, m := range order {
		names := byManifest[m]
		rel := RelativePath(ref.project, m)
		if len(names) > MaxDepNotesPerTurn {
			id, err := in.addNote(ref, NewNote{
				Tool: ref.tool, Session: ref.session, Type: "decision",
				Title: summary.Shorten(fmt.Sprintf("Added %d dependencies to %s", len(names), rel), summary.MaxTitleRunes),
				Body:  privacy.Truncate("Added: "+strings.Join(names, ", "), MaxTurnBodyRunes),
				Files: []string{rel}, Source: sourceRuleTag + "new-dependency", RuleKey: "dep:" + rel + ":" + strings.Join(names, ","),
			}, at)
			if err != nil {
				return ids, err
			}
			if id != 0 {
				ids = append(ids, id)
			}
			continue
		}
		for _, name := range names {
			body := "Added to " + rel + "."
			for _, src := range []string{prompt, e.Text} {
				if why := sentenceMentioning(src, name); why != "" {
					body += "\n" + why
				}
			}
			id, err := in.addNote(ref, NewNote{
				Tool: ref.tool, Session: ref.session, Type: "decision",
				Title: summary.Shorten(fmt.Sprintf("Added dependency %s (%s)", name, filepath.Base(m)), summary.MaxTitleRunes),
				Body:  privacy.Truncate(body, MaxTurnBodyRunes), Files: []string{rel},
				Source: sourceRuleTag + "new-dependency", RuleKey: "dep:" + rel + ":" + name,
			}, at)
			if err != nil {
				return ids, err
			}
			if id != 0 {
				ids = append(ids, id)
			}
		}
	}
	return ids, nil
}

// notedDeps returns the dependency names of a manifest that already have a
// note, whether one each ("dep:<manifest>:<name>") or combined
// ("dep:<manifest>:<a>,<b>,…").
func (in *ingestTx) notedDeps(ref sessionRef, manifest string) (map[string]bool, error) {
	prefix := "dep:" + manifest + ":"
	rows, err := in.tx.QueryContext(in.ctx, `SELECT rule_key FROM notes WHERE user_id = ? AND project_id = ? AND substr(rule_key, 1, ?) = ?`,
		in.userID, ref.projectID, len(prefix), prefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		for _, name := range strings.Split(strings.TrimPrefix(key, prefix), ",") {
			out[name] = true
		}
	}
	return out, rows.Err()
}

// sentenceMentioning returns the first sentence of text that names word,
// which is usually the agent's reason for adding it.
func sentenceMentioning(text, word string) string {
	flat := strings.Join(strings.Fields(text), " ")
	start := 0
	for i := 0; i <= len(flat); i++ {
		end := i == len(flat) || ((flat[i] == '.' || flat[i] == '!' || flat[i] == '?') && (i+1 == len(flat) || flat[i+1] == ' '))
		if !end {
			continue
		}
		stop := i
		if i < len(flat) {
			stop = i + 1
		}
		if s := strings.TrimSpace(flat[start:stop]); containsWord(s, word) {
			return privacy.Truncate(s, MaxErrorLineRunes)
		}
		start = stop
	}
	return ""
}

// containsWord reports whether word appears in s not as part of a longer
// name ("ms" is not in "items").
func containsWord(s, word string) bool {
	isNameChar := func(b byte) bool {
		return b == '_' || b == '-' || b == '/' || b == '.' || b == '@' ||
			(b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
	}
	for i := 0; ; {
		j := strings.Index(s[i:], word)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(word)
		before := start == 0 || !isNameChar(s[start-1]) || s[start-1] == '.' && (start < 2 || !isNameChar(s[start-2]))
		after := end == len(s) || !isNameChar(s[end]) || s[end] == '.' && (end+1 == len(s) || !isNameChar(s[end+1]))
		if before && after {
			return true
		}
		i = start + 1
	}
}
