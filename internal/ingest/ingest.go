// Package ingest moves captured events from the spool into the store
// (SPEC.md §5.3a).
package ingest

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/arminmacx/leftoff-mem/internal/adapter/antigravity"
	"github.com/arminmacx/leftoff-mem/internal/adapter/codex"
	"github.com/arminmacx/leftoff-mem/internal/adapter/copilot"
	"github.com/arminmacx/leftoff-mem/internal/deps"
	"github.com/arminmacx/leftoff-mem/internal/event"
	"github.com/arminmacx/leftoff-mem/internal/gitinfo"
	"github.com/arminmacx/leftoff-mem/internal/settings"
	"github.com/arminmacx/leftoff-mem/internal/spool"
	"github.com/arminmacx/leftoff-mem/internal/store"
)

// Every is how often the spool is checked for new events.
const Every = time.Second

// EnrichMaxAge: end-of-turn events younger than this get the project's git
// state (changed files, added dependencies) when ingested. Older ones (a
// replay after a restore, a helper that was down) don't, because today's
// git state says nothing about that old turn.
const EnrichMaxAge = 2 * time.Minute

// Ingester drains one spool into one store.
type Ingester struct {
	store    *store.Store
	spool    *spool.Spool
	log      *slog.Logger
	maxBytes int64
	keepDone time.Duration
	mu       sync.Mutex
}

// New returns an ingester. keepDone is how long ingested batches are kept
// for replay; it must cover the oldest snapshot kept.
func New(s *store.Store, sp *spool.Spool, logger *slog.Logger, keepDone time.Duration) *Ingester {
	return &Ingester{store: s, spool: sp, log: logger, maxBytes: spool.DefaultMaxBytes, keepDone: keepDone}
}

// Startup re-queues batches the database doesn't know (after a restore
// from an older snapshot) and removes batches too old to matter.
func (in *Ingester) Startup(ctx context.Context) error {
	n, err := in.spool.Requeue(func(name string) (bool, error) { return in.store.IsBatchIngested(ctx, name) })
	if err != nil {
		return err
	}
	if n > 0 {
		in.log.Warn("replaying captured events missing from the database", "batches", n)
	}
	return in.spool.PruneDone(in.keepDone)
}

// Drain ingests everything waiting in the spool now.
func (in *Ingester) Drain(ctx context.Context) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	if dropped, err := in.spool.EnforceCap(in.maxBytes); err != nil {
		in.log.Error("spool cap", "err", err)
	} else if len(dropped) > 0 {
		in.log.Error("spool over its size cap; oldest captured events dropped", "batches", dropped)
	}
	prefs, err := settings.Load(in.store.Dir())
	if err != nil {
		// Can't tell which folders are private: keep everything waiting.
		return fmt.Errorf("settings unreadable, ingestion paused: %w", err)
	}
	batches, err := in.spool.Claim(ctx)
	if err != nil {
		return err
	}
	for _, b := range batches {
		evs, skipped, err := b.Read()
		if err != nil {
			in.log.Error("reading spool batch; will retry", "batch", b.Name, "err", err)
			continue
		}
		kept := evs[:0]
		for _, e := range evs {
			if prefs.IsIgnored(e.Project) {
				continue // the folder became private after this was captured
			}
			enrich(&e, time.Now())
			kept = append(kept, e)
		}
		evs = kept
		res, err := in.store.IngestBatch(ctx, store.LocalUserID, b.Name, evs, skipped)
		if err != nil {
			in.log.Error("ingesting spool batch; will retry", "batch", b.Name, "err", err)
			return err
		}
		if res.Skipped > 0 {
			in.log.Warn("unusable events skipped", "batch", b.Name, "skipped", res.Skipped)
		}
		if err := in.spool.Done(b); err != nil {
			return err
		}
	}
	return nil
}

// Run drains on startup and then every Every until ctx ends.
func (in *Ingester) Run(ctx context.Context) {
	t := time.NewTicker(Every)
	defer t.Stop()
	for {
		if err := in.Drain(ctx); err != nil && ctx.Err() == nil {
			in.log.Error("ingest", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// replyReaders read an agent's reply from a tool's session log, for tools
// whose end-of-turn hook carries no reply text.
var replyReaders = map[string]func(path string, size int64) string{
	copilot.Tool:     copilot.ReplyText,
	antigravity.Tool: antigravity.ReplyText,
}

// outcomeReaders read whether a shell command succeeded from a tool's
// session log, for tools whose hook doesn't say, starting near size (the
// log's size when the hook ran). found is false while the command's entry
// isn't in the log yet; ok is nil when the entry says the outcome can't be
// known (e.g. the command still runs in the background).
var outcomeReaders = map[string]func(path, ref string, size int64) (ok *bool, output string, found bool){
	antigravity.Tool: antigravity.CommandOutcome,
	codex.Tool:       codex.CommandOutcome,
}

// ReplyWait: when a turn ended moments ago, the helper waits up to this long
// after the hook for the tool to write the reply to its session log (the
// log grows past the size the hook saw) before reading it.
const ReplyWait = 2 * time.Second

// replyPoll is how often the session log's size is checked while waiting.
const replyPoll = 25 * time.Millisecond

// waitForGrowth returns once the file at path is larger than size, can't be
// read, or until has passed. Old events (a replay) never wait.
func waitForGrowth(path string, size int64, until time.Time) {
	for time.Now().Before(until) {
		if info, err := os.Stat(path); err != nil || info.Size() > size {
			return
		}
		time.Sleep(replyPoll)
	}
}

// enrich adds git facts to a fresh end-of-turn event, and the reply text
// when the hook could only point at the tool's session log. This runs in
// the helper, never in the hook, so the AI tool doesn't wait.
func enrich(e *event.Event, now time.Time) {
	if e.Kind == event.ToolCall && e.OK == nil && e.Transcript != "" {
		if read := outcomeReaders[e.Tool]; read != nil {
			until := e.At.Add(ReplyWait)
			for {
				info, err := os.Stat(e.Transcript)
				if err != nil {
					break // no log: recorded without an outcome
				}
				ok, out, found := read(e.Transcript, e.TranscriptRef, e.TranscriptSize)
				if found {
					e.OK, e.Text = ok, out
					break
				}
				if !time.Now().Before(until) {
					break // unknown outcome: recorded without one
				}
				// Read again only once the log has grown.
				waitForGrowth(e.Transcript, info.Size(), until)
			}
		}
	}
	if e.Kind == event.AssistantMessage && e.Text == "" && e.Transcript != "" {
		if read := replyReaders[e.Tool]; read != nil {
			waitForGrowth(e.Transcript, e.TranscriptSize, e.At.Add(ReplyWait))
			e.Text = read(e.Transcript, e.TranscriptSize)
		}
	}
	fresh := now.Sub(e.At) <= EnrichMaxAge
	if fresh && e.Commits == nil && (e.Kind == event.AssistantMessage || e.Kind == event.SessionEnd) {
		e.Commits = gitinfo.Commits(e.Project, e.At.Add(-CommitLookback), MaxCommitsPerCheck)
	}
	if e.Kind != event.AssistantMessage || e.Changed != nil || !fresh {
		return
	}
	e.Changed = gitinfo.Changed(e.Project)
	e.Deps = deps.Added(e.Changed)
}

// Commit capture (SPEC.md §5.3h): at the end of a turn or session the
// helper reads commits made since CommitLookback before it, at most
// MaxCommitsPerCheck; ingestion keeps those from the session itself.
const (
	CommitLookback     = 24 * time.Hour
	MaxCommitsPerCheck = 20
)
