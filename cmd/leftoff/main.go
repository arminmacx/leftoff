// Command leftoff is the leftoff-mem memory service and its tools.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/arminmacx/leftoff-mem/internal/api"
	"github.com/arminmacx/leftoff-mem/internal/paths"
	"github.com/arminmacx/leftoff-mem/internal/store"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

// DefaultAddr is where the local API listens (SPEC.md §17).
const DefaultAddr = "127.0.0.1:47474"

// HTTP timeouts for the local service.
const (
	ShutdownGrace     = 10 * time.Second // in-flight requests get this long to finish on exit
	ReadHeaderTimeout = 5 * time.Second  // a client must send its headers within this time
	ReadTimeout       = 30 * time.Second // whole request, body included
	WriteTimeout      = 30 * time.Second // whole response
	IdleTimeout       = 2 * time.Minute  // keep-alive connections are closed after this much silence
)

const usage = `leftoff — memory for AI coding tools

Usage:
  leftoff serve [-addr host:port]     run the local memory service
  leftoff db check                    full consistency check (safe while running)
  leftoff db snapshots                list saved snapshots, newest first
  leftoff db backup                   take a snapshot now (leftoff must be stopped)
  leftoff db restore <file|latest>    restore a snapshot (leftoff must be stopped)
  leftoff version

Global flag (before the command):
  -data-dir <folder>   data folder (default: per-OS app data folder, or $LEFTOFF_DATA_DIR)
`

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(os.Args[1:], logger); err != nil {
		fmt.Fprintln(os.Stderr, "leftoff:", err)
		os.Exit(1)
	}
}

func run(args []string, logger *slog.Logger) error {
	global := flag.NewFlagSet("leftoff", flag.ContinueOnError)
	global.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	dataDir := global.String("data-dir", "", "data folder")
	if err := global.Parse(args); err != nil {
		return err
	}
	rest := global.Args()
	if len(rest) == 0 {
		global.Usage()
		return errors.New("no command given")
	}
	dir := *dataDir
	if dir == "" {
		d, err := paths.DataDir()
		if err != nil {
			return fmt.Errorf("find data folder: %w", err)
		}
		dir = d
	}

	switch rest[0] {
	case "serve":
		return serve(dir, rest[1:], logger)
	case "db":
		return dbCommand(dir, rest[1:], logger)
	case "version":
		fmt.Println("leftoff", version)
		return nil
	case "help", "-h", "--help":
		global.Usage()
		return nil
	default:
		global.Usage()
		return fmt.Errorf("unknown command %q", rest[0])
	}
}

func serve(dir string, args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("addr", DefaultAddr, "listen address (loopback only)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	host, _, err := net.SplitHostPort(*addr)
	if err != nil {
		return fmt.Errorf("bad -addr: %w", err)
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return errors.New("the local service only listens on loopback addresses; LAN access comes with server mode")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	s, err := store.Open(ctx, store.Options{Dir: dir, Logger: logger})
	if err != nil {
		return err
	}
	defer func() {
		if err := s.Close(); err != nil {
			logger.Error("closing database", "err", err)
		}
	}()
	if rec := s.Recovery(); rec.Happened {
		logger.Warn("the database was damaged and has been repaired",
			"restored_from", rec.RestoredFrom, "damaged_files_kept_in", rec.QuarantinedTo)
	}

	backupsDone := make(chan struct{})
	go func() {
		s.RunBackups(ctx)
		close(backupsDone)
	}()

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		stop()
		<-backupsDone
		return err
	}
	httpServer := &http.Server{
		Handler:           api.New(s, logger, version).Handler(),
		ReadHeaderTimeout: ReadHeaderTimeout,
		ReadTimeout:       ReadTimeout,
		WriteTimeout:      WriteTimeout,
		IdleTimeout:       IdleTimeout,
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- httpServer.Serve(ln) }()
	logger.Info("leftoff is running", "url", "http://"+ln.Addr().String(), "data", dir, "version", version)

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
	<-backupsDone
	logger.Info("leftoff stopped")
	return nil
}

func dbCommand(dir string, args []string, logger *slog.Logger) error {
	if len(args) == 0 {
		return errors.New("db needs a subcommand: check, snapshots, backup or restore")
	}
	ctx := context.Background()
	switch args[0] {
	case "check":
		if err := store.Check(ctx, dir); err != nil {
			return fmt.Errorf("check failed: %w", err)
		}
		fmt.Println("ok: database passed the full consistency check")
		return nil

	case "snapshots":
		snaps, err := store.ListBackups(dir)
		if err != nil {
			return err
		}
		if len(snaps) == 0 {
			fmt.Println("no snapshots yet")
			return nil
		}
		for _, sn := range snaps {
			fmt.Printf("%s  %8d bytes  %s\n", sn.Time.Local().Format("2006-01-02 15:04:05"), sn.Size, sn.Path)
		}
		return nil

	case "backup":
		s, err := store.Open(ctx, store.Options{Dir: dir, Logger: logger})
		if errors.Is(err, store.ErrLocked) {
			return errors.New("leftoff is running and already takes snapshots automatically; stop it to take one by hand")
		}
		if err != nil {
			return err
		}
		snap, err := s.Backup(ctx)
		if cerr := s.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
		fmt.Println("snapshot saved:", snap.Path)
		return nil

	case "restore":
		if len(args) != 2 {
			return errors.New("usage: leftoff db restore <file|latest>")
		}
		src := args[1]
		if src == "latest" {
			snaps, err := store.ListBackups(dir)
			if err != nil {
				return err
			}
			if len(snaps) == 0 {
				return errors.New("no snapshots to restore")
			}
			src = snaps[0].Path
		}
		q, err := store.RestoreSnapshot(ctx, dir, src)
		if errors.Is(err, store.ErrLocked) {
			return errors.New("stop leftoff before restoring")
		}
		if err != nil {
			if q != "" {
				fmt.Fprintln(os.Stderr, "your previous database is kept in:", q)
			}
			return err
		}
		fmt.Println("restored:", src)
		if q != "" {
			fmt.Println("previous database kept in:", q)
		}
		return nil

	default:
		return fmt.Errorf("unknown db subcommand %q", args[0])
	}
}
