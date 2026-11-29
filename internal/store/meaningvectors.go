package store

import (
	"context"
	"database/sql"
	"encoding/binary"
	"fmt"
	"math"
	"runtime/debug"
	"slices"
	"sync"
	"time"
)

// MeaningVectorsIdle: the vectors read into memory for search by meaning
// are let go after this long without a search, like the search model
// (embed.IdleUnload), so a helper nobody searches with holds neither.
const MeaningVectorsIdle = 5 * time.Minute

// meaningVectors keeps every note's vector from one model, with what
// searches filter on, in memory from the first search by meaning until
// MeaningVectorsIdle without one. Reading them from the database for every
// search took 0.6 s at 100k notes (SPEC.md §14). About 400 bytes a note:
// 40 MB at 100k notes, only while searches are being made.
type meaningVectors struct {
	mu      sync.Mutex
	d       meaningData
	lastUse time.Time
	timer   *time.Timer
}

type meaningData struct {
	model         string
	dim           int
	adds, changes int64 // meta's vector_adds and vector_changes when read
	minID, maxID  int64 // the notes read lie between these (none: maxID 0)
	ids, users    []int64
	projects      []int64
	tools, types  []string
	vecs          []byte // dim int8 values per note, as stored
	scales        []float32
}

// loadMeaningVectors brings s.meaning up to date for model and dim; the
// caller holds s.meaning.mu. New vectors for notes newer or older than all
// those in memory (the indexer goes newest first) are added to what is
// there; anything else (an edit, a deletion, a note moved) reads them all
// again.
func (s *Store) loadMeaningVectors(ctx context.Context, model string, dim int) error {
	mv := &s.meaning
	mv.lastUse = time.Now()
	if mv.timer == nil {
		mv.timer = time.AfterFunc(MeaningVectorsIdle, s.releaseMeaningVectorsIfIdle)
	}
	// One read transaction, so the counters and the rows agree.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var adds, changes int64
	if err := tx.QueryRowContext(ctx, `SELECT
(SELECT value FROM meta WHERE key = 'vector_adds'), (SELECT value FROM meta WHERE key = 'vector_changes')`).Scan(&adds, &changes); err != nil {
		return err
	}
	d := &mv.d
	known := d.ids != nil && d.model == model && d.dim == dim && d.changes == changes
	if known && d.adds == adds {
		return nil
	}
	if known {
		minID, maxID := d.minID, d.maxID
		n, err := readMeaningVectors(ctx, tx, d, `v.note_id > ?`, maxID)
		if err == nil && maxID > 0 {
			var older int
			older, err = readMeaningVectors(ctx, tx, d, `v.note_id < ?`, minID)
			n += older
		}
		if err != nil {
			mv.d = meaningData{}
			return err
		}
		known = d.adds+int64(n) == adds // else a vector came for a note in between
	}
	if !known {
		// Room for about as many as there are, so reading doesn't copy as
		// it goes: the counters say roughly; no more vectors than notes ever
		// made (a replaced vector counts as added, not changed).
		var lastNote int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(max(id), 0) FROM notes`).Scan(&lastNote); err != nil {
			return err
		}
		mv.d = meaningData{model: model, dim: dim, ids: []int64{}, minID: math.MaxInt64}
		mv.d.grow(int(max(0, min(adds-changes, lastNote))))
		if _, err := readMeaningVectors(ctx, tx, &mv.d, `v.note_id > ?`, 0); err != nil {
			mv.d = meaningData{}
			return err
		}
	}
	mv.d.adds, mv.d.changes = adds, changes
	return nil
}

// grow makes room for n more notes, so reading doesn't copy as it goes.
func (d *meaningData) grow(n int) {
	d.ids = slices.Grow(d.ids, n)
	d.users = slices.Grow(d.users, n)
	d.projects = slices.Grow(d.projects, n)
	d.tools = slices.Grow(d.tools, n)
	d.types = slices.Grow(d.types, n)
	d.scales = slices.Grow(d.scales, n)
	d.vecs = slices.Grow(d.vecs, n*d.dim)
}

// readMeaningVectors appends to d the vectors of the notes where (a
// condition on v.note_id with one argument) and reports how many rows it
// read.
func readMeaningVectors(ctx context.Context, tx *sql.Tx, d *meaningData, where string, arg int64) (int, error) {
	rows, err := tx.QueryContext(ctx, `SELECT v.note_id, n.user_id, n.project_id, n.tool, n.type, v.vec
FROM note_vectors v CROSS JOIN notes n INDEXED BY notes_filter ON n.id = v.note_id
WHERE v.model = ? AND `+where+` ORDER BY v.note_id`, d.model, arg)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	same := map[string]string{} // a few tools and types, shared by every note
	for _, t := range d.tools {
		same[t] = t
	}
	for _, t := range d.types {
		same[t] = t
	}
	one := func(b sql.RawBytes) string {
		if u, ok := same[string(b)]; ok { // no copy for the lookup
			return u
		}
		t := string(b)
		same[t] = t
		return t
	}
	n := 0
	for rows.Next() {
		var id, user, project int64
		var tool, typ, blob sql.RawBytes // valid until Next; copied below
		if err := rows.Scan(&id, &user, &project, &tool, &typ, &blob); err != nil {
			return n, err
		}
		n++
		d.minID, d.maxID = min(d.minID, id), max(d.maxID, id) // skipped ones too: read once
		if len(blob) != 4+d.dim {
			continue // another model's size, or a note without words
		}
		d.ids = append(d.ids, id)
		d.users = append(d.users, user)
		d.projects = append(d.projects, project)
		d.tools = append(d.tools, one(tool))
		d.types = append(d.types, one(typ))
		d.scales = append(d.scales, math.Float32frombits(binary.LittleEndian.Uint32(blob)))
		d.vecs = append(d.vecs, blob[4:]...)
	}
	if err := rows.Err(); err != nil {
		return n, fmt.Errorf("reading the vectors: %w", err)
	}
	return n, nil
}

// dropMeaningVectors lets go of the vectors at once (Close).
func (s *Store) dropMeaningVectors() {
	mv := &s.meaning
	mv.mu.Lock()
	defer mv.mu.Unlock()
	if mv.timer != nil {
		mv.timer.Stop()
	}
	mv.d, mv.timer = meaningData{}, nil
}

func (s *Store) releaseMeaningVectorsIfIdle() {
	mv := &s.meaning
	mv.mu.Lock()
	if idle := time.Since(mv.lastUse); idle < MeaningVectorsIdle {
		mv.timer = time.AfterFunc(MeaningVectorsIdle-idle, s.releaseMeaningVectorsIfIdle)
		mv.mu.Unlock()
		return
	}
	mv.d, mv.timer = meaningData{}, nil
	mv.mu.Unlock()
	debug.FreeOSMemory() // give the vectors back to the system now
}
