package update

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"0.21.0", "0.20.0", true}, {"0.20.0", "0.20.0", false}, {"0.19.9", "0.20.0", false}, {"1.0.0", "0.99.99", true},
		{"0.10.0", "0.9.0", true}, {"v0.21.0", "0.20.0", true}, {"0.21.0", "dev", false}, {"", "0.20.0", false},
		{"0.29.0-beta.2", "0.29.0-beta.1", true}, {"0.29.0-beta.10", "0.29.0-beta.9", true}, {"0.29.0", "0.29.0-beta.3", true},
		{"0.29.0-beta.3", "0.29.0", false}, {"0.29.0-beta.1", "0.28.3", true}, {"0.28.4", "0.29.0-beta.1", false},
		{"0.29.0-beta.0", "0.28.0", false}, {"0.29.0-rc.1", "0.28.0", false}, {"0.29.0-beta.", "0.28.0", false}} {
		if got := Newer(c.a, c.b); got != c.want {
			t.Errorf("Newer(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

func TestCheckOncePerDayAndNotice(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/api/releases/latest" || !strings.HasPrefix(r.UserAgent(), "leftoff/") {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`{"tag_name": "v0.21.0"}`))
	}))
	defer srv.Close()
	t.Setenv(EnvBase, srv.URL)
	dir := t.TempDir()
	now := time.Now()
	if s, err := Check(context.Background(), dir, "0.20.0", now); err != nil || s.Latest != "0.21.0" {
		t.Fatalf("%+v %v", s, err)
	}
	Check(context.Background(), dir, "0.20.0", now.Add(time.Hour))
	if calls != 1 {
		t.Fatalf("asked GitHub %d times within a day", calls)
	}
	if n := Notice(dir, "0.20.0"); !strings.Contains(n, "0.21.0") || !strings.Contains(n, "leftoff update") {
		t.Fatalf("notice %q", n)
	}
	if n := Notice(dir, "0.21.0"); n != "" {
		t.Fatalf("up to date, but %q", n)
	}
}

func release(t *testing.T, windows bool) (archive []byte, name string) {
	t.Helper()
	var buf bytes.Buffer
	if windows {
		zw := zip.NewWriter(&buf)
		for _, f := range []string{"leftoff_windows_amd64/", "leftoff_windows_amd64/leftoff.exe", "leftoff_windows_amd64/leftoffw.exe", "leftoff_windows_amd64/README.md"} {
			w, _ := zw.Create(f)
			if !strings.HasSuffix(f, "/") {
				w.Write([]byte("program " + f))
			}
		}
		zw.Close()
		return buf.Bytes(), "leftoff_windows_amd64.zip"
	}
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range []string{"leftoff_linux_amd64/leftoff", "leftoff_linux_amd64/leftoff-index", "leftoff_linux_amd64/third-party-licenses/leftoff"} {
		body := []byte("program " + f)
		tw.WriteHeader(&tar.Header{Name: f, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg})
		tw.Write(body)
	}
	tw.Close()
	gz.Close()
	return buf.Bytes(), "leftoff_linux_amd64.tar.gz"
}

func TestDownloadChecksAndUnpacks(t *testing.T) {
	for _, windows := range []bool{false, true} {
		archive, name := release(t, windows)
		sum := sha256.Sum256(archive)
		sums := hex.EncodeToString(sum[:]) + "  " + name + "\n"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/download/v0.21.0/SHA256SUMS":
				w.Write([]byte(sums))
			case "/download/v0.21.0/" + name:
				w.Write(archive)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Setenv(EnvBase, srv.URL)
		goos, names := "linux", []string{"leftoff"}
		if windows {
			goos, names = "windows", []string{"leftoff.exe", "leftoffw.exe"}
		}
		dir := t.TempDir()
		var done, total int64
		got, err := Download(context.Background(), "0.21.0", goos, "amd64", dir, names, []string{"leftoff-index"}, func(d, t int64) { done, total = d, t })
		if err != nil {
			t.Fatal(err)
		}
		if n := int64(len(archive)); done != n || (total != n && total != -1) {
			t.Fatalf("progress ended at %d of %d; the archive has %d bytes", done, total, n)
		}
		for _, n := range names {
			data, _ := os.ReadFile(got[n])
			if !strings.HasSuffix(string(data), "/"+n) {
				t.Fatalf("%s holds %q (only the top-level program counts)", n, data)
			}
		}
		// An optional program is unpacked when the archive has it (here the
		// Linux one), and its absence isn't an error.
		if _, has := got["leftoff-index"]; has == windows {
			t.Fatalf("leftoff-index unpacked: %v (windows archive: %v)", has, windows)
		}
		// A changed archive is refused.
		sums = strings.Repeat("0", 64) + "  " + name + "\n"
		if _, err := Download(context.Background(), "0.21.0", goos, "amd64", t.TempDir(), names, nil, nil); err == nil || !strings.Contains(err.Error(), "checksum") {
			t.Fatalf("tampered download: %v", err)
		}
		srv.Close()
	}
}

func TestHiddenReleases(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler()) // GitHub's answer for a private project
	defer srv.Close()
	t.Setenv(EnvBase, srv.URL)
	if _, err := Latest(context.Background(), "0.21.0"); !errors.Is(err, ErrNoReleases) {
		t.Fatalf("got %v", err)
	}
}

// A beta is offered newer betas and releases; a release only releases
// (GitHub's newest-release answer leaves pre-releases out).
func TestBetaSeesBetas(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/releases":
			w.Write([]byte(`[{"tag_name":"v0.29.0-beta.3","draft":true},{"tag_name":"v0.29.0-beta.2"},{"tag_name":"v0.28.4"},{"tag_name":"v0.29.0-beta.1"},{"tag_name":"nightly"}]`))
		case "/api/releases/latest":
			w.Write([]byte(`{"tag_name":"v0.28.4"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	t.Setenv(EnvBase, srv.URL)
	for current, want := range map[string]string{"0.29.0-beta.1": "0.29.0-beta.2", "0.28.3": "0.28.4"} {
		if got, err := Latest(context.Background(), current); err != nil || got != want {
			t.Errorf("Latest(%s) = %q, %v; want %q", current, got, err, want)
		}
	}
}
