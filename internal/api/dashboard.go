package api

import (
	"errors"
	"io/fs"
	"net/http"
	"strconv"
	"time"

	"github.com/arminmacx/leftoff-mem/internal/adapter/antigravity"
	"github.com/arminmacx/leftoff-mem/internal/adapter/claudecode"
	"github.com/arminmacx/leftoff-mem/internal/adapter/codex"
	"github.com/arminmacx/leftoff-mem/internal/adapter/copilot"
	"github.com/arminmacx/leftoff-mem/internal/embed"
	"github.com/arminmacx/leftoff-mem/internal/filedesc"
	"github.com/arminmacx/leftoff-mem/internal/gitinfo"
	"github.com/arminmacx/leftoff-mem/internal/meaning"
	"github.com/arminmacx/leftoff-mem/internal/settings"
	"github.com/arminmacx/leftoff-mem/internal/store"
)

// charsPerToken estimates tokens for the preview (about 4 characters each).
const charsPerToken = 4

// maxGraphDays caps the graph's time window (100 years), so the date can't overflow.
const maxGraphDays = 36500

// securityHeaders apply to every response: the dashboard loads only its
// own files and can't be framed by another site.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; font-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

// uiRoutes serves the dashboard: index.html at "/" and files under /assets/.
func uiRoutes(mux *http.ServeMux, ui fs.FS) {
	if ui == nil {
		return
	}
	assets := http.FileServer(http.FS(ui))
	mux.Handle("GET /assets/", assets)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		data, err := fs.ReadFile(ui, "index.html")
		if err != nil {
			http.Error(w, "dashboard missing from this build", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(data)
	})
}

func (srv *Server) projects(w http.ResponseWriter, r *http.Request) {
	srv.catchUp(r)
	ps, err := srv.store.ListProjects(r.Context(), store.LocalUserID)
	if err != nil {
		srv.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"projects": ps})
}

type preview struct {
	Tool   string `json:"tool"`
	Text   string `json:"text"`
	Chars  int    `json:"chars"`
	Tokens int    `json:"tokens"`
}

// project: GET /api/v1/project?key= — detail plus, for each tool, exactly
// what that tool would be given at its next session start.
func (srv *Server) project(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	if key == "" {
		writeError(w, http.StatusBadRequest, "key is required")
		return
	}
	srv.catchUp(r)
	d, err := srv.store.ProjectInfo(r.Context(), store.LocalUserID, key)
	if err != nil {
		srv.fail(w, r, err)
		return
	}
	tools, err := srv.store.ProjectTools(r.Context(), store.LocalUserID, key)
	if err != nil {
		srv.fail(w, r, err)
		return
	}
	previews := []preview{}
	for _, tool := range tools {
		text, err := srv.store.Resume(r.Context(), store.LocalUserID, store.ResumeOptions{
			Project: key, Tool: tool, Uncommitted: gitinfo.Uncommitted, Describe: filedesc.Describe,
		})
		if err != nil {
			srv.fail(w, r, err)
			return
		}
		previews = append(previews, preview{Tool: tool, Text: text, Chars: len(text), Tokens: (len(text) + charsPerToken - 1) / charsPerToken})
	}
	writeJSON(w, http.StatusOK, map[string]any{"project": d, "previews": previews})
}

type sharingIn struct {
	Key    string `json:"key"`
	Shared bool   `json:"shared"`
}

func (srv *Server) setSharing(w http.ResponseWriter, r *http.Request) {
	var in sharingIn
	if !decode(w, r, &in) {
		return
	}
	if err := srv.store.SetShared(r.Context(), store.LocalUserID, in.Key, in.Shared); err != nil {
		srv.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, in)
}

// deleteProject: DELETE /api/v1/project?key=&private=1. With private=1
// the folder is made private first, so events still waiting in the spool
// are dropped instead of bringing the project back; if the delete then
// fails, the earlier settings are put back.
func (srv *Server) deleteProject(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	if key == "" {
		writeError(w, http.StatusBadRequest, "key is required")
		return
	}
	var before *settings.Settings
	if r.URL.Query().Get("private") == "1" {
		s, err := settings.Load(srv.store.Dir())
		if err != nil {
			writeError(w, http.StatusConflict, "The settings file couldn't be read, so the folder can't be made private; nothing was deleted. ("+err.Error()+")")
			return
		}
		if !s.IsIgnored(key) {
			next := s
			next.Ignored = append(append([]string{}, s.Ignored...), key)
			if err := settings.Save(srv.store.Dir(), next); err != nil {
				var ve *settings.ValidationError
				if errors.As(err, &ve) {
					writeError(w, http.StatusBadRequest, ve.Msg+"; nothing was deleted")
					return
				}
				srv.fail(w, r, err)
				return
			}
			before = &s
		}
	}
	srv.catchUp(r) // ingest waiting events now, so they go with the rest
	if err := srv.store.DeleteProject(r.Context(), store.LocalUserID, key); err != nil {
		if before != nil {
			if rerr := settings.Save(srv.store.Dir(), *before); rerr != nil {
				srv.log.Error("putting settings back after a failed project delete", "err", rerr)
			}
		}
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "project not found")
			return
		}
		srv.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// isPrivate reports whether a folder is one the user asked never to record.
// Unreadable settings count as private: the list can't be checked.
func (srv *Server) isPrivate(dir string) (bool, error) {
	s, err := settings.Load(srv.store.Dir())
	if err != nil {
		return true, nil
	}
	return s.IsIgnored(dir), nil
}

type settingsOut struct {
	settings.Settings
	Warning string `json:"warning,omitempty"`
}

