package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/arminmacx/leftoff-mem/internal/store"
)

func newTestServer(t *testing.T) http.Handler {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	s, err := store.Open(context.Background(), store.Options{Dir: t.TempDir(), Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return New(s, logger, "test", nil, nil).Handler()
}

func do(t *testing.T, h http.Handler, method, target, body string, mutate ...func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(method, target, nil)
	}
	r.Host = "127.0.0.1:47474"
	for _, m := range mutate {
		m(r)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestNotesRoundTrip(t *testing.T) {
	h := newTestServer(t)
	w := do(t, h, "POST", "/api/v1/notes",
		`{"project":"/p","tool":"t","type":"bugfix","title":"Fix login loop","body":"b","files":["a.go"],"source":"explicit"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var n store.Note
	json.Unmarshal(w.Body.Bytes(), &n)

	if w := do(t, h, "GET", "/api/v1/notes/"+itoa(n.ID), ""); w.Code != 200 || !strings.Contains(w.Body.String(), "Fix login loop") {
		t.Fatalf("get: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "GET", "/api/v1/notes?ids="+itoa(n.ID)+",999", ""); w.Code != 200 || strings.Count(w.Body.String(), `"id"`) != 1 {
		t.Fatalf("batch get: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "GET", "/api/v1/search?q=login", ""); w.Code != 200 || !strings.Contains(w.Body.String(), "Fix login loop") {
		t.Fatalf("search: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "PATCH", "/api/v1/notes/"+itoa(n.ID), `{"title":"Fix sign-in loop"}`); w.Code != 200 || !strings.Contains(w.Body.String(), "sign-in") {
		t.Fatalf("update: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "DELETE", "/api/v1/notes/"+itoa(n.ID), ""); w.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "GET", "/api/v1/notes/"+itoa(n.ID), ""); w.Code != http.StatusNotFound {
		t.Fatalf("get deleted: %d", w.Code)
	}
}

func TestBadInput(t *testing.T) {
	h := newTestServer(t)
	cases := []struct {
		method, target, body string
		want                 int
	}{
		{"POST", "/api/v1/notes", `{"project":"/p","tool":"t","type":"nope","title":"x","source":"explicit"}`, 400},
		{"POST", "/api/v1/notes", `{"unknown":1}`, 400},
		{"POST", "/api/v1/notes", `not json`, 400},
		{"GET", "/api/v1/notes/abc", "", 400},
		{"GET", "/api/v1/notes", "", 400},
		{"GET", "/api/v1/notes?ids=1,x", "", 400},
		{"GET", "/api/v1/search?limit=-1", "", 400},
		{"GET", "/api/v1/search?type=nope", "", 400},
		{"PATCH", "/api/v1/notes/1", `{}`, 400},
		{"POST", "/api/v1/notes", `{"project":"/p","tool":"t","type":"note","title":"a","source":"explicit"}{"title":"b"}`, 400},
		{"POST", "/api/v1/notes", `{"project":"/p","tool":"t","type":"note","title":"a","source":"explicit"} junk`, 400},
	}
	for _, c := range cases {
		if w := do(t, h, c.method, c.target, c.body); w.Code != c.want {
			t.Errorf("%s %s %s: got %d want %d (%s)", c.method, c.target, c.body, w.Code, c.want, w.Body)
		}
	}
	big := `{"title":"` + strings.Repeat("a", MaxBodyBytes) + `"}`
	if w := do(t, h, "POST", "/api/v1/notes", big); w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized body: got %d", w.Code)
	}
}

func TestWebPagesCannotReachAPI(t *testing.T) {
	h := newTestServer(t)
	// DNS rebinding: a site resolving its own name to 127.0.0.1.
	if w := do(t, h, "GET", "/api/v1/search", "", func(r *http.Request) { r.Host = "evil.example:47474" }); w.Code != 403 {
		t.Errorf("foreign Host: got %d", w.Code)
	}
	// Cross-site fetch from a page on another origin.
	if w := do(t, h, "GET", "/api/v1/search", "", func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }); w.Code != 403 {
		t.Errorf("foreign Origin: got %d", w.Code)
	}
	// Plain HTML form post (no JSON content type).
	if w := do(t, h, "POST", "/api/v1/notes", "", func(r *http.Request) {
		r.Body = io.NopCloser(strings.NewReader("title=x"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}); w.Code != http.StatusUnsupportedMediaType {
		t.Errorf("form post: got %d", w.Code)
	}
	// Same-origin page and IPv6 loopback are fine.
	if w := do(t, h, "GET", "/api/v1/health", "", func(r *http.Request) { r.Header.Set("Origin", "http://127.0.0.1:47474") }); w.Code != 200 {
		t.Errorf("same origin: got %d", w.Code)
	}
	if w := do(t, h, "GET", "/api/v1/health", "", func(r *http.Request) { r.Host = "[::1]:47474" }); w.Code != 200 {
		t.Errorf("IPv6 loopback: got %d", w.Code)
	}
}

func TestHealth(t *testing.T) {
	h := newTestServer(t)
	w := do(t, h, "GET", "/api/v1/health", "")
	if w.Code != 200 {
		t.Fatalf("health: %d", w.Code)
	}
	var body healthBody
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Status != "ok" || body.Schema != store.SchemaVersion() {
		t.Fatalf("health body %s (%v)", w.Body, err)
	}
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
