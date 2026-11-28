package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/arminmacx/leftoff/internal/settings"
	"github.com/arminmacx/leftoff/internal/update"
)

// updateCheckDelay: the helper looks for a newer leftoff this long after
// it starts (so starting stays quick), then every updateCheckTick whether
// the daily check (update.CheckEvery) is due.
const (
	updateCheckDelay = time.Minute
	updateCheckTick  = time.Hour
)

// checkForUpdates records the newest release once a day, unless the user
// turned that off. The session-start line then names a newer one.
func checkForUpdates(ctx context.Context, dir string, logger *slog.Logger) {
	t := time.NewTimer(updateCheckDelay)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		t.Reset(updateCheckTick)
		if prefs, err := settings.Load(dir); err != nil || prefs.UpdateCheckOff {
			continue
		}
		if _, ok := update.Parse(version); !ok {
			continue // a development build has nothing to compare
		}
		before := update.Load(dir)
		s, err := update.Check(ctx, dir, version, time.Now())
		if err != nil {
			logger.Info("couldn't look for a newer leftoff; trying again tomorrow", "err", err)
		} else if s.CheckedAt != before.CheckedAt && update.Newer(s.Latest, version) {
			logger.Info("a newer leftoff is out", "version", s.Latest, "running", version)
		}
	}
}