// getSettings returns the settings. A broken settings file returns the
// defaults plus a warning, so the dashboard can still save over it.
func (srv *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	s, err := settings.Load(srv.store.Dir())
	out := settingsOut{Settings: s}
	if err != nil {
		out = settingsOut{Warning: "The settings file couldn't be read, so nothing is being recorded. Saving any setting here replaces it. (" + err.Error() + ")"}
	}
	if out.Ignored == nil {
		out.Ignored = []string{}
	}
	writeJSON(w, http.StatusOK, out)
}

func (srv *Server) putSettings(w http.ResponseWriter, r *http.Request) {
	var s settings.Settings
	if !decode(w, r, &s) {
		return
	}
	if err := settings.Save(srv.store.Dir(), s); err != nil {
		var ve *settings.ValidationError
		if errors.As(err, &ve) {
			writeError(w, http.StatusBadRequest, ve.Msg)
			return
		}
		srv.fail(w, r, err)
		return
	}
	srv.getSettings(w, r)
}

func (srv *Server) snapshots(w http.ResponseWriter, r *http.Request) {
	snaps, err := store.ListBackups(srv.store.Dir())
	if err != nil {
		srv.fail(w, r, err)
		return
	}
	if snaps == nil {
		snaps = []store.Snapshot{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"snapshots": snaps, "recovery": srv.store.Recovery()})
}

func (srv *Server) takeSnapshot(w http.ResponseWriter, r *http.Request) {
	snap, err := srv.store.Backup(r.Context())
	if err != nil {
		srv.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, snap)
}

// check runs the full consistency check on the live database.
func (srv *Server) check(w http.ResponseWriter, r *http.Request) {
	if err := store.Check(r.Context(), srv.store.Dir()); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "details": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

type toolStatus struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Connected bool   `json:"connected"`
	Where     string `json:"where"`
	Connect   string `json:"connect"` // command that connects it
}

func (srv *Server) tools(w http.ResponseWriter, r *http.Request) {
	path, err := claudecode.SettingsPath()
	if err != nil {
		srv.fail(w, r, err)
		return
	}
	hooksDir, err := copilot.ConnectedHooksDir(srv.store.Dir())
	if err != nil {
		srv.fail(w, r, err)
		return
	}
	agyHooks, err := antigravity.ConnectedHooksFile(srv.store.Dir())
	if err != nil {
		srv.fail(w, r, err)
		return
	}
	codexHooks, err := codex.ConnectedHooksFile(srv.store.Dir())
	if err != nil {
		srv.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tools": []toolStatus{{
		ID: claudecode.Tool, Name: "Claude Code", Connected: claudecode.Connected(path), Where: path,
		Connect: "leftoff connect " + claudecode.Tool,
	}, {
		ID: copilot.Tool, Name: "GitHub Copilot CLI", Connected: copilot.Connected(hooksDir), Where: hooksDir,
		Connect: "leftoff connect " + copilot.Tool,
	}, {
		ID: antigravity.Tool, Name: "Antigravity CLI", Connected: antigravity.Connected(agyHooks), Where: agyHooks,
		Connect: "leftoff connect " + antigravity.Tool,
	}, {
		ID: codex.Tool, Name: "OpenAI Codex CLI", Connected: codex.Connected(codexHooks), Where: codexHooks,
		Connect: "leftoff connect " + codex.Tool,
	}}})
}

// graph returns the memory graph: GET /api/v1/graph[?project=<key>][&days=<n>]
// (days=0 or missing means all time).
func (srv *Server) graph(w http.ResponseWriter, r *http.Request) {
	days, ok := intParam(w, r, "days", 0)
	if !ok {
		return
	}
	if days > maxGraphDays {
		writeError(w, http.StatusBadRequest, "days can be at most "+strconv.Itoa(maxGraphDays))
		return
	}
	srv.catchUp(r)
	q := store.GraphQuery{Project: r.URL.Query().Get("project")}
	if days > 0 {
		q.Since = time.Now().AddDate(0, 0, -days)
	}
	g, err := srv.store.MemoryGraph(r.Context(), store.LocalUserID, q)
	if err != nil {
		srv.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, g)
}

// meaningStatus reports search by meaning: whether it is on and how many
// notes are indexed. (Kept out of /settings, whose body is saved back.)
func (srv *Server) meaningStatus(w http.ResponseWriter, r *http.Request) {
	done, total, err := srv.store.VectorProgress(r.Context(), embed.ModelName)
	if err != nil {
		srv.fail(w, r, err)
		return
	}
	out := map[string]any{
		"enabled": meaning.Enabled(srv.store.Dir()), "indexed": done, "total": total,
		"model": embed.ModelName,
	}
	st := embed.CurrentStatus()
	out["loaded"], out["dir"] = st.Loaded, embed.Dir()
	if !st.Repaired.IsZero() {
		out["repaired_at"] = st.Repaired
	}
	if st.Err != nil {
		out["error"], out["error_at"], out["retry_at"] = st.Err.Error(), st.ErrAt, st.RetryAt
	}
	writeJSON(w, http.StatusOK, out)
}

// meaningRetry loads the search model now, even if a recent load failed,
// then answers like meaningStatus.
func (srv *Server) meaningRetry(w http.ResponseWriter, r *http.Request) {
	if meaning.Enabled(srv.store.Dir()) { // switched off: nothing to load
		if err := embed.Retry(); err != nil {
			srv.log.Error("search by meaning: loading the model failed", "err", err)
		}
	}
	srv.meaningStatus(w, r)
}
