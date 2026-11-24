// Package meaning runs search by meaning in the helper: a background
// indexer that gives every note a vector, and the vector of a search
// (SPEC.md §8.2). Nothing runs while it is switched off in the settings.
package meaning

import (
	"context"
	"log/slog"
	"runtime/debug"
	"strings"
	"time"

	"github.com/arminmacx/leftoff-mem/internal/embed"
	"github.com/arminmacx/leftoff-mem/internal/settings"
	"github.com/arminmacx/leftoff-mem/internal/store"
)

const (
	// MaxNoteRunes: a note is embedded from its title and the start of its
	// body, this many characters in all. Measured 2026-11-24 on the owner's
	// notes: 300 characters found the right note as often as the whole note
	// (and better than 600), at about a fifth of the cost.
	MaxNoteRunes = 300
	// IndexEvery is how often the indexer looks for notes without a vector.
	IndexEvery = 5 * time.Second
	// IndexBatch is how many notes are read per look; the indexer keeps
	// going while there are more.
	IndexBatch = 16
)

// NoteText is the text a note is embedded from.
func NoteText(title, body string) string {
	t := strings.TrimSpace(title + "\n" + body)
	if r := []rune(t); len(r) > MaxNoteRunes {
		t = string(r[:MaxNoteRunes])
	}
	return t
}

// Enabled reports whether search by meaning is on (the default).
func Enabled(dataDir string) bool {
	s, err := settings.Load(dataDir)
	return err == nil && !s.MeaningSearchOff
}

// Query returns the search options that add meaning to a keyword search,
// or the query unchanged when meaning search is off, the text is empty, or
// the search's vector can't be made (the error says why; a cancelled
// search returns ctx's error).
func Query(ctx context.Context, dataDir string, q store.SearchQuery) (store.SearchQuery, error) {
	if strings.TrimSpace(q.Text) == "" || !Enabled(dataDir) {
		return q, nil
	}
	v, err := embed.Vector(ctx, q.Text)
	if err != nil {
		return q, err
	}
	if v != nil {
		q.Vector, q.Model, q.MinScore = v, embed.ModelName, store.MinMeaningScore
	}
	return q, nil
}

// Run indexes notes until ctx ends.
func Run(ctx context.Context, s *store.Store, logger *slog.Logger) {
	t := time.NewTicker(IndexEvery)
	defer t.Stop()
	for {
		if Enabled(s.Dir()) {
			if err := indexAll(ctx, s); err != nil && ctx.Err() == nil {
				logger.Error("meaning index", "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func indexAll(ctx context.Context, s *store.Store) error {
	worked := false
	// Hand the working memory of a run back to the system right away
	// instead of keeping it for the next run.
	defer func() {
		if worked {
			debug.FreeOSMemory()
		}
	}()
	for ctx.Err() == nil {
		notes, err := s.NotesToEmbed(ctx, embed.ModelName, IndexBatch)
		if err != nil || len(notes) == 0 {
			return err
		}
		worked = true
		saved := 0
		for _, n := range notes {
			if ctx.Err() != nil || !Enabled(s.Dir()) {
				return nil
			}
			vec, err := embed.Vector(ctx, NoteText(n.Title, n.Body))
			if err != nil {
				return err // the model can't run: save nothing, try again later
			}
			// A note with no words gets an empty vector, so it isn't retried.
			ok, err := s.SaveVector(ctx, n, embed.ModelName, vec)
			if err != nil {
				return err
			}
			if ok {
				saved++
			}
		}
		if saved == 0 {
			return nil // every note changed meanwhile: wait for the next look
		}
	}
	return nil
}
