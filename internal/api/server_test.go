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
	"testing/fstest"
	"time"

	"github.com/arminmacx/leftoff-mem/internal/pairing"
	"github.com/arminmacx/leftoff-mem/internal/settings"
	"github.com/arminmacx/leftoff-mem/internal/store"
)

func newServerMode(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	s, err := store.Open(context.Background(), store.Options{Dir: t.TempDir(), Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	ui := fstest.MapFS{"index.html": {Data: []byte("<!doctype html><title>leftoff</title>")}}
	return New(s, logger, "test", nil, ui).WithServerMode(strings.Repeat("ab", 32)).Handler(), s
}

func from(addr string) func(*http.Request) {
	return func(r *http.Request) { r.RemoteAddr = addr + ":5000" }
}
func bearer(key string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+key) }
}
func withCookie(c *http.Cookie) func(*http.Request) { return func(r *http.Request) { r.AddCookie(c) } }

func sessionCookie(t *testing.T, w *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == SessionCookie && c.Value != "" {
			if !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
				t.Fatalf("cookie flags: %+v", c)
			}
			return c
		}
	}
	t.Fatalf("no session cookie: %v", w.Result().Cookies())
	return nil
}

func TestServerModeFlow(t *testing.T) {
	h, s := newServerMode(t)
	if err := settings.Save(s.Dir(), settings.Settings{Ignored: []string{"/w/secret"}}); err != nil {
		t.Fatal(err)
	}
	jsonOf := func(w *httptest.ResponseRecorder, v any) {
		t.Helper()
		if err := json.Unmarshal(w.Body.Bytes(), v); err != nil {
			t.Fatalf("%d %s: %v", w.Code, w.Body, err)
		}
	}

	// Unclaimed: the page shell and the claim code are public, data isn't.
	if w := do(t, h, "GET", "/", ""); w.Code != 200 {
		t.Fatalf("page: %d", w.Code)
	}
	if w := do(t, h, "GET", "/api/v1/projects", ""); w.Code != 401 {
		t.Fatalf("data without login: %d", w.Code)
	}
	var info serverInfoOut
	jsonOf(do(t, h, "GET", "/api/v1/server", ""), &info)
	code, err := pairing.Decode(info.PairingCode)
	if info.Claimed || err != nil || code.URL != "https://127.0.0.1:47474" || code.Fingerprint != strings.Repeat("ab", 32) {
		t.Fatalf("unclaimed info %+v %v", info, err)
	}
	if w := do(t, h, "POST", "/api/v1/login", `{"user":"admin","password":"whatever-long-enough"}`); w.Code != 409 {
		t.Fatalf("login before setup: %d", w.Code)
	}

	// Claim: the installer trades the code for a key and the admin login.
	if w := do(t, h, "POST", "/api/v1/pair", `{"token":"nope","device":"x"}`); w.Code != 401 {
		t.Fatalf("bad token: %d", w.Code)
	}
	var claimed pairOut
	jsonOf(do(t, h, "POST", "/api/v1/pair", `{"token":"`+code.Token+`","device":"desk"}`), &claimed)
	if claimed.Admin == nil || claimed.Admin.User != "admin" || len(claimed.Admin.Password) != 20 || claimed.DeviceKey == "" {
		t.Fatalf("claim %+v", claimed)
	}
	if w := do(t, h, "POST", "/api/v1/pair", `{"token":"`+code.Token+`","device":"intruder"}`); w.Code != 409 || !strings.Contains(w.Body.String(), "already set up") {
		t.Fatalf("second claim: %d %s", w.Code, w.Body)
	}
	info = serverInfoOut{}
	jsonOf(do(t, h, "GET", "/api/v1/server", ""), &info)
	if !info.Claimed || info.PairingCode != "" {
		t.Fatalf("claimed server still shows a code: %+v", info)
	}

	// The device key reaches device routes only.
	key := claimed.DeviceKey
	if w := do(t, h, "GET", "/api/v1/health", "", bearer(key)); w.Code != 200 {
		t.Fatalf("device health: %d", w.Code)
	}
	for _, c := range [][2]string{{"GET", "/api/v1/projects"}, {"GET", "/api/v1/devices"}, {"DELETE", "/api/v1/notes/1"}, {"PUT", "/api/v1/settings"}} {
		if w := do(t, h, c[0], c[1], "{}", bearer(key)); w.Code != 403 {
			t.Errorf("device %s %s: %d", c[0], c[1], w.Code)
		}
	}
	if w := do(t, h, "GET", "/api/v1/health", "", bearer("lo_wrong")); w.Code != 401 {
		t.Fatalf("unknown key: %d", w.Code)
	}

	// Batches: stored under the device, idempotent, private folders applied.
	batch := `{"name":"20261124-1.jsonl","events":[` +
		`{"v":1,"tool":"claude-code","session":"s1","project":"/w/app","kind":"user_prompt","at":"2026-11-24T10:00:00Z","text":"hi"},` +
		`{"v":1,"tool":"claude-code","session":"s2","project":"/w/secret","kind":"user_prompt","at":"2026-11-24T10:00:01Z","text":"x"}]}`
	var b batchOut
	jsonOf(do(t, h, "POST", "/api/v1/batches", batch, bearer(key)), &b)
	if b.Events != 1 || b.AlreadyDone {
		t.Fatalf("batch %+v", b)
	}
	jsonOf(do(t, h, "POST", "/api/v1/batches", batch, bearer(key)), &b)
	if !b.AlreadyDone {
		t.Fatalf("same batch twice: %+v", b)
	}
	if w := do(t, h, "POST", "/api/v1/batches", `{"name":"../x","events":[]}`, bearer(key)); w.Code != 400 {
		t.Fatalf("bad batch name: %d", w.Code)
	}

	// Only a paired computer may send its earlier notes.
	if w := do(t, h, "POST", "/api/v1/import", `{"computer":"0123456789abcdef0123456789abcdef","notes":[]}`, bearer(key)); w.Code != 200 {
		t.Fatalf("device import: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "POST", "/api/v1/import", `{"computer":"short","notes":[]}`, bearer(key)); w.Code != 400 {
		t.Fatalf("bad computer id: %d", w.Code)
	}

	// Login: wrong passwords are throttled per client address.
	for i := 0; i < LoginFreeFailures; i++ {
		if w := do(t, h, "POST", "/api/v1/login", `{"user":"admin","password":"wrong-password-here"}`, from("10.0.0.9")); w.Code != 401 {
			t.Fatalf("wrong password %d: %d", i, w.Code)
		}
	}
	if w := do(t, h, "POST", "/api/v1/login", `{"user":"admin","password":"`+claimed.Admin.Password+`"}`, from("10.0.0.9")); w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatalf("throttle: %d", w.Code)
	}
	if w := do(t, h, "POST", "/api/v1/login", `{"user":"root","password":"`+claimed.Admin.Password+`"}`, from("10.0.0.2")); w.Code != 401 {
		t.Fatalf("wrong user: %d", w.Code)
	}
	w := do(t, h, "POST", "/api/v1/login", `{"user":"Admin","password":"`+claimed.Admin.Password+`"}`, from("10.0.0.2"))
	if w.Code != 200 {
		t.Fatalf("login: %d %s", w.Code, w.Body)
	}
	cookie := sessionCookie(t, w)
	if w := do(t, h, "GET", "/api/v1/projects", "", withCookie(cookie)); w.Code != 200 || !strings.Contains(w.Body.String(), "/w/app") || strings.Contains(w.Body.String(), "/w/secret") {
		t.Fatalf("projects as admin: %d %s", w.Code, w.Body)
	}

	if w := do(t, h, "POST", "/api/v1/import", `{"computer":"0123456789abcdef0123456789abcdef","notes":[]}`, withCookie(cookie)); w.Code != 403 {
		t.Fatalf("admin import: %d", w.Code)
	}

	// A cross-site page can't use the admin's cookie.
	if w := do(t, h, "POST", "/api/v1/devices/pairing", `{}`, withCookie(cookie), func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }); w.Code != 403 {
		t.Fatalf("cross-site: %d", w.Code)
	}

	// More devices: a one-time code from the admin.
	var pc struct {
		PairingCode string `json:"pairing_code"`
	}
	jsonOf(do(t, h, "POST", "/api/v1/devices/pairing", `{}`, withCookie(cookie)), &pc)
	second, _ := pairing.Decode(pc.PairingCode)
	var paired pairOut
	jsonOf(do(t, h, "POST", "/api/v1/pair", `{"token":"`+second.Token+`","device":"laptop"}`), &paired)
	if paired.Admin != nil || paired.DeviceKey == "" {
		t.Fatalf("pair %+v", paired)
	}
	if w := do(t, h, "POST", "/api/v1/pair", `{"token":"`+second.Token+`","device":"again"}`); w.Code != 401 {
		t.Fatalf("pairing code reused: %d", w.Code)
	}
	var devs struct{ Devices []store.Device }
	jsonOf(do(t, h, "GET", "/api/v1/devices", "", withCookie(cookie)), &devs)
	if len(devs.Devices) != 2 {
		t.Fatalf("devices %+v", devs)
	}
	if w := do(t, h, "DELETE", "/api/v1/devices/"+itoa(paired.DeviceID), "", withCookie(cookie)); w.Code != 204 {
		t.Fatalf("remove device: %d", w.Code)
	}
	if w := do(t, h, "GET", "/api/v1/health", "", bearer(paired.DeviceKey)); w.Code != 401 {
		t.Fatalf("removed device still works: %d", w.Code)
	}

	// Password change keeps this session, ends the others.
	other := sessionCookie(t, do(t, h, "POST", "/api/v1/login", `{"user":"admin","password":"`+claimed.Admin.Password+`"}`, from("10.0.0.3")))
	if w := do(t, h, "POST", "/api/v1/password", `{"current":"wrong current password","new":"a much longer pass phrase"}`, withCookie(cookie)); w.Code != 403 {
		t.Fatalf("wrong current password: %d (must not be 401, which means signed out)", w.Code)
	}
	if w := do(t, h, "POST", "/api/v1/password", `{"current":"`+claimed.Admin.Password+`","new":"short"}`, withCookie(cookie)); w.Code != 400 {
		t.Fatalf("short password: %d", w.Code)
	}
	if w := do(t, h, "POST", "/api/v1/password", `{"current":"`+claimed.Admin.Password+`","new":"a much longer pass phrase"}`, withCookie(cookie)); w.Code != 204 {
		t.Fatalf("change: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "GET", "/api/v1/projects", "", withCookie(cookie)); w.Code != 200 {
		t.Fatalf("own session ended: %d", w.Code)
	}
	if w := do(t, h, "GET", "/api/v1/projects", "", withCookie(other)); w.Code != 401 {
		t.Fatalf("other session survived: %d", w.Code)
	}

	// Recovery code: sets a new password, gives a new code, ends sessions.
	if w := do(t, h, "POST", "/api/v1/recover", `{"recovery_code":"AAAA-BBBB","new_password":"recovered pass phrase"}`, from("10.0.0.4")); w.Code != 401 {
		t.Fatalf("wrong recovery code: %d", w.Code)
	}
	typed := strings.ToLower(strings.ReplaceAll(claimed.Admin.RecoveryCode, "-", " "))
	w = do(t, h, "POST", "/api/v1/recover", `{"recovery_code":"`+typed+`","new_password":"recovered pass phrase"}`, from("10.0.0.4"))
	var rec struct {
		RecoveryCode string `json:"recovery_code"`
	}
	jsonOf(w, &rec)
	if w.Code != 200 || rec.RecoveryCode == "" || rec.RecoveryCode == claimed.Admin.RecoveryCode {
		t.Fatalf("recover: %d %s", w.Code, w.Body)
	}
	sessionCookie(t, w)
	if w := do(t, h, "GET", "/api/v1/projects", "", withCookie(cookie)); w.Code != 401 {
		t.Fatalf("session survived recovery: %d", w.Code)
	}
	if w := do(t, h, "POST", "/api/v1/recover", `{"recovery_code":"`+typed+`","new_password":"another pass phrase"}`, from("10.0.0.5")); w.Code != 401 {
		t.Fatalf("recovery code reused: %d", w.Code)
	}
	w = do(t, h, "POST", "/api/v1/login", `{"user":"admin","password":"recovered pass phrase"}`, from("10.0.0.6"))
	if w.Code != 200 {
		t.Fatalf("login with recovered password: %d", w.Code)
	}
	last := sessionCookie(t, w)
	if w := do(t, h, "POST", "/api/v1/logout", "", withCookie(last), func(r *http.Request) { r.Header.Set("Content-Type", "application/json") }); w.Code != 204 {
		t.Fatalf("logout: %d", w.Code)
	}
	if w := do(t, h, "GET", "/api/v1/projects", "", withCookie(last)); w.Code != 401 {
		t.Fatalf("session after logout: %d", w.Code)
	}
}

