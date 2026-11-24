package ingest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/arminmacx/leftoff-mem/internal/event"
	"github.com/arminmacx/leftoff-mem/internal/remote"
	"github.com/arminmacx/leftoff-mem/internal/settings"
	"github.com/arminmacx/leftoff-mem/internal/spool"
	"github.com/arminmacx/leftoff-mem/internal/tlscert"
)

// fakeServer answers POST /api/v1/batches with status and records what it got.
type fakeServer struct {
	mu     sync.Mutex
	status int
	got    [][]event.Event
}

func (f *fakeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/v1/settings" {
		w.Write([]byte(`{"ignored_projects":["/server-private"]}`))
		return
	}
	var in struct {
		Events []event.Event `json:"events"`
	}
	json.NewDecoder(r.Body).Decode(&in)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, in.Events)
	w.WriteHeader(f.status)
	w.Write([]byte(`{"error":"x","events":1,"notes":[]}`))
}

func (f *fakeServer) set(status int) { f.mu.Lock(); f.status = status; f.mu.Unlock() }
func (f *fakeServer) calls() int     { f.mu.Lock(); defer f.mu.Unlock(); return len(f.got) }

func files(t *testing.T, dir, sub string) int {
	entries, err := os.ReadDir(filepath.Join(dir, "spool", sub))
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

func TestRemoteSendingWaitsRetriesAndFilters(t *testing.T) {
	ctx := context.Background()
	fake := &fakeServer{status: http.StatusServiceUnavailable}
	srv := httptest.NewTLSServer(fake)
	defer srv.Close()
	rc, err := remote.New(remote.Config{URL: srv.URL, Fingerprint: tlscert.Fingerprint(srv.Certificate().Raw), DeviceKey: "lo_k"})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	sp, _ := spool.Open(dir)
	settings.Save(dir, settings.Settings{Ignored: []string{"/secret"}})
	in := NewRemote(rc, dir, sp, quiet(), 24*time.Hour)
	if err := in.Startup(ctx); err != nil {
		t.Fatal(err)
	}

	// Server down: the batch stays waiting, and the next round doesn't hammer it.
	ev := turn("s1", "Moved the cache into its own package")
	secret := event.Event{Tool: "claude-code", Session: "s9", Project: "/secret/app", Kind: event.UserPrompt, At: time.Now().UTC(), Text: "private"}
	serverSecret := event.Event{Tool: "claude-code", Session: "s8", Project: "/server-private/x", Kind: event.UserPrompt, At: time.Now().UTC(), Text: "private there"}
	sp.Append(ctx, append(ev, secret, serverSecret)...)
	if err := in.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if files(t, dir, "pending") != 1 || files(t, dir, "done") != 0 || fake.calls() != 1 {
		t.Fatalf("down: pending %d done %d calls %d", files(t, dir, "pending"), files(t, dir, "done"), fake.calls())
	}
	in.Drain(ctx)
	if fake.calls() != 1 {
		t.Fatalf("retried before RemoteRetryEvery: %d calls", fake.calls())
	}

	// Back up: the waiting batch is sent and only then marked done.
	fake.set(http.StatusOK)
	in.retryAt.Store(0)
	if err := in.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if files(t, dir, "pending") != 0 || files(t, dir, "done") != 1 {
		t.Fatalf("after recovery: pending %d done %d", files(t, dir, "pending"), files(t, dir, "done"))
	}
	for _, sent := range fake.got {
		for _, e := range sent {
			if e.Project == "/secret/app" || e.Project == "/server-private/x" {
				t.Fatalf("an event from a private folder left this computer: %s", e.Project)
			}
		}
	}

	// A batch the server refuses as unusable doesn't block the rest.
	fake.set(http.StatusBadRequest)
	sp.Append(ctx, turn("s2", "Second turn")...)
	if err := in.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if files(t, dir, "pending") != 0 || files(t, dir, "done") != 2 {
		t.Fatalf("rejected batch: pending %d done %d", files(t, dir, "pending"), files(t, dir, "done"))
	}

	// A removed device keeps its batches and pauses.
	fake.set(http.StatusUnauthorized)
	sp.Append(ctx, turn("s3", "Third turn")...)
	in.Drain(ctx)
	if files(t, dir, "pending") != 1 || !in.Offline() {
		t.Fatalf("unauthorized: pending %d", files(t, dir, "pending"))
	}
}

func TestReadsNeverWaitForARunningSend(t *testing.T) {
	srv := httptest.NewTLSServer(&fakeServer{status: http.StatusOK})
	defer srv.Close()
	rc, _ := remote.New(remote.Config{URL: srv.URL, Fingerprint: tlscert.Fingerprint(srv.Certificate().Raw), DeviceKey: "lo_k"})
	dir := t.TempDir()
	sp, _ := spool.Open(dir)
	in := NewRemote(rc, dir, sp, quiet(), time.Hour)
	in.mu.Lock() // a long upload in progress
	start := time.Now()
	if err := in.DrainForRead(context.Background()); err != nil {
		t.Fatal(err)
	}
	in.mu.Unlock()
	if d := time.Since(start); d > 100*time.Millisecond {
		t.Fatalf("read waited %v for a running send", d)
	}
	if p, _ := in.Private("/server-private/y"); p {
		t.Fatal("server folders known before they were read")
	}
}
