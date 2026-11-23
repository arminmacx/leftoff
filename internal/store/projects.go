package store

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/arminmacx/leftoff-mem/internal/event"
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
}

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
SELECT key, name, shared, created_at, notes, sessions, sess_at, note_at, tools FROM (
  SELECT p.key, p.name, p.shared, p.created_at,
         (SELECT count(*) FROM notes n WHERE n.project_id = p.id) AS notes,
         (SELECT count(*) FROM sessions s WHERE s.project_id = p.id) AS sessions,
         coalesce((SELECT max(s.last_at) FROM sessions s WHERE s.project_id = p.id), 0) AS sess_at,
         coalesce((SELECT max(n.updated_at) FROM notes n WHERE n.project_id = p.id), 0) AS note_at,
         coalesce((SELECT group_concat(tool, ',') FROM (
             SELECT DISTINCT tool FROM sessions s WHERE s.project_id = p.id
             UNION SELECT DISTINCT tool FROM notes n WHERE n.project_id = p.id LIMIT ?)), '') AS tools
  FROM projects p WHERE p.user_id = ? AND (? = '' OR p.key = ?)
)
ORDER BY max(created_at, sess_at, note_at) DESC, key
LIMIT ?`, maxToolsListedPer, userID, key, key, MaxProjects)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ProjectSummary{}
	for rows.Next() {
		var p ProjectSummary
		var created, sessAt, noteAt int64
		var tools string
		if err := rows.Scan(&p.Key, &p.Name, &p.Shared, &created, &p.Notes, &p.Sessions, &sessAt, &noteAt, &tools); err != nil {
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
