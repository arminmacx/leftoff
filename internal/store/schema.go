package store

import (
	"context"
	"fmt"
)

// migrations[i] upgrades the schema from version i to i+1. Existing entries
// are never edited once released; changes go in a new entry.
var migrations = []string{
	// 1: change counter, users, projects, notes, keyword index.
	`
CREATE TABLE meta (
	key   TEXT    PRIMARY KEY,
	value INTEGER NOT NULL
) WITHOUT ROWID;
INSERT INTO meta (key, value) VALUES ('change_seq', 0);

CREATE TABLE users (
	id         INTEGER PRIMARY KEY,
	name       TEXT    NOT NULL,
	created_at INTEGER NOT NULL
);
INSERT INTO users (id, name, created_at)
VALUES (1, 'admin', CAST(unixepoch('subsec') * 1000 AS INTEGER));

CREATE TABLE projects (
	id         INTEGER PRIMARY KEY,
	user_id    INTEGER NOT NULL REFERENCES users(id),
	key        TEXT    NOT NULL,
	name       TEXT    NOT NULL,
	created_at INTEGER NOT NULL,
	UNIQUE (user_id, key)
);

CREATE TABLE notes (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id    INTEGER NOT NULL REFERENCES users(id),
	project_id INTEGER NOT NULL REFERENCES projects(id),
	tool       TEXT    NOT NULL,
	session    TEXT    NOT NULL DEFAULT '',
	type       TEXT    NOT NULL,
	title      TEXT    NOT NULL,
	body       TEXT    NOT NULL DEFAULT '',
	files      TEXT    NOT NULL DEFAULT '[]',
	source     TEXT    NOT NULL,
	confidence REAL    NOT NULL DEFAULT 1,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE INDEX notes_by_project_time ON notes (user_id, project_id, created_at DESC);
CREATE INDEX notes_by_user_time    ON notes (user_id, created_at DESC);

CREATE VIRTUAL TABLE notes_fts USING fts5 (
	title, body, files,
	content = 'notes', content_rowid = 'id',
	tokenize = 'porter unicode61 remove_diacritics 2'
);
CREATE TRIGGER notes_fts_insert AFTER INSERT ON notes BEGIN
	INSERT INTO notes_fts (rowid, title, body, files) VALUES (new.id, new.title, new.body, new.files);
END;
CREATE TRIGGER notes_fts_delete AFTER DELETE ON notes BEGIN
	INSERT INTO notes_fts (notes_fts, rowid, title, body, files) VALUES ('delete', old.id, old.title, old.body, old.files);
END;
CREATE TRIGGER notes_fts_update AFTER UPDATE ON notes BEGIN
	INSERT INTO notes_fts (notes_fts, rowid, title, body, files) VALUES ('delete', old.id, old.title, old.body, old.files);
	INSERT INTO notes_fts (rowid, title, body, files) VALUES (new.id, new.title, new.body, new.files);
END;

-- Every change bumps change_seq, so a snapshot can be compared exactly
-- with the live database.
CREATE TRIGGER notes_seq_insert AFTER INSERT ON notes BEGIN
	UPDATE meta SET value = value + 1 WHERE key = 'change_seq';
END;
CREATE TRIGGER notes_seq_update AFTER UPDATE ON notes BEGIN
	UPDATE meta SET value = value + 1 WHERE key = 'change_seq';
END;
CREATE TRIGGER notes_seq_delete AFTER DELETE ON notes BEGIN
	UPDATE meta SET value = value + 1 WHERE key = 'change_seq';
END;
`,
}

// SchemaVersion is the version this build writes.
func SchemaVersion() int { return len(migrations) }

func (s *Store) migrate(ctx context.Context) error {
	var current int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&current); err != nil {
		return fmt.Errorf("store: read schema version: %w", err)
	}
	target := len(migrations)
	if current > target {
		return fmt.Errorf("store: database has schema version %d but this leftoff only knows up to %d; update leftoff (the database was not touched)", current, target)
	}
	if current == target {
		return nil
	}
	if current > 0 {
		snap, err := s.Backup(ctx)
		if err != nil {
			return fmt.Errorf("store: snapshot before upgrade failed, upgrade skipped: %w", err)
		}
		s.log.Info("snapshot taken before schema upgrade", "path", snap.Path, "from", current, "to", target)
	}
	for v := current; v < target; v++ {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("store: upgrade to schema %d: %w", v+1, err)
		}
		if _, err := tx.ExecContext(ctx, migrations[v]); err != nil {
			tx.Rollback()
			return fmt.Errorf("store: upgrade to schema %d: %w", v+1, err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", v+1)); err != nil {
			tx.Rollback()
			return fmt.Errorf("store: upgrade to schema %d: %w", v+1, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("store: upgrade to schema %d: %w", v+1, err)
		}
	}
	s.markDirty()
	return nil
}
