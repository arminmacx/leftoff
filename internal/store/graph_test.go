package store

import (
	"context"
	"testing"
	"time"

	"github.com/arminmacx/leftoff-mem/internal/event"
)

func TestMemoryGraph(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	ctx := context.Background()

	// A session with a turn note that edited a file, plus a saved note
	// elsewhere that names the same file in another project.
	b := newEvb("s1")
	ingest(t, s, "b1",
		b.e(event.UserPrompt, func(e *event.Event) { e.Text = "move the cache"; e.Turn = "t1" }),
		b.e(event.FileEdit, func(e *event.Event) { e.Path = "/home/u/app/cache.go"; e.Turn = "t1" }),
		b.e(event.AssistantMessage, func(e *event.Event) { e.Text = "Moved the cache into its own package."; e.Turn = "t1" }))
	if _, err := s.CreateNote(ctx, LocalUserID, NewNote{Project: "/home/u/other", Tool: "codex-cli", Type: "decision", Title: "Keep the cache", Files: []string{"cache.go"}, Source: "explicit"}); err != nil {
		t.Fatal(err)
	}

	g, err := s.MemoryGraph(ctx, LocalUserID, GraphQuery{})
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int{}
	ids := map[string]bool{}
	for _, n := range g.Nodes {
		kinds[n.Kind]++
		ids[n.ID] = true
	}
	if kinds[GraphNote] != 2 || kinds[GraphProject] != 2 || kinds[GraphSession] != 1 || kinds[GraphFile] != 2 {
		t.Fatalf("node kinds = %v", kinds)
	}
	for _, e := range g.Edges {
		if !ids[e.Source] || !ids[e.Target] {
			t.Fatalf("edge %v points at a missing node", e)
		}
	}
	// note -> file, note -> session, session -> project, other note -> file, other note -> project
	if len(g.Edges) != 5 {
		t.Fatalf("%d edges, want 5: %v", len(g.Edges), g.Edges)
	}
	for _, n := range g.Nodes {
		if n.Kind == GraphSession && (n.Started == nil || n.Tool != "claude-code") {
			t.Fatalf("session node %+v", n)
		}
	}

	// One project: the other project's note is left out; the hub stays.
	g, err = s.MemoryGraph(ctx, LocalUserID, GraphQuery{Project: "/home/u/app/"})
	if err != nil {
		t.Fatal(err)
	}
	hubs := 0
	for _, n := range g.Nodes {
		if n.Project != "/home/u/app" {
			t.Fatalf("project filter let in %+v", n)
		}
		if n.Kind == GraphProject {
			hubs++
		}
	}
	if hubs != 1 {
		t.Fatalf("%d project hubs, want 1", hubs)
	}

	// A time window that starts after everything is empty.
	g, err = s.MemoryGraph(ctx, LocalUserID, GraphQuery{Since: time.Now().Add(time.Hour)})
	if err != nil || len(g.Nodes) != 0 || len(g.Edges) != 0 {
		t.Fatalf("future window: %v %+v", err, g)
	}
}
