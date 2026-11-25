package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/arminmacx/leftoff-mem/internal/summary"
)

// Moving a computer's memory to a server (SPEC.md §4 step 6).
const MaxImportNotes = 500 // notes per import request

// ExportNote is a note as it leaves a computer: with its rule key, so the
// server's rules recognise the fact it records.
type ExportNote struct {
	Note
	RuleKey string `json:"rule_key,omitempty"`
}

// ImportResult counts what happened to sent notes.
type ImportResult struct {
	Imported int `json:"imported"`
	Already  int `json:"already"` // sent before, or the same fact is already here
	Private  int `json:"private"` // in a folder private on the server
	Invalid  int `json:"invalid"` // can't be stored here (e.g. an unknown type)
}

// ExportNotes reads up to limit notes with an ID above after, oldest ID
// first, from the database in dir. It opens the file read-only and takes
// no lock, so it works while the helper runs.
func ExportNotes(ctx context.Context, dir string, after int64, limit int) ([]ExportNote, error) {
	path := filepath.Join(dir, DBFileName)
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil // nothing recorded here
		}
		return nil, err
	}
	if err := requireDatabaseFile(path); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", checkDSN(path)+"&_pragma=query_only(1)")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `SELECT `+noteColumns+`, n.rule_key FROM notes n JOIN projects p ON p.id = n.project_id
WHERE n.user_id = ? AND n.id > ? ORDER BY n.id LIMIT ?`, LocalUserID, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ExportNote
	for rows.Next() {
		var e ExportNote
		var files string
		var created, updated int64
		if err := rows.Scan(&e.ID, &e.Project, &e.Tool, &e.Session, &e.Type, &e.Title, &e.Body, &files, &e.Source, &e.Confidence, &created, &updated, &e.RuleKey); err != nil {
			return nil, err
		}
		if json.Unmarshal([]byte(files), &e.Files) != nil {
			e.Files = nil // a damaged files list doesn't stop the note from moving
		}
		e.CreatedAt, e.UpdatedAt = time.UnixMilli(created).UTC(), time.UnixMilli(updated).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}

// ImportNotes stores notes sent from a computer's own database. computer
// identifies that computer for good (not its pairing), so each note is
// stored once however often it is sent. Notes keep their dates, tool,
// session and rule key; a note whose rule key is already here (the same
// fact) isn't stored again. private reports folders private here.
func (s *Store) ImportNotes(ctx context.Context, userID int64, computer string, notes []ExportNote, private func(project string) bool) (ImportResult, error) {
	var res ImportResult
	if len(notes) > MaxImportNotes {
		return res, invalid("send at most %d notes at a time", MaxImportNotes)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return res, err
	}
	defer tx.Rollback()
	now := time.Now().UTC().UnixMilli()
	for _, n := range notes {
		source := computer + ":" + strconv.FormatInt(n.ID, 10)
		var seen int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM imported_notes WHERE user_id = ? AND source = ?`, userID, source).Scan(&seen); err != nil {
			return res, err
		}
		if seen > 0 {
			res.Already++
			continue
		}
		title := n.Title
		if utf8.RuneCountInString(title) > MaxTitleRunes {
			title = summary.Shorten(title, MaxTitleRunes) // an older, longer title: shortened, not lost
		}
		nn := NewNote{Project: n.Project, Tool: n.Tool, Session: n.Session, Type: n.Type, Title: title, Body: n.Body,
			Files: n.Files, Source: n.Source, Confidence: &n.Confidence, RuleKey: n.RuleKey}
		key, verr := validateNewNote(&nn)
		if verr != nil {
			res.Invalid++
			continue
		}
		if private(key) {
			res.Private++
			continue
		}
		projectID, err := ensureProject(ctx, tx, userID, key, now)
		if err != nil {
			return res, err
		}
		if nn.RuleKey != "" {
			var same int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM notes WHERE user_id = ? AND project_id = ? AND rule_key = ?`,
				userID, projectID, nn.RuleKey).Scan(&same); err != nil {
				return res, err
			}
			if same > 0 {
				res.Already++
				continue
			}
		}
		created, updated := n.CreatedAt.UTC().UnixMilli(), n.UpdatedAt.UTC().UnixMilli()
		if n.CreatedAt.IsZero() {
			created = now
		}
		if updated < created {
			updated = created
		}
		r, err := tx.ExecContext(ctx, `
INSERT INTO notes (user_id, project_id, tool, session, type, title, body, files, source, confidence, created_at, updated_at, turn, rule_key)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?)`,
			userID, projectID, nn.Tool, nn.Session, nn.Type, nn.Title, nn.Body, encodeFiles(nn.Files), nn.Source, *nn.Confidence, created, updated, nn.RuleKey)
		if err != nil {
			return res, err
		}
		id, err := r.LastInsertId()
		if err != nil {
			return res, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO imported_notes (user_id, source, note_id) VALUES (?, ?, ?)`, userID, source, id); err != nil {
			return res, err
		}
		res.Imported++
	}
	if err := tx.Commit(); err != nil {
		return res, err
	}
	if res.Imported > 0 {
		s.markDirty()
	}
	return res, nil
}
