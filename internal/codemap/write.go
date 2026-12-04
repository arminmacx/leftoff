package codemap

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

// FileState tells whether a file changed since it was read.
type FileState struct {
	Size    int64
	MtimeNs int64
	Hash    string
}

// Symbol is one definition, as leftoff-index found it.
type Symbol struct {
	Kind, Name, Qname    string
	Parent               int // index into the file's symbols, -1 at top level
	StartLine, EndLine   int
	Signature, Doc, Hash string
	Exported             bool
	Result               string // what calling it gives, or a variable's type (typenote's notation)
}

// Ref is one use of a name, or a field (kind field).
type Ref struct {
	Kind, Name, Qualifier, Alias string
	Recv                         string // a call through a value: the value's type; a field: its type
	Line                         int
}

// FileUpdate is one file as it is now.
type FileUpdate struct {
	Path, Lang string
	State      FileState
	HasError   bool
	Skipped    string // why it wasn't read; no symbols then
	Symbols    []Symbol
	Refs       []Ref
}

// Attribution is the AI session whose edit is being recorded; empty for a
// change found by a sweep (an editor, git pull, another tool).
type Attribution struct {
	Tool, Session string
}

// Project returns the id of the project with this key, adding it.
func (d *DB) Project(ctx context.Context, key, root string) (int64, error) {
	if _, err := d.db.ExecContext(ctx,
		`INSERT INTO projects (key, root) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET root = excluded.root`, key, root); err != nil {
		return 0, err
	}
	var id int64
	err := d.db.QueryRowContext(ctx, `SELECT id FROM projects WHERE key = ?`, key).Scan(&id)
	return id, err
}

// DropProject deletes a project's code map: its files, definitions, uses
// and changes.
func (d *DB) DropProject(ctx context.Context, key string) error {
	_, err := d.db.ExecContext(ctx, `DELETE FROM projects WHERE key = ?`, key)
	return err
}

// Recorded is the languages whose files' changes are recorded: those the
// project was read in full in. None before its first full read (reading
// a project, or a language, for the first time isn't a change).
func (d *DB) Recorded(ctx context.Context, projectID int64) (map[string]bool, error) {
	var at int64
	var langs string
	err := d.db.QueryRowContext(ctx, `SELECT indexed_at, langs FROM projects WHERE id = ?`, projectID).Scan(&at, &langs)
	if err != nil || at == 0 {
		return nil, err
	}
	out := map[string]bool{}
	for _, l := range strings.Fields(langs) {
		out[l] = true
	}
	return out, nil
}

// Files returns the state of every file of the project, by path.
func (d *DB) Files(ctx context.Context, projectID int64) (map[string]FileState, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT path, size, mtime_ns, hash FROM files WHERE project_id = ?`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]FileState{}
	for rows.Next() {
		var p string
		var s FileState
		if err := rows.Scan(&p, &s.Size, &s.MtimeNs, &s.Hash); err != nil {
			return nil, err
		}
		out[p] = s
	}
	return out, rows.Err()
}

// SetProgress records how far reading the project is.
func (d *DB) SetProgress(ctx context.Context, projectID int64, state string, done, total int) error {
	_, err := d.db.ExecContext(ctx, `UPDATE projects SET state = ?, done = ?, total = ? WHERE id = ?`, state, done, total, projectID)
	return err
}

// Finish marks a full read of the project done in languages langs, at git
// commit head, with the Go module path its go.mod names ("" without one).
func (d *DB) Finish(ctx context.Context, projectID int64, head, goModule string, jsPackages []JSPackage, langs []string, at time.Time) error {
	pkgs := ""
	if len(jsPackages) > 0 {
		b, err := json.Marshal(jsPackages)
		if err != nil {
			return err
		}
		pkgs = string(b)
	}
	_, err := d.db.ExecContext(ctx, `UPDATE projects SET state = 'ready', head = ?, go_module = ?, js_packages = ?, langs = ?, indexed_at = ?, done = total WHERE id = ?`,
		head, goModule, pkgs, strings.Join(langs, " "), at.UnixMilli(), projectID)
	return err
}

// Touch records a file whose time changed but whose contents didn't.
func (d *DB) Touch(ctx context.Context, projectID int64, path string, st FileState) error {
	_, err := d.db.ExecContext(ctx, `UPDATE files SET size = ?, mtime_ns = ? WHERE project_id = ? AND path = ?`,
		st.Size, st.MtimeNs, projectID, path)
	return err
}

// ClaimWindow is how far back an AI session's edit claims the changes a
// sweep found first in the same file (the memory tools check files before
// answering, sometimes before the helper reads the session's edit).
const ClaimWindow = 10 * time.Minute

// Claim credits a file's recent changes that no session was credited with
// to by.
func (d *DB) Claim(ctx context.Context, projectID int64, path string, by Attribution, now time.Time) error {
	_, err := d.db.ExecContext(ctx, `UPDATE changes SET tool = ?, session = ?
		WHERE project_id = ? AND path = ? AND tool = '' AND at >= ?`,
		by.Tool, by.Session, projectID, path, now.Add(-ClaimWindow).UnixMilli())
	return err
}

// Apply stores updated files and drops removed ones, in one transaction.
// For files in the languages record holds (Recorded), what their
// definitions gained, lost or changed (by their fingerprints) is kept in
// changes, credited to by.
func (d *DB) Apply(ctx context.Context, projectID int64, updates []FileUpdate, removed []string, record map[string]bool, by Attribution, at time.Time) error {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := at.UnixMilli()
	for _, path := range removed {
		var lang string
		err := tx.QueryRowContext(ctx, `SELECT lang FROM files WHERE project_id = ? AND path = ?`, projectID, path).Scan(&lang)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		old, err := dropFile(ctx, tx, projectID, path)
		if err != nil {
			return err
		}
		if record[lang] {
			if err := recordChanges(ctx, tx, projectID, path, old, nil, by, now); err != nil {
				return err
			}
		}
	}
	for _, u := range updates {
		old, err := dropFile(ctx, tx, projectID, u.Path)
		if err != nil {
			return err
		}
		if err := insertFile(ctx, tx, projectID, u, now); err != nil {
			return err
		}
		if record[u.Lang] && u.Skipped == "" {
			if err := recordChanges(ctx, tx, projectID, u.Path, old, u.Symbols, by, now); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// oldSymbol is what a file's definition was before an update.
type oldSymbol struct{ kind, hash string }

// dropFile deletes a file with its definitions and uses, returning its
// definitions by qualified name.
func dropFile(ctx context.Context, tx *sql.Tx, projectID int64, path string) (map[string]oldSymbol, error) {
	var fileID int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM files WHERE project_id = ? AND path = ?`, projectID, path).Scan(&fileID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	old := map[string]oldSymbol{}
	rows, err := tx.QueryContext(ctx, `SELECT qname, kind, body_hash FROM symbols WHERE file_id = ?`, fileID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var q string
		var s oldSymbol
		if err := rows.Scan(&q, &s.kind, &s.hash); err != nil {
			rows.Close()
			return nil, err
		}
		old[q] = s
	}
	rows.Close()
	if _, err := tx.ExecContext(ctx, `DELETE FROM files WHERE id = ?`, fileID); err != nil { // symbols and refs follow
		return nil, err
	}
	return old, nil
}

