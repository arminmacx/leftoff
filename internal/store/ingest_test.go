package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/arminmacx/leftoff/internal/event"
)

type evb struct {
	tool, session, project string
	t                      time.Time
}

func newEvb(session string) *evb {
	return &evb{tool: "claude-code", session: session, project: "/home/u/app", t: time.Now().UTC().Add(-time.Hour)}
}

func (b *evb) e(kind string, mod func(*event.Event)) event.Event {
	b.t = b.t.Add(time.Second)
	e := event.Event{V: 1, Tool: b.tool, Session: b.session, Project: b.project, Kind: kind, At: b.t}
	if mod != nil {
		mod(&e)
	}
	return e
}

func ptr(v bool) *bool { return &v }

func ingest(t *testing.T, s *Store, name string, evs ...event.Event) IngestResult {
	t.Helper()
	res, err := s.IngestBatch(context.Background(), LocalUserID, name, evs, 0)
	if err != nil {
		t.Fatalf("IngestBatch: %v", err)
	}
	return res
}

func TestIngestIsIdempotent(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	b := newEvb("s1")
	evs := []event.Event{b.e(event.UserPrompt, func(e *event.Event) { e.Text = "hi" })}
	if r := ingest(t, s, "batch-1", evs...); r.Events != 1 || r.AlreadyDone {
		t.Fatalf("first ingest %+v", r)
	}
	if r := ingest(t, s, "batch-1", evs...); !r.AlreadyDone {
		t.Fatalf("second ingest of same batch not skipped: %+v", r)
	}
	var n int
	s.db.QueryRow("SELECT count(*) FROM events").Scan(&n)
	if n != 1 {
		t.Fatalf("%d events stored, want 1", n)
	}
	if ok, _ := s.IsBatchIngested(context.Background(), "batch-1"); !ok {
		t.Fatal("batch not recorded")
	}
}

func TestBadEventsSkipped(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	b := newEvb("s1")
	good := b.e(event.UserPrompt, func(e *event.Event) { e.Text = "x" })
	noSession := b.e(event.UserPrompt, func(e *event.Event) { e.Session = "" })
	r := ingest(t, s, "b", good, noSession)
	if r.Events != 1 || r.Skipped != 1 {
		t.Fatalf("%+v", r)
	}
}

func TestTurnNote(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	ctx := context.Background()
	b := newEvb("s1")
	r := ingest(t, s, "b1",
		b.e(event.UserPrompt, func(e *event.Event) { e.Text = "fix the login loop"; e.Turn = "t1" }),
		b.e(event.FileEdit, func(e *event.Event) { e.Path = "/home/u/app/auth/login.go"; e.Turn = "t1" }),
		b.e(event.FileEdit, func(e *event.Event) { e.Path = "/home/u/app/auth/login.go"; e.Turn = "t1" }),
		b.e(event.AssistantMessage, func(e *event.Event) {
			e.Text = "Fixed the login redirect loop by checking the token first. Tests pass."
			e.Turn = "t1"
		}),
		// A short reply with no edits makes no note.
		b.e(event.UserPrompt, func(e *event.Event) { e.Text = "thanks"; e.Turn = "t2" }),
		b.e(event.AssistantMessage, func(e *event.Event) { e.Text = "You're welcome."; e.Turn = "t2" }),
	)
	if len(r.Notes) != 1 {
		t.Fatalf("want 1 note, got %v", r.Notes)
	}
	n, _ := s.GetNote(ctx, LocalUserID, r.Notes[0])
	if n.Type != "change" || n.Title != "Fixed the login redirect loop by checking the token first." ||
		len(n.Files) != 1 || n.Files[0] != "auth/login.go" || n.Source != "rule:turn" || n.Session != "s1" {
		t.Fatalf("note %+v", n)
	}
}

