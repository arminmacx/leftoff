package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/arminmacx/leftoff-mem/internal/event"
	"github.com/arminmacx/leftoff-mem/internal/summary"
)

// Resume card limits (SPEC.md §9.1). About 4 characters per token, so the
// default budget is roughly 400 tokens.
const (
	MaxResumeChars    = 1600
	resumePrompts     = 3   // last user prompts shown as the goal
	resumePromptRunes = 160 // each
	resumeStopRunes   = 300 // the agent's last message
	resumeTasks       = 5
	resumeFiles       = 6
	resumeEditedScan  = 50 // edited paths read before noise is filtered, so "(+N more)" stays right
	resumeUncommitted = 5
	resumeNotes       = 5
	resumeOtherTools  = 2
	resumeCommits     = 3 // commits of the last session, newest first
)

// ResumeOptions selects whose card to build.
type ResumeOptions struct {
	Project        string
	Tool           string
	CurrentSession string    // excluded: the session that is starting
	Now            time.Time // zero means time.Now()
	// Uncommitted lists uncommitted files of the project (nil: skip).
	Uncommitted func(project string) []string
	// Describe gives a one-line description of a file and whether it still
	// exists (nil: no project map).
	Describe func(abs string) (string, bool)
}

type resumeLine struct {
	priority int // lower lines are dropped first when over budget
	text     string
}

