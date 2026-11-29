package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/arminmacx/leftoff/internal/summary"
)

// Limits on note fields (SPEC.md §6.3).
const (
	MaxTitleRunes   = 80
	MaxBodyRunes    = 4000
	MaxFiles        = 100
	MaxProjectBytes = 1024
	MaxToolBytes    = 64
	MaxSessionBytes = 256
	MaxBatchIDs     = 100 // most notes fetched in one call
)

// Search limits.
const (
	DefaultSearchLimit = 20
	MaxSearchLimit     = 100
)

// Search ranking weights for title, body and files (bm25; higher counts more).
const (
	weightTitle = 5.0
	weightBody  = 1.0
	weightFiles = 2.0
)

// NoteTypes are the allowed note types (SPEC.md §6.2).
var NoteTypes = []string{"progress", "change", "bugfix", "decision", "gotcha", "discovery", "todo", "note", TypeCommit}

// Fixed note sources; rule-made notes use "rule:<name>".
const (
	SourceHarvest  = "harvest"
	SourceExplicit = "explicit"
	SourcePolish   = "polish"
	sourceRuleTag  = "rule:"
)

// ErrNotFound means no note with that ID exists for this user.
var ErrNotFound = errors.New("note not found")

// ValidationError means the input was rejected; the message says why.
type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return e.Msg }

func invalid(format string, args ...any) error {
	return &ValidationError{Msg: fmt.Sprintf(format, args...)}
}

