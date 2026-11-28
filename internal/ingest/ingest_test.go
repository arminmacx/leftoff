package ingest

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/arminmacx/leftoff/internal/adapter/codex"
	"github.com/arminmacx/leftoff/internal/adapter/copilot"
	"github.com/arminmacx/leftoff/internal/event"
	"github.com/arminmacx/leftoff/internal/settings"
	"github.com/arminmacx/leftoff/internal/spool"
	"github.com/arminmacx/leftoff/internal/store"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func turn(session, msg string) []event.Event {
	now := time.Now().UTC()
	return []event.Event{
		{Tool: "claude-code", Session: session, Project: "/p", Kind: event.UserPrompt, At: now, Text: "do the next step from the plan, please"},
		{Tool: "claude-code", Session: session, Project: "/p", Kind: event.AssistantMessage, At: now.Add(time.Second), Text: msg},
	}
}

func count(t *testing.T, s *store.Store) int {
	hits, err := s.Search(context.Background(), store.LocalUserID, store.SearchQuery{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return len(hits)
}

// TestReplayAfterRestore is SPEC.md §8.1 layer 6: notes captured after the
// snapshot come back when that snapshot is restored.
func TestReplayAfterRestore(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	sp, _ := spool.Open(dir)
	s, err := store.Open(ctx, store.Options{Dir: dir, Logger: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	in := New(s, sp, quiet(), 24*time.Hour)

	sp.Append(ctx, turn("s1", "Refactored the parser into two smaller files")...)
	if err := in.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	snap, err := s.Backup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Millisecond)
	sp.Append(ctx, turn("s2", "Added retries to the uploader with backoff")...)
	in.Drain(ctx)
	if got := count(t, s); got != 2 {
		t.Fatalf("before restore: %d notes", got)
	}
	s.Close()

	if _, err := store.RestoreSnapshot(ctx, dir, snap.Path); err != nil {
		t.Fatal(err)
	}
	s, err = store.Open(ctx, store.Options{Dir: dir, Logger: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got := count(t, s); got != 1 {
		t.Fatalf("restored snapshot should hold 1 note, has %d", got)
	}
	in = New(s, sp, quiet(), 24*time.Hour)
	if err := in.Startup(ctx); err != nil {
		t.Fatal(err)
	}
	if err := in.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if got := count(t, s); got != 2 {
		t.Fatalf("after replay: %d notes, want 2 (nothing lost, nothing doubled)", got)
	}
}

func TestEnrichOnlyFreshEndOfTurnEvents(t *testing.T) {
	now := time.Now()
	old := event.Event{Kind: event.AssistantMessage, At: now.Add(-time.Hour), Project: t.TempDir()}
	enrich(&old, now)
	if old.Changed != nil {
		t.Fatal("an old event was given today's git state")
	}
	prompt := event.Event{Kind: event.UserPrompt, At: now, Project: t.TempDir()}
	enrich(&prompt, now)
	if prompt.Changed != nil {
		t.Fatal("a prompt was enriched")
	}
}

func TestIngestDropsPrivateFolders(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	sp, _ := spool.Open(dir)
	s, err := store.Open(ctx, store.Options{Dir: dir, Logger: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sp.Append(ctx, turn("s1", "Captured before the folder became private")...)
	settings.Save(dir, settings.Settings{Ignored: []string{"/p"}})
	in := New(s, sp, quiet(), time.Hour)
	if err := in.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if got := count(t, s); got != 0 {
		t.Fatalf("%d notes from a private folder", got)
	}
}

func TestEnrichWaitsForTheReply(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	before := `{"type":"user.message","data":{"content":"go"}}` + "\n"
	if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	// The tool writes the reply a moment after its hook ran.
	go func() {
		time.Sleep(100 * time.Millisecond)
		f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		f.WriteString(`{"type":"assistant.message","data":{"content":"Moved the cache into its own package."}}` + "\n")
		f.Close()
	}()
	e := event.Event{Tool: copilot.Tool, Kind: event.AssistantMessage, At: time.Now(), Transcript: path, TranscriptSize: int64(len(before))}
	enrich(&e, time.Now())
	if e.Text != "Moved the cache into its own package." {
		t.Fatalf("reply: %q", e.Text)
	}

	// A replayed old event reads what is there and never waits.
	old := event.Event{Tool: copilot.Tool, Kind: event.AssistantMessage, At: time.Now().Add(-time.Hour), Transcript: path, TranscriptSize: 1 << 30}
	start := time.Now()
	enrich(&old, time.Now())
	if time.Since(start) > ReplyWait/2 {
		t.Fatalf("old event waited %v", time.Since(start))
	}
}

func TestEnrichDoesNotSpinWithoutTheLog(t *testing.T) {
	e := event.Event{Tool: codex.Tool, Kind: event.ToolCall, Command: "make", At: time.Now(),
		Transcript: filepath.Join(t.TempDir(), "missing.jsonl"), TranscriptRef: "c1"}
	start := time.Now()
	enrich(&e, time.Now())
	if time.Since(start) > ReplyWait/4 || e.OK != nil {
		t.Fatalf("took %v, ok=%v", time.Since(start), e.OK)
	}
}

func TestEnrichAddsCommitsToFreshEnds(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.email", "t@t"}, {"config", "user.name", "t"}, {"commit", "-q", "--allow-empty", "-m", "Wire the limiter"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	end := event.Event{Tool: "codex", Kind: event.SessionEnd, Project: dir, At: time.Now()}
	enrich(&end, time.Now())
	if len(end.Commits) != 1 || end.Commits[0].Message != "Wire the limiter" {
		t.Fatalf("fresh session end: %+v", end.Commits)
	}
	old := event.Event{Tool: "codex", Kind: event.SessionEnd, Project: dir, At: time.Now().Add(-time.Hour)}
	enrich(&old, time.Now())
	if old.Commits != nil {
		t.Fatalf("a replayed old event read git: %+v", old.Commits)
	}
}