// Resume builds the start-of-session card. It returns "" when there is
// nothing to say, so a new project costs zero tokens.
func (s *Store) Resume(ctx context.Context, userID int64, o ResumeOptions) (string, error) {
	now := o.Now
	if now.IsZero() {
		now = time.Now()
	}
	project := NormalizeProject(o.Project)
	var projectID int64
	var shared bool
	err := s.db.QueryRowContext(ctx, `SELECT id, shared FROM projects WHERE user_id = ? AND key = ?`, userID, project).Scan(&projectID, &shared)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}

	var lines []resumeLine
	add := func(priority int, format string, args ...any) {
		lines = append(lines, resumeLine{priority, fmt.Sprintf(format, args...)})
	}
	name := path.Base(project)
	// tf filters by tool; a shared project uses every tool's memory.
	tf := o.Tool
	if shared {
		tf = ""
	}

	var sessID int64
	var lastAt int64
	var lastTool string
	stoppedTitle := "" // the note made from the last message repeats "Stopped at"; skip it
	err = s.db.QueryRowContext(ctx, `
SELECT s.id, s.last_at, s.tool FROM sessions s
WHERE s.user_id = ? AND s.project_id = ? AND (? = '' OR s.tool = ?) AND s.tool_session <> ?
  AND EXISTS (SELECT 1 FROM events e WHERE e.session_id = s.id AND e.kind IN (?, ?))
ORDER BY s.last_at DESC LIMIT 1`,
		userID, projectID, tf, tf, o.CurrentSession, event.UserPrompt, event.AssistantMessage).Scan(&sessID, &lastAt, &lastTool)
	haveSession := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}

	if haveSession {
		if shared {
			add(100, "leftoff memory · %s (shared between tools) · last session %s in %s", name, ago(now, time.UnixMilli(lastAt)), lastTool)
		} else {
			add(100, "leftoff memory · %s · last session %s", name, ago(now, time.UnixMilli(lastAt)))
		}

		prompts, err := s.texts(ctx, `SELECT text FROM events WHERE session_id = ? AND kind = ? ORDER BY id DESC LIMIT ?`, sessID, event.UserPrompt, resumePrompts)
		if err != nil {
			return "", err
		}
		for i, j := 0, len(prompts)-1; i < j; i, j = i+1, j-1 {
			prompts[i], prompts[j] = prompts[j], prompts[i]
		}
		for i, p := range prompts {
			// The latest prompt matters most; earlier ones go first when trimming.
			add(60+i*10, "Asked: %s", summary.Shorten(p, resumePromptRunes))
		}

		stopped, err := s.texts(ctx, `SELECT text FROM events WHERE session_id = ? AND kind = ? AND coalesce(text, '') != '' ORDER BY id DESC LIMIT 1`, sessID, event.AssistantMessage)
		if err != nil {
			return "", err
		}
		if len(stopped) > 0 && strings.TrimSpace(stopped[0]) != "" {
			add(95, "Stopped at: %s", summary.Shorten(stopped[0], resumeStopRunes))
			stoppedTitle = summary.Title(stopped[0])
		}

		var lastSession string
		if err := s.db.QueryRowContext(ctx, `SELECT tool_session FROM sessions WHERE id = ?`, sessID).Scan(&lastSession); err != nil {
			return "", err
		}
		commits, err := s.texts(ctx, `
SELECT title || ' (' || substr(body, 1, ?) || ')' FROM notes
WHERE user_id = ? AND project_id = ? AND type = ? AND session = ? ORDER BY created_at DESC, id DESC LIMIT ?`,
			commitShortHash, userID, projectID, TypeCommit, lastSession, resumeCommits)
		if err != nil {
			return "", err
		}
		if len(commits) > 0 {
			add(80, "Committed: %s", strings.Join(commits, "; "))
		}

		// Tasks and edits come from the newest session that had any, so a
		// quick question-only session doesn't hide unfinished work.
		tasks, err := s.texts(ctx, `
SELECT subject FROM tasks WHERE session_id = (
	SELECT t.session_id FROM tasks t JOIN sessions s ON s.id = t.session_id
	WHERE s.user_id = ? AND s.project_id = ? AND (? = '' OR s.tool = ?) AND s.tool_session <> ?
	ORDER BY t.updated_at DESC LIMIT 1)
AND status NOT IN ('completed', 'deleted') AND subject <> '' ORDER BY updated_at LIMIT ?`,
			userID, projectID, tf, tf, o.CurrentSession, resumeTasks)
		if err != nil {
			return "", err
		}
		if len(tasks) > 0 {
			add(90, "Open tasks: %s", strings.Join(tasks, "; "))
		}

		if fail, err := s.lastUnfixedFailure(ctx, sessID); err != nil {
			return "", err
		} else if fail != "" {
			add(85, "Still failing: %s", fail)
		}

		edited, err := s.texts(ctx, `
SELECT path FROM events WHERE kind = ? AND path <> '' AND session_id = (
	SELECT e.session_id FROM events e JOIN sessions s ON s.id = e.session_id
	WHERE s.user_id = ? AND s.project_id = ? AND (? = '' OR s.tool = ?) AND s.tool_session <> ? AND e.kind = ?
	ORDER BY e.id DESC LIMIT 1)
GROUP BY path ORDER BY max(id) DESC LIMIT ?`,
			event.FileEdit, userID, projectID, tf, tf, o.CurrentSession, event.FileEdit, resumeEditedScan)
		if err != nil {
			return "", err
		}
		var shown []string
		for _, p := range edited {
			if rel := RelativePath(project, p); !isMapNoise(rel) {
				shown = append(shown, rel)
			}
		}
		if len(shown) > 0 {
			add(50, "Edited: %s", listMore(shown, resumeFiles))
		}

		if o.Uncommitted != nil {
			if files := o.Uncommitted(project); len(files) > 0 {
				add(40, "Uncommitted: %s", listMore(files, resumeUncommitted))
			}
		}
	}

	notes, err := s.recentNotes(ctx, userID, projectID, tf)
	if err != nil {
		return "", err
	}
	shown := 0
	for _, n := range notes {
		if stoppedTitle != "" && n.Title == stoppedTitle {
			continue
		}
		add(70-shown*10, "#%d %s: %s", n.ID, n.Type, n.Title)
		shown++
	}

	var others []otherTool
	if !shared { // when shared, other tools' work is already in the card
		others, err = s.otherTools(ctx, userID, projectID, o.Tool, lastAt)
		if err != nil {
			return "", err
		}
	}
	for _, ot := range others {
		noteWord := "notes"
		if ot.notes == 1 {
			noteWord = "note"
		}
		add(20, "Also here: %s worked on this %s (%d %s; not shared with this tool — sharing can be turned on in the leftoff dashboard)", ot.tool, ago(now, ot.lastAt), ot.notes, noteWord)
	}

	if len(lines) == 0 {
		return "", nil
	}
	if !haveSession {
		lines = append([]resumeLine{{100, "leftoff memory · " + name}}, lines...)
	}
	lines = append(lines, resumeLine{99, "Details: leftoff MCP tools (search, get, timeline)."})
	card := fitBudget(lines, MaxResumeChars)
	if !haveSession || o.Describe == nil {
		return card, nil
	}
	// The map changes least, so it goes first (SPEC.md §9.3).
	pm, err := s.projectMap(ctx, userID, projectID, project, tf, now, o.Describe)
	if err != nil {
		return "", err
	}
	if pm == "" {
		return card, nil
	}
	return pm + "\n" + card, nil
}

