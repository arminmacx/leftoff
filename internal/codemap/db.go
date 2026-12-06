// Package codemap keeps leftoff's code map: every project's files, the
// definitions in them (functions, types, ...) with their lines, and the
// uses between them (calls, imports, inheritance). It lives in its own
// database file next to the memory database, which it never touches, so
// it can be deleted and rebuilt at any time (SPEC.md, code map design).
// leftoff-index writes it; leftoff reads it.
package codemap

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

// FileName is the code map's database file in the data folder.
const FileName = "codemap.db"

// BusyTimeout is how long a reader or the writer waits for the other.
const BusyTimeout = 10 * time.Second

// DB is an open code map.
type DB struct {
	db *sql.DB
}

// migrations[i] upgrades the schema from version i to i+1. A newer schema
// than this build knows means the file came from a newer leftoff: it is a
// cache, so it is rebuilt rather than refused.
var migrations = []string{`
CREATE TABLE projects (
	id         INTEGER PRIMARY KEY,
	key        TEXT    NOT NULL UNIQUE, -- the project folder, as the memory spells it
	root       TEXT    NOT NULL,        -- the folder on this computer
	head       TEXT    NOT NULL DEFAULT '', -- git commit when last swept
	state      TEXT    NOT NULL DEFAULT '', -- indexing, ready
	done       INTEGER NOT NULL DEFAULT 0,
	total      INTEGER NOT NULL DEFAULT 0,
	indexed_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE files (
	id         INTEGER PRIMARY KEY,
	project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	path       TEXT    NOT NULL, -- relative to the project root, with /
	lang       TEXT    NOT NULL,
	size       INTEGER NOT NULL,
	mtime_ns   INTEGER NOT NULL,
	hash       TEXT    NOT NULL,
	has_error  INTEGER NOT NULL DEFAULT 0, -- the parser recovered from a syntax error
	skipped    TEXT    NOT NULL DEFAULT '', -- why it wasn't read (too slow, unreadable)
	indexed_at INTEGER NOT NULL,
	UNIQUE (project_id, path)
);
CREATE TABLE symbols (
	id         INTEGER PRIMARY KEY,
	file_id    INTEGER NOT NULL REFERENCES files(id) ON DELETE CASCADE,
	parent_id  INTEGER, -- the enclosing definition
	kind       TEXT    NOT NULL,
	name       TEXT    NOT NULL,
	qname      TEXT    NOT NULL,
	start_line INTEGER NOT NULL,
	end_line   INTEGER NOT NULL,
	signature  TEXT    NOT NULL,
	doc        TEXT    NOT NULL,
	body_hash  TEXT    NOT NULL,
	exported   INTEGER NOT NULL
);
CREATE INDEX symbols_by_file ON symbols (file_id);
CREATE INDEX symbols_by_name ON symbols (name);
-- A file's uses, kept together in source order (they are always read per
-- file); which definition a use is in follows from the definitions' lines.
CREATE TABLE refs (
	file_id   INTEGER NOT NULL REFERENCES files(id) ON DELETE CASCADE,
	seq       INTEGER NOT NULL,
	line      INTEGER NOT NULL,
	kind      TEXT    NOT NULL,
	name      TEXT    NOT NULL,
	qualifier TEXT    NOT NULL,
	alias     TEXT    NOT NULL,
	PRIMARY KEY (file_id, seq)
) WITHOUT ROWID;
CREATE INDEX refs_by_name ON refs (name);
-- Which definitions an edit changed, and in which session.
CREATE TABLE changes (
	id         INTEGER PRIMARY KEY,
	project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	path       TEXT    NOT NULL,
	qname      TEXT    NOT NULL,
	kind       TEXT    NOT NULL,
	change     TEXT    NOT NULL, -- added, changed, removed
	tool       TEXT    NOT NULL,
	session    TEXT    NOT NULL,
	at         INTEGER NOT NULL
);
CREATE INDEX changes_by_project ON changes (project_id, at DESC);
`, `
-- go.mod's module path at the project root: imports of it reach the root package.
ALTER TABLE projects ADD COLUMN go_module TEXT NOT NULL DEFAULT '';
`, `
-- Types (typenote's notation): the value a call is made through, a
-- field's type (refs of kind field), what a function gives or a variable is.
ALTER TABLE refs ADD COLUMN recv TEXT NOT NULL DEFAULT '';
ALTER TABLE symbols ADD COLUMN result TEXT NOT NULL DEFAULT '';
-- Files read before types were recorded are read again (their definitions
-- are the same, so no change is recorded).
UPDATE files SET hash = '', mtime_ns = 0;
`, `
-- The languages a project was read in full in (space-separated): a file new
-- in one of them is a change; one in a language read for the first time
-- isn't (builds before this one read Go and Python).
ALTER TABLE projects ADD COLUMN langs TEXT NOT NULL DEFAULT 'go python';
`, `
-- Its JavaScript packages (package.json files, as JSON): imports by their
-- names. Recorded at the next full read; until then such imports are
-- decided as before (by the names' paths).
ALTER TABLE projects ADD COLUMN js_packages TEXT NOT NULL DEFAULT '';
`}

