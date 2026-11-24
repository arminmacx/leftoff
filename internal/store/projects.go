package store

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/arminmacx/leftoff-mem/internal/event"
	"github.com/arminmacx/leftoff-mem/internal/summary"
)

// Project list limits.
const (
	MaxProjects       = 500
	ProjectSessions   = 10 // recent sessions shown on a project page
	maxToolsListedPer = 20
)

// ProjectSummary is one row of the project list.
type ProjectSummary struct {
	Key      string    `json:"key"`
	Name     string    `json:"name"`
	Notes    int       `json:"notes"`
	Sessions int       `json:"sessions"`
	Tools    []string  `json:"tools"`
	LastAt   time.Time `json:"last_at"`
	Shared   bool      `json:"shared"`
	// StoppedAt is the agent's last message in the project, shortened:
	// where work left off.
	StoppedAt string `json:"stopped_at"`
	// OpenTasks counts unfinished tasks of the newest session that had tasks.
	OpenTasks int `json:"open_tasks"`
}

// stoppedAtRunes caps the "where it stopped" line in the project list.
const stoppedAtRunes = 220

// SessionSummary is one recent session of a project.
type SessionSummary struct {
	Tool      string    `json:"tool"`
	StartedAt time.Time `json:"started_at"`
	LastAt    time.Time `json:"last_at"`
	Prompts   int       `json:"prompts"`
	Ended     bool      `json:"ended"`
}

// ProjectDetail is everything the project page shows besides notes.
type ProjectDetail struct {
	ProjectSummary
	TypeCounts map[string]int   `json:"type_counts"`
	Recent     []SessionSummary `json:"recent_sessions"`
}

// ListProjects returns the user's projects, most recently active first.
func (s *Store) ListProjects(ctx context.Context, userID int64) ([]ProjectSummary, error) {
	return s.projectRows(ctx, userID, "")
}

