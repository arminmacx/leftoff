package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/arminmacx/leftoff-mem/internal/event"
)

func TestErrorSignature(t *testing.T) {
	a := ErrorSignature("Exit code 1\n/home/u/app/db.go:42: undefined: Open")
	b := ErrorSignature("Exit code 2\n/other/path/db.go:7: undefined: Open")
	c := ErrorSignature("Exit code 1\npermission denied")
	if a == "" || a != b {
		t.Fatalf("same error shape should match: %q vs %q", a, b)
	}
	if a == c {
		t.Fatal("different errors matched")
	}
	if ErrorSignature("Exit code 1\n") != "" {
		t.Fatal("empty error got a signature")
	}
}

func TestRepeatedErrorBecomesGotcha(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	ctx := context.Background()
	fail := func(b *evb, path string) event.Event {
		return b.e(event.ToolCall, func(e *event.Event) {
			e.Command = "go build ./..."
			e.OK = ptr(false)
			e.Text = "Exit code 1\n" + path + ":12: cannot use x (type int) as string"
		})
	}
	b1 := newEvb("s1")
	r1 := ingest(t, s, "b1", fail(b1, "/home/u/app/a.go"), fail(b1, "/home/u/app/a.go"))
	if len(r1.Notes) != 0 {
		t.Fatalf("one session is not a pattern yet: %v", r1.Notes)
	}
	b2 := newEvb("s2")
	b2.t = b1.t.Add(time.Hour)
	r2 := ingest(t, s, "b2", fail(b2, "/home/u/app/b.go"))
	if len(r2.Notes) != 1 {
		t.Fatalf("want a gotcha in the second session, got %v", r2.Notes)
	}
	n, _ := s.GetNote(ctx, LocalUserID, r2.Notes[0])
	if n.Type != "gotcha" || !strings.HasPrefix(n.Title, "Recurring error: ") || !strings.Contains(n.Body, "Seen in 2 sessions") {
		t.Fatalf("gotcha %+v", n)
	}
	b3 := newEvb("s3")
	b3.t = b2.t.Add(time.Hour)
	if r3 := ingest(t, s, "b3", fail(b3, "/home/u/app/c.go")); len(r3.Notes) != 0 {
		t.Fatalf("the same gotcha was written twice: %v", r3.Notes)
	}
}

func TestNewDependencyDecision(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	ctx := context.Background()
	b := newEvb("s1")
	prompt := b.e(event.UserPrompt, func(e *event.Event) {
		e.Text = "Add retries. Use github.com/cenkalti/backoff so uploads survive flaky networks."
		e.Turn = "t1"
	})
	manifest := "/home/u/app/go.mod"
	msg := b.e(event.AssistantMessage, func(e *event.Event) {
		e.Turn = "t1"
		e.Text = "Added retries to the uploader. I used github.com/cenkalti/backoff because it handles jitter."
		e.Changed = []event.ChangedFile{{Path: manifest, ModTime: prompt.At.Add(time.Second)}}
		e.Deps = []event.Dependency{{Manifest: manifest, Name: "github.com/cenkalti/backoff"}}
	})
	r := ingest(t, s, "b1", prompt, msg)
	var dep *Note
	for _, id := range r.Notes {
		n, _ := s.GetNote(ctx, LocalUserID, id)
		if n.Type == "decision" {
			dep = &n
		}
	}
	if dep == nil || dep.Title != "Added dependency github.com/cenkalti/backoff (go.mod)" ||
		!strings.Contains(dep.Body, "because it handles jitter") || !strings.Contains(dep.Body, "so uploads survive flaky networks") || dep.Files[0] != "go.mod" {
		t.Fatalf("dependency note %+v", dep)
	}

	// Reported again later (still uncommitted): no second note.
	p2 := b.e(event.UserPrompt, func(e *event.Event) { e.Text = "more"; e.Turn = "t2" })
	m2 := b.e(event.AssistantMessage, func(e *event.Event) {
		e.Turn = "t2"
		e.Text = "Tidied the uploader code a bit more."
		e.Changed = []event.ChangedFile{{Path: manifest, ModTime: p2.At.Add(time.Second)}}
		e.Deps = []event.Dependency{{Manifest: manifest, Name: "github.com/cenkalti/backoff"}}
	})
	r2 := ingest(t, s, "b2", p2, m2)
	for _, id := range r2.Notes {
		if n, _ := s.GetNote(ctx, LocalUserID, id); n.Type == "decision" {
			t.Fatal("dependency noted twice")
		}
	}

	// A manifest not touched during this turn adds nothing (old uncommitted change).
	p3 := b.e(event.UserPrompt, func(e *event.Event) { e.Text = "x"; e.Turn = "t3" })
	m3 := b.e(event.AssistantMessage, func(e *event.Event) {
		e.Turn = "t3"
		e.Text = "Renamed a variable in the parser module."
		e.Changed = []event.ChangedFile{{Path: "/home/u/app/package.json", ModTime: p3.At.Add(-time.Hour)}}
		e.Deps = []event.Dependency{{Manifest: "/home/u/app/package.json", Name: "left-pad"}}
	})
	if r3 := ingest(t, s, "b3", p3, m3); len(r3.Notes) != 1 { // just the turn note
		t.Fatalf("old manifest change produced notes: %v", r3.Notes)
	}
}

