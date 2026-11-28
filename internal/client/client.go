// Package client talks to a running leftoff helper over its local API.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/arminmacx/leftoff/internal/store"
)

// maxErrorBody caps how much of an error response is read.
const maxErrorBody = 64 << 10

// Client calls one helper.
type Client struct {
	base string
	http *http.Client
}

// New returns a client for the helper at addr (host:port).
func New(addr string, timeout time.Duration) *Client {
	return &Client{base: "http://" + addr, http: &http.Client{Timeout: timeout}}
}

type apiError struct {
	Error string `json:"error"`
}

// APIError: the helper answered with an error. Message is its own words
// (empty if it gave none).
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string {
	if e.Message == "" {
		return "leftoff: " + http.StatusText(e.Status)
	}
	return "leftoff: " + e.Message
}

// ErrPrivate: the folder is private, so there is no memory to show.
var ErrPrivate = errors.New("leftoff: this folder is private; leftoff records nothing here")

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		var e apiError
		_ = json.NewDecoder(io.LimitReader(resp.Body, maxErrorBody)).Decode(&e)
		return &APIError{Status: resp.StatusCode, Message: e.Error}
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Health returns nil when the helper answers.
func (c *Client) Health(ctx context.Context) error {
	return c.do(ctx, http.MethodGet, "/api/v1/health", nil, nil)
}

// Resume returns the start-of-session card ("" when there is nothing).
func (c *Client) Resume(ctx context.Context, project, tool, session string) (string, error) {
	q := url.Values{"project": {project}, "tool": {tool}, "session": {session}}
	var out struct {
		Text    string `json:"text"`
		Private bool   `json:"private"`
	}
	err := c.do(ctx, http.MethodGet, "/api/v1/resume?"+q.Encode(), nil, &out)
	if err == nil && out.Private {
		return "", ErrPrivate
	}
	return out.Text, err
}

// Search runs a search.
func (c *Client) Search(ctx context.Context, q store.SearchQuery) ([]store.SearchHit, error) {
	v := url.Values{}
	for k, s := range map[string]string{"q": q.Text, "project": q.Project, "type": q.Type, "tool": q.Tool} {
		if s != "" {
			v.Set(k, s)
		}
	}
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	var out struct {
		Results []store.SearchHit `json:"results"`
	}
	err := c.do(ctx, http.MethodGet, "/api/v1/search?"+v.Encode(), nil, &out)
	return out.Results, err
}

// GetNotes fetches full notes; a non-empty tool limits them to that tool's notes.
func (c *Client) GetNotes(ctx context.Context, ids []int64, tool string) ([]store.Note, error) {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.FormatInt(id, 10)
	}
	var out struct {
		Notes []store.Note `json:"notes"`
	}
	q := url.Values{"ids": {strings.Join(parts, ",")}}
	if tool != "" {
		q.Set("tool", tool)
	}
	err := c.do(ctx, http.MethodGet, "/api/v1/notes?"+q.Encode(), nil, &out)
	return out.Notes, err
}

// Timeline returns notes around a note; a non-empty tool limits them to that tool's notes.
func (c *Client) Timeline(ctx context.Context, id int64, before, after int, tool string) ([]store.SearchHit, error) {
	q := url.Values{"id": {strconv.FormatInt(id, 10)}, "before": {strconv.Itoa(before)}, "after": {strconv.Itoa(after)}}
	if tool != "" {
		q.Set("tool", tool)
	}
	var out struct {
		Results []store.SearchHit `json:"results"`
	}
	err := c.do(ctx, http.MethodGet, "/api/v1/timeline?"+q.Encode(), nil, &out)
	return out.Results, err
}

// CreateNote saves a note.
func (c *Client) CreateNote(ctx context.Context, n store.NewNote) (store.Note, error) {
	var out store.Note
	err := c.do(ctx, http.MethodPost, "/api/v1/notes", n, &out)
	return out, err
}

// MeaningStatus is the helper's view of search by meaning.
type MeaningStatus struct {
	Enabled bool      `json:"enabled"`
	Indexed int       `json:"indexed"`
	Total   int       `json:"total"`
	Model   string    `json:"model"`
	Loaded  bool      `json:"loaded"`
	Error   string    `json:"error"`
	ErrorAt time.Time `json:"error_at"`
	RetryAt time.Time `json:"retry_at"`
	Dir     string    `json:"dir"`
}

// Meaning returns the helper's search-by-meaning status; with retry, the
// helper first tries to load the model again.
func (c *Client) Meaning(ctx context.Context, retry bool) (MeaningStatus, error) {
	var st MeaningStatus
	if retry {
		return st, c.do(ctx, http.MethodPost, "/api/v1/meaning/retry", struct{}{}, &st)
	}
	return st, c.do(ctx, http.MethodGet, "/api/v1/meaning", nil, &st)
}
