package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestCreateValidation(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	ctx := context.Background()
	ok := NewNote{Project: "/p", Tool: "t", Type: "note", Title: "fine", Source: SourceExplicit}
	bad := 1.5
	cases := map[string]func(n *NewNote){
		"no project":     func(n *NewNote) { n.Project = " " },
		"no tool":        func(n *NewNote) { n.Tool = "" },
		"bad type":       func(n *NewNote) { n.Type = "random" },
		"bad source":     func(n *NewNote) { n.Source = "rule:" },
		"empty title":    func(n *NewNote) { n.Title = "  " },
		"long title":     func(n *NewNote) { n.Title = strings.Repeat("a", MaxTitleRunes+1) },
		"long body":      func(n *NewNote) { n.Body = strings.Repeat("a", MaxBodyRunes+1) },
		"empty file":     func(n *NewNote) { n.Files = []string{""} },
		"bad confidence": func(n *NewNote) { n.Confidence = &bad },
	}
	for name, mutate := range cases {
		in := ok
		mutate(&in)
		_, err := s.CreateNote(ctx, LocalUserID, in)
		var ve *ValidationError
		if !errors.As(err, &ve) {
			t.Errorf("%s: error = %v, want ValidationError", name, err)
		}
	}
	// Multi-byte titles count characters, not bytes.
	in := ok
	in.Title = strings.Repeat("é", MaxTitleRunes)
	if _, err := s.CreateNote(ctx, LocalUserID, in); err != nil {
		t.Errorf("80-character accented title rejected: %v", err)
	}
	in.Source = "rule:fail-then-pass"
	if _, err := s.CreateNote(ctx, LocalUserID, in); err != nil {
		t.Errorf("rule source rejected: %v", err)
	}
}

func TestCRUD(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	ctx := context.Background()
	n, err := s.CreateNote(ctx, LocalUserID, NewNote{
		Project: "/home/u/app/", Tool: "t", Type: "bugfix", Title: "Fix login loop",
		Body: "Token check moved before redirect", Files: []string{"auth/login.go"}, Source: SourceExplicit,
	})
	if err != nil {
		t.Fatal(err)
	}
	if n.Project != "/home/u/app" || len(n.Files) != 1 || n.Confidence != 1 {
		t.Fatalf("unexpected note %+v", n)
	}

	title := "Fix login redirect loop"
	files := []string{"auth/login.go", "auth/session.go"}
	u, err := s.UpdateNote(ctx, LocalUserID, n.ID, NoteUpdate{Title: &title, Files: &files})
	if err != nil {
		t.Fatal(err)
	}
	if u.Title != title || len(u.Files) != 2 || u.Body != n.Body {
		t.Fatalf("update result %+v", u)
	}
	if _, err := s.UpdateNote(ctx, LocalUserID, n.ID, NoteUpdate{}); err == nil {
		t.Fatal("empty update accepted")
	}

	if err := s.DeleteNote(ctx, LocalUserID, n.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetNote(ctx, LocalUserID, n.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get after delete = %v", err)
	}
	if err := s.DeleteNote(ctx, LocalUserID, n.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete = %v", err)
	}
	// IDs are never reused, even for the highest deleted ID.
	again := mustCreate(t, s, "next")
	if again.ID <= n.ID {
		t.Fatalf("ID %d reused or lower than deleted %d", again.ID, n.ID)
	}
}

func TestOtherUsersCannotSeeNotes(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	ctx := context.Background()
	n := mustCreate(t, s, "private")
	if _, err := s.GetNote(ctx, 2, n.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("user 2 read user 1's note: %v", err)
	}
	if err := s.DeleteNote(ctx, 2, n.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("user 2 deleted user 1's note: %v", err)
	}
}

func TestGetNotesKeepsOrder(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	a, b, c := mustCreate(t, s, "a"), mustCreate(t, s, "b"), mustCreate(t, s, "c")
	got, err := s.GetNotes(context.Background(), LocalUserID, []int64{c.ID, 99999, a.ID, c.ID, b.ID}, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].ID != c.ID || got[1].ID != a.ID || got[2].ID != b.ID {
		t.Fatalf("order/dupes wrong: %+v", got)
	}
}

func TestSearch(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	ctx := context.Background()
	add := func(project, typ, title, body string, files ...string) Note {
		n, err := s.CreateNote(ctx, LocalUserID, NewNote{Project: project, Tool: "t", Type: typ, Title: title, Body: body, Files: files, Source: SourceExplicit})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	login := add("/a", "bugfix", "Fix login redirect loop", "token checked too late", "auth/login.go")
	add("/a", "decision", "Use SQLite for storage", "single file, no server")
	add("/b", "change", "Rename helper", "nothing about logins here")

	hits, err := s.Search(ctx, LocalUserID, SearchQuery{Text: "login"})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 || hits[0].ID != login.ID {
		t.Fatalf("title match should rank first: %+v", hits)
	}
	// Stemming: "logins" in the /b note matches "login" too.
	if len(hits) != 2 {
		t.Fatalf("want 2 hits for login, got %d", len(hits))
	}

	// Search as you type: prefix of the last word.
	if hits, _ := s.Search(ctx, LocalUserID, SearchQuery{Text: "redir"}); len(hits) != 1 {
		t.Fatalf("prefix search got %d hits", len(hits))
	}
	// File names are searchable.
	if hits, _ := s.Search(ctx, LocalUserID, SearchQuery{Text: "login.go"}); len(hits) != 1 {
		t.Fatalf("file search got %d hits", len(hits))
	}
	// Filters.
	if hits, _ := s.Search(ctx, LocalUserID, SearchQuery{Text: "login", Project: "/b"}); len(hits) != 1 {
		t.Fatalf("project filter got %d hits", len(hits))
	}
	if hits, _ := s.Search(ctx, LocalUserID, SearchQuery{Type: "decision"}); len(hits) != 1 {
		t.Fatalf("type filter got %d hits", len(hits))
	}
	// Characters that are FTS5 syntax must not break the search.
	for _, q := range []string{`"`, `login"`, `-login`, `AND OR NOT`, `(`, `*`, `login:`, `NEAR(`} {
		if _, err := s.Search(ctx, LocalUserID, SearchQuery{Text: q}); err != nil {
			t.Errorf("query %q failed: %v", q, err)
		}
	}
	// Empty text lists newest first.
	hits, _ = s.Search(ctx, LocalUserID, SearchQuery{})
	if len(hits) != 3 || hits[0].Title != "Rename helper" {
		t.Fatalf("recent list wrong: %+v", hits)
	}
	// Edits and deletes are reflected in the index.
	newTitle := "Fix sign-in redirect loop"
	if _, err := s.UpdateNote(ctx, LocalUserID, login.ID, NoteUpdate{Title: &newTitle}); err != nil {
		t.Fatal(err)
	}
	if hits, _ := s.Search(ctx, LocalUserID, SearchQuery{Text: "sign"}); len(hits) != 1 {
		t.Fatalf("updated title not indexed: %d hits", len(hits))
	}
	s.DeleteNote(ctx, LocalUserID, login.ID)
	if hits, _ := s.Search(ctx, LocalUserID, SearchQuery{Text: "redirect"}); len(hits) != 0 {
		t.Fatalf("deleted note still found")
	}
}
