package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/arminmacx/leftoff-mem/internal/event"
	"github.com/arminmacx/leftoff-mem/internal/store"
)

func newDashboard(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	s, err := store.Open(context.Background(), store.Options{Dir: t.TempDir(), Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	ui := fstest.MapFS{"index.html": {Data: []byte("<!doctype html><title>leftoff</title>")}, "assets/app.js": {Data: []byte("//")}}
	return New(s, logger, "test", nil, ui).Handler(), s
}

func seed(t *testing.T, s *store.Store) {
	t.Helper()
	now := time.Now().UTC().Add(-time.Hour)
	ev := func(tool, sess, kind, text string, mins int) event.Event {
		return event.Event{Tool: tool, Session: sess, Project: "/p/app", Kind: kind, At: now.Add(time.Duration(mins) * time.Minute), Text: text}
	}
	if _, err := s.IngestBatch(context.Background(), store.LocalUserID, "b1", []event.Event{
		ev("claude-code", "c1", event.UserPrompt, "add caching", 0),
		ev("claude-code", "c1", event.AssistantMessage, "Added a small LRU cache in front of the database.", 1),
		ev("codex-cli", "x1", event.UserPrompt, "fix the build", 2),
		ev("codex-cli", "x1", event.AssistantMessage, "Fixed the build by pinning the linker version.", 3),
	}, 0); err != nil {
		t.Fatal(err)
	}
}

func TestDashboardServedWithStrictHeaders(t *testing.T) {
	h, _ := newDashboard(t)
	w := do(t, h, "GET", "/", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "<title>leftoff</title>") {
		t.Fatalf("index: %d %s", w.Code, w.Body)
	}
	csp := w.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "default-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") || strings.Contains(csp, "unsafe") {
		t.Fatalf("csp %q", csp)
	}
	if w := do(t, h, "GET", "/assets/app.js", ""); w.Code != 200 {
		t.Fatalf("asset: %d", w.Code)
	}
	if w := do(t, h, "GET", "/api/v1/health", ""); w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("security headers missing on API responses")
	}
}

