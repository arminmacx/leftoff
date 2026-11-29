package store

import (
	"context"
	"encoding/binary"
	"math"
	"math/rand"
	"testing"
	"time"
)

const testModel = "test-model"

func unit(x, y, z float32) []float32 { return []float32{x, y, z} } // already length 1 where used

func TestVectorsFollowNoteEdits(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	ctx := context.Background()
	n, err := s.CreateNote(ctx, LocalUserID, NewNote{Project: "/p", Tool: "codex", Type: "change", Title: "Moved the cache", Source: SourceExplicit})
	if err != nil {
		t.Fatal(err)
	}
	todo, _ := s.NotesToEmbed(ctx, testModel, 10)
	if len(todo) != 1 || todo[0].ID != n.ID {
		t.Fatalf("to embed: %+v", todo)
	}
	// The note changes while it is being embedded: the old vector is dropped.
	title := "Moved the cache into its own package"
	if _, err := s.UpdateNote(ctx, LocalUserID, n.ID, NoteUpdate{Title: &title}); err != nil {
		t.Fatal(err)
	}
	if saved, err := s.SaveVector(ctx, todo[0], testModel, unit(1, 0, 0)); err != nil || saved {
		t.Fatalf("saved a vector of old text: %v %v", saved, err)
	}
	if done, total, _ := s.VectorProgress(ctx, testModel); done != 0 || total != 1 {
		t.Fatalf("a vector of old text was saved: %d/%d", done, total)
	}
	todo, _ = s.NotesToEmbed(ctx, testModel, 10)
	s.SaveVector(ctx, todo[0], testModel, unit(1, 0, 0))
	if done, _, _ := s.VectorProgress(ctx, testModel); done != 1 {
		t.Fatal("vector not saved")
	}
	// Editing the text drops the vector; another model's vectors don't count.
	if _, err := s.UpdateNote(ctx, LocalUserID, n.ID, NoteUpdate{Title: &title}); err != nil {
		t.Fatal(err)
	}
	body := "now with tests"
	s.UpdateNote(ctx, LocalUserID, n.ID, NoteUpdate{Body: &body})
	if done, _, _ := s.VectorProgress(ctx, testModel); done != 0 {
		t.Fatal("vector kept after the body changed")
	}
	if todo, _ := s.NotesToEmbed(ctx, "other-model", 10); len(todo) != 1 {
		t.Fatal("another model's vector counted")
	}
	todo, _ = s.NotesToEmbed(ctx, testModel, 10)
	s.SaveVector(ctx, todo[0], testModel, unit(1, 0, 0))
	if err := s.DeleteNote(ctx, LocalUserID, n.ID); err != nil {
		t.Fatal(err)
	}
	var left int
	s.db.QueryRow(`SELECT count(*) FROM note_vectors`).Scan(&left)
	if left != 0 {
		t.Fatal("vector kept after the note was deleted")
	}
}

func TestFusedSearch(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	ctx := context.Background()
	mk := func(project, title string, vec []float32) int64 {
		n, err := s.CreateNote(ctx, LocalUserID, NewNote{Project: project, Tool: "codex", Type: "change", Title: title, Source: SourceExplicit})
		if err != nil {
			t.Fatal(err)
		}
		todo, _ := s.NotesToEmbed(ctx, testModel, 1)
		if saved, err := s.SaveVector(ctx, todo[0], testModel, vec); err != nil || !saved {
			t.Fatal("vector not saved", err)
		}
		return n.ID
	}
	webgl := mk("/p", "The graph now works in your Chromium", unit(1, 0, 0))
	tail := mk("/p", "Your usage limit has been reached", unit(0.6, 0.8, 0)) // above MinScore, far below the best
	cache := mk("/p", "Moved the cache into its own package", unit(0, 1, 0))
	other := mk("/q", "Graph colours in another project", unit(0.8, 0.6, 0))
	query := unit(1, 0, 0) // "why did the graph break in my browser"

	q := SearchQuery{Text: "why did the graph break in my browser", Vector: query, Model: testModel, MinScore: 0.5}
	hits, err := s.Search(ctx, LocalUserID, q)
	if err != nil {
		t.Fatal(err)
	}
	// No note has all those words, so keyword search alone finds nothing.
	if len(hits) != 2 || hits[0].ID != webgl || hits[0].Match != MatchMeaning || hits[1].ID != other {
		t.Fatalf("meaning hits: %+v", hits)
	}
	for _, h := range hits {
		if h.ID == cache || h.ID == tail {
			t.Fatalf("note %d below the cut-off was shown", h.ID)
		}
	}
	// A note found by both comes first; filters apply to meaning hits too.
	q.Text, q.Project = "graph", "/p"
	hits, _ = s.Search(ctx, LocalUserID, q)
	if len(hits) != 1 || hits[0].ID != webgl || hits[0].Match != MatchBoth {
		t.Fatalf("both, one project: %+v", hits)
	}
	// Paging through the merged list: two pages, two different notes.
	q.Text, q.Project, q.Limit, q.Offset = "graph", "", 1, 0
	first, _ := s.Search(ctx, LocalUserID, q)
	q.Offset = 1
	second, _ := s.Search(ctx, LocalUserID, q)
	if len(first) != 1 || len(second) != 1 || first[0].ID == second[0].ID ||
		(first[0].ID != webgl && second[0].ID != webgl) || (first[0].ID != other && second[0].ID != other) {
		t.Fatalf("pages: %+v / %+v", first, second)
	}
	q.Offset = 5
	if past, _ := s.Search(ctx, LocalUserID, q); len(past) != 0 {
		t.Fatalf("past the end: %+v", past)
	}
	// Without a vector the search is the keyword search, unchanged.
	hits, _ = s.Search(ctx, LocalUserID, SearchQuery{Text: "why did the graph break in my browser"})
	if len(hits) != 0 {
		t.Fatalf("keyword only: %+v", hits)
	}
}

