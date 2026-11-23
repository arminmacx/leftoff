// Package ingest moves captured events from the spool into the store
// (SPEC.md §5.3a).
package ingest

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/arminmacx/leftoff-mem/internal/spool"
	"github.com/arminmacx/leftoff-mem/internal/store"
)

// Every is how often the spool is checked for new events.
const Every = time.Second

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