func TestFailThenPass(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	ctx := context.Background()
	b := newEvb("s1")
	r := ingest(t, s, "b1",
		b.e(event.ToolCall, func(e *event.Event) {
			e.Command = "go test ./..."
			e.OK = ptr(false)
			e.Text = "Exit code 1\n--- FAIL: TestLogin\nexpected 200 got 302"
		}),
		b.e(event.FileEdit, func(e *event.Event) { e.Path = "/home/u/app/auth/login.go" }),
		b.e(event.ToolCall, func(e *event.Event) { e.Command = "go test ./..."; e.OK = ptr(true) }),
		// Passing again without a new failure makes no second note.
		b.e(event.ToolCall, func(e *event.Event) { e.Command = "go test ./..."; e.OK = ptr(true) }),
		// Flaky: fail then pass with no edit in between is not a fix.
		b.e(event.ToolCall, func(e *event.Event) { e.Command = "make lint"; e.OK = ptr(false); e.Text = "timeout" }),
		b.e(event.ToolCall, func(e *event.Event) { e.Command = "make lint"; e.OK = ptr(true) }),
	)
	if len(r.Notes) != 1 {
		t.Fatalf("want 1 bugfix note, got %v", r.Notes)
	}
	n, _ := s.GetNote(ctx, LocalUserID, r.Notes[0])
	if n.Type != "bugfix" || !strings.Contains(n.Title, "go test") || !strings.Contains(n.Body, "--- FAIL: TestLogin") ||
		strings.Contains(n.Body, "Exit code") || n.Files[0] != "auth/login.go" {
		t.Fatalf("note %+v", n)
	}
}

