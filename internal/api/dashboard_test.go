package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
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
