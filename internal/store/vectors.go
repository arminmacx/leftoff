package store

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"math"
	"sort"
	"strings"
	"time"
)

// Search by meaning (SPEC.md §8.2). Calibrated 2026-11-24 on the owner's
// real notes with all-MiniLM-L6-v2 (8-bit), notes embedded from their first
// 300 characters: 14 unrelated searches scored at most 0.242; right answers
// that came first scored 0.256–0.72.
const (
	// MinMeaningScore: meaning matches below this cosine are not shown, so
	// a search unrelated to every note returns no meaning results at all.
	MinMeaningScore = 0.27
	// MeaningRelativeCut: a meaning match must also score this share of the
	// search's best match. On the same notes, related notes scored within
	// 70% of the best and the loosely related tail below it (e.g. 0.62 best;
	// related 0.57, 0.53; unrelated 0.39 and lower).
	MeaningRelativeCut = 0.7
	// meaningCandidates and keywordCandidates: how many of each list are
	// merged; results past them are not reachable by paging.
	meaningCandidates = 100
	keywordCandidates = 100
	// rrfK is the rank-fusion constant: each list adds 1/(rrfK + rank).
	rrfK = 60
)

// Match says which search found a hit.
const (
	MatchKeyword = "keyword"
	MatchMeaning = "meaning"
	MatchBoth    = "both"
)

// NoteText is a note waiting for its vector.
type NoteText struct {
	ID    int64
	Title string
	Body  string
}

