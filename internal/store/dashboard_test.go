package store

import (
	"context"
	"testing"

	"github.com/arminmacx/leftoff-mem/internal/event"
)

func TestExcerptStripsTitleOnlyAtWordBoundary(t *testing.T) {
	cases := []struct{ body, title, want string }{
		{"Update deps to the latest versions", "Update dep", "Update deps to the latest versions"},
		{"Fixture data added", "Fix", "Fixture data added"},
		{"Fix the login loop. Sessions now refresh.", "Fix the login loop", "Sessions now refresh."},
		{"Moved the cache", "Moved the cache", ""},
		{"Long title cut here and the rest", "Long title cut…", "here and the rest"},
		{"", "Anything", ""},
	}
	for _, c := range cases {
		if got := excerpt(c.body, c.title); got != c.want {
			t.Errorf("excerpt(%q, %q) = %q, want %q", c.body, c.title, got, c.want)
		}
	}
}

func TestStoppedAtSkipsEmptyLastMessage(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	b := newEvb("s1")
	ingest(t, s, "b1",
		b.e(event.UserPrompt, func(e *event.Event) { e.Text = "move the cache" }),
		b.e(event.AssistantMessage, func(e *event.Event) { e.Text = "Moved the cache into its own package." }),
		b.e(event.AssistantMessage, func(e *event.Event) { e.Text = "  " }))
	ps, err := s.ListProjects(context.Background(), LocalUserID)
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 1 || ps[0].StoppedAt != "Moved the cache into its own package." {
		t.Fatalf("stopped_at = %+v", ps)
	}
}

func TestDeleteProjectRemovesEverythingInIt(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	ctx := context.Background()
	gone, kept := newEvb("s1"), newEvb("s2")
	kept.project = "/home/u/other"
	for _, b := range []*evb{gone, kept} {
		r := ingest(t, s, "batch-"+b.session,
			b.e(event.UserPrompt, func(e *event.Event) { e.Text = "move the cache"; e.Turn = "t1" }),
			b.e(event.TaskUpdate, func(e *event.Event) { e.TaskID = "1"; e.TaskSubject = "Move cache"; e.TaskStatus = "pending" }),
			b.e(event.FileEdit, func(e *event.Event) { e.Path = b.project + "/cache.go"; e.Turn = "t1" }),
			b.e(event.AssistantMessage, func(e *event.Event) { e.Text = "Moved the cache into its own package."; e.Turn = "t1" }))
		if len(r.Notes) != 1 {
			t.Fatalf("%s: want 1 note, got %v", b.project, r.Notes)
		}
		n, _ := s.GetNote(ctx, LocalUserID, r.Notes[0])
		if _, err := s.SaveVector(ctx, NoteText{ID: n.ID, Title: n.Title, Body: n.Body}, "m", []float32{1}); err != nil {
			t.Fatal(err)
		}
	}
	seq := func() (n int64) { s.db.QueryRow(`SELECT value FROM meta WHERE key = 'change_seq'`).Scan(&n); return }
	before := seq()

	if err := s.DeleteProject(ctx, LocalUserID, gone.project+"/"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		q    string
		want int
	}{
		{`SELECT count(*) FROM projects`, 1},
		{`SELECT count(*) FROM notes`, 1},
		{`SELECT count(*) FROM notes_fts WHERE notes_fts MATCH 'cache'`, 1},
		{`SELECT count(*) FROM note_vectors`, 1},
		{`SELECT count(*) FROM sessions`, 1},
		{`SELECT count(*) FROM events`, 4},
		{`SELECT count(*) FROM tasks`, 1},
	} {
		var n int
		if err := s.db.QueryRow(c.q).Scan(&n); err != nil || n != c.want {
			t.Errorf("%s = %d (%v), want %d", c.q, n, err, c.want)
		}
	}
	if seq() <= before {
		t.Error("change_seq not bumped")
	}
	if ps, _ := s.ListProjects(ctx, LocalUserID); len(ps) != 1 || ps[0].Key != kept.project {
		t.Fatalf("projects left = %+v", ps)
	}
	if err := s.DeleteProject(ctx, LocalUserID, gone.project); err != ErrNotFound {
		t.Fatalf("second delete: %v, want ErrNotFound", err)
	}
}