func TestResumeCard(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	ctx := context.Background()

	// A new project costs nothing.
	card, err := s.Resume(ctx, LocalUserID, ResumeOptions{Project: "/home/u/app", Tool: "claude-code"})
	if err != nil || card != "" {
		t.Fatalf("empty project card = %q, %v", card, err)
	}

	b := newEvb("s1")
	ingest(t, s, "b1",
		b.e(event.SessionStart, nil),
		b.e(event.UserPrompt, func(e *event.Event) { e.Text = "add rate limiting to the API" }),
		b.e(event.TaskUpdate, func(e *event.Event) { e.TaskID = "1"; e.TaskSubject = "Write limiter"; e.TaskStatus = "pending" }),
		b.e(event.TaskUpdate, func(e *event.Event) { e.TaskID = "2"; e.TaskSubject = "Add tests"; e.TaskStatus = "pending" }),
		b.e(event.TaskUpdate, func(e *event.Event) { e.TaskID = "1"; e.TaskStatus = "completed" }),
		b.e(event.FileEdit, func(e *event.Event) { e.Path = "/home/u/app/api/limit.go" }),
		b.e(event.ToolCall, func(e *event.Event) {
			e.Command = "go test ./api"
			e.OK = ptr(false)
			e.Text = "Exit code 1\nlimit_test.go:12: want 429"
		}),
		b.e(event.AssistantMessage, func(e *event.Event) {
			e.Text = "Added a token-bucket limiter in api/limit.go. One test still fails on the 429 status."
		}),
		b.e(event.SessionEnd, func(e *event.Event) { e.Reason = "prompt_input_exit" }),
	)
	// Another tool worked here later.
	o := newEvb("c1")
	o.tool = "codex-cli"
	o.t = b.t.Add(time.Minute)
	ingest(t, s, "b2", o.e(event.UserPrompt, func(e *event.Event) { e.Text = "something else" }))

	card, err = s.Resume(ctx, LocalUserID, ResumeOptions{
		Project: "/home/u/app", Tool: "claude-code", CurrentSession: "s2",
		Uncommitted: func(string) []string { return []string{"api/limit.go"} },
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"leftoff memory · app · last session",
		"Asked: add rate limiting to the API",
		"Stopped at: Added a token-bucket limiter",
		"Open tasks: Add tests",
		"Still failing: `go test ./api` — limit_test.go:12: want 429",
		"Edited: api/limit.go",
		"Uncommitted: api/limit.go",
		"Also here: codex-cli",
		"Details: leftoff MCP tools",
	} {
		if !strings.Contains(card, want) {
			t.Errorf("card missing %q:\n%s", want, card)
		}
	}
	if strings.Contains(card, "change: Added a token-bucket limiter") {
		t.Error("the note made from the last message repeats the Stopped at line")
	}
	if strings.Contains(card, "Write limiter") {
		t.Error("completed task shown as open")
	}
	if strings.Contains(card, "something else") {
		t.Error("another tool's content leaked into the card (sharing is off)")
	}
	if len(card) > MaxResumeChars {
		t.Errorf("card is %d chars, budget %d", len(card), MaxResumeChars)
	}
	// A later question-only session must not hide the open task or edits.
	q := newEvb("s3")
	q.t = o.t.Add(time.Minute)
	ingest(t, s, "b3",
		q.e(event.UserPrompt, func(e *event.Event) { e.Text = "what is left?" }),
		q.e(event.AssistantMessage, func(e *event.Event) { e.Text = "The tests task is still open." }))
	card3, _ := s.Resume(ctx, LocalUserID, ResumeOptions{Project: "/home/u/app", Tool: "claude-code", CurrentSession: "s4"})
	if !strings.Contains(card3, "Open tasks: Add tests") || !strings.Contains(card3, "Edited: api/limit.go") || !strings.Contains(card3, "Asked: what is left?") {
		t.Errorf("question-only session hid earlier work:\n%s", card3)
	}

	// The session that is starting is not its own "last session".
	card2, _ := s.Resume(ctx, LocalUserID, ResumeOptions{Project: "/home/u/app", Tool: "claude-code", CurrentSession: "s1"})
	if strings.Contains(card2, "Stopped at: Added a token-bucket") || strings.Contains(card2, "Open tasks: Add tests") {
		t.Errorf("current session used as last session:\n%s", card2)
	}
}

func TestFitBudgetKeepsEssentials(t *testing.T) {
	lines := []resumeLine{
		{100, "header"},
		{10, strings.Repeat("x", 500)},
		{50, strings.Repeat("y", 500)},
		{99, "footer"},
	}
	got := fitBudget(lines, 600)
	if !strings.Contains(got, "header") || !strings.Contains(got, "footer") || strings.Contains(got, "xxx") || !strings.Contains(got, "yyy") {
		t.Fatalf("fitBudget dropped the wrong lines: %q", got)
	}
}

func TestTimeline(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	ctx := context.Background()
	var ids []int64
	for i := 0; i < 5; i++ {
		ids = append(ids, mustCreate(t, s, "n"+string(rune('a'+i))).ID)
	}
	other, _ := s.CreateNote(ctx, LocalUserID, NewNote{Project: "/elsewhere", Tool: "t", Type: "note", Title: "other project", Source: SourceExplicit})
	hits, err := s.Timeline(ctx, LocalUserID, ids[2], 1, 1, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 3 || hits[0].ID != ids[1] || hits[1].ID != ids[2] || hits[2].ID != ids[3] {
		t.Fatalf("timeline %+v", hits)
	}
	for _, h := range hits {
		if h.ID == other.ID {
			t.Fatal("timeline crossed projects")
		}
	}
}

func TestShellEditsFromGitAreCounted(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	ctx := context.Background()
	b := newEvb("s1")
	prompt := b.e(event.UserPrompt, func(e *event.Event) { e.Text = "fix greeting"; e.Turn = "t1" })
	msg := b.e(event.AssistantMessage, func(e *event.Event) {
		e.Turn = "t1"
		e.Text = "Fixed the typo in greeting.txt with a shell command."
		e.Changed = []event.ChangedFile{
			{Path: "/home/u/app/greeting.txt", ModTime: prompt.At.Add(500 * time.Millisecond)},
			{Path: "/home/u/app/old-untracked.log", ModTime: prompt.At.Add(-time.Hour)}, // changed before this turn
		}
	})
	r := ingest(t, s, "b1", prompt, msg)
	if len(r.Notes) != 1 {
		t.Fatalf("notes %v", r.Notes)
	}
	n, _ := s.GetNote(ctx, LocalUserID, r.Notes[0])
	if n.Type != "change" || len(n.Files) != 1 || n.Files[0] != "greeting.txt" {
		t.Fatalf("note %+v", n)
	}
	// The message stays the last event of its turn.
	var lastKind string
	s.db.QueryRow("SELECT kind FROM events ORDER BY id DESC LIMIT 1").Scan(&lastKind)
	if lastKind != event.AssistantMessage {
		t.Fatalf("last event is %s", lastKind)
	}
}

// A turn the tool started itself (a background task reporting back) has
// no prompt, but its shell edits still count.
func TestShellEditsInATurnWithoutPrompt(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	ctx := context.Background()
	b := newEvb("s1")
	start := b.e(event.TurnStart, func(e *event.Event) { e.Turn = "t1" })
	msg := b.e(event.AssistantMessage, func(e *event.Event) {
		e.Turn = "t1"
		e.Text = "The build finished, so I fixed the typo in greeting.txt."
		e.Changed = []event.ChangedFile{{Path: "/home/u/app/greeting.txt", ModTime: start.At.Add(500 * time.Millisecond)}}
	})
	r := ingest(t, s, "b1", start, msg)
	if len(r.Notes) != 1 {
		t.Fatalf("notes %v", r.Notes)
	}
	if n, _ := s.GetNote(ctx, LocalUserID, r.Notes[0]); len(n.Files) != 1 || n.Files[0] != "greeting.txt" {
		t.Fatalf("note %+v", n)
	}
}

// Without turn IDs, a turn the tool started itself still begins at its
// own start, not at the user's earlier prompt.
func TestTurnStartWithoutTurnID(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	ctx := context.Background()
	b := newEvb("s1")
	r := ingest(t, s, "b1",
		b.e(event.UserPrompt, func(e *event.Event) { e.Text = "fix a" }),
		b.e(event.FileEdit, func(e *event.Event) { e.Path = "/home/u/app/a.go" }),
		b.e(event.AssistantMessage, func(e *event.Event) { e.Text = "Fixed the bug in a.go." }),
		b.e(event.TurnStart, nil),
		b.e(event.FileEdit, func(e *event.Event) { e.Path = "/home/u/app/b.go" }),
		b.e(event.AssistantMessage, func(e *event.Event) { e.Text = "The tests finished, so I fixed b.go." }),
	)
	if len(r.Notes) != 2 {
		t.Fatalf("notes %v", r.Notes)
	}
	if n, _ := s.GetNote(ctx, LocalUserID, r.Notes[1]); len(n.Files) != 1 || n.Files[0] != "b.go" {
		t.Fatalf("second turn's note %+v", n)
	}
}

func TestOtherToolsNotesStayHiddenFromTimelineAndGet(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	ctx := context.Background()
	add := func(tool, title string) Note {
		n, err := s.CreateNote(ctx, LocalUserID, NewNote{Project: "/p", Tool: tool, Type: "note", Title: title, Source: SourceExplicit})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	mine1 := add("claude-code", "mine one")
	theirs := add("cursor", "theirs")
	mine2 := add("claude-code", "mine two")
	hits, err := s.Timeline(ctx, LocalUserID, mine1.ID, 5, 5, "claude-code")
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 || hits[1].ID != mine2.ID {
		t.Fatalf("timeline for claude-code: %+v", hits)
	}
	if _, err := s.Timeline(ctx, LocalUserID, theirs.ID, 1, 1, "claude-code"); err == nil {
		t.Fatal("timeline anchored on another tool's note")
	}
	notes, _ := s.GetNotes(ctx, LocalUserID, []int64{mine1.ID, theirs.ID}, "claude-code")
	if len(notes) != 1 || notes[0].ID != mine1.ID {
		t.Fatalf("get returned another tool's note: %+v", notes)
	}
}

func TestOneNotePerTurn(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	ctx := context.Background()
	b := newEvb("s1")
	r := ingest(t, s, "b1",
		b.e(event.UserPrompt, func(e *event.Event) { e.Text = "lint it"; e.Turn = "t1" }),
		b.e(event.FileEdit, func(e *event.Event) { e.Path = "/home/u/app/a.go"; e.Turn = "t1" }),
		b.e(event.AssistantMessage, func(e *event.Event) { e.Text = "Fixed the first lint error in a.go."; e.Turn = "t1" }),
		// Another Stop hook made the agent continue the same turn.
		b.e(event.FileEdit, func(e *event.Event) { e.Path = "/home/u/app/b.go"; e.Turn = "t1" }),
		b.e(event.AssistantMessage, func(e *event.Event) { e.Text = "Fixed all lint errors in a.go and b.go."; e.Turn = "t1" }),
	)
	hits, _ := s.Search(ctx, LocalUserID, SearchQuery{})
	if len(hits) != 1 || len(r.Notes) != 1 {
		t.Fatalf("want one note for the turn, got %d (%v)", len(hits), r.Notes)
	}
	n, _ := s.GetNote(ctx, LocalUserID, hits[0].ID)
	if n.Title != "Fixed all lint errors in a.go and b.go." || len(n.Files) != 2 {
		t.Fatalf("note not updated to the latest summary: %+v", n)
	}
}

func TestShellEditWithoutTurnID(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	ctx := context.Background()
	b := newEvb("s1")
	p1 := b.e(event.UserPrompt, func(e *event.Event) { e.Text = "edit a" })
	ingest(t, s, "b1", p1,
		b.e(event.FileEdit, func(e *event.Event) { e.Path = "/home/u/app/a.go" }),
		b.e(event.AssistantMessage, func(e *event.Event) { e.Text = "Edited a.go with the edit tool." }))
	p2 := b.e(event.UserPrompt, func(e *event.Event) { e.Text = "change a again with sed" })
	r := ingest(t, s, "b2", p2,
		b.e(event.AssistantMessage, func(e *event.Event) {
			e.Text = "Changed a.go again with a sed command."
			e.Changed = []event.ChangedFile{{Path: "/home/u/app/a.go", ModTime: p2.At.Add(100 * time.Millisecond)}}
		}))
	n, _ := s.GetNote(ctx, LocalUserID, r.Notes[0])
	if n.Type != "change" || len(n.Files) != 1 || n.Files[0] != "a.go" {
		t.Fatalf("shell edit in a later turn without turn IDs was lost: %+v", n)
	}
}

func TestNoNoteForUnreadableMessageWithoutEdits(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	b := newEvb("s1")
	r := ingest(t, s, "b1",
		b.e(event.UserPrompt, func(e *event.Event) { e.Text = "show code" }),
		b.e(event.AssistantMessage, func(e *event.Event) { e.Text = "```go\nfunc main() { println(\"hi\") }\n```" }))
	if len(r.Notes) != 0 {
		t.Fatalf("made a note from a code-only message: %v", r.Notes)
	}
}

func TestEmptyReplyKeepsLastStoppedAt(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	b := newEvb("s1")
	ingest(t, s, "b1",
		b.e(event.UserPrompt, func(e *event.Event) { e.Text = "move the cache" }),
		b.e(event.AssistantMessage, func(e *event.Event) { e.Text = "Moved the cache into its own package." }),
		b.e(event.UserPrompt, func(e *event.Event) { e.Text = "and the tests" }),
		// A reply that couldn't be read from the tool's log arrives empty.
		b.e(event.AssistantMessage, nil),
	)
	card, err := s.Resume(context.Background(), LocalUserID, ResumeOptions{Project: b.project, Tool: b.tool, CurrentSession: "s2"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(card, "Stopped at: Moved the cache into its own package.") {
		t.Fatalf("card lost the last reply:\n%s", card)
	}
}

func TestCommitNotes(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	ctx := context.Background()
	b := newEvb("s1")
	start := b.t
	before := event.Commit{Hash: strings.Repeat("a", 40), At: start.Add(-time.Hour), Message: "Old work before the session"}
	// Events come at start+1s (prompt), +2s (turn end), +3s (session end);
	// each commit is made before the event that sees it.
	c1 := event.Commit{Hash: "1111111" + strings.Repeat("0", 33), At: start.Add(1500 * time.Millisecond),
		Message: "Add a rate limiter\n\nToken bucket per client.\n\nReviewed-by: x <x@y>\nSigned-off-by: u <u@y>",
		Files:   []string{"/home/u/app/api/limit.go", "/home/u/app/api/limit_test.go"}}
	c2 := event.Commit{Hash: "2222222" + strings.Repeat("0", 33), At: start.Add(3500 * time.Millisecond), Message: "Fix the 429 status"}
	ingest(t, s, "b1",
		b.e(event.UserPrompt, func(e *event.Event) { e.Text = "add rate limiting" }),
		b.e(event.AssistantMessage, func(e *event.Event) {
			e.Text = "Added the limiter and committed it."
			e.Commits = []event.Commit{c1, before} // git lists newest first
		}),
		b.e(event.SessionEnd, func(e *event.Event) { e.Commits = []event.Commit{c2, c1, before} }), // c1 seen again
	)
	var notes []struct{ title, body, files, source string }
	rows, err := s.db.Query(`SELECT title, body, files, source FROM notes WHERE type = 'commit' ORDER BY created_at`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var n struct{ title, body, files, source string }
		rows.Scan(&n.title, &n.body, &n.files, &n.source)
		notes = append(notes, n)
	}
	rows.Close()
	if len(notes) != 2 {
		t.Fatalf("%d commit notes, want 2 (one per commit, none before the session): %+v", len(notes), notes)
	}
	if n := notes[0]; n.title != "Add a rate limiter" || n.body != "1111111 · Token bucket per client." ||
		n.files != `["api/limit.go","api/limit_test.go"]` || n.source != "rule:commit" {
		t.Fatalf("first commit note: %+v", n)
	}
	if notes[1].title != "Fix the 429 status" || notes[1].body != "2222222" {
		t.Fatalf("second commit note: %+v", notes[1])
	}

	card, err := s.Resume(ctx, LocalUserID, ResumeOptions{Project: b.project, Tool: b.tool, CurrentSession: "s2"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(card, "Committed: Fix the 429 status (2222222); Add a rate limiter (1111111)") {
		t.Fatalf("card has no Committed line:\n%s", card)
	}
	if strings.Contains(card, "commit: ") {
		t.Fatalf("commit notes repeated among the recent notes:\n%s", card)
	}
}

func TestLocalFileLinksKeepTheirName(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	b := newEvb("s1")
	ingest(t, s, "b1",
		b.e(event.UserPrompt, func(e *event.Event) { e.Text = "read notes" }),
		b.e(event.AssistantMessage, func(e *event.Event) {
			e.Text = "The contents of [notes.txt](file:///w/proj/notes.txt#L2) are fine; see [the docs](https://example.com/x)."
		}))
	var text string
	s.db.QueryRow(`SELECT text FROM events WHERE kind = ?`, event.AssistantMessage).Scan(&text)
	if text != "The contents of notes.txt are fine; see [the docs](https://example.com/x)." {
		t.Fatalf("stored text: %q", text)
	}
}

func TestSplitCommitMessage(t *testing.T) {
	for _, c := range []struct{ msg, subject, body string }{
		{"Add limiter\n\nToken bucket.\n\nReviewed-By: Bot <x@y>\nSigned-Off-By: u <u@y>", "Add limiter", "Token bucket."},
		{"Fix cache\n\nBug: the cache never expired entries.\nNow TTL is enforced.", "Fix cache", "Bug: the cache never expired entries. Now TTL is enforced."},
		{"Only a subject", "Only a subject", ""},
		{"Subject\n\nChange-Id: I123", "Subject", ""},
		{"Subject\r\n\r\nBody line one\r\nline two", "Subject", "Body line one line two"},
	} {
		if s, b := splitCommitMessage(c.msg); s != c.subject || b != c.body {
			t.Errorf("%q: got %q / %q", c.msg, s, b)
		}
	}
}

func TestCommitCreditedToTheTurnThatMadeIt(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	claude, codex := newEvb("cc"), newEvb("cx")
	codex.tool = "codex"
	codex.t = claude.t
	// Codex commits during its turn; Claude Code's turn in the same project
	// ends a little later and sees the same commit in git log.
	fix := event.Commit{Hash: "3333333" + strings.Repeat("0", 33), At: claude.t.Add(30 * time.Second), Message: "Fix X"}
	ingest(t, s, "b1",
		claude.e(event.UserPrompt, func(e *event.Event) { e.Text = "look around" }),
		codex.e(event.UserPrompt, func(e *event.Event) { e.Text = "fix X" }),
	)
	codex.t = fix.At.Add(5 * time.Second)
	ingest(t, s, "b2", codex.e(event.AssistantMessage, func(e *event.Event) { e.Text = "Fixed X and committed."; e.Commits = []event.Commit{fix} }))
	var tool string
	s.db.QueryRow(`SELECT tool FROM notes WHERE type = 'commit'`).Scan(&tool)
	if tool != "codex" {
		t.Fatalf("commit credited to %q", tool)
	}

	// The user deletes the note; Codex's next turn sees the commit in git
	// log again but must not bring the note back (outside the new window).
	if _, err := s.db.Exec(`DELETE FROM notes WHERE type = 'commit'`); err != nil {
		t.Fatal(err)
	}
	codex.t = fix.At.Add(10 * time.Minute)
	ingest(t, s, "b3",
		codex.e(event.UserPrompt, func(e *event.Event) { e.Text = "next" }),
		codex.e(event.AssistantMessage, func(e *event.Event) { e.Text = "Done with the next thing."; e.Commits = []event.Commit{fix} }))
	var n int
	s.db.QueryRow(`SELECT count(*) FROM notes WHERE type = 'commit'`).Scan(&n)
	if n != 0 {
		t.Fatal("a deleted commit note came back")
	}
}

func TestLocalFileLinkEdgeCases(t *testing.T) {
	for in, want := range map[string]string{
		"see [foo(1).txt](file:///p/foo(1).txt) now":     "see foo(1).txt now",
		"![shot](file:///p/a.png)":                       "![shot](file:///p/a.png)",
		"[a.go](file:///p/a.go#L3) and [b](file:///p/b)": "a.go and b",
	} {
		if got := localFileLink.ReplaceAllString(in, "$1$2"); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func TestAnswerBecomesDecision(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	ctx := context.Background()
	b := newEvb("s1")
	answer := func(key, header, q, text string) event.Event {
		return b.e(event.UserAnswer, func(e *event.Event) {
			e.Turn, e.AnswerKey, e.Header, e.Question, e.Text = "t1", key, header, q, text
		})
	}
	evs := []event.Event{
		b.e(event.UserPrompt, func(e *event.Event) { e.Text = "set up the server"; e.Turn = "t1" }),
		answer("toolu_1:0", "Docker", "Where does Docker run?", "on my other machine in the lan\nNote: I can give you ssh access"),
		answer("toolu_1:1", "", "Commit it?", "Approve"),
		b.e(event.FileEdit, func(e *event.Event) { e.Path = "/home/u/app/compose.yaml"; e.Turn = "t1" }),
		b.e(event.AssistantMessage, func(e *event.Event) { e.Text = "Wrote the compose file for the server."; e.Turn = "t1" }),
	}
	r := ingest(t, s, "b1", evs...)
	if len(r.Notes) != 3 {
		t.Fatalf("want 2 decisions + 1 turn note, got %v", r.Notes)
	}
	n, _ := s.GetNote(ctx, LocalUserID, r.Notes[0])
	if n.Type != "decision" || n.Title != "Docker: on my other machine in the lan" || n.Source != "rule:answer" ||
		n.Body != "Asked: Where does Docker run?\nAnswer: on my other machine in the lan\nNote: I can give you ssh access" {
		t.Fatalf("decision %+v", n)
	}
	if n, _ := s.GetNote(ctx, LocalUserID, r.Notes[1]); n.Title != "Approve" {
		t.Fatalf("no header: %+v", n)
	}
	if n, _ := s.GetNote(ctx, LocalUserID, r.Notes[2]); n.Type != "change" {
		t.Fatalf("turn note suppressed or wrong: %+v", n)
	}
	// The same answer arriving again (another batch) makes no second note.
	if r := ingest(t, s, "b2", answer("toolu_1:0", "Docker", "Where does Docker run?", "on my other machine in the lan")); len(r.Notes) != 0 {
		t.Fatalf("duplicate decision: %v", r.Notes)
	}
	var row string
	s.db.QueryRow(`SELECT text FROM events WHERE kind = ? ORDER BY id LIMIT 1`, event.UserAnswer).Scan(&row)
	if !strings.HasPrefix(row, "Asked: Where does Docker run?\nAnswer: on my other") {
		t.Fatalf("event row lost its question: %q", row)
	}
	if res, _ := s.Search(ctx, LocalUserID, SearchQuery{Text: "docker"}); len(res) != 1 {
		t.Fatalf("search docker: %d results", len(res))
	}
}

// A greeting is small talk; a short prompt whose turn did work or got a
// long answer, a long prompt, and a turn the tool started still count.
func TestSmallTalkTurnsAreNotNotes(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	b := newEvb("s1")
	turn := func(id string, prompt string, work bool, reply string) []event.Event {
		set := func(e *event.Event) { e.Turn = id }
		kind := event.UserPrompt
		if prompt == "" {
			kind = event.TurnStart
		}
		out := []event.Event{b.e(kind, func(e *event.Event) { set(e); e.Text = prompt })}
		if work {
			out = append(out, b.e(event.ToolCall, func(e *event.Event) { set(e); e.Command = "go test ./..."; ok := true; e.OK = &ok }))
		}
		return append(out, b.e(event.AssistantMessage, func(e *event.Event) { set(e); e.Text = reply }))
	}
	var evs []event.Event
	evs = append(evs, turn("t1", "hello", false, "Hi! This repo looks empty so far: no commits, and the working tree is clean. What would you like to work on?")...)
	evs = append(evs, turn("t2", "run the tests", true, "All tests pass on main, including the new ingest tests.")...)
	evs = append(evs, turn("t3", "Explain in two plain sentences what a README file is for.", false, "A README explains what a project is and how to use it.")...)
	evs = append(evs, turn("t4", "", false, "The background build finished and every test passed.")...)
	evs = append(evs, turn("t5", "explain the auth flow", false, "The login page posts to /session, which checks the password hash and sets a signed cookie. "+
		"Every later request passes through the auth middleware, which reads that cookie, checks its signature and expiry, and loads the user before the handler runs.")...)
	r := ingest(t, s, "b1", evs...)
	if len(r.Notes) != 4 {
		t.Fatalf("want 4 notes (not the greeting), got %v", r.Notes)
	}
	for _, id := range r.Notes {
		if n, _ := s.GetNote(context.Background(), LocalUserID, id); strings.HasPrefix(n.Title, "Hi!") {
			t.Fatalf("greeting kept: %+v", n)
		}
	}

	// Without turn IDs the turn starts at the last prompt.
	b2 := newEvb("s2")
	r = ingest(t, s, "b2",
		b2.e(event.UserPrompt, func(e *event.Event) { e.Text = "thanks!" }),
		b2.e(event.AssistantMessage, func(e *event.Event) { e.Text = "You're welcome. Tell me when you want to continue with the release." }),
	)
	if len(r.Notes) != 0 {
		t.Fatalf("thanks kept: %v", r.Notes)
	}
}
