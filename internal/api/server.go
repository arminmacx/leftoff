package api

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/arminmacx/leftoff-mem/internal/auth"
	"github.com/arminmacx/leftoff-mem/internal/event"
	"github.com/arminmacx/leftoff-mem/internal/pairing"
	"github.com/arminmacx/leftoff-mem/internal/remote"
	"github.com/arminmacx/leftoff-mem/internal/settings"
	"github.com/arminmacx/leftoff-mem/internal/store"
)

// Server-mode limits (SPEC.md §3a).
const (
	PairTokenTTL          = 15 * time.Minute
	MaxPairTokens         = 50 // unused pairing codes kept at once
	LoginFreeFailures     = 5
	LoginBackoff          = time.Minute
	LoginBackoffMax       = 15 * time.Minute
	LoginBackoffDoublings = 4     // the wait doubles this many times at most (1 → 16 min, capped by LoginBackoffMax)
	MaxThrottled          = 10000 // client addresses remembered by the login throttle
	MaxConcurrentHashes   = 2     // password checks at once (19 MiB each)
	MaxBatchBytes         = remote.MaxBatchBytes
	MaxBatchNameBytes     = 200
	SessionCookie         = "leftoff_session"
)

// serverState is what server mode keeps in memory.
type serverState struct {
	fingerprint string
	hashes      chan struct{} // limits concurrent password checks

	mu        sync.Mutex
	claim     string    // current claim token while unclaimed
	claimExp  time.Time //
	usedClaim map[string]bool
	pair      map[string]time.Time // token digest → expiry
	throttle  map[string]*failures // client address → login failures
}

type failures struct {
	n    int
	last time.Time
}

// WithServerMode switches the API to server mode: HTTPS-only use, admin
// sessions and device keys. fingerprint is the server certificate's.
func (srv *Server) WithServerMode(fingerprint string) *Server {
	srv.remote = &serverState{
		fingerprint: fingerprint,
		hashes:      make(chan struct{}, MaxConcurrentHashes),
		usedClaim:   map[string]bool{},
		pair:        map[string]time.Time{},
		throttle:    map[string]*failures{},
	}
	return srv
}

// Routes anyone may call, and the ones a device key may call.
var (
	publicRoutes = map[string]bool{
		"GET /{$}": true, "GET /assets/": true,
		"GET /api/v1/server": true, "POST /api/v1/pair": true,
		"POST /api/v1/login": true, "POST /api/v1/logout": true, "POST /api/v1/recover": true,
	}
	deviceRoutes = map[string]bool{
		"POST /api/v1/batches": true, "GET /api/v1/health": true,
		"GET /api/v1/resume": true, "GET /api/v1/search": true, "GET /api/v1/timeline": true,
		"GET /api/v1/notes": true, "GET /api/v1/notes/{id}": true, "POST /api/v1/notes": true,
		"GET /api/v1/meaning":  true,
		"GET /api/v1/settings": true, // devices apply the server's private folders before sending
		"POST /api/v1/import":  true, // moving a computer's earlier notes here (installer)
	}
)

type ctxKey int

const deviceKey ctxKey = 1

func (srv *Server) serverRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/server", srv.serverInfo)
	mux.HandleFunc("POST /api/v1/pair", srv.pairDevice)
	mux.HandleFunc("POST /api/v1/login", srv.login)
	mux.HandleFunc("POST /api/v1/logout", srv.logout)
	mux.HandleFunc("POST /api/v1/recover", srv.recoverAdmin)
	mux.HandleFunc("POST /api/v1/password", srv.changePassword)
	mux.HandleFunc("GET /api/v1/devices", srv.devices)
	mux.HandleFunc("POST /api/v1/devices/pairing", srv.newPairing)
	mux.HandleFunc("DELETE /api/v1/devices/{id}", srv.removeDevice)
	mux.HandleFunc("POST /api/v1/batches", srv.batches)
	mux.HandleFunc("POST /api/v1/import", srv.importNotes)
}

