package tlscert

import (
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCreateReloadAndPin(t *testing.T) {
	dir := t.TempDir()
	cert, created, err := LoadOrCreate(dir)
	if err != nil || !created {
		t.Fatalf("create: %v created=%v", err, created)
	}
	fp := Fingerprint(cert.Certificate[0])
	if info, err := os.Stat(filepath.Join(dir, Dir, KeyFile)); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatalf("key file mode: %v %v", info.Mode(), err)
	}
	again, created, err := LoadOrCreate(dir)
	if err != nil || created || Fingerprint(again.Certificate[0]) != fp {
		t.Fatalf("reload changed the certificate: %v created=%v", err, created)
	}

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "hi") }))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	defer srv.Close()
	get := func(pin string) error {
		c := &http.Client{Transport: &http.Transport{TLSClientConfig: Pinned(pin)}}
		res, err := c.Get(srv.URL)
		if err == nil {
			res.Body.Close()
		}
		return err
	}
	if err := get(fp); err != nil {
		t.Fatalf("pinned fingerprint refused: %v", err)
	}
	if err := get(strings.ToUpper(fp[:2]) + ":" + fp[2:]); err != nil {
		t.Fatalf("colon/upper-case form refused: %v", err)
	}
	if err := get(strings.Repeat("0", 64)); err == nil || !strings.Contains(err.Error(), "not the paired one") {
		t.Fatalf("wrong fingerprint accepted: %v", err)
	}
}

func TestHalfPairIsReported(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := LoadOrCreate(dir); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(dir, Dir, CertFile))
	if _, _, err := LoadOrCreate(dir); err == nil || !strings.Contains(err.Error(), "only one of") {
		t.Fatalf("half pair: %v", err)
	}
}