// NotesToEmbed lists up to limit notes, newest first, that have no vector
// from model.
func (s *Store) NotesToEmbed(ctx context.Context, model string, limit int) ([]NoteText, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT n.id, n.title, n.body FROM notes n
LEFT JOIN note_vectors v ON v.note_id = n.id AND v.model = ?
WHERE v.note_id IS NULL ORDER BY n.id DESC LIMIT ?`, model, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NoteText
	for rows.Next() {
		var n NoteText
		if err := rows.Scan(&n.ID, &n.Title, &n.Body); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// SaveVector stores a note's vector, unless the note's text changed (or
// the note went) since it was read: then the vector would describe old text
// and saved is false.
func (s *Store) SaveVector(ctx context.Context, n NoteText, model string, vec []float32) (saved bool, err error) {
	res, err := s.db.ExecContext(ctx, `
INSERT OR REPLACE INTO note_vectors (note_id, model, vec)
SELECT ?, ?, ? WHERE EXISTS (SELECT 1 FROM notes WHERE id = ? AND title = ? AND body = ?)`,
		n.ID, model, encodeVector(vec), n.ID, n.Title, n.Body)
	if err != nil {
		return false, err
	}
	rows, err := res.RowsAffected()
	return rows > 0, err
}

// VectorProgress reports how many notes have a vector from model.
func (s *Store) VectorProgress(ctx context.Context, model string) (done, total int, err error) {
	err = s.db.QueryRowContext(ctx, `
SELECT (SELECT count(*) FROM note_vectors v JOIN notes n ON n.id = v.note_id WHERE v.model = ?), (SELECT count(*) FROM notes)`,
		model).Scan(&done, &total)
	return done, total, err
}

// encodeVector stores v in one byte per value (schema 10): a float32
// scale, then each value as an int8 of value/scale. A quarter of the
// float32 size, so a search reads a quarter as much; a score moves by
// about 0.001 (measured on the owner's notes, 2026-11-29: see SPEC.md §8.2).
func encodeVector(v []float32) []byte {
	var top float32
	for _, f := range v {
		top = max(top, float32(math.Abs(float64(f))))
	}
	scale := top / math.MaxInt8
	b := make([]byte, 4+len(v))
	binary.LittleEndian.PutUint32(b, math.Float32bits(scale))
	if scale == 0 {
		return b
	}
	for i, f := range v {
		b[4+i] = byte(int8(math.Round(float64(f / scale))))
	}
	return b
}

// meaningHits returns note IDs whose vector from q.Model scores at least
// q.MinScore against q.Vector, best first, with the same filters as the
// keyword search. The vectors are scored in memory (meaningVectors).
func (s *Store) meaningHits(ctx context.Context, userID int64, q SearchQuery) ([]int64, error) {
	project := int64(-1) // any
	if q.Project != "" {
		err := s.db.QueryRowContext(ctx, `SELECT id FROM projects WHERE user_id = ? AND key = ?`, userID, NormalizeProject(q.Project)).Scan(&project)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
	}
	shared := map[int64]bool{}
	if q.Tool != "" {
		rows, err := s.db.QueryContext(ctx, `SELECT id FROM projects WHERE user_id = ? AND shared = 1`, userID)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			shared[id] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	type scored struct {
		id    int64
		score float32
	}
	var found []scored
	mv := &s.meaning
	mv.mu.Lock()
	err := s.loadMeaningVectors(ctx, q.Model, len(q.Vector))
	if err != nil {
		mv.mu.Unlock()
		return nil, err
	}
	d, dim := &mv.d, len(q.Vector)
	for i, id := range d.ids {
		if d.users[i] != userID || project >= 0 && d.projects[i] != project ||
			q.Type != "" && d.types[i] != q.Type || q.Tool != "" && d.tools[i] != q.Tool && !shared[d.projects[i]] {
			continue
		}
		vec := d.vecs[i*dim : (i+1)*dim]
		var dot float32
		for j, x := range q.Vector {
			dot += x * float32(int8(vec[j]))
		}
		if dot *= d.scales[i]; dot >= q.MinScore {
			found = append(found, scored{id, dot})
		}
	}
	mv.mu.Unlock()
	sort.Slice(found, func(i, j int) bool {
		if found[i].score != found[j].score {
			return found[i].score > found[j].score
		}
		return found[i].id > found[j].id
	})
	if len(found) > 0 {
		cut := found[0].score * MeaningRelativeCut
		keep := 0
		for keep < len(found) && found[keep].score >= cut {
			keep++
		}
		found = found[:keep]
	}
	if len(found) > meaningCandidates {
		found = found[:meaningCandidates]
	}
	ids := make([]int64, len(found))
	for i, f := range found {
		ids[i] = f.id
	}
	return ids, nil
}

// fusedSearch merges keyword and meaning results by rank fusion and pages
// through the merged list.
func (s *Store) fusedSearch(ctx context.Context, userID int64, q SearchQuery, limit int) ([]SearchHit, error) {
	kq := q
	kq.Vector, kq.Limit, kq.Offset = nil, keywordCandidates, 0
	var keyword []SearchHit
	if ftsQuery(q.Text) != "" { // text with no words (only symbols) matches nothing by keyword
		var err error
		if keyword, err = s.Search(ctx, userID, kq); err != nil {
			return nil, err
		}
	}
	meaning, err := s.meaningHits(ctx, userID, q)
	if err != nil {
		return nil, err
	}
	score := map[int64]float64{}
	match := map[int64]string{}
	byID := map[int64]SearchHit{}
	for r, h := range keyword {
		score[h.ID] += 1 / float64(rrfK+r+1)
		match[h.ID] = MatchKeyword
		byID[h.ID] = h
	}
	for r, id := range meaning {
		score[id] += 1 / float64(rrfK+r+1)
		if match[id] == MatchKeyword {
			match[id] = MatchBoth
		} else {
			match[id] = MatchMeaning
		}
	}
	ids := make([]int64, 0, len(score))
	for id := range score {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		if score[ids[i]] != score[ids[j]] {
			return score[ids[i]] > score[ids[j]]
		}
		return ids[i] > ids[j]
	})
	// Past the merged list, paging goes on through the keyword hits it had
	// no room for, so every keyword match stays reachable.
	var tail []SearchHit
	if end := q.Offset + limit; end > len(ids) && len(keyword) == keywordCandidates {
		kq.Offset = keywordCandidates + max(0, q.Offset-len(ids))
		kq.Limit = end - max(q.Offset, len(ids))
		more, err := s.Search(ctx, userID, kq)
		if err != nil {
			return nil, err
		}
		for _, h := range more {
			if _, dup := score[h.ID]; !dup {
				h.Match = MatchKeyword
				tail = append(tail, h)
			}
		}
	}
	if q.Offset >= len(ids) {
		return append([]SearchHit{}, tail...), nil
	}
	ids = ids[q.Offset:min(len(ids), q.Offset+limit)]

	var missing []any
	for _, id := range ids {
		if _, ok := byID[id]; !ok {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		rows, err := s.db.QueryContext(ctx, `SELECT n.id, p.key, n.tool, n.type, n.title, `+excerptCol+`, n.created_at
FROM notes n JOIN projects p ON p.id = n.project_id WHERE n.id IN (?`+strings.Repeat(", ?", len(missing)-1)+`)`, missing...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var h SearchHit
			var created int64
			if err := rows.Scan(&h.ID, &h.Project, &h.Tool, &h.Type, &h.Title, &h.Excerpt, &created); err != nil {
				return nil, err
			}
			h.CreatedAt = time.UnixMilli(created).UTC()
			h.Excerpt = excerpt(h.Excerpt, h.Title)
			byID[h.ID] = h
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	hits := make([]SearchHit, 0, len(ids)+len(tail))
	for _, id := range ids {
		h, ok := byID[id]
		if !ok {
			continue // deleted between the two queries
		}
		h.Match = match[id]
		hits = append(hits, h)
	}
	return append(hits, tail...), nil
}
