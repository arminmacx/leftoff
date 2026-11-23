// Package ingest moves captured events from the spool into the store
// (SPEC.md §5.3a).
package ingest

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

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

// enrich adds git facts to a fresh end-of-turn event. This runs in the
// helper, never in the hook, so the AI tool doesn't wait for git.
func enrich(e *event.Event, now time.Time) {
	if e.Kind != event.AssistantMessage || e.Changed != nil || now.Sub(e.At) > EnrichMaxAge {
		return
	}
	e.Changed = gitinfo.Changed(e.Project)
	e.Deps = deps.Added(e.Changed)
}