// serverGuard lets a request through if its route is public, it carries a
// live device key for a device route, or it comes with an admin session.
func (srv *Server) serverGuard(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !sameOriginJSON(w, r) {
			return
		}
		_, pattern := mux.Handler(r)
		if pattern == "" || publicRoutes[pattern] {
			mux.ServeHTTP(w, r) // unknown routes get the mux's own 404/405
			return
		}
		if key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
			d, err := srv.store.DeviceByKey(r.Context(), auth.Digest(strings.TrimSpace(key)), time.Now())
			if errors.Is(err, store.ErrNotFound) {
				writeError(w, http.StatusUnauthorized, "this device key is unknown or was removed; pair the device again")
				return
			}
			if err != nil {
				srv.fail(w, r, err)
				return
			}
			if !deviceRoutes[pattern] {
				writeError(w, http.StatusForbidden, "a device key can't do this; sign in as admin")
				return
			}
			mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), deviceKey, d.ID)))
			return
		}
		if _, ok, err := srv.session(r); err != nil {
			srv.fail(w, r, err)
			return
		} else if ok {
			mux.ServeHTTP(w, r)
			return
		}
		writeError(w, http.StatusUnauthorized, "sign in first")
	})
}

// session returns the digest of the request's live admin session.
func (srv *Server) session(r *http.Request) (string, bool, error) {
	c, err := r.Cookie(SessionCookie)
	if err != nil || c.Value == "" {
		return "", false, nil
	}
	digest := auth.Digest(c.Value)
	ok, err := srv.store.SessionValid(r.Context(), digest, time.Now())
	return digest, ok, err
}

func (srv *Server) startSession(w http.ResponseWriter, r *http.Request) error {
	token, err := auth.Token()
	if err != nil {
		return err
	}
	if err := srv.store.CreateSession(r.Context(), auth.Digest(token), time.Now()); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name: SessionCookie, Value: token, Path: "/", MaxAge: int(store.SessionLifetime.Seconds()),
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
	return nil
}

type serverInfoOut struct {
	Mode        string     `json:"mode"`
	Claimed     bool       `json:"claimed"`
	SignedIn    bool       `json:"signed_in"`
	Fingerprint string     `json:"fingerprint"`
	PairingCode string     `json:"pairing_code,omitempty"` // only while unclaimed
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
}

// serverInfo: GET /api/v1/server. While nobody has claimed the server, it
// shows the claim code to whoever asks (the owner's design, SPEC.md §3a).
func (srv *Server) serverInfo(w http.ResponseWriter, r *http.Request) {
	claimed, err := srv.store.Claimed(r.Context())
	if err != nil {
		srv.fail(w, r, err)
		return
	}
	_, signedIn, err := srv.session(r)
	if err != nil {
		srv.fail(w, r, err)
		return
	}
	out := serverInfoOut{Mode: "server", Claimed: claimed, SignedIn: signedIn, Fingerprint: srv.remote.fingerprint}
	if !claimed {
		token, exp, err := srv.remote.claimToken(time.Now())
		if err != nil {
			srv.fail(w, r, err)
			return
		}
		out.PairingCode = srv.pairingCode(r, token)
		out.ExpiresAt = &exp
	}
	writeJSON(w, http.StatusOK, out)
}

func (srv *Server) pairingCode(r *http.Request, token string) string {
	return pairing.Code{URL: "https://" + r.Host, Fingerprint: srv.remote.fingerprint, Token: token}.Encode()
}

// claimToken returns the live claim token, making a new one when needed.
func (st *serverState) claimToken(now time.Time) (string, time.Time, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.claim == "" || !now.Before(st.claimExp) {
		t, err := auth.Token()
		if err != nil {
			return "", time.Time{}, err
		}
		st.claim, st.claimExp = t, now.Add(PairTokenTTL)
	}
	return st.claim, st.claimExp, nil
}

// wait says how long a client must wait before its next attempt.
func (st *serverState) wait(addr string, now time.Time) time.Duration {
	st.mu.Lock()
	defer st.mu.Unlock()
	return waitLocked(st.throttle[addr], now)
}