// Note is one stored memory.
type Note struct {
	ID         int64     `json:"id"`
	Project    string    `json:"project"`
	Tool       string    `json:"tool"`
	Session    string    `json:"session,omitempty"`
	Type       string    `json:"type"`
	Title      string    `json:"title"`
	Body       string    `json:"body"`
	Files      []string  `json:"files"`
	Source     string    `json:"source"`
	Confidence float64   `json:"confidence"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// NewNote is the input for CreateNote.
type NewNote struct {
	Project    string   `json:"project"`
	Tool       string   `json:"tool"`
	Session    string   `json:"session"`
	Type       string   `json:"type"`
	Title      string   `json:"title"`
	Body       string   `json:"body"`
	Files      []string `json:"files"`
	Source     string   `json:"source"`
	Confidence *float64 `json:"confidence"` // nil means 1
	Turn       string   `json:"-"`          // set by rules: the tool's turn ID
	RuleKey    string   `json:"-"`          // set by rules: the fact this note records, once per project
}

// NoteUpdate changes only the fields that are set.
type NoteUpdate struct {
	Type  *string   `json:"type"`
	Title *string   `json:"title"`
	Body  *string   `json:"body"`
	Files *[]string `json:"files"`
}

// NormalizeProject turns a project folder path into a stable key.
// A Windows drive path ("C:\work\app") becomes "C:/work/app" on every system,
// so a server on Linux keys it the same way a Windows computer does.
func NormalizeProject(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if windowsDrivePath(p) {
		p = slashPath(p)
		p = p[:2] + path.Clean(p[2:])
	} else {
		p = filepath.ToSlash(filepath.Clean(p))
	}
	if len(p) > 1 {
		p = strings.TrimRight(p, "/")
	}
	return p
}

// slashPath writes p with "/" between folders. A Windows path is rewritten
// on every system: a server on Linux receives them too.
func slashPath(p string) string {
	if windowsDrivePath(p) {
		return strings.ReplaceAll(p, `\`, "/")
	}
	return filepath.ToSlash(p)
}

// windowsDrivePath reports whether p starts like "C:\" or "C:/".
func windowsDrivePath(p string) bool {
	if len(p) < 3 || p[1] != ':' || (p[2] != '\\' && p[2] != '/') {
		return false
	}
	c := p[0] | 0x20 // lower case
	return c >= 'a' && c <= 'z'
}

func validType(t string) bool {
	for _, nt := range NoteTypes {
		if t == nt {
			return true
		}
	}
	return false
}

func validSource(s string) bool {
	switch s {
	case SourceHarvest, SourceExplicit, SourcePolish:
		return true
	}
	return strings.HasPrefix(s, sourceRuleTag) && len(s) > len(sourceRuleTag)
}

func validateTitle(t string) error {
	if strings.TrimSpace(t) == "" {
		return invalid("title is required")
	}
	if n := utf8.RuneCountInString(t); n > MaxTitleRunes {
		return invalid("title is %d characters; the limit is %d", n, MaxTitleRunes)
	}
	return nil
}

func validateBody(b string) error {
	if n := utf8.RuneCountInString(b); n > MaxBodyRunes {
		return invalid("body is %d characters; the limit is %d", n, MaxBodyRunes)
	}
	return nil
}

func validateFiles(files []string) error {
	if len(files) > MaxFiles {
		return invalid("%d files listed; the limit is %d", len(files), MaxFiles)
	}
	for _, f := range files {
		if strings.TrimSpace(f) == "" {
			return invalid("file paths must not be empty")
		}
	}
	return nil
}

func encodeFiles(files []string) string {
	if files == nil {
		files = []string{}
	}
	b, _ := json.Marshal(files) // []string always marshals
	return string(b)
}

// CreateNote validates and stores a note.
func (s *Store) CreateNote(ctx context.Context, userID int64, in NewNote) (Note, error) {
	project, err := validateNewNote(&in)
	if err != nil {
		return Note{}, err
	}
	now := time.Now().UTC().UnixMilli()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Note{}, err
	}
	defer tx.Rollback()

	projectID, err := ensureProject(ctx, tx, userID, project, now)
	if err != nil {
		return Note{}, err
	}
	id, err := insertNote(ctx, tx, userID, projectID, in, now)
	if err != nil {
		return Note{}, err
	}
	if err := tx.Commit(); err != nil {
		return Note{}, err
	}
	s.markDirty()
	// The note is saved; a cancelled request must not turn that into a
	// reported failure (the caller might retry and store a duplicate).
	return s.GetNote(context.WithoutCancel(ctx), userID, id)
}

// validateNewNote checks in, fills defaults and returns the project key.
func validateNewNote(in *NewNote) (string, error) {
	project := NormalizeProject(in.Project)
	switch {
	case project == "":
		return "", invalid("project is required")
	case len(project) > MaxProjectBytes:
		return "", invalid("project is too long")
	case strings.TrimSpace(in.Tool) == "":
		return "", invalid("tool is required")
	case len(in.Tool) > MaxToolBytes:
		return "", invalid("tool is too long")
	case len(in.Session) > MaxSessionBytes:
		return "", invalid("session is too long")
	case !validType(in.Type):
		return "", invalid("type must be one of %s", strings.Join(NoteTypes, ", "))
	case !validSource(in.Source):
		return "", invalid("source must be harvest, explicit, polish or rule:<name>")
	}
	if err := validateTitle(in.Title); err != nil {
		return "", err
	}
	if err := validateBody(in.Body); err != nil {
		return "", err
	}
	if err := validateFiles(in.Files); err != nil {
		return "", err
	}
	if in.Confidence == nil {
		one := 1.0
		in.Confidence = &one
	} else if *in.Confidence < 0 || *in.Confidence > 1 {
		return "", invalid("confidence must be between 0 and 1")
	}
	in.Project = project
	return project, nil
}

// insertNote stores an already validated note inside tx.
func insertNote(ctx context.Context, tx *sql.Tx, userID, projectID int64, in NewNote, now int64) (int64, error) {
	res, err := tx.ExecContext(ctx, `
INSERT INTO notes (user_id, project_id, tool, session, type, title, body, files, source, confidence, created_at, updated_at, turn, rule_key)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		userID, projectID, in.Tool, in.Session, in.Type, in.Title, in.Body, encodeFiles(in.Files), in.Source, *in.Confidence, now, now, in.Turn, in.RuleKey)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func ensureProject(ctx context.Context, tx *sql.Tx, userID int64, key string, now int64) (int64, error) {
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO projects (user_id, key, name, created_at) VALUES (?, ?, ?, ?) ON CONFLICT (user_id, key) DO NOTHING`,
		userID, key, path.Base(key), now); err != nil {
		return 0, err
	}
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM projects WHERE user_id = ? AND key = ?`, userID, key).Scan(&id)
	return id, err
}

const noteColumns = `n.id, p.key, n.tool, n.session, n.type, n.title, n.body, n.files, n.source, n.confidence, n.created_at, n.updated_at`

func scanNote(sc interface{ Scan(...any) error }) (Note, error) {
	var n Note
	var files string
	var created, updated int64
	if err := sc.Scan(&n.ID, &n.Project, &n.Tool, &n.Session, &n.Type, &n.Title, &n.Body, &files, &n.Source, &n.Confidence, &created, &updated); err != nil {
		return Note{}, err
	}
	if err := json.Unmarshal([]byte(files), &n.Files); err != nil {
		return Note{}, fmt.Errorf("note %d: bad files list: %w", n.ID, err)
	}
	n.CreatedAt = time.UnixMilli(created).UTC()
	n.UpdatedAt = time.UnixMilli(updated).UTC()
	return n, nil
}