// projectRows lists projects (or the one with key, if set), newest
// activity first; ordering happens before the limit.
func (s *Store) projectRows(ctx context.Context, userID int64, key string) ([]ProjectSummary, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT key, name, shared, created_at, notes, sessions, sess_at, note_at, tools, stopped, open_tasks FROM (
  SELECT p.key, p.name, p.shared, p.created_at,
         (SELECT count(*) FROM notes n WHERE n.project_id = p.id) AS notes,
         (SELECT count(*) FROM sessions s WHERE s.project_id = p.id) AS sessions,
         coalesce((SELECT max(s.last_at) FROM sessions s WHERE s.project_id = p.id), 0) AS sess_at,
         coalesce((SELECT max(n.updated_at) FROM notes n WHERE n.project_id = p.id), 0) AS note_at,
         coalesce((SELECT group_concat(tool, ',') FROM (
             SELECT DISTINCT tool FROM sessions s WHERE s.project_id = p.id
             UNION SELECT DISTINCT tool FROM notes n WHERE n.project_id = p.id LIMIT ?)), '') AS tools,
         coalesce((SELECT e.text FROM events e JOIN sessions s ON s.id = e.session_id
                   WHERE s.user_id = p.user_id AND s.project_id = p.id AND e.kind = ? AND trim(e.text) <> ''
                   ORDER BY e.at DESC, e.id DESC LIMIT 1), '') AS stopped,
         (SELECT count(*) FROM tasks t WHERE t.status NOT IN ('completed', 'deleted') AND t.subject <> '' AND t.session_id = (
             SELECT t2.session_id FROM tasks t2 JOIN sessions s2 ON s2.id = t2.session_id
             WHERE s2.user_id = p.user_id AND s2.project_id = p.id ORDER BY t2.updated_at DESC LIMIT 1)) AS open_tasks
  FROM projects p WHERE p.user_id = ? AND (? = '' OR p.key = ?)
)
ORDER BY max(created_at, sess_at, note_at) DESC, key
LIMIT ?`, maxToolsListedPer, event.AssistantMessage, userID, key, key, MaxProjects)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ProjectSummary{}
	for rows.Next() {
		var p ProjectSummary
		var created, sessAt, noteAt int64
		var tools string
		if err := rows.Scan(&p.Key, &p.Name, &p.Shared, &created, &p.Notes, &p.Sessions, &sessAt, &noteAt, &tools, &p.StoppedAt, &p.OpenTasks); err != nil {
			return nil, err
		}
		last := created
		if sessAt > last {
			last = sessAt
		}
		if noteAt > last {
			last = noteAt
		}
		p.LastAt = time.UnixMilli(last).UTC()
		p.StoppedAt = summary.Shorten(p.StoppedAt, stoppedAtRunes)
		p.Tools = []string{}
		if tools != "" {
			p.Tools = strings.Split(tools, ",")
			sort.Strings(p.Tools)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ProjectInfo returns the detail of one project.
func (s *Store) ProjectInfo(ctx context.Context, userID int64, key string) (ProjectDetail, error) {
	key = NormalizeProject(key)
	one, err := s.projectRows(ctx, userID, key)
	if err != nil {
		return ProjectDetail{}, err
	}
	if len(one) == 0 {
		return ProjectDetail{}, ErrNotFound
	}
	var d ProjectDetail
	d.ProjectSummary = one[0]
	d.TypeCounts = map[string]int{}
	rows, err := s.db.QueryContext(ctx, `
SELECT n.type, count(*) FROM notes n JOIN projects p ON p.id = n.project_id
WHERE n.user_id = ? AND p.key = ? GROUP BY n.type`, userID, key)
	if err != nil {
		return d, err
	}
	for rows.Next() {
		var t string
		var c int
		if err := rows.Scan(&t, &c); err != nil {
			rows.Close()
			return d, err
		}
		d.TypeCounts[t] = c
	}
	rows.Close()

	rows, err = s.db.QueryContext(ctx, `
SELECT s.tool, s.started_at, s.last_at, s.ended_at IS NOT NULL,
       (SELECT count(*) FROM events e WHERE e.session_id = s.id AND e.kind = ?)
FROM sessions s JOIN projects p ON p.id = s.project_id
WHERE s.user_id = ? AND p.key = ? ORDER BY s.last_at DESC LIMIT ?`, event.UserPrompt, userID, key, ProjectSessions)
	if err != nil {
		return d, err
	}
	defer rows.Close()
	d.Recent = []SessionSummary{}
	for rows.Next() {
		var ss SessionSummary
		var started, last int64
		if err := rows.Scan(&ss.Tool, &started, &last, &ss.Ended, &ss.Prompts); err != nil {
			return d, err
		}
		ss.StartedAt, ss.LastAt = time.UnixMilli(started).UTC(), time.UnixMilli(last).UTC()
		d.Recent = append(d.Recent, ss)
	}
	return d, rows.Err()
}

// SetShared turns sharing between tools on or off for a project.
func (s *Store) SetShared(ctx context.Context, userID int64, key string, shared bool) error {
	res, err := s.db.ExecContext(ctx, `UPDATE projects SET shared = ? WHERE user_id = ? AND key = ?`, shared, userID, NormalizeProject(key))
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	s.markDirty()
	return nil
}

// DeleteProject removes a project and everything recorded in it: notes
// (their keyword entries and vectors go with them through triggers),
// sessions, events and tasks. Snapshots taken earlier still hold it.
func (s *Store) DeleteProject(ctx context.Context, userID int64, key string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var id int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM projects WHERE user_id = ? AND key = ?`, userID, NormalizeProject(key)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	for _, q := range []string{
		`DELETE FROM tasks WHERE session_id IN (SELECT id FROM sessions WHERE project_id = ?)`,
		`DELETE FROM events WHERE session_id IN (SELECT id FROM sessions WHERE project_id = ?)`,
		`DELETE FROM sessions WHERE project_id = ?`,
		`DELETE FROM notes WHERE project_id = ?`,
		`DELETE FROM projects WHERE id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, q, id); err != nil {
			return err
		}
	}
	// Sessions and events have no change counter of their own; count the
	// removal so a snapshot check sees the database changed.
	if _, err := tx.ExecContext(ctx, `UPDATE meta SET value = value + 1 WHERE key = 'change_seq'`); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.markDirty()
	return nil
}

// ProjectTools lists the tools that worked in a project.
func (s *Store) ProjectTools(ctx context.Context, userID int64, key string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT DISTINCT s.tool FROM sessions s JOIN projects p ON p.id = s.project_id
WHERE s.user_id = ? AND p.key = ? ORDER BY s.tool`, userID, NormalizeProject(key))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
