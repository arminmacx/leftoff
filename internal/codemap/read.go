package codemap

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// ErrPrivate: the user chose not to record this folder, so its code isn't
// read either.
var ErrPrivate = errors.New("this folder is private in leftoff's settings")

// Status is how far the code map of a project is.
type Status struct {
	State          string // "" (never read), indexing, ready
	Done, Total    int    // files read so far of those to read, while indexing
	Files, Symbols int
	IndexedAt      time.Time // the last full read
	ErrorFiles     int       // files the parser had to recover from a syntax error in
	Skipped        int       // files that couldn't be read
}

// ProjectStatus says how far the project with this key is; a project
// never read has an empty State.
func (d *DB) ProjectStatus(ctx context.Context, key string) (Status, error) {
	var s Status
	var id, at int64
	err := d.db.QueryRowContext(ctx, `SELECT id, state, done, total, indexed_at FROM projects WHERE key = ?`, key).
		Scan(&id, &s.State, &s.Done, &s.Total, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if at > 0 {
		s.IndexedAt = time.UnixMilli(at)
	}
	err = d.db.QueryRowContext(ctx, `SELECT count(*), coalesce(sum(has_error), 0), coalesce(sum(skipped <> ''), 0),
		(SELECT count(*) FROM symbols JOIN files f ON f.id = symbols.file_id WHERE f.project_id = ?)
		FROM files WHERE project_id = ?`, id, id).Scan(&s.Files, &s.ErrorFiles, &s.Skipped, &s.Symbols)
	return s, err
}

// Change is a definition an edit added, changed or removed.
type Change struct {
	Path, Qname, Kind, Change string
	Tool, Session             string // empty: found by a sweep, not an AI session's edit
	At                        time.Time
}

// RecentChanges lists the project's changes since a time, newest first.
func (d *DB) RecentChanges(ctx context.Context, key string, since time.Time, limit int) ([]Change, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT c.path, c.qname, c.kind, c.change, c.tool, c.session, c.at
		FROM changes c JOIN projects p ON p.id = c.project_id
		WHERE p.key = ? AND c.at >= ? ORDER BY c.at DESC, c.id DESC LIMIT ?`, key, since.UnixMilli(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Change
	for rows.Next() {
		var c Change
		var at int64
		if err := rows.Scan(&c.Path, &c.Qname, &c.Kind, &c.Change, &c.Tool, &c.Session, &at); err != nil {
			return nil, err
		}
		c.At = time.UnixMilli(at)
		out = append(out, c)
	}
	return out, rows.Err()
}
