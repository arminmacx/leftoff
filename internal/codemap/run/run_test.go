package run

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/arminmacx/leftoff/internal/event"
)

// The runner reads an edited file credited to its session, then sweeps the
// project once for the session start.
func TestRunnerEditsThenSweep(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in leftoff-index is a shell script")
	}
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	exe := filepath.Join(dir, "leftoff-index")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\necho \"$*\" >> \""+calls+"\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := newRunner("/data", exe, slog.New(slog.NewTextHandler(io.Discard, nil)), true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.Run(ctx)
	r.Note([]event.Event{
		{Kind: event.SessionStart, Project: "/p", Tool: "claude-code", Session: "s1"},
		{Kind: event.FileEdit, Project: "/p", Path: "/p/a.go", Tool: "claude-code", Session: "s1"},
		{Kind: event.FileEdit, Project: "/p", Path: "b.py", Tool: "claude-code", Session: "s1"},
		{Kind: event.FileRead, Project: "/p", Path: "/p/c.go"},
	})
	want := "-data-dir /data -project /p -tool claude-code -session s1 /p/a.go /p/b.py\n-data-dir /data -project /p\n"
	deadline := time.Now().Add(EditSettle + 5*time.Second)
	for {
		got, _ := os.ReadFile(calls)
		if string(got) == want {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("leftoff-index was run with:\n%s\nwant:\n%s", got, want)
		}
		time.Sleep(50 * time.Millisecond)
	}
	// A second session start within SweepEvery doesn't sweep again.
	r.Note([]event.Event{{Kind: event.SessionStart, Project: "/p"}})
	time.Sleep(EditSettle + 500*time.Millisecond)
	if got, _ := os.ReadFile(calls); strings.Count(string(got), "\n") != 2 {
		t.Fatalf("swept again: %s", got)
	}
}

// Without leftoff-index nothing is noted or run.
func TestRunnerWithoutIndexer(t *testing.T) {
	r := newRunner("/data", "", slog.New(slog.NewTextHandler(io.Discard, nil)), false)
	r.Note([]event.Event{{Kind: event.SessionStart, Project: "/p"}})
	if len(r.work) != 0 {
		t.Fatal("noted work without leftoff-index")
	}
}