func insertFile(ctx context.Context, tx *sql.Tx, projectID int64, u FileUpdate, now int64) error {
	res, err := tx.ExecContext(ctx,
		`INSERT INTO files (project_id, path, lang, size, mtime_ns, hash, has_error, skipped, indexed_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		projectID, u.Path, u.Lang, u.State.Size, u.State.MtimeNs, u.State.Hash, u.HasError, u.Skipped, now)
	if err != nil {
		return err
	}
	fileID, err := res.LastInsertId()
	if err != nil {
		return err
	}
	ids := make([]int64, len(u.Symbols))
	for i, s := range u.Symbols {
		var parent any
		if s.Parent >= 0 && s.Parent < i {
			parent = ids[s.Parent]
		}
		r, err := tx.ExecContext(ctx,
			`INSERT INTO symbols (file_id, parent_id, kind, name, qname, start_line, end_line, signature, doc, body_hash, exported, result)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			fileID, parent, s.Kind, s.Name, s.Qname, s.StartLine, s.EndLine, s.Signature, s.Doc, s.Hash, s.Exported, s.Result)
		if err != nil {
			return err
		}
		if ids[i], err = r.LastInsertId(); err != nil {
			return err
		}
	}
	for seq, r := range u.Refs {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO refs (file_id, seq, line, kind, name, qualifier, alias, recv) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			fileID, seq, r.Line, r.Kind, r.Name, r.Qualifier, r.Alias, r.Recv); err != nil {
			return err
		}
	}
	return nil
}

// recordChanges compares a file's definitions before and after. A
// definition that only changed because something inside it did (a class
// whose method changed) isn't listed itself.
func recordChanges(ctx context.Context, tx *sql.Tx, projectID int64, path string, old map[string]oldSymbol, now []Symbol, by Attribution, at int64) error {
	type change struct{ qname, kind, what string }
	var found []change
	seen := map[string]bool{}
	for _, s := range now {
		if seen[s.Qname] { // two definitions with one name (overloads): the first speaks for both
			continue
		}
		seen[s.Qname] = true
		switch o, had := old[s.Qname]; {
		case !had:
			found = append(found, change{s.Qname, s.Kind, "added"})
		case o.hash != s.Hash:
			found = append(found, change{s.Qname, s.Kind, "changed"})
		}
	}
	for q, o := range old {
		if !seen[q] {
			found = append(found, change{q, o.kind, "removed"})
		}
	}
	for _, c := range found {
		if c.what == "changed" && slices.ContainsFunc(found, func(in change) bool { return strings.HasPrefix(in.qname, c.qname+".") }) {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO changes (project_id, path, qname, kind, change, tool, session, at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			projectID, path, c.qname, c.kind, c.what, by.Tool, by.Session, at); err != nil {
			return err
		}
	}
	return nil
}