func waitLocked(f *failures, now time.Time) time.Duration {
	if f == nil || f.n < LoginFreeFailures {
		return 0
	}
	backoff := min(LoginBackoff<<min(f.n-LoginFreeFailures, LoginBackoffDoublings), LoginBackoffMax)
	return max(f.last.Add(backoff).Sub(now), 0)
}

// begin counts a password attempt before it is checked, so attempts sent
// in parallel can't all pass the gate; it returns the wait if the client
// must not try now. A success clears the count (succeeded).
func (st *serverState) begin(addr string, now time.Time) time.Duration {
	st.mu.Lock()
	defer st.mu.Unlock()
	f := st.throttle[addr]
	if d := waitLocked(f, now); d > 0 {
		return d
	}
	if f == nil {
		if len(st.throttle) >= MaxThrottled {
			for a, old := range st.throttle {
				if now.Sub(old.last) > LoginBackoffMax {
					delete(st.throttle, a)
				}
			}
		}
		if len(st.throttle) >= MaxThrottled {
			return LoginBackoff // full of recent failures: new addresses wait too
		}
		f = &failures{}
		st.throttle[addr] = f
	}
	f.n++
	f.last = now
	return 0
}

// failed counts a failure that wasn't counted in advance (pairing tokens).
func (st *serverState) failed(addr string, now time.Time) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if f := st.throttle[addr]; f != nil {
		f.n++
		f.last = now
	} else if len(st.throttle) < MaxThrottled {
		st.throttle[addr] = &failures{n: 1, last: now}
	}
}

func (st *serverState) succeeded(addr string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	delete(st.throttle, addr)
}