// fitBudget drops the lowest-priority lines until the card fits; it never
// cuts a line in half. Order is kept.
func fitBudget(lines []resumeLine, max int) string {
	keep := make([]bool, len(lines))
	total := 0
	for i, l := range lines {
		keep[i] = true
		total += len(l.text) + 1
	}
	order := make([]int, len(lines))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return lines[order[a]].priority < lines[order[b]].priority })
	for _, i := range order {
		if total <= max {
			break
		}
		if lines[i].priority >= 99 { // header, stop line and footer always stay
			continue
		}
		keep[i] = false
		total -= len(lines[i].text) + 1
	}
	var b strings.Builder
	for i, l := range lines {
		if keep[i] {
			b.WriteString(l.text)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func listMore(items []string, n int) string {
	if len(items) <= n {
		return strings.Join(items, ", ")
	}
	return fmt.Sprintf("%s (+%d more)", strings.Join(items[:n], ", "), len(items)-n)
}

func (s *Store) texts(ctx context.Context, q string, args ...any) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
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

// lastUnfixedFailure returns "`cmd` — error" for the newest failed command
// in the session that never succeeded afterwards.
func (s *Store) lastUnfixedFailure(ctx context.Context, sessID int64) (string, error) {
	var cmd, text string
	err := s.db.QueryRowContext(ctx, `
SELECT f.command, f.text FROM events f
WHERE f.session_id = ? AND f.kind = ? AND f.ok = 0 AND f.command <> ''
  AND NOT EXISTS (SELECT 1 FROM events p WHERE p.session_id = f.session_id AND p.kind = f.kind AND p.ok = 1 AND p.command = f.command AND p.id > f.id)
ORDER BY f.id DESC LIMIT 1`, sessID, event.ToolCall).Scan(&cmd, &text)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return "`" + summary.Shorten(cmd, MaxCommandTitleLen) + "` — " + ErrorLine(text), nil
}

type noteLine struct {
	ID    int64
	Type  string
	Title string
}

// recentNotes picks the newest notes worth carrying over; plain progress
// notes are left out (the "Stopped at" line covers the latest one).
func (s *Store) recentNotes(ctx context.Context, userID, projectID int64, tool string) ([]noteLine, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, type, title FROM notes WHERE user_id = ? AND project_id = ? AND (? = '' OR tool = ?) AND type NOT IN ('progress', ?)
ORDER BY created_at DESC, id DESC LIMIT ?`, userID, projectID, tool, tool, TypeCommit, resumeNotes)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []noteLine
	for rows.Next() {
		var n noteLine
		if err := rows.Scan(&n.ID, &n.Type, &n.Title); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

type otherTool struct {
	tool   string
	lastAt time.Time
	notes  int
}

// otherTools lists other tools that worked in the project more recently
// than this tool's last session (names and counts only; no content).
func (s *Store) otherTools(ctx context.Context, userID, projectID int64, tool string, since int64) ([]otherTool, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT s.tool, max(s.last_at),
       (SELECT count(*) FROM notes n WHERE n.user_id = s.user_id AND n.project_id = s.project_id AND n.tool = s.tool)
FROM sessions s WHERE s.user_id = ? AND s.project_id = ? AND s.tool <> ?
GROUP BY s.tool HAVING max(s.last_at) > ? ORDER BY max(s.last_at) DESC LIMIT ?`,
		userID, projectID, tool, since, resumeOtherTools)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []otherTool
	for rows.Next() {
		var ot otherTool
		var at int64
		if err := rows.Scan(&ot.tool, &at, &ot.notes); err != nil {
			return nil, err
		}
		ot.lastAt = time.UnixMilli(at)
		out = append(out, ot)
	}
	return out, rows.Err()
}

// hoursUntilDays: younger times are shown in hours, older ones in days.
const hoursUntilDays = 48 * time.Hour

// Ago writes a short relative time ("3 h ago"), as in the resume card.
func Ago(now, t time.Time) string { return ago(now, t) }

// ago writes a short relative time.
func ago(now, t time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < hoursUntilDays:
		return fmt.Sprintf("%d h ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%d days ago", int(d.Hours()/24))
	}
}

