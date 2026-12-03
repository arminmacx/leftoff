// Package api serves the store over HTTP as JSON under /api/v1.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/arminmacx/leftoff/internal/filedesc"
	"github.com/arminmacx/leftoff/internal/gitinfo"
	"github.com/arminmacx/leftoff/internal/meaning"
	"github.com/arminmacx/leftoff/internal/store"
)

// MaxBodyBytes caps request bodies.
const MaxBodyBytes = 1 << 20

// Server exposes one store.
type Server struct {
	store   *store.Store
	log     *slog.Logger
	version string
	started time.Time
	drain   func(context.Context) error // ingests waiting events before reads; may be nil
	ui      fs.FS                       // the dashboard; may be nil
	remote  *serverState                // set in server mode (SPEC.md §3a)
	stop    func()                      // stops the helper; may be nil
}

// WithStop lets a local caller stop the helper (POST /api/v1/shutdown),
// used by `leftoff pair` and `unpair` to switch modes.
func (srv *Server) WithStop(stop func()) *Server {
	srv.stop = stop
	return srv
}

// New returns a server for s. drain, if set, runs before reads so they see
// events captured a moment ago. ui, if set, is the dashboard served at "/".
func New(s *store.Store, logger *slog.Logger, version string, drain func(context.Context) error, ui fs.FS) *Server {
	return &Server{store: s, log: logger, version: version, started: time.Now(), drain: drain, ui: ui}
}

func (srv *Server) catchUp(r *http.Request) {
	if srv.drain == nil {
		return
	}
	if err := srv.drain(r.Context()); err != nil {
		srv.log.Warn("ingest before read", "err", err)
	}
}

// Handler returns the HTTP routes, guarded for local-only use.
func (srv *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", srv.health)
	mux.HandleFunc("POST /api/v1/notes", srv.createNote)
	mux.HandleFunc("GET /api/v1/notes", srv.getNotes)
	mux.HandleFunc("GET /api/v1/notes/{id}", srv.getNote)
	mux.HandleFunc("PATCH /api/v1/notes/{id}", srv.updateNote)
	mux.HandleFunc("DELETE /api/v1/notes/{id}", srv.deleteNote)
	mux.HandleFunc("GET /api/v1/search", srv.search)
	mux.HandleFunc("GET /api/v1/timeline", srv.timeline)
	mux.HandleFunc("GET /api/v1/resume", srv.resume)
	mux.HandleFunc("GET /api/v1/projects", srv.projects)
	mux.HandleFunc("GET /api/v1/project", srv.project)
	mux.HandleFunc("PATCH /api/v1/project", srv.setSharing)
	mux.HandleFunc("DELETE /api/v1/project", srv.deleteProject)
	mux.HandleFunc("GET /api/v1/settings", srv.getSettings)
	mux.HandleFunc("PUT /api/v1/settings", srv.putSettings)
	mux.HandleFunc("GET /api/v1/snapshots", srv.snapshots)
	mux.HandleFunc("POST /api/v1/snapshots", srv.takeSnapshot)
	mux.HandleFunc("POST /api/v1/check", srv.check)
	mux.HandleFunc("GET /api/v1/tools", srv.tools)
	mux.HandleFunc("GET /api/v1/graph", srv.graph)
	mux.HandleFunc("GET /api/v1/meaning", srv.meaningStatus)
	mux.HandleFunc("POST /api/v1/meaning/retry", srv.meaningRetry)
	uiRoutes(mux, srv.ui)
	if srv.remote != nil {
		srv.serverRoutes(mux)
		return securityHeaders(srv.serverGuard(mux))
	}
	if srv.stop != nil {
		mux.HandleFunc("POST /api/v1/shutdown", shutdownHandler(srv.stop))
	}
	codeRoutes(mux, srv.store.Dir(), srv.log) // the code map is this computer's
	// The dashboard asks which mode it's in; locally there's nothing more to say.
	mux.HandleFunc("GET /api/v1/server", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"mode": "local"})
	})
	return securityHeaders(localOnly(mux))
}