func TestProjectMap(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	ctx := context.Background()
	b := newEvb("s1")
	var evs []event.Event
	edit := func(p string, n int) {
		for i := 0; i < n; i++ {
			evs = append(evs, b.e(event.FileEdit, func(e *event.Event) { e.Path = "/home/u/app/" + p }))
		}
	}
	read := func(p string) {
		evs = append(evs, b.e(event.FileRead, func(e *event.Event) { e.Path = "/home/u/app/" + p }))
	}
	evs = append(evs, b.e(event.UserPrompt, func(e *event.Event) { e.Text = "work" }))
	edit("internal/store/notes.go", 5)
	edit("cmd/main.go", 1)
	read("README.md")
	edit("go.sum", 3)                                                                       // noise
	edit("deleted.go", 4)                                                                   // no longer exists
	evs = append(evs, b.e(event.FileRead, func(e *event.Event) { e.Path = "/etc/passwd" })) // outside the project
	evs = append(evs, b.e(event.AssistantMessage, func(e *event.Event) { e.Text = "Refactored the notes store into smaller parts." }))
	ingest(t, s, "b1", evs...)

	describe := func(abs string) (string, bool) {
		switch {
		case strings.HasSuffix(abs, "deleted.go"):
			return "", false
		case strings.HasSuffix(abs, "notes.go"):
			return "Notes CRUD and search.", true
		}
		return "", true
	}
	card, err := s.Resume(ctx, LocalUserID, ResumeOptions{Project: "/home/u/app", Tool: "claude-code", CurrentSession: "s2", Describe: describe})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(card, "Key files in this project:\n") {
		t.Fatalf("map not first:\n%s", card)
	}
	for _, want := range []string{"- internal/store/notes.go — Notes CRUD and search.", "- cmd/main.go (edited 1×, read 0×)", "- README.md"} {
		if !strings.Contains(card, want) {
			t.Errorf("map missing %q:\n%s", want, card)
		}
	}
	mapBlock := card[:strings.Index(card, "\n\n")]
	for _, bad := range []string{"go.sum", "deleted.go", "/etc/passwd"} {
		if strings.Contains(mapBlock, bad) {
			t.Errorf("map lists %q:\n%s", bad, card)
		}
	}
	if strings.Contains(card, "go.sum") {
		t.Errorf("lock file shown in the card:\n%s", card)
	}
	// Sorted by path, so it reads the same next time.
	if strings.Index(card, "README.md") > strings.Index(card, "cmd/main.go") {
		t.Errorf("map not sorted by path:\n%s", card)
	}
	if len(mapBlock) > MaxMapChars {
		t.Errorf("map over budget: %d", len(mapBlock))
	}
}
