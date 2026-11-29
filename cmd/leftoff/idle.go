package main

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/arminmacx/leftoff/internal/settings"
)

// The background helper starts with the first AI tool use (a hook, an MCP
// call or "leftoff ui") and keeps running, so the dashboard always answers
// (owner, 2026-11-29). Only with helper_idle_minutes set does it quit
// after that long with nothing to do; the next use starts it again
// (measured: a session start then takes 0.07 s instead of 0.01 s).
const (
	idleCheckEvery = time.Minute
	// lockRetryFor is how long a helper being started waits for the data
	// folder while the previous one is still shutting down (it snapshots
	// and lets go of the lock). Shorter than a session start's ResumeWait.
	lockRetryFor = 2 * time.Second
)

// activity is when the helper was last used.
type activity struct{ last atomic.Int64 }

func newActivity() *activity {
	a := &activity{}
	a.touch()
	return a
}

func (a *activity) touch() { a.last.Store(time.Now().UnixNano()) }

func (a *activity) idleFor() time.Duration { return time.Since(time.Unix(0, a.last.Load())) }

// listener counts every connection as use: hooks only connect to check
// the helper is there.
func (a *activity) listener(ln net.Listener) net.Listener { return activeListener{ln, a} }

// handler counts every request as use (browsers reuse connections).
func (a *activity) handler(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.touch()
		h.ServeHTTP(w, r)
	})
}

type activeListener struct {
	net.Listener
	a *activity
}

func (l activeListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		l.a.touch()
	}
	return c, err
}

// exitWhenIdle calls stop once the helper has been unused for the idle
// time in the settings and settled reports that nothing waits to be
// stored or sent. The settings are read at each check, so a change needs
// no restart.
func exitWhenIdle(ctx context.Context, dir string, a *activity, settled func() (bool, error), stop func(), logger *slog.Logger) {
	t := time.NewTicker(idleCheckEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		prefs, err := settings.Load(dir)
		if err != nil {
			continue // keep running until the settings can be read
		}
		limit := prefs.HelperIdle()
		if limit <= 0 || a.idleFor() < limit {
			continue
		}
		if ok, err := settled(); err != nil || !ok || a.idleFor() < limit {
			continue // something came in meanwhile
		}
		logger.Info("no AI tool used leftoff for a while; stopping until the next use", "idle", a.idleFor().Round(time.Second))
		stop()
		return
	}
}
