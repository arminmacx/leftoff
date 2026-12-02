// Command leftoff is the leftoff memory service and its tools.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/arminmacx/leftoff/internal/api"
	codemaprun "github.com/arminmacx/leftoff/internal/codemap/run"
	"github.com/arminmacx/leftoff/internal/helper"
	"github.com/arminmacx/leftoff/internal/ingest"
	"github.com/arminmacx/leftoff/internal/meaning"
	"github.com/arminmacx/leftoff/internal/paths"
	"github.com/arminmacx/leftoff/internal/remote"
	"github.com/arminmacx/leftoff/internal/spool"
	"github.com/arminmacx/leftoff/internal/store"
	"github.com/arminmacx/leftoff/internal/tlscert"
	"github.com/arminmacx/leftoff/web"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

// ServerAddr is where -server listens unless -addr says otherwise: every
// interface, on its own port, so a server and the local helper (47474) can
// run on the same computer.
const ServerAddr = ":47475"

// ServerDirName is the server's data folder inside the default data folder,
// used when no folder is given, so it never shares the helper's database.
const ServerDirName = "server"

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
  leftoff install                     set leftoff up: local or with a server, and connect your AI tools
  leftoff uninstall [-yes] [-delete-data]  remove leftoff from your AI tools and this computer (keeps your memory unless -delete-data)
  leftoff update [-check]             get the newest leftoff (it checks GitHub once a day and says so when a session starts)
  leftoff serve [-addr host:port]     run the local memory service (started automatically by hooks)
  leftoff serve -server [-addr :port] run the LAN server (HTTPS, admin login, device keys; port 47475)
  leftoff server reset-admin          on the server machine: new admin password and recovery code
  leftoff server health               on the server machine: exit 0 if the server answers (Docker uses it)
  leftoff server bundle <folder>      write the files to build and run the server with Docker
  leftoff pair [-name n] <code>       connect this computer to a leftoff server (code from its page)
  leftoff unpair                      stop using the server; this computer uses its local memory again
  leftoff connect claude-code         add leftoff to Claude Code as a plugin (hooks and MCP server)
  leftoff disconnect claude-code      remove them again
  leftoff claude-plugin               write the Claude Code plugin and print its folder (run by Claude Code when installing it)
  leftoff connect copilot-cli         add leftoff's hooks and MCP server to GitHub Copilot CLI
  leftoff disconnect copilot-cli      remove them again
  leftoff connect antigravity         add leftoff's hooks and MCP server to Antigravity CLI (agy)
  leftoff disconnect antigravity      remove them again
  leftoff connect codex               add leftoff's hooks and MCP server to OpenAI Codex CLI
  leftoff disconnect codex            remove them again
  leftoff meaning check               test search by meaning (its model files, and the running leftoff)
  leftoff meaning repair              rewrite the search model's files from the copy inside leftoff
  leftoff meaning retry               make the running leftoff load the search model again now
  leftoff hook <tool> <event>         called by an AI tool's hooks (reads the event on stdin)
  leftoff mcp -tool <tool>            MCP server on stdin/stdout, called by an AI tool
  leftoff bench [-since 72h] [dir]    measure memory injected at session start in Claude Code transcripts
  leftoff ui                          open the dashboard in your browser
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
		return serve(dir, *dataDir != "" || os.Getenv(paths.EnvDataDir) != "", rest[1:], logger)
	case "db":
		return dbCommand(dir, rest[1:], logger)
	case "install":
		return installCommand(dir, *dataDir != "" || os.Getenv(paths.EnvDataDir) != "", rest[1:])
	case "uninstall":
		return uninstallCommand(dir, rest[1:])
	case "update":
		return updateCommand(dir, *dataDir != "" || os.Getenv(paths.EnvDataDir) != "", rest[1:])
	case "pair":
		return pairCommand(dir, rest[1:])
	case "unpair":
		return unpairCommand(dir)
	case "server":
		if *dataDir == "" && os.Getenv(paths.EnvDataDir) == "" {
			dir = filepath.Join(dir, ServerDirName) // where `serve -server` keeps its data by default
		}
		return serverCommand(dir, rest[1:])
	case "meaning":
		return meaningCommand(dir, rest[1:])
	case "hook":
		return hookCommand(dir, rest[1:])
	case "mcp":
		return mcpCommand(dir, rest[1:])
	case "connect":
		return connectCommand(dir, *dataDir != "", rest[1:])
	case "disconnect":
		return disconnectCommand(dir, rest[1:])
	case "claude-plugin":
		return claudePluginCommand(dir, *dataDir != "", rest[1:])
	case "bench":
		return benchCommand(rest[1:])
	case "ui":
		return uiCommand(dir)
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

