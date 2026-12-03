// Package ingest moves captured events from the spool into the store
// (SPEC.md §5.3a).
package ingest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/arminmacx/leftoff/internal/adapter/antigravity"
	"github.com/arminmacx/leftoff/internal/adapter/codex"
	"github.com/arminmacx/leftoff/internal/adapter/copilot"
	"github.com/arminmacx/leftoff/internal/deps"
	"github.com/arminmacx/leftoff/internal/event"
	"github.com/arminmacx/leftoff/internal/gitinfo"
	"github.com/arminmacx/leftoff/internal/remote"
	"github.com/arminmacx/leftoff/internal/settings"
	"github.com/arminmacx/leftoff/internal/spool"
	"github.com/arminmacx/leftoff/internal/store"
)

// Every is how often the spool is checked for new events.
const Every = time.Second

// EnrichMaxAge: end-of-turn events younger than this get the project's git
// state (changed files, added dependencies) when ingested. Older ones (a
// replay after a restore, a helper that was down) don't, because today's
// git state says nothing about that old turn.
const EnrichMaxAge = 2 * time.Minute

// Paired computers (SPEC.md §3b).
const (
	// RemoteRetryEvery: after a batch couldn't reach the server, sending
	// waits this long before trying again.
	RemoteRetryEvery = 10 * time.Second
	// ReadDrainBudget: before a read, waiting batches are sent for at most
	// this long, so a slow server never holds up a hook.
	ReadDrainBudget = time.Second
	// RemoteSettingsEvery: how often the server's private folders are read
	// again; they are applied here, before anything is sent.
	RemoteSettingsEvery = time.Minute
)

// Ingester drains one spool into one store, or into the paired server.
type Ingester struct {
	store    *store.Store   // local mode; nil on a paired computer
	remote   *remote.Client // on a paired computer
	dir      string
	spool    *spool.Spool
	log      *slog.Logger
	maxBytes int64
	keepDone time.Duration
	mu       sync.Mutex
	offline  atomic.Bool  // remote: the server didn't answer (logged once per outage)
	retryAt  atomic.Int64 // remote: no sending before this (Unix ns); read by Offline
	whyMu    sync.Mutex   // guards why
	why      error        // remote: why the server didn't answer last time

	smu        sync.RWMutex // guards the server's private folders below
	serverPriv []string
	settingsAt time.Time
	settingsOK bool // the last read of the server's settings worked (logged once)

	note  func([]event.Event) // told each batch's events (the code map's runner); must not wait
	noted map[string]bool     // batches note was told about (guarded by mu)
}

// Notify has f told about the events of each batch as it is taken in,
// once per batch, also while a paired computer's server can't be reached.
func (in *Ingester) Notify(f func([]event.Event)) { in.note = f }

// tell passes a batch's events to note once. Called with mu held.
func (in *Ingester) tell(batch string, evs []event.Event) {
	if in.note == nil || in.noted[batch] {
		return
	}
	if in.noted == nil {
		in.noted = map[string]bool{}
	}
	in.noted[batch] = true
	in.note(evs)
}

// noteWaiting tells note about the batches waiting for the server. Called
// with mu held.
func (in *Ingester) noteWaiting(ctx context.Context) {
	if in.note == nil {
		return
	}
	prefs, err := settings.Load(in.dir)
	if err != nil {
		return // can't tell which folders are private
	}
	in.withServerPrivate(&prefs)
	batches, err := in.spool.Claim(ctx)
	if err != nil {
		return
	}
	for _, b := range batches {
		if in.noted[b.Name] {
			continue
		}
		evs, _, err := b.Read()
		if err != nil {
			continue
		}
		kept := evs[:0]
		for _, e := range evs {
			if !prefs.IsIgnored(e.Project) {
				kept = append(kept, e)
			}
		}
		in.tell(b.Name, kept)
	}
}

// New returns an ingester. keepDone is how long ingested batches are kept
// for replay; it must cover the oldest snapshot kept.
func New(s *store.Store, sp *spool.Spool, logger *slog.Logger, keepDone time.Duration) *Ingester {
	return &Ingester{store: s, dir: s.Dir(), spool: sp, log: logger, maxBytes: spool.DefaultMaxBytes, keepDone: keepDone}
}

// NewRemote returns an ingester that sends batches to the paired server.
func NewRemote(rc *remote.Client, dataDir string, sp *spool.Spool, logger *slog.Logger, keepDone time.Duration) *Ingester {
	return &Ingester{remote: rc, dir: dataDir, spool: sp, log: logger, maxBytes: spool.DefaultMaxBytes, keepDone: keepDone}
}

// Startup re-queues batches the database doesn't know (after a restore
// from an older snapshot) and removes batches too old to matter.
func (in *Ingester) Startup(ctx context.Context) error {
	if in.store == nil {
		return in.spool.PruneDone(in.keepDone) // the server keeps its own replay
	}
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
	return in.drainLocked(ctx, false)
}

// DrainForRead sends waiting batches before a read on a paired computer,
// for at most ReadDrainBudget, and not at all while another drain runs
// (the read then shows what the server has).
func (in *Ingester) DrainForRead(ctx context.Context) error {
	if !in.mu.TryLock() {
		return nil
	}
	defer in.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, ReadDrainBudget)
	defer cancel()
	return in.drainLocked(ctx, true)
}

// MarkOffline records that the server didn't answer (a forwarded read
// failed), so reads answer at once until RemoteRetryEvery has passed.
// It never waits for a drain in progress.
func (in *Ingester) MarkOffline(err error) { in.wentOffline(err) }