func TestProjectsDetailAndSharing(t *testing.T) {
	h, s := newDashboard(t)
	seed(t, s)
	w := do(t, h, "GET", "/api/v1/projects", "")
	var list struct {
		Projects []store.ProjectSummary `json:"projects"`
	}
	json.Unmarshal(w.Body.Bytes(), &list)
	if len(list.Projects) != 1 || list.Projects[0].Notes != 2 || len(list.Projects[0].Tools) != 2 || list.Projects[0].Shared {
		t.Fatalf("projects %s", w.Body)
	}

	w = do(t, h, "GET", "/api/v1/project?key=/p/app", "")
	var detail struct {
		Project  store.ProjectDetail `json:"project"`
		Previews []preview           `json:"previews"`
	}
	json.Unmarshal(w.Body.Bytes(), &detail)
	if w.Code != 200 || len(detail.Previews) != 2 || detail.Project.TypeCounts["progress"] != 2 || len(detail.Project.Recent) != 2 {
		t.Fatalf("detail %d %s", w.Code, w.Body)
	}
	for _, p := range detail.Previews {
		if p.Tokens == 0 || p.Chars != len(p.Text) {
			t.Fatalf("preview %+v", p)
		}
		if p.Tool == "claude-code" && strings.Contains(p.Text, "pinning the linker") {
			t.Fatal("codex note leaked into claude-code's card while sharing is off")
		}
	}
	// Search as claude-code sees only its own notes.
	if w := do(t, h, "GET", "/api/v1/search?project=/p/app&tool=claude-code", ""); strings.Contains(w.Body.String(), "linker") {
		t.Fatal("search crossed tools while sharing is off")
	}

	if w := do(t, h, "PATCH", "/api/v1/project", `{"key":"/p/app","shared":true}`); w.Code != 200 {
		t.Fatalf("share: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "GET", "/api/v1/search?project=/p/app&tool=claude-code", ""); !strings.Contains(w.Body.String(), "linker") {
		t.Fatal("sharing on, but claude-code doesn't see codex's note")
	}
	card, _ := s.Resume(context.Background(), store.LocalUserID, store.ResumeOptions{Project: "/p/app", Tool: "claude-code", CurrentSession: "new"})
	if !strings.Contains(card, "shared between tools") || !strings.Contains(card, "in codex-cli") || strings.Contains(card, "Also here") {
		t.Fatalf("shared card:\n%s", card)
	}
	if w := do(t, h, "PATCH", "/api/v1/project", `{"key":"/nope","shared":true}`); w.Code != 404 {
		t.Fatalf("unknown project: %d", w.Code)
	}
	if w := do(t, h, "GET", "/api/v1/project?key=/nope", ""); w.Code != 404 {
		t.Fatalf("unknown project detail: %d", w.Code)
	}
}

func TestSettingsSnapshotsCheckTools(t *testing.T) {
	h, _ := newDashboard(t)
	if w := do(t, h, "PUT", "/api/v1/settings", `{"hide_saved_line":true,"ignored_projects":["/home/u/secret/"]}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"/home/u/secret"`) {
		t.Fatalf("put settings: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "GET", "/api/v1/settings", ""); !strings.Contains(w.Body.String(), `"hide_saved_line":true`) {
		t.Fatalf("get settings: %s", w.Body)
	}
	if w := do(t, h, "PUT", "/api/v1/settings", `{"ignored_projects":["relative"]}`); w.Code != 400 {
		t.Fatalf("bad folder accepted: %d", w.Code)
	}
	if w := do(t, h, "POST", "/api/v1/snapshots", `{}`); w.Code != 201 {
		t.Fatalf("snapshot: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "GET", "/api/v1/snapshots", ""); !strings.Contains(w.Body.String(), `"snapshots":[{`) {
		t.Fatalf("snapshots: %s", w.Body)
	}
	if w := do(t, h, "POST", "/api/v1/check", `{}`); !strings.Contains(w.Body.String(), `"ok":true`) {
		t.Fatalf("check: %s", w.Body)
	}
	if w := do(t, h, "GET", "/api/v1/tools", ""); !strings.Contains(w.Body.String(), `"id":"claude-code"`) {
		t.Fatalf("tools: %s", w.Body)
	}
}

func TestPrivateFoldersAtEveryEntry(t *testing.T) {
	h, s := newDashboard(t)
	seed(t, s)
	if w := do(t, h, "PUT", "/api/v1/settings", `{"ignored_projects":["/p/app"]}`); w.Code != 200 {
		t.Fatalf("settings: %d", w.Code)
	}
	if w := do(t, h, "POST", "/api/v1/notes", `{"project":"/p/app/sub","tool":"t","type":"note","title":"x","source":"explicit"}`); w.Code != http.StatusForbidden {
		t.Fatalf("note saved in a private folder: %d", w.Code)
	}
	if w := do(t, h, "GET", "/api/v1/resume?project=/p/app&tool=claude-code", ""); !strings.Contains(w.Body.String(), `"text":""`) {
		t.Fatalf("resume served for a private folder: %s", w.Body)
	}
	// A broken settings file: treated as private everywhere, page still loads.
	os.WriteFile(filepath.Join(s.Dir(), "settings.json"), []byte("{broken"), 0o600)
	if w := do(t, h, "POST", "/api/v1/notes", `{"project":"/other","tool":"t","type":"note","title":"x","source":"explicit"}`); w.Code != http.StatusForbidden {
		t.Fatalf("note saved while settings were unreadable: %d", w.Code)
	}
	w := do(t, h, "GET", "/api/v1/settings", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "couldn't be read") {
		t.Fatalf("settings page with broken file: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "PUT", "/api/v1/settings", `{"ignored_projects":[]}`); w.Code != 200 {
		t.Fatalf("saving over a broken file: %d", w.Code)
	}
}

func TestSearchOffsetAndProjectOrder(t *testing.T) {
	h, s := newDashboard(t)
	for i := 0; i < 5; i++ {
		s.CreateNote(context.Background(), store.LocalUserID, store.NewNote{Project: "/old", Tool: "t", Type: "note", Title: "n" + string(rune('a'+i)), Source: store.SourceExplicit})
	}
	s.CreateNote(context.Background(), store.LocalUserID, store.NewNote{Project: "/new", Tool: "t", Type: "note", Title: "fresh", Source: store.SourceExplicit})
	var page struct {
		Results []store.SearchHit `json:"results"`
	}
	json.Unmarshal(do(t, h, "GET", "/api/v1/search?project=/old&limit=3&offset=3", "").Body.Bytes(), &page)
	if len(page.Results) != 2 {
		t.Fatalf("second page: %d", len(page.Results))
	}
	if w := do(t, h, "GET", "/api/v1/search?offset=-1", ""); w.Code != 400 {
		t.Fatalf("negative offset: %d", w.Code)
	}
	var list struct {
		Projects []store.ProjectSummary `json:"projects"`
	}
	json.Unmarshal(do(t, h, "GET", "/api/v1/projects", "").Body.Bytes(), &list)
	if len(list.Projects) != 2 || list.Projects[0].Key != "/new" {
		t.Fatalf("newest project not first: %+v", list.Projects)
	}
}

func TestGraphEndpoint(t *testing.T) {
	h, s := newDashboard(t)
	seed(t, s)
	w := do(t, h, "GET", "/api/v1/graph", "")
	var g store.Graph
	if err := json.Unmarshal(w.Body.Bytes(), &g); w.Code != 200 || err != nil {
		t.Fatalf("graph: %d %v %s", w.Code, err, w.Body)
	}
	if len(g.Nodes) == 0 || len(g.Edges) == 0 {
		t.Fatalf("empty graph from seeded data: %s", w.Body)
	}
	if w := do(t, h, "GET", "/api/v1/graph?project=/p/app&days=7", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"kind":"project"`) {
		t.Fatalf("one project, last week: %d %s", w.Code, w.Body)
	}
	for _, bad := range []string{"days=x", "days=-1", "days=1000000000000"} {
		if w := do(t, h, "GET", "/api/v1/graph?"+bad, ""); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", bad, w.Code)
		}
	}
}