func serve(dir string, explicitDir bool, args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("addr", helper.Addr(), "listen address (loopback only, except with -server)")
	serverMode := fs.Bool("server", false, "run as the LAN server: HTTPS, admin login and device keys (SPEC.md §3a)")
	logFile := fs.String("log-file", "", "append logs to this file instead of stderr")
	quietIfRunning := fs.Bool("quiet-if-running", false, "exit without error if leftoff already runs (used when hooks start it)")
	exitIdle := fs.Bool("exit-when-idle", false, "quit after a while without use, as the background helper does (settings: helper_idle_minutes)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *logFile != "" {
		f, err := os.OpenFile(*logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		logger = slog.New(slog.NewTextHandler(f, nil))
	}
	addrSet := false
	fs.Visit(func(f *flag.Flag) { addrSet = addrSet || f.Name == "addr" })
	if *serverMode && !addrSet {
		*addr = ServerAddr
	}
	if *serverMode && !explicitDir {
		dir = filepath.Join(dir, ServerDirName)
	}
	host, _, err := net.SplitHostPort(*addr)
	if err != nil {
		return fmt.Errorf("bad -addr: %w", err)
	}
	if ip := net.ParseIP(host); !*serverMode && host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return errors.New("the local service only listens on loopback addresses; use -server for LAN access")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if !*serverMode {
		cfg, paired, err := remote.Load(dir)
		if err != nil {
			return err
		}
		if paired {
			return serveDevice(ctx, stop, dir, *addr, cfg, *quietIfRunning, *exitIdle && !*serverMode, logger)
		}
	}

	s, err := store.Open(ctx, store.Options{Dir: dir, Logger: logger})
	// A helper that is shutting down no longer answers but still holds the
	// folder for a moment: wait for it rather than leave the hook without one.
	for wait := time.Now().Add(lockRetryFor); errors.Is(err, store.ErrLocked) && *quietIfRunning &&
		!helper.Listening(*addr) && time.Now().Before(wait); {
		time.Sleep(helper.PollEvery)
		s, err = store.Open(ctx, store.Options{Dir: dir, Logger: logger})
	}
	if errors.Is(err, store.ErrLocked) && *quietIfRunning {
		return nil
	}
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

	var workers sync.WaitGroup
	var drain func(context.Context) error
	var sp *spool.Spool
	if !*serverMode {
		// The server has no spool of its own: helpers send their batches.
		sp, err = spool.Open(dir)
		if err != nil {
			return err
		}
		// Ingested batches are kept as long as the oldest snapshot, plus a day.
		keepDone := time.Duration(store.DefaultBackupPolicy.KeepDays+1) * 24 * time.Hour
		ingester := ingest.New(s, sp, logger, keepDone)
		if err := ingester.Startup(ctx); err != nil {
			logger.Error("spool startup", "err", err)
		}
		drain = ingester.Drain
		codeMap := codemaprun.NewRunner(dir, logger) // the code map is read on this computer
		ingester.Notify(codeMap.Note)
		workers.Add(2)
		go func() { defer workers.Done(); ingester.Run(ctx) }()
		go func() { defer workers.Done(); codeMap.Run(ctx) }()
	}
	var tlsConfig *tls.Config
	var fingerprint string
	if *serverMode {
		cert, created, err := tlscert.LoadOrCreate(dir)
		if err != nil {
			stop()
			workers.Wait()
			return err
		}
		fingerprint = tlscert.Fingerprint(cert.Certificate[0])
		if created {
			logger.Info("made the server's certificate", "folder", filepath.Join(dir, tlscert.Dir))
		}
		tlsConfig = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	}

	workers.Add(2)
	go func() { defer workers.Done(); s.RunBackups(ctx) }()
	go func() { defer workers.Done(); meaning.Run(ctx, s, logger) }()

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		stop()
		workers.Wait()
		return err
	}
	used := newActivity()
	ln = used.listener(ln)
	if *exitIdle && !*serverMode {
		workers.Add(1)
		go func() { defer workers.Done(); exitWhenIdle(ctx, dir, used, sp.Empty, stop, logger) }()
	}
	if !*serverMode { // a server is updated through its image
		workers.Add(1)
		go func() { defer workers.Done(); checkForUpdates(ctx, dir, logger) }()
	}
	apiServer := api.New(s, logger, version, drain, web.Files)
	if !*serverMode {
		apiServer.WithStop(stop)
	}
	if *serverMode {
		apiServer.WithServerMode(fingerprint)
		ln = tls.NewListener(tlscert.AcceptPreface(ln), tlsConfig)
	}
	httpServer := &http.Server{
		Handler:           used.handler(apiServer.Handler()),
		ReadHeaderTimeout: ReadHeaderTimeout,
		ReadTimeout:       ReadTimeout,
		WriteTimeout:      WriteTimeout,
		IdleTimeout:       IdleTimeout,
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- httpServer.Serve(ln) }()
	if *serverMode {
		logger.Info("leftoff server is running", "url", "https://"+ln.Addr().String(), "fingerprint", fingerprint, "data", dir, "version", version)
		if claimed, err := s.Claimed(ctx); err == nil && !claimed {
			logger.Info("not set up yet: open https://<this machine's address>:" + portOf(ln.Addr().String()) + " in a browser and follow the steps")
		}
	} else {
		logger.Info("leftoff is running", "url", "http://"+ln.Addr().String(), "data", dir, "version", version)
	}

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

func portOf(addr string) string {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	return port
}
