package main

import (
	"bufio"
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

	"github.com/arminmacx/leftoff-mem/internal/api"
	"github.com/arminmacx/leftoff-mem/internal/auth"
	"github.com/arminmacx/leftoff-mem/internal/pairing"
	"github.com/arminmacx/leftoff-mem/internal/remote"
	"github.com/arminmacx/leftoff-mem/internal/settings"
	"github.com/arminmacx/leftoff-mem/internal/store"
	"github.com/arminmacx/leftoff-mem/internal/tlscert"
)

// testInstaller answers with the given lines and records commands.
func testInstaller(t *testing.T, goos, answers string, onPath ...string) (*installer, *strings.Builder, *[]string) {
	t.Helper()
	out := &strings.Builder{}
	var ran []string
	ins := &installer{in: bufio.NewReader(strings.NewReader(answers)), out: out, goos: goos, interact: true, dir: t.TempDir(),
		lookPath: func(name string) (string, error) {
			for _, p := range onPath {
				if p == name {
					return "/usr/bin/" + name, nil
				}
			}
			return "", errors.New("not found")
		},
		run: func(name string, args ...string) (string, error) {
			ran = append(ran, name+" "+strings.Join(args, " "))
			return "", nil
		},
		runLive: func(name string, args ...string) error {
			ran = append(ran, name+" "+strings.Join(args, " "))
			return nil
		},
		docker: []string{"docker"},
	}
	return ins, out, &ran
}

func TestAskAndConfirm(t *testing.T) {
	ins, _, _ := testInstaller(t, "linux", "\n7\n2\ny\n\n")
	opts := []option{{"a", ""}, {"b", ""}}
	if i, _ := ins.ask("q", opts, 0); i != 0 {
		t.Errorf("Enter took %d", i)
	}
	if i, _ := ins.ask("q", opts, 0); i != 1 { // 7 is refused, then 2
		t.Errorf("got %d", i)
	}
	if ok, _ := ins.confirm("q", false); !ok {
		t.Error("y not taken")
	}
	if ok, _ := ins.confirm("q", true); !ok {
		t.Error("Enter didn't take the default")
	}
	quiet, _, _ := testInstaller(t, "linux", "")
	quiet.interact = false
	if _, err := quiet.ask("Where?", opts, 0); err == nil {
		t.Error("asked without a terminal")
	}
	quiet.yes = true
	if i, err := quiet.ask("Where?", opts, 1); err != nil || i != 1 {
		t.Errorf("-yes: %d %v", i, err)
	}
}

func TestPickTools(t *testing.T) {
	found := installTools[:3]
	if got, _ := pickTools("", found); len(got) != 3 {
		t.Error("Enter should pick all")
	}
	if got, _ := pickTools("none", found); len(got) != 0 {
		t.Error("none")
	}
	if got, _ := pickTools("1,3", found); len(got) != 2 || got[1].id != found[2].id {
		t.Errorf("1,3: %v", got)
	}
	if _, err := pickTools("4", found); err == nil {
		t.Error("out of range accepted")
	}
}

func TestRemoteInstructions(t *testing.T) {
	ins, out, _ := testInstaller(t, "linux", "")
	ins.remoteInstructions("ghcr.io/arminmacx/leftoff-server:0.15.0")
	s := out.String()
	for _, want := range []string{
		"docker run -d --name leftoff-server --restart unless-stopped -p 47475:47475 -v leftoff-data:/data ghcr.io/arminmacx/leftoff-server:0.15.0",
		"image: ghcr.io/arminmacx/leftoff-server:0.15.0", `- "47475:47475"`, "https://<that machine's address>:47475",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("instructions lack %q:\n%s", want, s)
		}
	}
}

func TestDockerInstallPerSystem(t *testing.T) {
	cases := []struct {
		goos   string
		onPath []string
		want   string // first command run, or the error text
		runs   bool
	}{
		{"linux", []string{"curl"}, "curl -fsSL https://get.docker.com -o", true},
		{"linux", nil, dockerEngineDocsURL, false},
		{"darwin", []string{"brew"}, "brew install --cask docker-desktop", true},
		{"darwin", nil, dockerDesktopURL, false},
		{"windows", []string{"winget"}, "winget install -e --id Docker.DockerDesktop", true},
		{"windows", nil, dockerDesktopURL, false},
	}
	for _, c := range cases {
		ins, out, ran := testInstaller(t, c.goos, "y\n", c.onPath...)
		err := ins.installDocker(false)
		if c.runs {
			if err != nil || len(*ran) == 0 || !strings.HasPrefix((*ran)[0], c.want) || !strings.Contains(out.String(), c.want) {
				t.Errorf("%s %v: err %v ran %v", c.goos, c.onPath, err, *ran)
			}
		} else if err == nil || !strings.Contains(err.Error(), c.want) || len(*ran) != 0 {
			t.Errorf("%s without its installer: err %v ran %v", c.goos, err, *ran)
		}
	}
	// Saying no runs nothing.
	ins, _, ran := testInstaller(t, "darwin", "n\n", "brew")
	if err := ins.installDocker(false); err == nil || len(*ran) != 0 {
		t.Errorf("declined install: %v %v", err, *ran)
	}
}