// localOnly blocks web pages from talking to the local API: requests must be
// addressed to a loopback name (stops DNS rebinding), cross-site browser
// requests are refused, and writes must be JSON (stops plain form posts).
func localOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isLoopbackHost(r.Host) {
			writeError(w, http.StatusForbidden, "requests must be addressed to localhost")
			return
		}
		if !sameOriginJSON(w, r) {
			return
		}
		next.ServeHTTP(w, r)
	})
}

// sameOriginJSON refuses cross-site browser requests and writes that aren't
// JSON (plain form posts), in both modes.
func sameOriginJSON(w http.ResponseWriter, r *http.Request) bool {
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Host != r.Host {
			writeError(w, http.StatusForbidden, "cross-site requests are not allowed")
			return false
		}
	}
	if r.Method == http.MethodPost || r.Method == http.MethodPatch || r.Method == http.MethodPut {
		ct := r.Header.Get("Content-Type")
		if ct != "application/json" && !strings.HasPrefix(ct, "application/json;") {
			writeError(w, http.StatusUnsupportedMediaType, "send JSON with Content-Type: application/json")
			return false
		}
	}
	return true
}

func isLoopbackHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

type errorBody struct {
	Error string `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, errorBody{Error: msg})
}

// fail maps store errors to HTTP answers; unexpected errors are logged and
// reported without internal details.
func (srv *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	var ve *store.ValidationError
	switch {
	case errors.As(err, &ve):
		writeError(w, http.StatusBadRequest, ve.Msg)
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	default:
		srv.log.Error("request failed", "method", r.Method, "path", r.URL.Path, "err", err)
		writeError(w, http.StatusInternalServerError, "internal error; see the leftoff log")
	}
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	return decodeLimit(w, r, v, MaxBodyBytes)
}

func decodeLimit(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("the request is larger than %d bytes", tooBig.Limit))
			return false
		}
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return false
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeError(w, http.StatusBadRequest, "invalid JSON: send exactly one object")
		return false
	}
	return true
}

func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "note ID must be a positive number")
		return 0, false
	}
	return id, true
}

type healthBody struct {
	Status        string          `json:"status"`
	Version       string          `json:"version"`
	Schema        int             `json:"schema"`
	UptimeSeconds int64           `json:"uptime_seconds"`
	LastSnapshot  *store.Snapshot `json:"last_snapshot"`
	Recovery      *store.Recovery `json:"recovery,omitempty"`
}

func (srv *Server) health(w http.ResponseWriter, r *http.Request) {
	body := healthBody{
		Status:        "ok",
		Version:       srv.version,
		Schema:        store.SchemaVersion(),
		UptimeSeconds: int64(time.Since(srv.started).Seconds()),
	}
	if snaps, err := store.ListBackups(srv.store.Dir()); err == nil && len(snaps) > 0 {
		body.LastSnapshot = &snaps[0]
	}
	if rec := srv.store.Recovery(); rec.Happened {
		body.Recovery = &rec
	}
	writeJSON(w, http.StatusOK, body)
}

func (srv *Server) createNote(w http.ResponseWriter, r *http.Request) {
	var in store.NewNote
	if !decode(w, r, &in) {
		return
	}
	if private, err := srv.isPrivate(in.Project); err != nil {
		srv.fail(w, r, err)
		return
	} else if private {
		writeError(w, http.StatusForbidden, "this folder is private: leftoff records nothing there (see Settings)")
		return
	}
	n, err := srv.store.CreateNote(r.Context(), store.LocalUserID, in)
	if err != nil {
		srv.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, n)
}

func (srv *Server) getNote(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	n, err := srv.store.GetNote(r.Context(), store.LocalUserID, id)
	if err != nil {
		srv.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, n)
}

// getNotes returns several notes: GET /api/v1/notes?ids=3,1,2[&tool=]
func (srv *Server) getNotes(w http.ResponseWriter, r *http.Request) {
	raw := r.URL.Query().Get("ids")
	if raw == "" {
		writeError(w, http.StatusBadRequest, "ids is required, e.g. ?ids=3,1,2")
		return
	}
	var ids []int64
	for _, part := range strings.Split(raw, ",") {
		id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
		if err != nil || id <= 0 {
			writeError(w, http.StatusBadRequest, "ids must be positive numbers separated by commas")
			return
		}
		ids = append(ids, id)
	}
	notes, err := srv.store.GetNotes(r.Context(), store.LocalUserID, ids, r.URL.Query().Get("tool"))
	if err != nil {
		srv.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"notes": notes})
}

func (srv *Server) updateNote(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var u store.NoteUpdate
	if !decode(w, r, &u) {
		return
	}
	n, err := srv.store.UpdateNote(r.Context(), store.LocalUserID, id, u)
	if err != nil {
		srv.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, n)
}

func (srv *Server) deleteNote(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := srv.store.DeleteNote(r.Context(), store.LocalUserID, id); err != nil {
		srv.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// search: GET /api/v1/search?q=&project=&type=&tool=&limit=
func (srv *Server) search(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	sq := store.SearchQuery{Text: q.Get("q"), Project: q.Get("project"), Type: q.Get("type"), Tool: q.Get("tool")}
	if l := q.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n <= 0 {
			writeError(w, http.StatusBadRequest, "limit must be a positive number")
			return
		}
		sq.Limit = n
	}
	if o := q.Get("offset"); o != "" {
		n, err := strconv.Atoi(o)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "offset must be a number of 0 or more")
			return
		}
		sq.Offset = n
	}
	srv.catchUp(r)
	// A model problem is reported once by the indexer and in the status;
	// here the search simply goes on with keywords.
	sq, _ = meaning.Query(r.Context(), srv.store.Dir(), sq)
	if r.Context().Err() != nil {
		return // the client gave up on this search
	}
	hits, err := srv.store.Search(r.Context(), store.LocalUserID, sq)
	if err != nil {
		srv.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": hits})
}

// Timeline defaults.
const (
	DefaultTimelineSpan = 5
)

func intParam(w http.ResponseWriter, r *http.Request, name string, def int) (int, bool) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return def, true
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		writeError(w, http.StatusBadRequest, name+" must be a number of 0 or more")
		return 0, false
	}
	return n, true
}

// timeline: GET /api/v1/timeline?id=&before=&after=[&tool=]
func (srv *Server) timeline(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "id must be a positive note ID")
		return
	}
	before, ok := intParam(w, r, "before", DefaultTimelineSpan)
	if !ok {
		return
	}
	after, ok := intParam(w, r, "after", DefaultTimelineSpan)
	if !ok {
		return
	}
	hits, err := srv.store.Timeline(r.Context(), store.LocalUserID, id, before, after, r.URL.Query().Get("tool"))
	if err != nil {
		srv.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": hits})
}

// resume: GET /api/v1/resume?project=&tool=&session=
func (srv *Server) resume(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("project") == "" || q.Get("tool") == "" {
		writeError(w, http.StatusBadRequest, "project and tool are required")
		return
	}
	if private, err := srv.isPrivate(q.Get("project")); err != nil {
		srv.fail(w, r, err)
		return
	} else if private {
		writeJSON(w, http.StatusOK, map[string]any{"text": "", "private": true})
		return
	}
	srv.catchUp(r)
	text, err := srv.store.Resume(r.Context(), store.LocalUserID, store.ResumeOptions{
		Project: q.Get("project"), Tool: q.Get("tool"), CurrentSession: q.Get("session"),
		Uncommitted: gitinfo.Uncommitted, Describe: filedesc.Describe,
	})
	if err != nil {
		srv.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"text": text})
}
