package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/arminmacx/leftoff/internal/codemap"
	"github.com/arminmacx/leftoff/internal/settings"
	"github.com/arminmacx/leftoff/internal/store"
)

// How much one code answer for the dashboard holds.
const (
	codeFindLimit   = 60
	codeTopLimit    = 30
	codeUseLimit    = 40
	codeChangeLimit = 10
	codeCountLimit  = 100000 // callers counted for the totals (all of them, in practice)
)

// codeRoutes serves this computer's code map to the dashboard (SPEC.md,
// code map design): read only, local and paired modes; a leftoff server
// has no code, so it doesn't serve these.
func codeRoutes(mux *http.ServeMux, dataDir string, logger *slog.Logger) {
	c := &codeAPI{dir: dataDir, log: logger}
	mux.HandleFunc("GET /api/v1/code/status", c.status)
	mux.HandleFunc("GET /api/v1/code/find", c.find)
	mux.HandleFunc("GET /api/v1/code/symbol", c.symbol)
}

type codeAPI struct {
	dir string
	log *slog.Logger
}

// open opens the code map for a project, unless the project is private
// (then a private project's code map is dropped) or none exists yet.
func (c *codeAPI) open(ctx context.Context, w http.ResponseWriter, project string) (*codemap.DB, string, bool) {
	if project == "" {
		writeError(w, http.StatusBadRequest, "project is required")
		return nil, "", false
	}
	key := store.NormalizeProject(project)
	prefs, err := settings.LoadWithServer(c.dir)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "settings unreadable: "+err.Error())
		return nil, "", false
	}
	if _, err := os.Stat(filepath.Join(c.dir, codemap.FileName)); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"state": "", "private": prefs.IsIgnored(key)})
		return nil, "", false
	}
	if prefs.IsIgnored(key) {
		if err := codemap.Forget(ctx, c.dir, key); err != nil {
			c.log.Warn("dropping a private folder's code map", "err", err)
		}
		writeJSON(w, http.StatusOK, map[string]any{"state": "", "private": true})
		return nil, "", false
	}
	db, err := codemap.Open(ctx, c.dir)
	if errors.Is(err, codemap.ErrNewer) {
		writeError(w, http.StatusServiceUnavailable, "the code map was written by a newer leftoff than this helper runs: restart leftoff")
		return nil, "", false
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return nil, "", false
	}
	return db, key, true
}

type codeSym struct {
	Kind      string `json:"kind"`
	Qname     string `json:"qname"`
	Path      string `json:"path"`
	Start     int    `json:"start"`
	End       int    `json:"end"`
	Signature string `json:"signature,omitempty"`
	Doc       string `json:"doc,omitempty"`
	Sure      int    `json:"sure,omitempty"`  // callers written or worked out (most called)
	Total     int    `json:"total,omitempty"` // all callers (most called)
}

func toCodeSym(s codemap.Sym, detail bool) codeSym {
	o := codeSym{Kind: s.Kind, Qname: s.Qname, Path: s.Path, Start: s.Start, End: s.End}
	if detail {
		o.Signature, o.Doc = s.Signature, s.Doc
	}
	return o
}

// status: GET /api/v1/code/status?project=
func (c *codeAPI) status(w http.ResponseWriter, r *http.Request) {
	db, key, ok := c.open(r.Context(), w, r.URL.Query().Get("project"))
	if !ok {
		return
	}
	defer db.Close()
	st, err := db.ProjectStatus(r.Context(), key)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := map[string]any{"state": st.State, "done": st.Done, "total": st.Total, "files": st.Files, "symbols": st.Symbols,
		"error_files": st.ErrorFiles, "skipped": st.Skipped}
	if !st.IndexedAt.IsZero() {
		out["indexed_at"] = st.IndexedAt.UTC().Format(time.RFC3339)
	}
	writeJSON(w, http.StatusOK, out)
}

// codeKinds are the definitions each of the dashboard's kind chips shows;
// a Python constant is a module variable.
var codeKinds = map[string][]string{
	"function": {"function"},
	"method":   {"method"},
	"types":    {"struct", "interface", "type", "class", "enum", "trait"},
	"const":    {"const", "var"},
}

