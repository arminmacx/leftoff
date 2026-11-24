package store

import (
	"context"
	"testing"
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