// GetNote returns one note.
func (s *Store) GetNote(ctx context.Context, userID, id int64) (Note, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+noteColumns+` FROM notes n JOIN projects p ON p.id = n.project_id WHERE n.user_id = ? AND n.id = ?`,
		userID, id)
	n, err := scanNote(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Note{}, ErrNotFound
	}
	return n, err
}

// GetNotes returns the notes that exist among ids, in the order asked. A
// non-empty tool returns only that tool's notes.
func (s *Store) GetNotes(ctx context.Context, userID int64, ids []int64, tool string) ([]Note, error) {
	if len(ids) == 0 {
		return []Note{}, nil
	}
	if len(ids) > MaxBatchIDs {
		return nil, invalid("%d IDs requested; the limit is %d", len(ids), MaxBatchIDs)
	}
	args := []any{userID}
	marks := make([]string, len(ids))
	for i, id := range ids {
		marks[i] = "?"
		args = append(args, id)
	}
	q := `SELECT ` + noteColumns + ` FROM notes n JOIN projects p ON p.id = n.project_id WHERE n.user_id = ? AND n.id IN (` + strings.Join(marks, ",") + `)`
	if tool != "" {
		q += ` AND (n.tool = ? OR p.shared = 1)`
		args = append(args, tool)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byID := make(map[int64]Note, len(ids))
	for rows.Next() {
		n, err := scanNote(rows)
		if err != nil {
			return nil, err
		}
		byID[n.ID] = n
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]Note, 0, len(byID))
	seen := make(map[int64]bool, len(ids))
	for _, id := range ids {
		if n, ok := byID[id]; ok && !seen[id] {
			out = append(out, n)
			seen[id] = true
		}
	}
	return out, nil
}

// UpdateNote changes the fields set in u.
func (s *Store) UpdateNote(ctx context.Context, userID, id int64, u NoteUpdate) (Note, error) {
	sets := []string{}
	args := []any{}
	if u.Type != nil {
		if !validType(*u.Type) {
			return Note{}, invalid("type must be one of %s", strings.Join(NoteTypes, ", "))
		}
		sets, args = append(sets, "type = ?"), append(args, *u.Type)
	}
	if u.Title != nil {
		if err := validateTitle(*u.Title); err != nil {
			return Note{}, err
		}
		sets, args = append(sets, "title = ?"), append(args, *u.Title)
	}
	if u.Body != nil {
		if err := validateBody(*u.Body); err != nil {
			return Note{}, err
		}
		sets, args = append(sets, "body = ?"), append(args, *u.Body)
	}
	if u.Files != nil {
		if err := validateFiles(*u.Files); err != nil {
			return Note{}, err
		}
		sets, args = append(sets, "files = ?"), append(args, encodeFiles(*u.Files))
	}
	if len(sets) == 0 {
		return Note{}, invalid("nothing to change")
	}
	sets, args = append(sets, "updated_at = ?"), append(args, time.Now().UTC().UnixMilli())
	args = append(args, userID, id)
	res, err := s.db.ExecContext(ctx, `UPDATE notes SET `+strings.Join(sets, ", ")+` WHERE user_id = ? AND id = ?`, args...)
	if err != nil {
		return Note{}, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return Note{}, err
	} else if n == 0 {
		return Note{}, ErrNotFound
	}
	s.markDirty()
	return s.GetNote(context.WithoutCancel(ctx), userID, id)
}

