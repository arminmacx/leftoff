// Package update finds out whether a newer leftoff has been released and
// downloads it (owner-approved outside call, 2026-11-28: GitHub's release
// page for leftoff, nothing about the user is sent).
package update

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Where releases are published, and limits.
const (
	Repo        = "arminmacx/leftoff"
	APIBase     = "https://api.github.com/repos/" + Repo
	DownloadURL = "https://github.com/" + Repo + "/releases/download"

	CheckEvery   = 24 * time.Hour   // at most one check a day
	CheckTimeout = 10 * time.Second // per check
	// MaxDownloadBytes caps one archive (a release archive is ~25 MB).
	MaxDownloadBytes = 200 << 20
	// MaxMetadataBytes caps the release description and SHA256SUMS
	// (both a few hundred bytes).
	MaxMetadataBytes = 1 << 20
	// EnvBase replaces GitHub (APIBase and DownloadURL) for tests.
	EnvBase = "LEFTOFF_UPDATE_BASE"
)

// ErrNoReleases: GitHub shows no leftoff release to this computer. That is
// the case while the project isn't public (GitHub then answers 404 to
// anyone not signed in), so whether a newer version is out is unknown.
var ErrNoReleases = errors.New("GitHub shows no leftoff releases to this computer")

// StateFile, in the data folder, holds the last check.
const StateFile = "update.json"

// State is the last check's result.
type State struct {
	CheckedAt time.Time `json:"checked_at"`
	Latest    string    `json:"latest"` // e.g. "0.21.0"; empty if unknown
}

// Load reads the last check; a missing or broken file is an empty state.
func Load(dataDir string) State {
	var s State
	if data, err := os.ReadFile(filepath.Join(dataDir, StateFile)); err == nil {
		json.Unmarshal(data, &s)
	}
	return s
}

func save(dataDir string, s State) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	tmp := filepath.Join(dataDir, StateFile+".tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dataDir, StateFile))
}

// Due reports whether a check is due.
func (s State) Due(now time.Time) bool { return now.Sub(s.CheckedAt) >= CheckEvery }

// Newer reports whether release version a is newer than b ("0.21.0" >
// "0.20.0"). Versions that aren't x.y.z or x.y.z-beta.N (a development
// build) never are. A beta comes before its release.
func Newer(a, b string) bool {
	pa, ba, okA := parse(a)
	pb, bb, okB := parse(b)
	if !okA || !okB {
		return false
	}
	for i := range pa {
		if pa[i] != pb[i] {
			return pa[i] > pb[i]
		}
	}
	if ba == 0 || bb == 0 { // the release itself is newer than any of its betas
		return ba == 0 && bb != 0
	}
	return ba > bb
}

// betaMark starts a test version's suffix: 0.29.0-beta.3 is the third test
// build before 0.29.0. Betas are GitHub pre-releases, which the newest-release
// lookup leaves out, so only someone already running a beta is offered one.
const betaMark = "-beta."

// Parse reads an x.y.z release version, or an x.y.z-beta.N test version.
func Parse(v string) ([3]int, bool) {
	core, _, ok := parse(v)
	return core, ok
}

// IsBeta reports whether v is a test version.
func IsBeta(v string) bool {
	_, beta, ok := parse(v)
	return ok && beta > 0
}

// parse also returns the beta number, 0 for a release.
func parse(v string) (core [3]int, beta int, ok bool) {
	v = strings.TrimPrefix(v, "v")
	if i := strings.Index(v, betaMark); i >= 0 {
		n, err := strconv.Atoi(v[i+len(betaMark):])
		if err != nil || n < 1 {
			return core, 0, false
		}
		v, beta = v[:i], n
	}
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return core, 0, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return core, 0, false
		}
		core[i] = n
	}
	return core, beta, true
}

func bases() (api, download string) {
	if b := os.Getenv(EnvBase); b != "" {
		return b + "/api", b + "/download"
	}
	return APIBase, DownloadURL
}

func get(ctx context.Context, url, userAgent string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent) // GitHub requires one
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		resp.Body.Close()
		return nil, fmt.Errorf("%w (%s answered %s)", ErrNoReleases, url, resp.Status)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("%s answered %s", url, resp.Status)
	}
	return resp, nil
}

// Latest asks GitHub for the newest release's version. Someone running a
// beta is also offered newer betas.
func Latest(ctx context.Context, current string) (string, error) {
	api, _ := bases()
	if IsBeta(current) {
		return newestWithBetas(ctx, api, current)
	}
	resp, err := get(ctx, api+"/releases/latest", "leftoff/"+current)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var r struct {
		Tag string `json:"tag_name"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, MaxMetadataBytes)).Decode(&r); err != nil {
		return "", err
	}
	v := strings.TrimPrefix(r.Tag, "v")
	if _, ok := Parse(v); !ok {
		return "", fmt.Errorf("unexpected release name %q", r.Tag)
	}
	return v, nil
}

// releasesListed is how many of the most recent releases a beta looks at.
const releasesListed = 30

// newestWithBetas is the newest of the recent releases, betas included
// (GitHub lists them newest first; drafts aren't shown to others).
func newestWithBetas(ctx context.Context, api, current string) (string, error) {
	resp, err := get(ctx, api+"/releases?per_page="+strconv.Itoa(releasesListed), "leftoff/"+current)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var rs []struct {
		Tag   string `json:"tag_name"`
		Draft bool   `json:"draft"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, MaxMetadataBytes)).Decode(&rs); err != nil {
		return "", err
	}
	best := ""
	for _, r := range rs {
		v := strings.TrimPrefix(r.Tag, "v")
		if _, ok := Parse(v); ok && !r.Draft && (best == "" || Newer(v, best)) {
			best = v
		}
	}
	if best == "" {
		return "", errors.New("GitHub lists no leftoff release")
	}
	return best, nil
}