func TestFusedSearchReviewCases(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	ctx := context.Background()
	for i := 0; i < keywordCandidates+5; i++ {
		if _, err := s.CreateNote(ctx, LocalUserID, NewNote{Project: "/p", Tool: "codex", Type: "change", Title: "fix number " + string(rune('a'+i%26)), Source: SourceExplicit}); err != nil {
			t.Fatal(err)
		}
	}
	for {
		todo, _ := s.NotesToEmbed(ctx, testModel, 50)
		if len(todo) == 0 {
			break
		}
		for _, n := range todo {
			s.SaveVector(ctx, n, testModel, unit(0, 1, 0)) // unlike the search
		}
	}
	q := SearchQuery{Text: "fix", Vector: unit(1, 0, 0), Model: testModel, MinScore: 0.5, Limit: 10, Offset: keywordCandidates}
	hits, err := s.Search(ctx, LocalUserID, q)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 5 {
		t.Fatalf("keyword hits past the merged list: %d, want 5", len(hits))
	}
	all := map[int64]bool{}
	for off := 0; off < keywordCandidates+5; off += 10 {
		q.Offset = off
		page, _ := s.Search(ctx, LocalUserID, q)
		for _, h := range page {
			if all[h.ID] {
				t.Fatalf("note %d on two pages", h.ID)
			}
			all[h.ID] = true
		}
	}
	if len(all) != keywordCandidates+5 {
		t.Fatalf("paging reached %d notes, want %d", len(all), keywordCandidates+5)
	}

	// Text of symbols only: no keyword list (not "the newest notes").
	if hits, _ := s.Search(ctx, LocalUserID, SearchQuery{Text: "???", Vector: unit(1, 0, 0), Model: testModel, MinScore: 0.5}); len(hits) != 0 {
		t.Fatalf("symbols-only search: %d hits", len(hits))
	}

	// Rewriting a note with the same text keeps its vector.
	first, _ := s.Search(ctx, LocalUserID, SearchQuery{Text: "fix", Limit: 1})
	same := first[0].Title
	before, _, _ := s.VectorProgress(ctx, testModel)
	if _, err := s.UpdateNote(ctx, LocalUserID, first[0].ID, NoteUpdate{Title: &same}); err != nil {
		t.Fatal(err)
	}
	if after, _, _ := s.VectorProgress(ctx, testModel); after != before {
		t.Fatalf("an unchanged rewrite dropped the vector: %d -> %d", before, after)
	}
}

