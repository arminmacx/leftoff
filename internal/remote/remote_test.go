package remote_test

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/arminmacx/leftoff/internal/api"
	"github.com/arminmacx/leftoff/internal/event"
	"github.com/arminmacx/leftoff/internal/pairing"
	"github.com/arminmacx/leftoff/internal/remote"
	"github.com/arminmacx/leftoff/internal/settings"
	"github.com/arminmacx/leftoff/internal/store"
	"github.com/arminmacx/leftoff/internal/tlscert"
)

// server starts the real server-mode API over TLS with leftoff's own
// certificate and returns its first pairing code.
func server(t *testing.T) (*httptest.Server, *store.Store, pairing.Code) {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	dir := t.TempDir()
	s, err := store.Open(context.Background(), store.Options{Dir: dir, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	cert, _, err := tlscert.LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}
	fp := tlscert.Fingerprint(cert.Certificate[0])
	srv := httptest.NewUnstartedServer(api.New(s, logger, "test", nil, nil).WithServerMode(fp).Handler())
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	insecure := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	res, err := insecure.Get(srv.URL + "/api/v1/server")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var info struct {
		PairingCode string `json:"pairing_code"`
	}
	json.NewDecoder(res.Body).Decode(&info)
	code, err := pairing.Decode(info.PairingCode)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(code.URL, "https://127.0.0.1:") {
		t.Fatalf("code URL %s", code.URL)
	}
	return srv, s, code
}

func TestPairSendAndRelay(t *testing.T) {
	_, s, code := server(t)
	ctx := context.Background()
	cfg, admin, err := remote.Pair(ctx, code, "laptop")
	if err != nil || admin == nil || cfg.DeviceKey == "" || cfg.Device != "laptop" {
		t.Fatalf("pair: %+v %+v %v", cfg, admin, err)
	}
	if _, _, err := remote.Pair(ctx, code, "again"); err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("second claim: %v", err)
	}
	wrong := code
	wrong.Fingerprint = strings.Repeat("0", 64)
	if _, _, err := remote.Pair(ctx, wrong, "x"); err == nil || !strings.Contains(err.Error(), "not the paired one") {
		t.Fatalf("wrong fingerprint: %v", err)
	}

	dir := t.TempDir()
	if err := remote.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	back, ok, err := remote.Load(dir)
	if !ok || err != nil || back.DeviceKey != cfg.DeviceKey {
		t.Fatalf("load: %+v %v %v", back, ok, err)
	}
	rc, err := remote.New(back)
	if err != nil {
		t.Fatal(err)
	}

	// A batch reaches the server's store.
	at := time.Now().UTC().Add(-time.Minute)
	evs := []event.Event{
		{V: 1, Tool: "claude-code", Session: "s1", Project: "/w/app", Kind: event.UserPrompt, At: at, Text: "move the cache", Turn: "t1"},
		{V: 1, Tool: "claude-code", Session: "s1", Project: "/w/app", Kind: event.FileEdit, At: at.Add(time.Second), Path: "/w/app/cache.go", Turn: "t1"},
		{V: 1, Tool: "claude-code", Session: "s1", Project: "/w/app", Kind: event.AssistantMessage, At: at.Add(2 * time.Second), Text: "Moved the cache into its own package.", Turn: "t1"},
	}
	res, err := rc.SendBatch(ctx, "b1.jsonl", evs, 0)
	if err != nil || res.Events != 3 || len(res.Notes) != 1 {
		t.Fatalf("send: %+v %v", res, err)
	}
	if again, _ := rc.SendBatch(ctx, "b1.jsonl", evs, 0); !again.AlreadyDone {
		t.Fatal("resent batch stored twice")
	}

	// The local relay answers health itself and forwards reads with the key.
	src := &fakeSource{dir: dir}
	relay := httptest.NewServer(api.Relay(rc, src, dir, "test", func() {}, slog.New(slog.NewTextHandler(io.Discard, nil))))
	defer relay.Close()
	get := func(path string) (int, string) {
		req, _ := http.NewRequest("GET", relay.URL+path, nil)
		req.Host = "127.0.0.1:47474"
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r.StatusCode, string(b)
	}
	if st, body := get("/api/v1/health"); st != 200 || !strings.Contains(body, `"mode":"device"`) {
		t.Fatalf("health: %d %s", st, body)
	}
	if st, body := get("/api/v1/resume?project=/w/app&tool=claude-code&session=new"); st != 200 || !strings.Contains(body, "Moved the cache") || src.drained != 0 {
		t.Fatalf("resume via relay (sends nothing first): %d %s (drained %d)", st, body, src.drained)
	}
	if st, body := get("/api/v1/search?q=cache"); st != 200 || !strings.Contains(body, "Moved the cache") || src.drained == 0 {
		t.Fatalf("search via relay (sends waiting events first): %d %s", st, body)
	}
	// Saving honours this computer's private folders before anything leaves it.
	settings.Save(dir, settings.Settings{Ignored: []string{"/w/secret"}})
	post := func(project string) int {
		req, _ := http.NewRequest("POST", relay.URL+"/api/v1/notes", strings.NewReader(`{"project":"`+project+`","tool":"claude-code","type":"note","title":"x","source":"explicit"}`))
		req.Host = "127.0.0.1:47474"
		req.Header.Set("Content-Type", "application/json")
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	if st := post("/w/secret"); st != http.StatusForbidden {
		t.Fatalf("private save: %d", st)
	}
	if st := post("/w/app"); st != http.StatusCreated {
		t.Fatalf("save via relay: %d", st)
	}

	// Server known to be down: reads answer at once, nothing is sent first.
	src.offline = true
	before := src.drained
	if st, body := get("/api/v1/search?q=cache"); st != http.StatusBadGateway || src.drained != before || !strings.Contains(body, "can't be reached") {
		t.Fatalf("offline read: %d %s", st, body)
	}
	// …but a new session still gets the last card, marked as a saved copy.
	if st, body := get("/api/v1/resume?project=/w/app&tool=claude-code&session=new"); st != 200 || !strings.Contains(body, "saved just now") || !strings.Contains(body, "Moved the cache") {
		t.Fatalf("saved card while offline: %d %s", st, body)
	}
	if st, _ := get("/api/v1/resume?project=/w/other&tool=claude-code&session=new"); st != http.StatusBadGateway {
		t.Fatalf("no saved card for another project: %d", st)
	}
	// A program opening the connection is named, in reads and in the card.
	src.why = &tlscert.MismatchError{Got: "b3", Want: "1f"}
	if _, body := get("/api/v1/search?q=cache"); !strings.Contains(body, "another program on this computer") || !strings.Contains(body, "captured events wait here") {
		t.Fatalf("intercepted read: %s", body)
	}
	if _, body := get("/api/v1/resume?project=/w/app&tool=claude-code&session=new"); !strings.Contains(body, `"text":"Status: another program on this computer`) || !strings.Contains(body, "Moved the cache") {
		t.Fatalf("intercepted card: %s", body)
	}
	src.why = nil
	// A folder made private afterwards never shows its saved card.
	settings.Save(dir, settings.Settings{Ignored: []string{"/w/secret", "/w/app"}})
	if st, body := get("/api/v1/resume?project=/w/app&tool=claude-code&session=new"); st != http.StatusOK || !strings.Contains(body, `"private":true`) || strings.Contains(body, "Moved the cache") {
		t.Fatalf("private folder's saved card shown: %d %s", st, body)
	}
	settings.Save(dir, settings.Settings{Ignored: []string{"/w/secret"}})
	src.offline = false

	// A batch over the size limit goes in parts, each saved once.
	big := strings.Repeat("x", 256<<10)
	var many []event.Event
	for i := 0; i < remote.MaxBatchBytes/len(big)+4; i++ {
		many = append(many, event.Event{V: 1, Tool: "claude-code", Session: "s2", Project: "/w/app", Kind: event.UserPrompt, At: at, Text: big})
	}
	if res, err := rc.SendBatch(ctx, "big.jsonl", many, 0); err != nil || res.Events != len(many) {
		t.Fatalf("big batch: %+v %v", res, err)
	}
	if res, _ := rc.SendBatch(ctx, "big.jsonl", many, 0); !res.AlreadyDone {
		t.Fatal("big batch parts stored twice")
	}

	// The server's private folders can be read by a device.
	if f, err := rc.PrivateFolders(ctx); err != nil || f == nil {
		t.Fatalf("private folders: %v %v", f, err)
	}

	// A removed device: the server stops accepting it.
	devs, _ := s.ListDevices(ctx)
	for _, d := range devs {
		s.RevokeDevice(ctx, d.ID)
	}
	if _, err := rc.SendBatch(ctx, "b2.jsonl", evs, 0); !remote.Unauthorized(err) || remote.Rejected(err) {
		t.Fatalf("revoked device: %v", err)
	}
}

type fakeSource struct {
	dir     string
	drained int
	offline bool
	why     error
}

func (f *fakeSource) DrainForRead(context.Context) error { f.drained++; return nil }
func (f *fakeSource) Offline() bool                      { return f.offline }
func (f *fakeSource) MarkOffline(error)                  { f.offline = true }
func (f *fakeSource) OfflineErr() error                  { return f.why }
func (f *fakeSource) Private(project string) (bool, error) {
	prefs, err := settings.Load(f.dir)
	return prefs.IsIgnored(project), err
}

func TestRejectedOnlyForMalformed(t *testing.T) {
	for status, want := range map[int]bool{400: true, 422: true, 401: false, 404: false, 405: false, 413: false, 429: false, 500: false} {
		if got := remote.Rejected(&remote.Error{Status: status}); got != want {
			t.Errorf("%d: rejected=%v", status, got)
		}
	}
}

// A pinned client meeting another certificate (antivirus HTTPS scanning, a
// server set up again) gets an error Problem names in plain words.
func TestInterceptedCertificateIsNamed(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: tlscert.Pinned(strings.Repeat("ab", 32))}}
	_, err := c.Get(srv.URL)
	if err == nil || !remote.Intercepted(err) {
		t.Fatalf("not recognised: %v", err)
	}
	msg := remote.Problem(err, "https://192.168.0.111:47475")
	if !strings.Contains(msg, "another program on this computer") || !strings.Contains(msg, "exception for 192.168.0.111 ") {
		t.Fatalf("message %q", msg)
	}
	if got := remote.Problem(&remote.Error{Status: http.StatusUnauthorized}, "https://s:1"); !strings.Contains(got, "no longer accepts") {
		t.Fatalf("unauthorized: %q", got)
	}
	if got := remote.Problem(errors.New("dial tcp: i/o timeout"), "https://s:1"); got != "the leftoff server at https://s:1 can't be reached right now" {
		t.Fatalf("unreachable: %q", got)
	}
	if remote.Intercepted(errors.New("x")) || remote.Intercepted(nil) {
		t.Fatal("plain errors counted as intercepted")
	}
}
