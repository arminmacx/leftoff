package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/arminmacx/leftoff/internal/adapter"
	"github.com/arminmacx/leftoff/internal/remote"
	"github.com/arminmacx/leftoff/internal/store"
)

// relayReads are the local routes a paired computer forwards to the server:
// what hooks and MCP read (SPEC.md §3b).
var relayReads = []string{
	"GET /api/v1/search", "GET /api/v1/timeline",
	"GET /api/v1/notes", "GET /api/v1/notes/{id}", "GET /api/v1/meaning",
}

// RelaySource is what the relay needs from the helper's sender.
type RelaySource interface {
	DrainForRead(context.Context) error   // send waiting batches first, briefly
	Offline() bool                        // the server didn't answer a moment ago
	MarkOffline(error)                    // a forwarded read found the server unreachable
	OfflineErr() error                    // why the server didn't answer last time
	Private(project string) (bool, error) // this computer's or the server's private folders
}

// Relay is the helper's local API on a paired computer. Hooks and MCP call
// it exactly as in local mode; reads go on to the server after waiting
// batches are sent, and the dashboard lives on the server.
func Relay(rc *remote.Client, src RelaySource, dataDir, version string, stop func(), logger *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	started := time.Now()
	fwd := rc.Forward(src.MarkOffline)
	server := rc.Config().URL
	// down says why the server can't be used, in plain words.
	down := func(cause error) string { return remote.Problem(cause, server) }
	const waiting = "; captured events wait here and are sent when it's back"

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
			writeError(w, http.StatusBadGateway, down(src.OfflineErr())+waiting)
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
	// The resume card: each one from the server is saved, and the saved
	// copy is shown, marked, when the server can't be reached.
	mux.HandleFunc("GET /api/v1/resume", func(w http.ResponseWriter, r *http.Request) {
		project, tool := r.URL.Query().Get("project"), r.URL.Query().Get("tool")
		var cause error // why the server can't be used, if it can't
		// No sending first: the card describes earlier sessions, and the
		// events just captured (this session's start) don't change it, so
		// the whole time goes to reaching the server.
		if src.Offline() {
			cause = src.OfflineErr()
		} else {
			status, body, err := rc.Get(r.Context(), "/api/v1/resume?"+r.URL.RawQuery)
			if err == nil && status < http.StatusInternalServerError {
				var card struct {
					Text string `json:"text"`
				}
				if status == http.StatusOK && json.Unmarshal(body, &card) == nil {
					if card.Text == "" {
						remote.DeleteCard(dataDir, server, project, tool) // nothing to show there now (or it became private)
					} else if err := remote.SaveCard(dataDir, server, project, tool, card.Text, time.Now()); err != nil {
						logger.Warn("saving the card for outages", "err", err)
					}
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Cache-Control", "no-store")
				w.WriteHeader(status)
				w.Write(body)
				return
			}
			if err != nil && r.Context().Err() == nil {
				src.MarkOffline(err)
			}
			cause = err
			if err == nil { // a server error (5xx) falls back to the saved card too
				cause = fmt.Errorf("the server answered %d", status)
			}
		}
		if private, err := src.Private(project); err != nil {
			writeError(w, http.StatusBadGateway, down(cause))
			return
		} else if private {
			writeJSON(w, http.StatusOK, map[string]any{"text": "", "private": true})
			return
		}
		if text, at, ok := remote.LoadCard(dataDir, server, project, tool); ok {
			writeJSON(w, http.StatusOK, map[string]string{"text": adapter.CardStatus + down(cause) + "; this is the memory saved " +
				store.Ago(time.Now(), at) + ", so the latest work may be missing.\n" + text})
			return
		}
		writeError(w, http.StatusBadGateway, down(cause)+waiting)
	})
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
	codeRoutes(mux, dataDir, logger) // the code map stays on this computer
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