// DeleteNote removes a note. Its ID is never given to another note.
func (s *Store) DeleteNote(ctx context.Context, userID, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM notes WHERE user_id = ? AND id = ?`, userID, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	s.markDirty()
	return nil
}

// SearchQuery filters notes. Empty Text lists the newest notes.
type SearchQuery struct {
	Text    string
	Project string
	Type    string
	Tool    string
	Limit   int
	Offset  int // results to skip, for "show more"
	// Vector, when set, adds search by meaning: notes whose vector from
	// Model scores at least MinScore, merged with the keyword results.
	Vector   []float32
	Model    string
	MinScore float32
}

// SearchHit is one compact result row: enough to decide whether to fetch the note.
type SearchHit struct {
	ID        int64     `json:"id"`
	Project   string    `json:"project"`
	Tool      string    `json:"tool"`
	Type      string    `json:"type"`
	Title     string    `json:"title"`
	Excerpt   string    `json:"excerpt"` // start of the body, one line
	CreatedAt time.Time `json:"created_at"`
	Match     string    `json:"match,omitempty"` // with meaning search: keyword, meaning or both
}

// excerptRunes caps a search hit's excerpt.
const excerptRunes = 160

// excerptScanRunes is how much of a note body is read to build an excerpt:
// enough for a body that repeats the title (up to 80 runes) plus the excerpt.
const excerptScanRunes = 400

// excerptCol selects the start of a note body for excerpt().
var excerptCol = fmt.Sprintf("substr(n.body, 1, %d)", excerptScanRunes)

// ftsQuery turns free text into a safe FTS5 query: every word must match,
// and the last word also matches as a prefix (search as you type).
func ftsQuery(text string) string {
	words := strings.FieldsFunc(text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_'
	})
	for i, w := range words {
		words[i] = `"` + w + `"`
		if i == len(words)-1 {
			words[i] += "*"
		}
	}
	return strings.Join(words, " ")
}

// Search finds notes by keywords and filters.
func (s *Store) Search(ctx context.Context, userID int64, q SearchQuery) ([]SearchHit, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = DefaultSearchLimit
	}
	if limit > MaxSearchLimit {
		limit = MaxSearchLimit
	}
	if q.Type != "" && !validType(q.Type) {
		return nil, invalid("type must be one of %s", strings.Join(NoteTypes, ", "))
	}
	if q.Offset < 0 {
		return nil, invalid("offset must be 0 or more")
	}
	if len(q.Vector) > 0 && strings.TrimSpace(q.Text) != "" {
		return s.fusedSearch(ctx, userID, q, limit)
	}

	var sb strings.Builder
	args := []any{}
	match := ftsQuery(q.Text)
	if match != "" {
		// Ranked and filtered through notes_filter first; only the page's
		// notes are read (a common word matched 7k of 100k notes, and
		// reading each took 140 ms; SPEC.md §14).
		fmt.Fprintf(&sb, `SELECT n.id, bm25(notes_fts, %g, %g, %g) AS rank, n.created_at AS at
FROM notes_fts f CROSS JOIN notes n INDEXED BY notes_filter ON n.id = f.rowid CROSS JOIN projects p ON p.id = n.project_id
WHERE notes_fts MATCH ? AND n.user_id = ?`, weightTitle, weightBody, weightFiles)
		args = append(args, match, userID)
	} else {
		sb.WriteString(`SELECT n.id, p.key, n.tool, n.type, n.title, ` + excerptCol + `, n.created_at
FROM notes n JOIN projects p ON p.id = n.project_id
WHERE n.user_id = ?`)
		args = append(args, userID)
	}
	if q.Project != "" {
		sb.WriteString(` AND p.key = ?`)
		args = append(args, NormalizeProject(q.Project))
	}
	if q.Type != "" {
		sb.WriteString(` AND n.type = ?`)
		args = append(args, q.Type)
	}
	if q.Tool != "" {
		sb.WriteString(` AND (n.tool = ? OR p.shared = 1)`)
		args = append(args, q.Tool)
	}
	if match != "" {
		sb.WriteString(` ORDER BY rank, at DESC, n.id DESC`) // the id: pages never share a note
	} else {
		sb.WriteString(` ORDER BY n.created_at DESC, n.id DESC`)
	}
	sb.WriteString(` LIMIT ? OFFSET ?`)
	args = append(args, limit, q.Offset)
	query := sb.String()
	if match != "" {
		query = `SELECT n.id, p.key, n.tool, n.type, n.title, ` + excerptCol + `, n.created_at
FROM (` + query + `) r CROSS JOIN notes n ON n.id = r.id CROSS JOIN projects p ON p.id = n.project_id
ORDER BY r.rank, r.at DESC, r.id DESC`
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	hits := []SearchHit{}
	for rows.Next() {
		var h SearchHit
		var created int64
		if err := rows.Scan(&h.ID, &h.Project, &h.Tool, &h.Type, &h.Title, &h.Excerpt, &created); err != nil {
			return nil, err
		}
		h.CreatedAt = time.UnixMilli(created).UTC()
		h.Excerpt = excerpt(h.Excerpt, h.Title)
		hits = append(hits, h)
	}
	return hits, rows.Err()
}

// excerpt makes a one-line preview of a note body, skipping a body that
// only repeats the title.
func excerpt(body, title string) string {
	flat := strings.Join(strings.Fields(body), " ")
	head := strings.TrimSuffix(title, "…")
	// The body repeats the title only if the title ends on a word boundary.
	if rest, ok := strings.CutPrefix(flat, head); ok && head != "" {
		if r, _ := utf8.DecodeRuneInString(rest); rest == "" || !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flat = strings.TrimLeftFunc(rest, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsPunct(r) })
		}
	}
	if flat == "" {
		return ""
	}
	return summary.Shorten(flat, excerptRunes)
}
