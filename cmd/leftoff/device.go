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

	"github.com/arminmacx/leftoff-mem/internal/api"
	"github.com/arminmacx/leftoff-mem/internal/ingest"
	"github.com/arminmacx/leftoff-mem/internal/remote"
	"github.com/arminmacx/leftoff-mem/internal/spool"
	"github.com/arminmacx/leftoff-mem/internal/store"
)

// serveDevice runs the helper on a computer paired with a server
// (SPEC.md §3b): no local database, no search model; the spool's batches
// go to the server and reads are forwarded there.
func serveDevice(ctx context.Context, stop context.CancelFunc, dir, addr string, cfg remote.Config, quietIfRunning bool, logger *slog.Logger) error {
	// One helper per data folder, as in local mode (same lock file).
	lock := flock.New(filepath.Join(dir, store.LockFileName))
	ok, err := lock.TryLock()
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
	var workers sync.WaitGroup
	workers.Add(1)
	go func() { defer workers.Done(); ingester.Run(ctx) }()

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		stop()
		workers.Wait()
		return err
	}
	httpServer := &http.Server{
		Handler:           api.Relay(rc, ingester, dir, version, stop, logger),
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