// Timeline returns notes of the same project around an anchor note,
// oldest first, anchor included. A non-empty tool keeps only that tool's
// notes, the anchor included.
func (s *Store) Timeline(ctx context.Context, userID, anchorID int64, before, after int, tool string) ([]SearchHit, error) {
	if before < 0 || after < 0 || before > MaxSearchLimit || after > MaxSearchLimit {
		return nil, invalid("before and after must be between 0 and %d", MaxSearchLimit)
	}
	var projectID, created int64
	err := s.db.QueryRowContext(ctx, `
SELECT n.project_id, n.created_at FROM notes n JOIN projects p ON p.id = n.project_id
WHERE n.user_id = ? AND n.id = ? AND (? = '' OR n.tool = ? OR p.shared = 1)`,
		userID, anchorID, tool, tool).Scan(&projectID, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	cols := `SELECT n.id, p.key, n.tool, n.type, n.title, ` + excerptCol + `, n.created_at FROM notes n JOIN projects p ON p.id = n.project_id WHERE n.user_id = ? AND n.project_id = ? AND (? = '' OR n.tool = ? OR p.shared = 1)`
	older, err := s.hits(ctx, cols+` AND (n.created_at < ? OR (n.created_at = ? AND n.id < ?)) ORDER BY n.created_at DESC, n.id DESC LIMIT ?`,
		userID, projectID, tool, tool, created, created, anchorID, before)
	if err != nil {
		return nil, err
	}
	rest, err := s.hits(ctx, cols+` AND (n.created_at > ? OR (n.created_at = ? AND n.id >= ?)) ORDER BY n.created_at, n.id LIMIT ?`,
		userID, projectID, tool, tool, created, created, anchorID, after+1)
	if err != nil {
		return nil, err
	}
	for i, j := 0, len(older)-1; i < j; i, j = i+1, j-1 {
		older[i], older[j] = older[j], older[i]
	}
	return append(older, rest...), nil
}

func (s *Store) hits(ctx context.Context, q string, args ...any) ([]SearchHit, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SearchHit{}
	for rows.Next() {
		var h SearchHit
		var created int64
		if err := rows.Scan(&h.ID, &h.Project, &h.Tool, &h.Type, &h.Title, &h.Excerpt, &created); err != nil {
			return nil, err
		}
		h.CreatedAt = time.UnixMilli(created).UTC()
		h.Excerpt = excerpt(h.Excerpt, h.Title)
		out = append(out, h)
	}
	return out, rows.Err()
}
