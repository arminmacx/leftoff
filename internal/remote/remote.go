// Package remote connects a computer to a leftoff server (SPEC.md §3b):
// the saved pairing, the pinned HTTPS connection, sending spool batches
// and forwarding reads.
package remote

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/arminmacx/leftoff/internal/event"
	"github.com/arminmacx/leftoff/internal/pairing"
	"github.com/arminmacx/leftoff/internal/settings"
	"github.com/arminmacx/leftoff/internal/store"
	"github.com/arminmacx/leftoff/internal/tlscert"
)

// FileName is the pairing saved in the data folder.
const FileName = "server.json"

// Limits for talking to the server (a LAN: connecting takes milliseconds).
const (
	// Connecting and the TLS handshake. Short, so a dead server doesn't hold
	// up a hook for long, but a program's first connection on Windows can
	// take more than a second (the firewall checks it): 1 s made the owner's
	// first pairing and first session time out (2026-11-25).
	DialTimeout      = 3 * time.Second
	HandshakeTimeout = 3 * time.Second
	// PairTimeout is the connect and handshake limit while pairing, when the
	// user waits anyway.
	PairTimeout           = 10 * time.Second
	ResponseHeaderTimeout = 10 * time.Second // forwarded reads: a server that accepts but doesn't answer
	RequestTimeout        = 30 * time.Second // whole request (sending a batch)
	IdleConnTimeout       = 90 * time.Second // kept-alive connections are closed after this much silence
	MaxIdleConns          = 4                // kept-alive connections to the server
	maxErrorBody          = 64 << 10
)

// MaxBatchBytes is the largest batch body the server accepts; bigger
// batches are sent in parts (the server's limit uses this constant).
const MaxBatchBytes = 16 << 20

// Config is a saved pairing.
type Config struct {
	URL         string    `json:"url"`
	Fingerprint string    `json:"fingerprint"`
	DeviceKey   string    `json:"device_key"`
	DeviceID    int64     `json:"device_id"`
	Device      string    `json:"device"`
	PairedAt    time.Time `json:"paired_at"`
}

// Load reads the pairing; ok is false when this computer isn't paired.
func Load(dataDir string) (cfg Config, ok bool, err error) {
	data, err := os.ReadFile(filepath.Join(dataDir, FileName))
	if errors.Is(err, os.ErrNotExist) {
		return Config{}, false, nil
	}
	if err != nil {
		return Config{}, false, err
	}
	if err := json.Unmarshal(data, &cfg); err != nil || cfg.URL == "" || cfg.DeviceKey == "" || cfg.Fingerprint == "" {
		return Config{}, false, fmt.Errorf("%s is damaged; run leftoff pair again (err: %v)", filepath.Join(dataDir, FileName), err)
	}
	return cfg, true, nil
}