// wentOffline pauses sending for RemoteRetryEvery; the first time, it logs why.
func (in *Ingester) wentOffline(err error) {
	in.whyMu.Lock()
	newKind := remote.Intercepted(err) && !remote.Intercepted(in.why) // worth saying even mid-outage
	in.why = err
	in.whyMu.Unlock()
	in.retryAt.Store(time.Now().Add(RemoteRetryEvery).UnixNano())
	if !in.offline.CompareAndSwap(false, true) && !newKind {
		return
	}
	switch {
	case remote.Unauthorized(err):
		in.log.Error("the leftoff server no longer accepts this computer; run leftoff pair with a new code (captured events wait here)", "err", err)
	case remote.Intercepted(err):
		in.log.Error(remote.Problem(err, in.remote.Config().URL)+" (captured events wait here)", "err", err)
	default:
		in.log.Warn("the leftoff server can't be reached; captured events wait here and are sent when it's back", "err", err)
	}
}

// Offline reports whether the server didn't answer a moment ago.
func (in *Ingester) Offline() bool { return time.Now().UnixNano() < in.retryAt.Load() }

// OfflineErr is why the server didn't answer the last time it didn't.
func (in *Ingester) OfflineErr() error {
	in.whyMu.Lock()
	defer in.whyMu.Unlock()
	return in.why
}

// Private reports whether project is in this computer's private folders or
// the server's (as last read).
func (in *Ingester) Private(project string) (bool, error) {
	prefs, err := settings.Load(in.dir)
	if err != nil {
		return true, err // can't tell: treat as private
	}
	in.withServerPrivate(&prefs)
	return prefs.IsIgnored(project), nil
}

func (in *Ingester) withServerPrivate(prefs *settings.Settings) {
	in.smu.RLock()
	defer in.smu.RUnlock()
	prefs.Ignored = append(append([]string{}, prefs.Ignored...), in.serverPriv...)
}

// refreshServerPrivate reads the server's private folders when due.
func (in *Ingester) refreshServerPrivate(ctx context.Context) {
	in.smu.RLock()
	due := time.Since(in.settingsAt) >= RemoteSettingsEvery
	in.smu.RUnlock()
	if !due {
		return
	}
	ignored, err := in.remote.PrivateFolders(ctx)
	in.smu.Lock()
	defer in.smu.Unlock()
	in.settingsAt = time.Now()
	if err != nil {
		if in.settingsOK || in.serverPriv == nil {
			msg := "couldn't read the server's private folders; this computer's own are applied"
			if remote.Intercepted(err) {
				msg += ": " + remote.Problem(err, in.remote.Config().URL)
			}
			in.log.Warn(msg, "err", err)
		}
		in.settingsOK = false
		return
	}
	in.serverPriv, in.settingsOK = ignored, true
	if err := settings.SaveServerIgnored(in.dir, ignored); err != nil { // for the code map
		in.log.Warn("couldn't keep the server's private folders for the code map", "err", err)
	}
}

// drainLocked does the work of Drain; forRead keeps it within a read's budget.
func (in *Ingester) drainLocked(ctx context.Context, forRead bool) error {
	if dropped, err := in.spool.EnforceCap(in.maxBytes); err != nil {
		in.log.Error("spool cap", "err", err)
	} else if len(dropped) > 0 {
		in.log.Error("spool over its size cap; oldest captured events dropped", "batches", dropped)
		for _, name := range dropped {
			delete(in.noted, name)
		}
	}
	if in.remote != nil && in.Offline() {
		in.noteWaiting(ctx) // the code map stays on this computer: it still learns of edits
		return nil          // the server was unreachable a moment ago; batches wait in pending
	}
	prefs, err := settings.Load(in.dir)
	if err != nil {
		// Can't tell which folders are private: keep everything waiting.
		return fmt.Errorf("settings unreadable, ingestion paused: %w", err)
	}
	if in.remote != nil {
		if !forRead {
			in.refreshServerPrivate(ctx) // not within a read's budget
		}
		in.withServerPrivate(&prefs)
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
		in.tell(b.Name, evs)
		if in.remote != nil {
			if done, err := in.send(ctx, b, evs, skipped); !done {
				return err
			}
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
		delete(in.noted, b.Name)
	}
	return nil
}

// send stores one batch on the server. done is false when sending stopped
// (the batch stays in pending and is sent again later).
func (in *Ingester) send(ctx context.Context, b spool.Batch, evs []event.Event, skipped int) (done bool, err error) {
	res, err := in.remote.SendBatch(ctx, b.Name, evs, skipped)
	switch {
	case err == nil:
		if in.offline.CompareAndSwap(true, false) {
			in.log.Info("the leftoff server answers again; sending what waited")
		}
		in.whyMu.Lock()
		in.why = nil
		in.whyMu.Unlock()
		if res.Skipped > 0 {
			in.log.Warn("unusable events skipped by the server", "batch", b.Name, "skipped", res.Skipped)
		}
	case remote.Rejected(err):
		// Malformed: sending it again can't help; keep it in done/ for a look, go on.
		in.log.Error("the server refused a batch as malformed; it is kept in the spool's done folder", "batch", b.Name, "err", err)
	case errors.Is(ctx.Err(), context.Canceled):
		return false, nil // the caller gave up; not the server's fault
	default:
		// Includes a read's budget running out: a LAN server that can't take
		// one batch within ReadDrainBudget counts as unreachable for now.
		in.wentOffline(err)
		return false, nil
	}
	if err := in.spool.Done(b); err != nil {
		return false, err
	}
	delete(in.noted, b.Name)
	return true, nil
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
