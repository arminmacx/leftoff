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

// LastSession is the newest session of tool, other than except, that
// changed the project's code: its id, when its first change was, and its
// changes (one per definition, newest first, at most limit).
func (d *DB) LastSession(ctx context.Context, key, tool, except string, limit int) (string, time.Time, []Change, error) {
	var session string
	err := d.db.QueryRowContext(ctx, `SELECT c.session FROM changes c JOIN projects p ON p.id = c.project_id
		WHERE p.key = ? AND c.tool = ? AND c.session <> ? ORDER BY c.at DESC, c.id DESC LIMIT 1`, key, tool, except).Scan(&session)
	if errors.Is(err, sql.ErrNoRows) {
		return "", time.Time{}, nil, nil
	}
	if err != nil {
		return "", time.Time{}, nil, err
	}
	var first int64
	if err := d.db.QueryRowContext(ctx, `SELECT min(c.at) FROM changes c JOIN projects p ON p.id = c.project_id
		WHERE p.key = ? AND c.tool = ? AND c.session = ?`, key, tool, session).Scan(&first); err != nil {
		return "", time.Time{}, nil, err
	}
	cs, err := d.changes(ctx, `p.key = ? AND c.tool = ? AND c.session = ?`, []any{key, tool, session}, limit)
	return session, time.UnixMilli(first), cs, err
}

// ChangedSince lists the project's changes from a time on made by anyone
// but one session (other tools, or outside any AI session), one per
// definition, newest first.
func (d *DB) ChangedSince(ctx context.Context, key string, since time.Time, tool, session string, limit int) ([]Change, error) {
	return d.changes(ctx, `p.key = ? AND c.at >= ? AND NOT (c.tool = ? AND c.session = ?)`,
		[]any{key, since.UnixMilli(), tool, session}, limit)
}

// changes lists changes matching where, the newest per definition.
func (d *DB) changes(ctx context.Context, where string, args []any, limit int) ([]Change, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT c.path, c.qname, c.kind, c.change, c.tool, c.session, max(c.at)
		FROM changes c JOIN projects p ON p.id = c.project_id
		WHERE `+where+` GROUP BY c.path, c.qname ORDER BY max(c.at) DESC, max(c.id) DESC LIMIT ?`, append(args, limit)...)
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

// Line is where a definition starts now, 0 if it's gone.
func (d *DB) Line(ctx context.Context, key, path, qname string) (int, error) {
	var line int
	err := d.db.QueryRowContext(ctx, `SELECT s.start_line FROM symbols s JOIN files f ON f.id = s.file_id JOIN projects p ON p.id = f.project_id
		WHERE p.key = ? AND f.path = ? AND s.qname = ? ORDER BY s.start_line LIMIT 1`, key, path, qname).Scan(&line)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return line, err
}
