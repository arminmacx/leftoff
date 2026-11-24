package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/arminmacx/leftoff-mem/internal/remote"
)

// relayReads are the local routes a paired computer forwards to the server:
// what hooks and MCP read (SPEC.md §3b).
var relayReads = []string{
	"GET /api/v1/resume", "GET /api/v1/search", "GET /api/v1/timeline",
	"GET /api/v1/notes", "GET /api/v1/notes/{id}", "GET /api/v1/meaning",
}

// RelaySource is what the relay needs from the helper's sender.
type RelaySource interface {
	DrainForRead(context.Context) error   // send waiting batches first, briefly
	Offline() bool                        // the server didn't answer a moment ago
	MarkOffline(error)                    // a forwarded read found the server unreachable
	Private(project string) (bool, error) // this computer's or the server's private folders
}

// Relay is the helper's local API on a paired computer. Hooks and MCP call
// it exactly as in local mode; reads go on to the server after waiting
// batches are sent, and the dashboard lives on the server.
func Relay(rc *remote.Client, src RelaySource, version string, stop func(), logger *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	started := time.Now()
	fwd := rc.Forward(src.MarkOffline)
	server := rc.Config().URL

	mux.HandleFunc("GET /api/v1/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "version": version, "mode": "device",
			"server": server, "uptime_seconds": int64(time.Since(started).Seconds())})
	})
	mux.HandleFunc("GET /api/v1/server", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"mode": "device", "url": server})
	})
	read := func(w http.ResponseWriter, r *http.Request) {
		offline := func() bool {
			if !src.Offline() {
				return false
			}
			// Known to be down: answer now instead of making a hook wait.
			writeError(w, http.StatusBadGateway, "the leftoff server at "+server+" can't be reached right now; captured events wait here and are sent when it's back")
			return true
		}
		if offline() {
			return
		}
		if err := src.DrainForRead(r.Context()); err != nil {
			logger.Warn("sending waiting events before a read", "err", err)
		}
		if offline() { // sending just now found it down
			return
		}
		fwd.ServeHTTP(w, r)
	}
	for _, p := range relayReads {
		mux.HandleFunc(p, read)
	}
	// Saving a note (MCP save) honours this computer's private folders
	// before anything leaves it.
	mux.HandleFunc("POST /api/v1/notes", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBodyBytes))
		if err != nil {
			writeError(w, http.StatusRequestEntityTooLarge, "note too large")
			return
		}
		var n struct {
			Project string `json:"project"`
		}
		if json.Unmarshal(body, &n) != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		if private, err := src.Private(n.Project); err != nil || private {
			writeError(w, http.StatusForbidden, "this folder is private: leftoff records nothing there (see Settings)")
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		read(w, r)
	})
	mux.HandleFunc("POST /api/v1/meaning/retry", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusConflict, "search by meaning runs on the server, not on this computer; its state is in the server's Settings ("+server+")")
	})
	mux.HandleFunc("POST /api/v1/shutdown", shutdownHandler(stop))
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, server+"/", http.StatusFound) // the dashboard is on the server
	})
	return securityHeaders(localOnly(mux))
}

// shutdownHandler stops the helper (after `leftoff pair` / `unpair`; the
// next hook starts it again in the new mode). Loopback, JSON-only and
// same-origin, like every local write.
func shutdownHandler(stop func()) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusAccepted, map[string]bool{"stopping": true})
		go stop()
	}
}