// Check asks for the newest release when a check is due and records it.
func Check(ctx context.Context, dataDir, current string, now time.Time) (State, error) {
	s := Load(dataDir)
	if !s.Due(now) {
		return s, nil
	}
	ctx, cancel := context.WithTimeout(ctx, CheckTimeout)
	defer cancel()
	latest, err := Latest(ctx, current)
	s.CheckedAt = now // a failed check waits a day too: no retry storm while offline
	if err == nil {
		s.Latest = latest
	}
	if serr := save(dataDir, s); err == nil {
		err = serr
	}
	return s, err
}

// Notice is the line shown at session start when a newer release is
// known, or "".
func Notice(dataDir, current string) string {
	s := Load(dataDir)
	if !Newer(s.Latest, current) {
		return ""
	}
	return fmt.Sprintf("Update: leftoff %s is out (you have %s). Run `leftoff update` in a terminal.", s.Latest, current)
}

// ArchiveName is the release archive for a system.
func ArchiveName(goos, goarch string) string {
	name := "leftoff_" + goos + "_" + goarch
	if goos == "windows" {
		return name + ".zip"
	}
	return name + ".tar.gz"
}

// Download fetches version's archive for goos/goarch, checks it against the
// release's SHA256SUMS, and unpacks the named programs into dir. It
// returns their paths by name. progress, when not nil, is told how much of
// the archive has arrived (total is -1 when the server doesn't say).
// Programs in optional are unpacked when the archive has them.
func Download(ctx context.Context, version, goos, goarch, dir string, names, optional []string, progress func(done, total int64)) (map[string]string, error) {
	_, base := bases()
	archive := ArchiveName(goos, goarch)
	ua := "leftoff/" + version
	sums, err := fetch(ctx, base+"/v"+version+"/SHA256SUMS", ua, MaxMetadataBytes, nil)
	if err != nil {
		return nil, err
	}
	want := ""
	sc := bufio.NewScanner(bytes.NewReader(sums))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == archive {
			want = f[0]
		}
	}
	if want == "" {
		return nil, fmt.Errorf("%s is not in the release's checksums", archive)
	}
	data, err := fetch(ctx, base+"/v"+version+"/"+archive, ua, MaxDownloadBytes, progress)
	if err != nil {
		return nil, err
	}
	if got := sha256.Sum256(data); hex.EncodeToString(got[:]) != want {
		return nil, errors.New("the download doesn't match the release's checksum; nothing was changed")
	}
	return unpack(data, goos == "windows", dir, names, optional)
}

func fetch(ctx context.Context, url, ua string, limit int64, progress func(done, total int64)) ([]byte, error) {
	resp, err := get(ctx, url, ua)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var body io.Reader = resp.Body
	if progress != nil {
		body = &counter{r: body, total: resp.ContentLength, progress: progress}
	}
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is larger than expected", url)
	}
	return data, nil
}

// counter reports how much has been read through it.
type counter struct {
	r        io.Reader
	done     int64
	total    int64
	progress func(done, total int64)
}

func (c *counter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.done += int64(n)
	c.progress(c.done, c.total)
	return n, err
}

// unpack writes the archive's files with the given base names (inside its
// one top folder) into dir.
func unpack(data []byte, isZip bool, dir string, names, optional []string) (map[string]string, error) {
	wanted := map[string]bool{}
	for _, n := range append(append([]string{}, names...), optional...) {
		wanted[n] = true
	}
	out := map[string]string{}
	write := func(name string, r io.Reader) error {
		if strings.Count(name, "/") != 1 || !wanted[path.Base(name)] {
			return nil // only top-level programs of the archive's folder
		}
		dest := filepath.Join(dir, path.Base(name))
		f, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err != nil {
			return err
		}
		if _, err := io.Copy(f, io.LimitReader(r, MaxDownloadBytes)); err != nil {
			f.Close()
			return err
		}
		out[path.Base(name)] = dest
		return f.Close()
	}
	if isZip {
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return nil, err
		}
		for _, f := range zr.File {
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			err = write(f.Name, rc)
			rc.Close()
			if err != nil {
				return nil, err
			}
		}
	} else {
		gz, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		tr := tar.NewReader(gz)
		for {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, err
			}
			if h.Typeflag == tar.TypeReg {
				if err := write(h.Name, tr); err != nil {
					return nil, err
				}
			}
		}
	}
	for _, n := range names {
		if out[n] == "" {
			return nil, fmt.Errorf("%s is missing from the download", n)
		}
	}
	return out, nil
}