// find: GET /api/v1/code/find?project=&q=&kind= — definitions of kind (a
// chip: function, method, types, const; none: any) whose name holds q;
// with no q, the most called of them (sure callers only), and for one kind
// then the rest in file order (constants aren't called; Go types rarely are).
func (c *codeAPI) find(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	db, key, ok := c.open(r.Context(), w, q.Get("project"))
	if !ok {
		return
	}
	defer db.Close()
	kinds := codeKinds[q.Get("kind")]
	out := []codeSym{}
	if q.Get("q") == "" {
		top, err := db.TopCalled(r.Context(), key, kinds, codeTopLimit)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		listed := map[int64]bool{}
		for _, t := range top {
			s := toCodeSym(t.Sym, false)
			s.Sure, s.Total = t.Sure, t.Total
			out = append(out, s)
			listed[t.ID] = true
		}
		if len(out) < codeTopLimit && kinds != nil { // a kind chip lists all of its kind; "all" stays the most called
			rest, err := db.Search(r.Context(), key, "", kinds, codeTopLimit+len(listed))
			if err != nil {
				writeError(w, http.StatusInternalServerError, err.Error())
				return
			}
			for _, s := range rest {
				if !listed[s.ID] && len(out) < codeTopLimit {
					out = append(out, toCodeSym(s, false))
				}
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"list": "top", "items": out})
		return
	}
	syms, err := db.Search(r.Context(), key, q.Get("q"), kinds, codeFindLimit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	for _, s := range syms {
		out = append(out, toCodeSym(s, false))
	}
	writeJSON(w, http.StatusOK, map[string]any{"list": "found", "items": out})
}

// symbol: GET /api/v1/code/symbol?project=&path=&qname=&line= — one
// definition (line tells same-named ones in a file apart; optional) with
// what's inside it, its callers, its calls and its changes.
func (c *codeAPI) symbol(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	db, key, ok := c.open(r.Context(), w, q.Get("project"))
	if !ok {
		return
	}
	defer db.Close()
	ctx := r.Context()
	line, _ := strconv.Atoi(q.Get("line")) // 0: the first
	found, ok, err := db.At(ctx, key, q.Get("path"), q.Get("qname"), line)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "not in the code map (the file may have changed)")
		return
	}
	s := &found
	type use struct {
		Path      string   `json:"path"`
		Line      int      `json:"line"`
		In        string   `json:"in,omitempty"`
		Certainty string   `json:"certainty"`
		Target    *codeSym `json:"target,omitempty"`
	}
	out := map[string]any{"symbol": toCodeSym(*s, true)}
	members, err := db.Members(ctx, *s)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	ms := []codeSym{}
	for _, m := range members {
		ms = append(ms, toCodeSym(m, false))
	}
	out["members"] = ms
	callers, total, err := db.Callers(ctx, key, *s, codeCountLimit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	cs, maybe, from := []use{}, 0, map[string]bool{}
	for _, u := range callers {
		if len(cs) < codeUseLimit {
			cs = append(cs, use{Path: u.Path, Line: u.Line, In: u.In, Certainty: u.Certainty})
		}
		if u.Certainty == codemap.Unclear {
			maybe++
		}
		from[u.Path+"|"+u.In] = true // the same function calling it twice is one caller on the board
	}
	out["callers"], out["callers_total"], out["callers_maybe"], out["callers_from"] = cs, total, maybe, len(from)
	calls, vague, outside, err := db.Calls(ctx, key, *s)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	ts := []use{}
	for _, u := range calls {
		t := toCodeSym(*u.Target, false)
		ts = append(ts, use{Path: u.Path, Line: u.Line, Certainty: u.Certainty, Target: &t})
	}
	out["calls"], out["vague"], out["outside"] = ts, nonNil(vague), nonNil(outside)
	changes, err := db.ChangesOf(ctx, key, s.Path, s.Qname, codeChangeLimit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	ch := []map[string]string{}
	for _, c := range changes {
		ch = append(ch, map[string]string{"change": c.Change, "tool": c.Tool, "session": c.Session, "at": c.At.UTC().Format(time.RFC3339)})
	}
	out["changes"] = ch
	writeJSON(w, http.StatusOK, out)
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