func TestDockerPermissionUsesSudo(t *testing.T) {
	ins, _, _ := testInstaller(t, "linux", "y\n", "docker")
	calls := 0
	ins.run = func(name string, args ...string) (string, error) {
		calls++
		if name == "docker" {
			return "permission denied while trying to connect to the Docker daemon socket", errors.New("exit 1")
		}
		return "29.10.0", nil // via sudo
	}
	if err := ins.dockerAnswers(); err != nil || ins.docker[0] != "sudo" {
		t.Fatalf("sudo fallback: %v %v", err, ins.docker)
	}
}

// repairWith pairs dir again with the same server using a fresh admin-made code.
func repairWith(t *testing.T, dir string, s *store.Store) {
	t.Helper()
	cfg, _, _ := remote.Load(dir)
	// A second device on the same server, as pairing again would give.
	key := "lo_second" + strings.Repeat("x", 30)
	d, err := s.AddDevice(context.Background(), "again", authDigest(key))
	if err != nil {
		t.Fatal(err)
	}
	cfg.DeviceKey, cfg.DeviceID = key, d.ID
	if err := remote.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
}

// pairedWithTestServer starts the real server-mode API over TLS and pairs dir with it.
func pairedWithTestServer(t *testing.T, dir string) *store.Store {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	sdir := t.TempDir()
	s, err := store.Open(context.Background(), store.Options{Dir: sdir, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	cert, _, _ := tlscert.LoadOrCreate(sdir)
	srv := httptest.NewUnstartedServer(api.New(s, logger, "test", nil, nil).WithServerMode(tlscert.Fingerprint(cert.Certificate[0])).Handler())
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	resp, err := c.Get(srv.URL + "/api/v1/server")
	if err != nil {
		t.Fatal(err)
	}
	var info struct {
		PairingCode string `json:"pairing_code"`
	}
	json.NewDecoder(resp.Body).Decode(&info)
	resp.Body.Close()
	code, _ := pairing.Decode(info.PairingCode)
	cfg, _, err := remote.Pair(context.Background(), code, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Save(dir, cfg); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestMoveMemoryOnceAndPrivate(t *testing.T) {
	ins, out, _ := testInstaller(t, "linux", "")
	local, err := store.Open(context.Background(), store.Options{Dir: ins.dir, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	for i, p := range []string{"/w/app", "/w/app", "/w/secret"} {
		if _, err := local.CreateNote(context.Background(), store.LocalUserID, store.NewNote{Project: p, Tool: "claude-code", Type: "decision",
			Title: "Note " + string(rune('A'+i)), Source: "explicit"}); err != nil {
			t.Fatal(err)
		}
	}
	local.Close()
	settings.Save(ins.dir, settings.Settings{Ignored: []string{"/w/secret"}})
	server := pairedWithTestServer(t, ins.dir)

	if err := ins.moveMemory("yes"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Sent 2 notes") {
		t.Fatalf("output: %s", out.String())
	}
	hits, _ := server.Search(context.Background(), store.LocalUserID, store.SearchQuery{Limit: 10})
	if len(hits) != 2 {
		t.Fatalf("server has %d notes", len(hits))
	}
	for _, h := range hits {
		if h.Project == "/w/secret" {
			t.Fatal("a private folder's note was sent")
		}
	}
	out.Reset()
	if err := ins.moveMemory("yes"); err != nil || !strings.Contains(out.String(), "Sent 0 notes") || !strings.Contains(out.String(), "2 were already there") {
		t.Fatalf("second run: %v %s", err, out.String())
	}
	// Pairing again gives a new device number; the notes still go once.
	repairWith(t, ins.dir, server)
	out.Reset()
	if err := ins.moveMemory("yes"); err != nil || !strings.Contains(out.String(), "Sent 0 notes") {
		t.Fatalf("after pairing again: %v %s", err, out.String())
	}
	if hits, _ := server.Search(context.Background(), store.LocalUserID, store.SearchQuery{Limit: 10}); len(hits) != 2 {
		t.Fatalf("notes sent twice: %d", len(hits))
	}
}

func authDigest(s string) string { return auth.Digest(s) }

func TestConnectedToolsFollowsTheConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", "")
	t.Setenv("COPILOT_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("PATH", t.TempDir()) // never run the real claude CLI from a test
	dir := t.TempDir()
	if got := connectedTools(dir); len(got) != 0 {
		t.Fatalf("nothing connected yet: %v", got)
	}
	if err := connectCommand(dir, true, []string{"claude-code", "-no-mcp"}); err != nil {
		t.Fatal(err)
	}
	got := connectedTools(dir)
	if len(got) != 1 || got[0].id != "claude-code" {
		t.Fatalf("after connecting Claude Code: %v", got)
	}
	if err := disconnectCommand(dir, []string{"claude-code"}); err != nil {
		t.Fatal(err)
	}
	if got := connectedTools(dir); len(got) != 0 {
		t.Fatalf("after disconnecting: %v", got)
	}
}