// Save writes the pairing atomically, readable by this user only.
func Save(dataDir string, cfg Config) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(dataDir, FileName)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// Remove forgets the pairing.
func Remove(dataDir string) error {
	os.Remove(filepath.Join(dataDir, settings.ServerIgnoredFile)) // the server's private folders go with it
	err := os.Remove(filepath.Join(dataDir, FileName))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// transport pins the server's certificate and never uses a proxy: the
// server is on the LAN.
func transport(fingerprint string) *http.Transport {
	return transportWith(fingerprint, DialTimeout, HandshakeTimeout)
}

func transportWith(fingerprint string, dial, handshake time.Duration) *http.Transport {
	// The dialer connects, sends the preface and does the pinned handshake
	// with its own timeouts (net/http then ignores TLSClientConfig and
	// TLSHandshakeTimeout, so they aren't set).
	d := &tlscert.PrefaceDialer{Fingerprint: fingerprint, Dial: dial, Handshake: handshake}
	return &http.Transport{
		Proxy:                 nil,
		DialTLSContext:        d.DialTLSContext,
		ResponseHeaderTimeout: ResponseHeaderTimeout,
		MaxIdleConnsPerHost:   MaxIdleConns,
		IdleConnTimeout:       IdleConnTimeout,
	}
}

// Client talks to the paired server.
type Client struct {
	cfg  Config
	base *url.URL
	http *http.Client
	tr   *http.Transport
}

// New returns a client for a saved pairing.
func New(cfg Config) (*Client, error) {
	u, err := url.Parse(cfg.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("the saved server address %q isn't usable; run leftoff pair again", cfg.URL)
	}
	tr := transport(cfg.Fingerprint)
	return &Client{cfg: cfg, base: u, tr: tr, http: &http.Client{Transport: tr, Timeout: RequestTimeout}}, nil
}

// Config returns the pairing this client uses.
func (c *Client) Config() Config { return c.cfg }

// Error is an answer from the server other than success.
type Error struct {
	Status int
	Msg    string
}

func (e *Error) Error() string { return fmt.Sprintf("server answered %d: %s", e.Status, e.Msg) }

// Unauthorized reports whether the server no longer accepts this device.
func Unauthorized(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == http.StatusUnauthorized
}

// Intercepted reports whether the server answered with another
// certificate than the paired one (tlscert.MismatchError).
func Intercepted(err error) bool {
	var e *tlscert.MismatchError
	return errors.As(err, &e)
}

// Problem says in plain words why the server at serverURL couldn't be
// used, for the user: at session start, in the AI's memory tools and in
// the log.
func Problem(err error, serverURL string) string {
	host := serverURL
	if u, perr := url.Parse(serverURL); perr == nil && u.Hostname() != "" {
		host = u.Hostname()
	}
	switch {
	case Intercepted(err):
		return "another program on this computer is opening leftoff's connection to your server, so leftoff refuses it " +
			"(often antivirus HTTPS scanning, such as Avast's Web Shield): add an exception for " + host + " there. " +
			"If the server was set up again, pair this computer again with `leftoff pair`"
	case Unauthorized(err):
		return "the leftoff server at " + serverURL + " no longer accepts this computer: pair it again with `leftoff pair` and a new code"
	}
	return "the leftoff server at " + serverURL + " can't be reached right now"
}

// Rejected reports whether the server refused the request as malformed, so
// sending it again can't help. Anything else (not found from an older
// server, too large, too many requests) is worth sending again later.
func Rejected(err error) bool {
	var e *Error
	return errors.As(err, &e) && (e.Status == http.StatusBadRequest || e.Status == http.StatusUnprocessableEntity)
}

func (c *Client) post(ctx context.Context, path string, body, out any, key string) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return c.send(ctx, http.MethodPost, path, b, out, key)
}

func (c *Client) send(ctx context.Context, method, path string, b []byte, out any, key string) error {
	var rd io.Reader
	if b != nil {
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base.JoinPath(path).String(), rd)
	if err != nil {
		return err
	}
	if b != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, maxErrorBody)).Decode(&e)
		if e.Error == "" {
			e.Error = resp.Status
		}
		return &Error{Status: resp.StatusCode, Msg: e.Error}
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

type batchIn struct {
	Name    string        `json:"name"`
	Events  []event.Event `json:"events"`
	Skipped int           `json:"skipped"`
}

type batchOut struct {
	AlreadyDone bool    `json:"already_done"`
	Events      int     `json:"events"`
	Skipped     int     `json:"skipped"`
	Notes       []int64 `json:"notes"`
}

// SendBatch stores one spool batch on the server; success means it is
// saved. A batch over MaxBatchBytes goes in parts named <name>~1, ~2, …
// (each saved once, like any batch).
func (c *Client) SendBatch(ctx context.Context, name string, evs []event.Event, skipped int) (store.IngestResult, error) {
	if evs == nil {
		evs = []event.Event{}
	}
	b, err := json.Marshal(batchIn{Name: name, Events: evs, Skipped: skipped})
	if err != nil {
		return store.IngestResult{}, err
	}
	if len(b) > MaxBatchBytes && len(evs) > 1 {
		half := len(evs) / 2
		first, err := c.SendBatch(ctx, name+"~1", evs[:half], skipped)
		if err != nil {
			return store.IngestResult{}, err
		}
		second, err := c.SendBatch(ctx, name+"~2", evs[half:], 0)
		if err != nil {
			return store.IngestResult{}, err
		}
		return store.IngestResult{AlreadyDone: first.AlreadyDone && second.AlreadyDone, Events: first.Events + second.Events,
			Skipped: first.Skipped + second.Skipped, Notes: append(first.Notes, second.Notes...)}, nil
	}
	var out batchOut
	if err := c.send(ctx, http.MethodPost, "/api/v1/batches", b, &out, c.cfg.DeviceKey); err != nil {
		return store.IngestResult{}, err
	}
	return store.IngestResult{AlreadyDone: out.AlreadyDone, Events: out.Events, Skipped: out.Skipped, Notes: out.Notes}, nil
}