func TestClaimCodeRenewsAndThrottleBacksOff(t *testing.T) {
	st := (&Server{}).WithServerMode("fp").remote
	now := time.Now()
	a, _, _ := st.claimToken(now)
	if b, _, _ := st.claimToken(now.Add(time.Minute)); b != a {
		t.Fatal("claim token changed before expiry")
	}
	if c, _, _ := st.claimToken(now.Add(PairTokenTTL)); c == a {
		t.Fatal("claim token not renewed after expiry")
	}
	for i := 0; i < LoginFreeFailures+10; i++ {
		st.failed("x", now)
	}
	if d := st.wait("x", now); d != LoginBackoffMax {
		t.Fatalf("backoff cap: %v", d)
	}
	st.succeeded("x")
	if d := st.wait("x", now); d != 0 {
		t.Fatalf("after success: %v", d)
	}
}

func TestParallelGuessesAreThrottled(t *testing.T) {
	h, _ := newServerMode(t)
	var info serverInfoOut
	w := do(t, h, "GET", "/api/v1/server", "")
	json.Unmarshal(w.Body.Bytes(), &info)
	code, _ := pairing.Decode(info.PairingCode)
	do(t, h, "POST", "/api/v1/pair", `{"token":"`+code.Token+`","device":"d"}`)

	const guesses = 20
	results := make(chan int, guesses)
	for i := 0; i < guesses; i++ {
		go func() {
			results <- do(t, h, "POST", "/api/v1/login", `{"user":"admin","password":"guess-number-one-two"}`, from("10.9.9.9")).Code
		}()
	}
	counts := map[int]int{}
	for i := 0; i < guesses; i++ {
		counts[<-results]++
	}
	if counts[401] != LoginFreeFailures || counts[429] != guesses-LoginFreeFailures {
		t.Fatalf("parallel guesses: %v", counts)
	}
}
