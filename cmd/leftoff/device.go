package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"sync"
	"time"

	"github.com/gofrs/flock"

	"github.com/arminmacx/leftoff/internal/api"
	codemaprun "github.com/arminmacx/leftoff/internal/codemap/run"
	"github.com/arminmacx/leftoff/internal/helper"
	"github.com/arminmacx/leftoff/internal/ingest"
	"github.com/arminmacx/leftoff/internal/remote"
	"github.com/arminmacx/leftoff/internal/spool"
	"github.com/arminmacx/leftoff/internal/store"
)

// serveDevice runs the helper on a computer paired with a server
// (SPEC.md §3b): no local database, no search model; the spool's batches
// go to the server and reads are forwarded there.
func serveDevice(ctx context.Context, stop context.CancelFunc, dir, addr string, cfg remote.Config, quietIfRunning, exitIdle bool, logger *slog.Logger) error {
	// One helper per data folder, as in local mode (same lock file).
	lock := flock.New(filepath.Join(dir, store.LockFileName))
	ok, err := lock.TryLock()
	// Wait for a helper that is shutting down, as in local mode.
	for wait := time.Now().Add(lockRetryFor); err == nil && !ok && quietIfRunning &&
		!helper.Listening(addr) && time.Now().Before(wait); {
		time.Sleep(helper.PollEvery)
		ok, err = lock.TryLock()
	}
	if err != nil {
		return err
	}
	if !ok {
		if quietIfRunning {
			return nil
		}
		return store.ErrLocked
	}
	defer lock.Unlock()

	rc, err := remote.New(cfg)
	if err != nil {
		return err
	}
	sp, err := spool.Open(dir)
	if err != nil {
		return err
	}
	keepDone := time.Duration(store.DefaultBackupPolicy.KeepDays+1) * 24 * time.Hour
	ingester := ingest.NewRemote(rc, dir, sp, logger, keepDone)
	if err := ingester.Startup(ctx); err != nil {
		logger.Error("spool startup", "err", err)
	}
	codeMap := codemaprun.NewRunner(dir, logger) // code stays on this computer: its map too
	ingester.Notify(codeMap.Note)
	var workers sync.WaitGroup
	workers.Add(2)
	go func() { defer workers.Done(); ingester.Run(ctx) }()
	go func() { defer workers.Done(); codeMap.Run(ctx) }()

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		stop()
		workers.Wait()
		return err
	}
	used := newActivity()
	ln = used.listener(ln)
	if exitIdle {
		// Batches the server hasn't taken yet keep the helper running.
		workers.Add(1)
		go func() { defer workers.Done(); exitWhenIdle(ctx, dir, used, sp.Empty, stop, logger) }()
	}
	workers.Add(1)
	go func() { defer workers.Done(); checkForUpdates(ctx, dir, logger) }()
	httpServer := &http.Server{
		Handler:           used.handler(api.Relay(rc, ingester, dir, version, stop, logger)),
		ReadHeaderTimeout: ReadHeaderTimeout,
		ReadTimeout:       ReadTimeout,
		WriteTimeout:      WriteTimeout,
		IdleTimeout:       IdleTimeout,
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- httpServer.Serve(ln) }()
	logger.Info("leftoff is running for a server", "url", "http://"+ln.Addr().String(), "server", cfg.URL, "device", cfg.Device, "data", dir, "version", version)

	select {
	case <-ctx.Done():
	case err := <-serveErr:
		if !errors.Is(err, http.ErrServerClosed) {
			logger.Error("server stopped", "err", err)
		}
	}
	stop()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), ShutdownGrace)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		logger.Warn("shutdown", "err", err)
	}
	workers.Wait()
	logger.Info("leftoff stopped")
	return nil
}