// contentSteps are changes to a code map's contents that leave its schema as it
// is, each done once (recorded in the table steps): builds that know the
// schema go on reading it. A new schema version is only for what older
// builds can't read, since builds up to 0.29.0-beta.4 delete a code map
// newer than they know.
//
// A step is done once per code map: files an older build reads again after
// it (an older leftoff installed again) aren't redone when the newer one
// comes back, until they change.
var contentSteps = []struct{ name, sql string }{
	// JavaScript files read before modules were marked (refs of kind
	// module) are read again (their definitions are the same, so no change
	// is recorded).
	{"js-modules", `UPDATE files SET hash = '', mtime_ns = 0 WHERE lang IN ('javascript', 'typescript', 'tsx')`},
	// Renamed exports, import module marks, JavaScript's default keyword
	// forms: read again likewise (a map that ran js-modules before they
	// were recorded gets them too).
	{"js-exports", `UPDATE files SET hash = '', mtime_ns = 0 WHERE lang IN ('javascript', 'typescript', 'tsx')`},
	// Definitions exported under another name, looked up by that name.
	// An index adds nothing older builds can't read, so it is a step, not
	// a schema version.
	{"export-alias-index", `CREATE INDEX IF NOT EXISTS refs_by_export_alias ON refs (alias) WHERE kind = 'export'`},
	{"js-types", `UPDATE files SET hash = '', mtime_ns = 0 WHERE lang IN ('javascript', 'typescript', 'tsx')`},
}

// Open opens (or creates) the code map in dataDir. One written by a newer
// leftoff is left as it is (ErrNewer): an AI session started before an
// update still runs the older build, and the newer one keeps the changes
// recorded in it. Content steps are left to the indexer, so a reader (a
// hook among them) doesn't wait for one; an older schema is still brought
// up to date here, as the reader's questions need it.
func Open(ctx context.Context, dataDir string) (*DB, error) {
	return open(ctx, filepath.Join(dataDir, FileName), false)
}

// Forget drops project key from the code map in dataDir (a folder made
// private), also from one a newer leftoff wrote: no upgrade is run, and
// only a project that is there is written. Later schemas keep this so: a
// project is its row in projects, and what is read from it goes with the
// row.
func Forget(ctx context.Context, dataDir, key string) error {
	path := filepath.Join(dataDir, FileName)
	if _, err := os.Stat(path); err != nil {
		return nil // no code map
	}
	db, err := sql.Open("sqlite", path+fmt.Sprintf("?_pragma=busy_timeout(%d)", BusyTimeout.Milliseconds())+"&_pragma=foreign_keys(1)")
	if err != nil {
		return err
	}
	defer db.Close()
	var there bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM projects WHERE key = ?)`, key).Scan(&there); err != nil || !there {
		return err
	}
	_, err = db.ExecContext(ctx, `DELETE FROM projects WHERE key = ?`, key)
	return err
}

// OpenToWrite is Open for the indexer, always the installed build: a code
// map from a newer leftoff means an older one was installed again, so it
// starts over.
func OpenToWrite(ctx context.Context, dataDir string) (*DB, error) {
	path := filepath.Join(dataDir, FileName)
	d, err := open(ctx, path, true)
	if errors.Is(err, ErrNewer) {
		for _, p := range []string{path, path + "-wal", path + "-shm"} {
			os.Remove(p)
		}
		d, err = open(ctx, path, true)
	}
	return d, err
}

// ErrNewer: the code map was written by a newer leftoff.
var ErrNewer = errors.New("the code map was written by a newer leftoff")

func open(ctx context.Context, path string, write bool) (*DB, error) {
	dsn := path + fmt.Sprintf("?_pragma=busy_timeout(%d)", BusyTimeout.Milliseconds()) +
		"&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	d := &DB{db: db}
	if err := d.migrate(ctx, write); err != nil {
		db.Close()
		return nil, err
	}
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		os.Chmod(p, 0o600) // like the memory: only this user reads it
	}
	return d, nil
}

// migrate brings the schema up to this build's, and with steps (only the
// indexer's, write) the contents.
func (d *DB) migrate(ctx context.Context, steps bool) error {
	var v int
	if err := d.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	if v > len(migrations) {
		return ErrNewer
	}
	for ; v < len(migrations); v++ {
		tx, err := d.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, migrations[v]); err != nil {
			tx.Rollback()
			return fmt.Errorf("code map schema %d: %w", v+1, err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", v+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	if !steps {
		return nil
	}
	// Steps: read which are done, write only when one isn't.
	done := map[string]bool{}
	var has bool
	if err := d.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'steps')`).Scan(&has); err != nil {
		return err
	}
	if has {
		rows, err := d.db.QueryContext(ctx, `SELECT name FROM steps`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				rows.Close()
				return err
			}
			done[n] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	} else if _, err := d.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS steps (name TEXT PRIMARY KEY) WITHOUT ROWID`); err != nil {
		return err
	}
	for _, s := range contentSteps {
		if done[s.name] {
			continue
		}
		tx, err := d.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO steps (name) VALUES (?)`, s.name)
		if err == nil {
			if n, _ := res.RowsAffected(); n == 1 {
				_, err = tx.ExecContext(ctx, s.sql)
			}
		}
		if err != nil {
			tx.Rollback()
			return fmt.Errorf("code map step %s: %w", s.name, err)
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// Close closes the code map.
func (d *DB) Close() error { return d.db.Close() }