// PrivateFolders returns the folders marked private on the server; this
// computer leaves their events out before sending (SPEC.md §3b).
func (c *Client) PrivateFolders(ctx context.Context) ([]string, error) {
	var out struct {
		Ignored []string `json:"ignored_projects"`
	}
	if err := c.send(ctx, http.MethodGet, "/api/v1/settings", nil, &out, c.cfg.DeviceKey); err != nil {
		return nil, err
	}
	return out.Ignored, nil
}

// Forward returns a handler that sends a local request on to the server
// with the device key (and nothing of the caller's own credentials).
// unreachable is told when the server can't be reached.
func (c *Client) Forward(unreachable func(error)) http.Handler {
	return &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(c.base)
			r.Out.Host = c.base.Host
			r.Out.Header.Del("Cookie")
			r.Out.Header.Del("Origin")
			r.Out.Header.Set("Authorization", "Bearer "+c.cfg.DeviceKey)
		},
		Transport: c.tr,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() == nil {
				unreachable(err)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			json.NewEncoder(w).Encode(map[string]string{"error": Problem(err, c.cfg.URL) + " (" + err.Error() + ")"})
		},
	}
}

// Get sends a GET with the device key. err is set only when the server
// couldn't be asked; any answer comes back as status and body.
func (c *Client) Get(ctx context.Context, pathAndQuery string) (status int, body []byte, err error) {
	u, err := c.base.Parse(pathAndQuery)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.cfg.DeviceKey)
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err = io.ReadAll(io.LimitReader(resp.Body, maxCardBody+1))
	if err != nil || len(body) > maxCardBody {
		// The server answered but the body didn't arrive whole: a server
		// problem, not an unreachable server.
		return http.StatusBadGateway, []byte(`{"error":"the leftoff server's answer was cut off or too large"}`), nil
	}
	return resp.StatusCode, body, nil
}

// maxCardBody caps a resume answer read by Get (cards are a few KB).
const maxCardBody = 1 << 20

// Admin is the login a pairing receives when it set the server up.
type Admin struct {
	User         string `json:"user"`
	Password     string `json:"password"`
	RecoveryCode string `json:"recovery_code"`
}

// Pair trades a pairing code for a device key. admin is set when this
// pairing set up the server.
func Pair(ctx context.Context, code pairing.Code, device string) (cfg Config, admin *Admin, err error) {
	u, err := url.Parse(code.URL)
	if err != nil {
		return Config{}, nil, err
	}
	c := &Client{base: u, http: &http.Client{Transport: transportWith(code.Fingerprint, PairTimeout, PairTimeout), Timeout: RequestTimeout}}
	var out struct {
		DeviceKey string `json:"device_key"`
		DeviceID  int64  `json:"device_id"`
		Admin     *Admin `json:"admin"`
	}
	if err := c.post(ctx, "/api/v1/pair", map[string]string{"token": code.Token, "device": device}, &out, ""); err != nil {
		return Config{}, nil, err
	}
	if out.DeviceKey == "" {
		return Config{}, nil, errors.New("the server's answer had no device key; is it a leftoff server of the same version?")
	}
	return Config{URL: code.URL, Fingerprint: code.Fingerprint, DeviceKey: out.DeviceKey, DeviceID: out.DeviceID,
		Device: device, PairedAt: time.Now().UTC()}, out.Admin, nil
}

// ImportNotes sends notes from this computer's own database to the server
// (at most store.MaxImportNotes at a time); computer is ComputerID, so each
// note is stored there once.
func (c *Client) ImportNotes(ctx context.Context, computer string, notes []store.ExportNote) (store.ImportResult, error) {
	var out store.ImportResult
	err := c.post(ctx, "/api/v1/import", map[string]any{"computer": computer, "notes": notes}, &out, c.cfg.DeviceKey)
	return out, err
}

// ComputerIDFile holds this computer's permanent random ID in the data folder.
const ComputerIDFile = "computer-id"

// ComputerID returns this computer's permanent ID (32 hex characters),
// making it the first time. Unlike a device key it survives pairing again.
func ComputerID(dataDir string) (string, error) {
	path := filepath.Join(dataDir, ComputerIDFile)
	if b, err := os.ReadFile(path); err == nil {
		if id := strings.TrimSpace(string(b)); len(id) == 32 {
			return id, nil
		}
	}
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	id := hex.EncodeToString(buf)
	if err := os.WriteFile(path, []byte(id+"\n"), 0o600); err != nil {
		return "", err
	}
	return id, nil
}