func clientAddr(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// throttled answers 429 if the client must wait; it reports whether it did.
func (srv *Server) throttled(w http.ResponseWriter, r *http.Request) bool {
	return srv.refuse(w, srv.remote.wait(clientAddr(r), time.Now()))
}

// attempt counts a password attempt; false means it was refused with 429.
func (srv *Server) attempt(w http.ResponseWriter, r *http.Request) bool {
	return !srv.refuse(w, srv.remote.begin(clientAddr(r), time.Now()))
}

func (srv *Server) refuse(w http.ResponseWriter, d time.Duration) bool {
	if d <= 0 {
		return false
	}
	secs := int(d.Round(time.Second).Seconds())
	w.Header().Set("Retry-After", strconv.Itoa(max(secs, 1)))
	writeError(w, http.StatusTooManyRequests, "too many wrong attempts; try again in "+d.Round(time.Second).String())
	return true
}

// checkPassword verifies pw with at most MaxConcurrentHashes checks at once.
func (srv *Server) checkPassword(ctx context.Context, hash, pw string) error {
	select {
	case srv.remote.hashes <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-srv.remote.hashes }()
	return auth.VerifyPassword(hash, pw)
}

func (srv *Server) hashPassword(ctx context.Context, pw string) (string, error) {
	select {
	case srv.remote.hashes <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	defer func() { <-srv.remote.hashes }()
	return auth.HashPassword(pw)
}

type pairIn struct {
	Token  string `json:"token"`
	Device string `json:"device"`
}

type adminOut struct {
	User         string `json:"user"`
	Password     string `json:"password"`
	RecoveryCode string `json:"recovery_code"`
}

type pairOut struct {
	DeviceKey string    `json:"device_key"`
	DeviceID  int64     `json:"device_id"`
	Admin     *adminOut `json:"admin,omitempty"` // only when this pairing set up the server
}

// pairDevice: POST /api/v1/pair. The installer trades a one-time token for
// a device key. With the claim token it also sets up the admin login.
func (srv *Server) pairDevice(w http.ResponseWriter, r *http.Request) {
	if srv.throttled(w, r) {
		return
	}
	var in pairIn
	if !decode(w, r, &in) {
		return
	}
	if _, err := store.DeviceName(in.Device); err != nil {
		srv.fail(w, r, err)
		return
	}
	digest := auth.Digest(in.Token)
	st := srv.remote
	now := time.Now()

	st.mu.Lock()
	isClaim := st.claim != "" && now.Before(st.claimExp) && subtle.ConstantTimeCompare([]byte(in.Token), []byte(st.claim)) == 1
	wasClaim := st.usedClaim[digest]
	pairExp, isPair := st.pair[digest]
	if isPair {
		delete(st.pair, digest) // one use, even if what follows fails
		isPair = now.Before(pairExp)
	}
	if isClaim {
		st.claim = "" // one use; a failed claim shows a new code
		st.usedClaim[digest] = true
	}
	st.mu.Unlock()

	switch {
	case isClaim:
		if !srv.claimServer(w, r, in.Device) {
			st.mu.Lock()
			delete(st.usedClaim, digest) // not claimed after all: a retry with a new code must not read "already set up"
			st.mu.Unlock()
		}
	case wasClaim:
		writeError(w, http.StatusConflict, "this server was already set up by another device; if that wasn't you, reset the server's data and set it up again")
	case isPair:
		key, err := auth.DeviceKey()
		if err != nil {
			srv.fail(w, r, err)
			return
		}
		d, err := srv.store.AddDevice(r.Context(), in.Device, auth.Digest(key))
		if err != nil {
			srv.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, pairOut{DeviceKey: key, DeviceID: d.ID})
	default:
		st.failed(clientAddr(r), now)
		writeError(w, http.StatusUnauthorized, "this pairing code is unknown, used or expired; make a new one in the server's Settings → Devices")
	}
}

// claimServer sets up the admin and pairs the device; it reports whether
// the server is claimed now (by this or an earlier request).
func (srv *Server) claimServer(w http.ResponseWriter, r *http.Request, device string) bool {
	password, err := auth.RandomPassword()
	if err != nil {
		srv.fail(w, r, err)
		return false
	}
	recovery, err := auth.RecoveryCode()
	if err != nil {
		srv.fail(w, r, err)
		return false
	}
	key, err := auth.DeviceKey()
	if err != nil {
		srv.fail(w, r, err)
		return false
	}
	hash, err := srv.hashPassword(r.Context(), password)
	if err != nil {
		srv.fail(w, r, err)
		return false
	}
	d, err := srv.store.Claim(r.Context(), hash, auth.Digest(auth.NormalizeRecoveryCode(recovery)), device, auth.Digest(key))
	if errors.Is(err, store.ErrClaimed) {
		writeError(w, http.StatusConflict, "this server was already set up by another device; if that wasn't you, reset the server's data and set it up again")
		return true
	}
	if err != nil {
		srv.fail(w, r, err)
		return false
	}
	srv.log.Info("server set up", "device", d.Name, "from", clientAddr(r))
	writeJSON(w, http.StatusOK, pairOut{DeviceKey: key, DeviceID: d.ID,
		Admin: &adminOut{User: store.AdminName, Password: password, RecoveryCode: recovery}})
	return true
}

type loginIn struct {
	User     string `json:"user"`
	Password string `json:"password"`
}

func (srv *Server) login(w http.ResponseWriter, r *http.Request) {
	var in loginIn
	if !decode(w, r, &in) {
		return
	}
	if !srv.attempt(w, r) {
		return
	}
	hash, _, err := srv.store.AdminHashes(r.Context())
	if err != nil {
		srv.fail(w, r, err)
		return
	}
	if hash == "" {
		writeError(w, http.StatusConflict, "this server isn't set up yet")
		return
	}
	err = srv.checkPassword(r.Context(), hash, in.Password)
	if err != nil && !errors.Is(err, auth.ErrMismatch) {
		srv.fail(w, r, err)
		return
	}
	if err != nil || !strings.EqualFold(strings.TrimSpace(in.User), store.AdminName) {
		writeError(w, http.StatusUnauthorized, "wrong user name or password")
		return
	}
	srv.remote.succeeded(clientAddr(r))
	if err := srv.startSession(w, r); err != nil {
		srv.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"signed_in": true})
}

func (srv *Server) logout(w http.ResponseWriter, r *http.Request) {
	if digest, ok, _ := srv.session(r); ok {
		if err := srv.store.DeleteSession(r.Context(), digest); err != nil {
			srv.fail(w, r, err)
			return
		}
	}
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: "", Path: "/", MaxAge: -1, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	w.WriteHeader(http.StatusNoContent)
}

type recoverIn struct {
	RecoveryCode string `json:"recovery_code"`
	NewPassword  string `json:"new_password"`
}

// recoverAdmin: POST /api/v1/recover. The recovery code sets a new
// password; it is then replaced by a new code, shown once.
func (srv *Server) recoverAdmin(w http.ResponseWriter, r *http.Request) {
	var in recoverIn
	if !decode(w, r, &in) {
		return
	}
	if err := auth.CheckPassword(in.NewPassword); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !srv.attempt(w, r) {
		return
	}
	_, stored, err := srv.store.AdminHashes(r.Context())
	if err != nil {
		srv.fail(w, r, err)
		return
	}
	given := auth.Digest(auth.NormalizeRecoveryCode(in.RecoveryCode))
	if stored == "" || subtle.ConstantTimeCompare([]byte(given), []byte(stored)) != 1 {
		writeError(w, http.StatusUnauthorized, "that recovery code isn't right")
		return
	}
	next, err := auth.RecoveryCode()
	if err != nil {
		srv.fail(w, r, err)
		return
	}
	hash, err := srv.hashPassword(r.Context(), in.NewPassword)
	if err != nil {
		srv.fail(w, r, err)
		return
	}
	if err := srv.store.SetAdminPassword(r.Context(), hash, auth.Digest(auth.NormalizeRecoveryCode(next)), ""); err != nil {
		srv.fail(w, r, err)
		return
	}
	srv.remote.succeeded(clientAddr(r))
	if err := srv.startSession(w, r); err != nil {
		srv.fail(w, r, err)
		return
	}
	srv.log.Info("admin password reset with the recovery code", "from", clientAddr(r))
	writeJSON(w, http.StatusOK, map[string]string{"recovery_code": next})
}

type passwordIn struct {
	Current string `json:"current"`
	New     string `json:"new"`
}

// changePassword: POST /api/v1/password (admin). Other sessions end.
func (srv *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	var in passwordIn
	if !decode(w, r, &in) {
		return
	}
	if err := auth.CheckPassword(in.New); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !srv.attempt(w, r) {
		return
	}
	hash, _, err := srv.store.AdminHashes(r.Context())
	if err != nil {
		srv.fail(w, r, err)
		return
	}
	if err := srv.checkPassword(r.Context(), hash, in.Current); err != nil {
		if errors.Is(err, auth.ErrMismatch) {
			// 403, not 401: the session is fine, only this check failed.
			writeError(w, http.StatusForbidden, "the current password isn't right")
			return
		}
		srv.fail(w, r, err)
		return
	}
	next, err := srv.hashPassword(r.Context(), in.New)
	if err != nil {
		srv.fail(w, r, err)
		return
	}
	srv.remote.succeeded(clientAddr(r))
	keep, _, _ := srv.session(r)
	if err := srv.store.SetAdminPassword(r.Context(), next, "", keep); err != nil {
		srv.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (srv *Server) devices(w http.ResponseWriter, r *http.Request) {
	list, err := srv.store.ListDevices(r.Context())
	if err != nil {
		srv.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": list})
}

// newPairing: POST /api/v1/devices/pairing (admin) makes a one-time code
// for the next device.
func (srv *Server) newPairing(w http.ResponseWriter, r *http.Request) {
	token, err := auth.Token()
	if err != nil {
		srv.fail(w, r, err)
		return
	}
	now := time.Now()
	exp := now.Add(PairTokenTTL)
	st := srv.remote
	st.mu.Lock()
	for d, e := range st.pair {
		if !now.Before(e) {
			delete(st.pair, d)
		}
	}
	full := len(st.pair) >= MaxPairTokens
	if !full {
		st.pair[auth.Digest(token)] = exp
	}
	st.mu.Unlock()
	if full {
		writeError(w, http.StatusTooManyRequests, "too many unused pairing codes; wait until older ones expire")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pairing_code": srv.pairingCode(r, token), "expires_at": exp})
}

func (srv *Server) removeDevice(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "device ID must be a positive number")
		return
	}
	if err := srv.store.RevokeDevice(r.Context(), id); errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "no such device")
		return
	} else if err != nil {
		srv.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type batchIn struct {
	Name    string        `json:"name"`
	Events  []event.Event `json:"events"`
	Skipped int           `json:"skipped"`
}

type batchOut struct {
	Name        string  `json:"name"`
	AlreadyDone bool    `json:"already_done"`
	Events      int     `json:"events"`
	Skipped     int     `json:"skipped"`
	Notes       []int64 `json:"notes"`
}

// batches: POST /api/v1/batches. A helper sends one spool batch; it is
// stored in one transaction under the device's own name space and the
// answer confirms it, so the helper can delete its copy.
func (srv *Server) batches(w http.ResponseWriter, r *http.Request) {
	var in batchIn
	if !decodeLimit(w, r, &in, MaxBatchBytes) {
		return
	}
	if in.Name == "" || len(in.Name) > MaxBatchNameBytes || strings.ContainsAny(in.Name, "/\\") {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("batch name must be 1–%d bytes without slashes", MaxBatchNameBytes))
		return
	}
	if in.Skipped < 0 {
		writeError(w, http.StatusBadRequest, "skipped can't be negative")
		return
	}
	owner := "admin"
	if id, ok := r.Context().Value(deviceKey).(int64); ok {
		owner = "d" + strconv.FormatInt(id, 10)
	}
	prefs, err := settings.Load(srv.store.Dir())
	if err != nil {
		// Can't tell which folders are private: refuse, the helper keeps the batch.
		writeError(w, http.StatusServiceUnavailable, "the server's settings can't be read, so nothing is stored yet")
		return
	}
	kept := in.Events[:0]
	for _, e := range in.Events {
		if !prefs.IsIgnored(e.Project) {
			kept = append(kept, e)
		}
	}
	res, err := srv.store.IngestBatch(r.Context(), store.LocalUserID, owner+"/"+in.Name, kept, in.Skipped)
	if err != nil {
		srv.fail(w, r, err)
		return
	}
	notes := res.Notes
	if notes == nil {
		notes = []int64{}
	}
	writeJSON(w, http.StatusOK, batchOut{Name: in.Name, AlreadyDone: res.AlreadyDone, Events: res.Events, Skipped: res.Skipped, Notes: notes})
}

type importIn struct {
	Computer string             `json:"computer"`
	Notes    []store.ExportNote `json:"notes"`
}

// importNotes: POST /api/v1/import. A paired computer sends the notes from
// its own database (installer, SPEC.md §4 step 6), named by its permanent
// computer ID so each is stored once; the server's private folders are
// left out.
func (srv *Server) importNotes(w http.ResponseWriter, r *http.Request) {
	if _, ok := r.Context().Value(deviceKey).(int64); !ok {
		writeError(w, http.StatusForbidden, "only a paired computer can send its notes")
		return
	}
	var in importIn
	if !decodeLimit(w, r, &in, MaxBatchBytes) {
		return
	}
	if !validComputerID(in.Computer) {
		writeError(w, http.StatusBadRequest, "computer must be the computer's ID (32 hex characters)")
		return
	}
	prefs, err := settings.Load(srv.store.Dir())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "the server's settings can't be read, so nothing is stored yet")
		return
	}
	res, err := srv.store.ImportNotes(r.Context(), store.LocalUserID, in.Computer, in.Notes, prefs.IsIgnored)
	if err != nil {
		srv.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func validComputerID(s string) bool {
	if len(s) != 32 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