// The vectors kept in memory follow every change: a new note, a vector for
// an older note, a changed type, an edited and a deleted note.
func TestMeaningVectorsStayCurrent(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	ctx := context.Background()
	add := func(title string) int64 {
		n, err := s.CreateNote(ctx, LocalUserID, NewNote{Project: "/p", Tool: "codex", Type: "change", Title: title, Source: SourceExplicit})
		if err != nil {
			t.Fatal(err)
		}
		return n.ID
	}
	embedAll := func() {
		for {
			todo, _ := s.NotesToEmbed(ctx, testModel, 1) // newest first, as the indexer does
			if len(todo) == 0 {
				return
			}
			s.SaveVector(ctx, todo[0], testModel, unit(1, 0, 0))
		}
	}
	found := func(q SearchQuery) map[int64]bool {
		t.Helper()
		q.Vector, q.Model, q.MinScore = unit(1, 0, 0), testModel, 0.5
		ids, err := s.meaningHits(ctx, LocalUserID, q)
		if err != nil {
			t.Fatal(err)
		}
		out := map[int64]bool{}
		for _, id := range ids {
			out[id] = true
		}
		return out
	}
	a := add("first")
	embedAll()
	if got := found(SearchQuery{}); !got[a] || len(got) != 1 {
		t.Fatalf("first search: %v", got)
	}
	// A new note's vector is added to what was read.
	b := add("second")
	embedAll()
	if got := found(SearchQuery{}); !got[a] || !got[b] {
		t.Fatalf("new note: %v", got)
	}
	// Vectors for older notes come after newer ones (the indexer goes
	// newest first): read again.
	c, d := add("third"), add("fourth")
	todo, _ := s.NotesToEmbed(ctx, testModel, 1)
	s.SaveVector(ctx, todo[0], testModel, unit(1, 0, 0)) // d
	if got := found(SearchQuery{}); !got[d] || got[c] {
		t.Fatalf("before the older one: %v", got)
	}
	embedAll() // c, older than d
	if got := found(SearchQuery{}); !got[c] {
		t.Fatalf("older note's vector missed: %v", got)
	}
	// A changed type moves the note between filters.
	bug := "bugfix"
	if _, err := s.UpdateNote(ctx, LocalUserID, a, NoteUpdate{Type: &bug}); err != nil {
		t.Fatal(err)
	}
	if got := found(SearchQuery{Type: "bugfix"}); !got[a] || len(got) != 1 {
		t.Fatalf("type filter after the change: %v", got)
	}
	// An edited note has no vector until it is embedded again; a deleted one is gone.
	title := "second, edited"
	s.UpdateNote(ctx, LocalUserID, b, NoteUpdate{Title: &title})
	s.DeleteNote(ctx, LocalUserID, c)
	if got := found(SearchQuery{}); got[b] || got[c] || !got[a] || !got[d] {
		t.Fatalf("after edit and delete: %v", got)
	}
	// Released when unused: the next search reads them again.
	s.meaning.mu.Lock()
	s.meaning.lastUse = time.Now().Add(-MeaningVectorsIdle)
	s.meaning.mu.Unlock()
	s.releaseMeaningVectorsIfIdle()
	if s.meaning.d.ids != nil {
		t.Fatal("not released")
	}
	if got := found(SearchQuery{}); !got[a] || !got[d] {
		t.Fatalf("after release: %v", got)
	}
}

// One byte per value moves a score by far less than the gaps the search's
// limits were set by (MinMeaningScore was calibrated to two decimals).
func TestVectorEncodingKeepsScores(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	const dim = 384
	unitVec := func() []float32 {
		v := make([]float32, dim)
		var norm float64
		for i := range v {
			v[i] = float32(r.NormFloat64())
			norm += float64(v[i] * v[i])
		}
		for i := range v {
			v[i] /= float32(math.Sqrt(norm))
		}
		return v
	}
	worst := 0.0
	for k := 0; k < 500; k++ {
		q, n := unitVec(), unitVec()
		// Make n related to q, as real matches are.
		for i := range n {
			n[i] = 0.6*q[i] + 0.8*n[i]
		}
		b := encodeVector(n)
		scale := math.Float32frombits(binary.LittleEndian.Uint32(b))
		var exact, stored float64
		for i := range q {
			exact += float64(q[i] * n[i])
			stored += float64(q[i]) * float64(int8(b[4+i])) * float64(scale)
		}
		worst = math.Max(worst, math.Abs(exact-stored))
	}
	if worst > 0.005 {
		t.Fatalf("a score moved by %.4f", worst)
	}
	if b := encodeVector(make([]float32, 4)); len(b) != 8 {
		t.Fatal("zero vector")
	}
}

// While the indexer fills in older notes (newest first, as after an
// upgrade), their vectors are added to those in memory, not all read again.
func TestMeaningVectorsBackfill(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	ctx := context.Background()
	var ids []int64
	for _, title := range []string{"one", "two", "three"} {
		n, err := s.CreateNote(ctx, LocalUserID, NewNote{Project: "/p", Tool: "codex", Type: "change", Title: title, Source: SourceExplicit})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, n.ID)
	}
	q := SearchQuery{Vector: unit(1, 0, 0), Model: testModel, MinScore: 0.5}
	for want := 1; want <= 3; want++ {
		todo, _ := s.NotesToEmbed(ctx, testModel, 1)
		s.SaveVector(ctx, todo[0], testModel, unit(1, 0, 0))
		got, err := s.meaningHits(ctx, LocalUserID, q)
		if err != nil || len(got) != want {
			t.Fatalf("after %d vectors: %v %v", want, got, err)
		}
	}
	// Read once, then added to: newest first, as the indexer saved them.
	if d := s.meaning.d.ids; len(d) != 3 || d[0] != ids[2] || d[2] != ids[0] {
		t.Fatalf("read again instead of added to: %v", d)
	}
}
