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
	// 2: captured sessions, events and tasks; ingested spool batches.
	`
CREATE TABLE sessions (
	id           INTEGER PRIMARY KEY,
	user_id      INTEGER NOT NULL REFERENCES users(id),
	project_id   INTEGER NOT NULL REFERENCES projects(id),
	tool         TEXT    NOT NULL,
	tool_session TEXT    NOT NULL,
	started_at   INTEGER NOT NULL,
	last_at      INTEGER NOT NULL,
	ended_at     INTEGER,
	end_reason   TEXT    NOT NULL DEFAULT '',
	UNIQUE (user_id, tool, tool_session)
);
CREATE INDEX sessions_by_project ON sessions (user_id, project_id, tool, last_at DESC);

CREATE TABLE events (
	id         INTEGER PRIMARY KEY,
	session_id INTEGER NOT NULL REFERENCES sessions(id),
	kind       TEXT    NOT NULL,
	at         INTEGER NOT NULL,
	turn       TEXT    NOT NULL DEFAULT '',
	text       TEXT    NOT NULL DEFAULT '',
	path       TEXT    NOT NULL DEFAULT '',
	command    TEXT    NOT NULL DEFAULT '',
	tool_name  TEXT    NOT NULL DEFAULT '',
	ok         INTEGER -- 1 or 0 for tool_call, NULL otherwise
);
CREATE INDEX events_by_session_kind ON events (session_id, kind, id);

CREATE TABLE tasks (
	session_id INTEGER NOT NULL REFERENCES sessions(id),
	task_id    TEXT    NOT NULL,
	subject    TEXT    NOT NULL DEFAULT '',
	status     TEXT    NOT NULL,
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (session_id, task_id)
) WITHOUT ROWID;

CREATE TABLE ingested_batches (
	name        TEXT    PRIMARY KEY,
	ingested_at INTEGER NOT NULL,
	events      INTEGER NOT NULL,
	skipped     INTEGER NOT NULL
) WITHOUT ROWID;
CREATE TRIGGER batches_seq AFTER INSERT ON ingested_batches BEGIN
	UPDATE meta SET value = value + 1 WHERE key = 'change_seq';
END;
`,
	// 3: notes made from a turn remember it, so a turn never gets two notes.
	`
ALTER TABLE notes ADD COLUMN turn TEXT NOT NULL DEFAULT '';
CREATE INDEX notes_by_session_turn ON notes (user_id, session, turn) WHERE turn <> '';
`,
	// 4: error signatures for the repeated-error rule; rule keys so a rule
	// writes each fact once per project.
	`
ALTER TABLE events ADD COLUMN sig TEXT NOT NULL DEFAULT '';
CREATE INDEX events_by_sig ON events (sig) WHERE sig <> '';
ALTER TABLE notes ADD COLUMN rule_key TEXT NOT NULL DEFAULT '';
CREATE INDEX notes_by_rule_key ON notes (user_id, project_id, rule_key) WHERE rule_key <> '';
`,
	// 5: per-project sharing between tools (off by default).
	`
ALTER TABLE projects ADD COLUMN shared INTEGER NOT NULL DEFAULT 0;
CREATE TRIGGER projects_seq AFTER UPDATE ON projects BEGIN
	UPDATE meta SET value = value + 1 WHERE key = 'change_seq';
END;
`,
	// 6: vectors for search by meaning. Derived data, rebuilt by the
	// indexer: deliberately no change_seq triggers, so indexing never makes
	// a snapshot necessary. A note's vector goes when its text changes.
	`
CREATE TABLE note_vectors (
	note_id INTEGER PRIMARY KEY,
	model   TEXT    NOT NULL,
	vec     BLOB    NOT NULL
);
CREATE TRIGGER note_vectors_on_edit AFTER UPDATE OF title, body ON notes
WHEN old.title IS NOT new.title OR old.body IS NOT new.body BEGIN
	DELETE FROM note_vectors WHERE note_id = old.id;
END;
CREATE TRIGGER note_vectors_on_delete AFTER DELETE ON notes BEGIN
	DELETE FROM note_vectors WHERE note_id = old.id;
END;
`,
	// 7: server mode (SPEC.md §3a): the admin's password and recovery code
	// (empty until the server is claimed), browser sessions and device
	// keys. Secrets are stored only as hashes. Sessions are short-lived
	// and left out of the change counter; logins and devices are not.
	`
ALTER TABLE users ADD COLUMN password_hash TEXT NOT NULL DEFAULT '';
ALTER TABLE users ADD COLUMN recovery_hash TEXT NOT NULL DEFAULT '';
CREATE TRIGGER users_seq AFTER UPDATE ON users BEGIN
	UPDATE meta SET value = value + 1 WHERE key = 'change_seq';
END;

CREATE TABLE web_sessions (
	token_hash TEXT    PRIMARY KEY,
	user_id    INTEGER NOT NULL REFERENCES users(id),
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL
) WITHOUT ROWID;

CREATE TABLE devices (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id      INTEGER NOT NULL REFERENCES users(id),
	name         TEXT    NOT NULL,
	key_hash     TEXT    NOT NULL UNIQUE,
	created_at   INTEGER NOT NULL,
	last_seen_at INTEGER,
	revoked_at   INTEGER
);
CREATE TRIGGER devices_seq_insert AFTER INSERT ON devices BEGIN
	UPDATE meta SET value = value + 1 WHERE key = 'change_seq';
END;
CREATE TRIGGER devices_seq_revoke AFTER UPDATE OF revoked_at, name ON devices BEGIN
	UPDATE meta SET value = value + 1 WHERE key = 'change_seq';
END;
`,
	// 8: notes moved here from a computer's own database (installer), by
	// "<computer id>:<its note id>", so each is stored once however often
	// the computer pairs again. A note deleted here stays deleted.
	`
CREATE TABLE imported_notes (
	user_id INTEGER NOT NULL REFERENCES users(id),
	source  TEXT    NOT NULL,
	note_id INTEGER NOT NULL,
	PRIMARY KEY (user_id, source)
) WITHOUT ROWID;
CREATE TRIGGER imported_notes_seq AFTER INSERT ON imported_notes BEGIN
	UPDATE meta SET value = value + 1 WHERE key = 'change_seq';
END;
`,
	// 9: Windows project keys spelt like NormalizeProject now spells them
	// ("C:/work/app"): a server on Linux had kept the backslashes, and the
	// project's whole path as its name. Two spellings of one folder become
	// one project. Tools report their folder already clean, so only the
	// slashes and a trailing slash change here. Recorded file paths get the
	// same slashes; notes keep the file names they were written with (the
	// only server with Windows computers had no note with such a path). The background-task reports Claude Code had passed in as
	// prompts become turn starts (adapter/claudecode).
	`
CREATE TEMP TABLE win_keys AS
SELECT id, user_id, rtrim(replace(key, '\', '/'), '/') AS new_key FROM projects
WHERE key GLOB '[A-Za-z]:[\/]*';
CREATE TEMP TABLE win_moves AS
SELECT w.id AS old_id, w.new_key, COALESCE(
	(SELECT p.id FROM projects p WHERE p.user_id = w.user_id AND p.key = w.new_key),
	(SELECT min(v.id) FROM win_keys v WHERE v.user_id = w.user_id AND v.new_key = w.new_key)) AS new_id
FROM win_keys w;
UPDATE notes SET project_id = (SELECT new_id FROM win_moves WHERE old_id = notes.project_id)
WHERE project_id IN (SELECT old_id FROM win_moves WHERE new_id <> old_id);
UPDATE sessions SET project_id = (SELECT new_id FROM win_moves WHERE old_id = sessions.project_id)
WHERE project_id IN (SELECT old_id FROM win_moves WHERE new_id <> old_id);
-- A rule writes each fact once per project (schema 4): keep the oldest.
DELETE FROM notes WHERE rule_key <> ''
  AND project_id IN (SELECT new_id FROM win_moves WHERE new_id <> old_id)
  AND id NOT IN (SELECT min(id) FROM notes WHERE rule_key <> '' GROUP BY user_id, project_id, rule_key);
UPDATE projects SET shared = 1 WHERE shared = 0 AND id IN
	(SELECT m.new_id FROM win_moves m JOIN projects o ON o.id = m.old_id WHERE o.shared = 1);
DELETE FROM projects WHERE id IN (SELECT old_id FROM win_moves WHERE new_id <> old_id);
UPDATE projects SET
	key  = (SELECT new_key FROM win_moves WHERE old_id = projects.id),
	name = (SELECT substr(new_key, length(rtrim(new_key, replace(new_key, '/', ''))) + 1) FROM win_moves WHERE old_id = projects.id)
WHERE id IN (SELECT old_id FROM win_moves WHERE new_id = old_id)
  AND key IS NOT (SELECT new_key FROM win_moves WHERE old_id = projects.id);
DROP TABLE win_moves;
DROP TABLE win_keys;

UPDATE events SET path = replace(path, '\', '/') WHERE path GLOB '[A-Za-z]:\*';
UPDATE events SET kind = 'turn_start', text = ''
WHERE kind = 'user_prompt' AND ltrim(text, ' ' || char(9, 10, 13)) LIKE '<task-notification>%';
`,
	// 10: search at 100k notes (SPEC.md §14; measured 4.4 s, 2026-11-29).
	// notes_filter holds what searches filter on, so they don't read each
	// matching note's text. Vectors become one byte per value (vectors.go),
	// a quarter of the reading; they are derived data, so the old ones go
	// and the indexer makes them again. The counters tell the vectors kept
	// in memory what changed since they were read. Safe to run twice.
	`
CREATE INDEX IF NOT EXISTS notes_filter ON notes (id, user_id, project_id, tool, type, created_at);
DELETE FROM note_vectors;
INSERT OR IGNORE INTO meta (key, value) VALUES ('vector_adds', 0), ('vector_changes', 0);
CREATE TRIGGER IF NOT EXISTS note_vectors_added AFTER INSERT ON note_vectors BEGIN
	UPDATE meta SET value = value + 1 WHERE key = 'vector_adds';
END;
CREATE TRIGGER IF NOT EXISTS note_vectors_removed AFTER DELETE ON note_vectors BEGIN
	UPDATE meta SET value = value + 1 WHERE key = 'vector_changes';
END;
CREATE TRIGGER IF NOT EXISTS note_vectors_updated AFTER UPDATE ON note_vectors BEGIN
	UPDATE meta SET value = value + 1 WHERE key = 'vector_changes';
END;
CREATE TRIGGER IF NOT EXISTS notes_filter_changed AFTER UPDATE OF user_id, project_id, tool, type ON notes
WHEN old.user_id IS NOT new.user_id OR old.project_id IS NOT new.project_id OR old.tool IS NOT new.tool OR old.type IS NOT new.type BEGIN
	UPDATE meta SET value = value + 1 WHERE key = 'vector_changes';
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
