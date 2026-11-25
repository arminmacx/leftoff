package main

import (
	"context"
	"debug/elf"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/arminmacx/leftoff-mem/internal/tlscert"
)

// healthTimeout bounds `leftoff server health` (Docker's health check).
const healthTimeout = 5 * time.Second

// serverHealth asks the server on this machine whether it answers, over
// HTTPS pinned to its own certificate. Exit status 0 means healthy.
func serverHealth(dir string, args []string) error {
	fs := flag.NewFlagSet("health", flag.ContinueOnError)
	addr := fs.String("addr", ServerAddr, "where the server listens")
	if err := fs.Parse(args); err != nil {
		return err
	}
	_, port, err := net.SplitHostPort(*addr)
	if err != nil {
		return fmt.Errorf("bad -addr: %w", err)
	}
	cert, err := tlscert.Load(dir)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: healthTimeout, Transport: &http.Transport{Proxy: nil, TLSClientConfig: tlscert.Pinned(tlscert.Fingerprint(cert.Certificate[0]))}}
	ctx, cancel := context.WithTimeout(context.Background(), healthTimeout)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://127.0.0.1:"+port+"/api/v1/server", nil)
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("the server doesn't answer: %w", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the server answered %s", resp.Status)
	}
	fmt.Println("ok")
	return nil
}

// Image settings (SPEC.md §3c).
const (
	ImageUser         = "65532:65532" // not root; owns /data
	HealthEvery       = "30s"
	HealthStartPeriod = "20s"
	HealthRetries     = 3
	ImageStopGrace    = "15s" // ShutdownGrace plus margin
	maxTagLen         = 128   // Docker's limit on a tag's length
)

// Files `leftoff server bundle` writes. The image is built from the
// leftoff program next to the Dockerfile; "scratch" is Docker's built-in
// empty image, so nothing is downloaded (SPEC.md §3c). {{…}} are filled
// from the settings above.
const (
	bundleDockerfile = `# leftoff server, built from the leftoff program in this folder.
# Nothing is downloaded: "scratch" is Docker's built-in empty image. So this
# image has no shell: a terminal from Docker web interfaces can't open in it.
# Run leftoff commands with: docker compose exec leftoff /leftoff <command>
# For an image with a shell, use ghcr.io/arminmacx/leftoff-server instead.
FROM scratch
COPY leftoff /leftoff
# An empty data folder owned by the leftoff user, so the volume starts with that owner.
COPY --chown={{USER}} data/ /data/
ENV LEFTOFF_DATA_DIR=/data
USER {{USER}}
EXPOSE {{PORT}}
ENTRYPOINT ["/leftoff"]
CMD ["serve", "-server"]
`
	bundleCompose = `# leftoff server.
#   Start or update:      docker compose up -d --build
#   First set-up:         open https://<this machine's address>:{{PORT}} in a browser
#   Logs:                 docker compose logs -f
#   Forgotten password:   docker compose exec leftoff /leftoff server reset-admin
# The memory lives in the volume "leftoff-data"; it survives updates and restarts.
# This is the offline image: it has no shell, so the terminal button of Docker web
# interfaces (Dockhand, Portainer) can't open it. Run leftoff commands as above.
# With internet access, the published image has a shell: in place of "build: .",
# use "image: ghcr.io/arminmacx/leftoff-server:{{TAG}}".
services:
  leftoff:
    build: .
    image: leftoff-server:{{TAG}}
    restart: unless-stopped
    ports:
      - "{{PORT}}:{{PORT}}"
    volumes:
      - leftoff-data:/data
    healthcheck:
      test: ["CMD", "/leftoff", "server", "health"]
      interval: {{HEALTH_EVERY}}
      timeout: {{HEALTH_TIMEOUT}}
      retries: {{HEALTH_RETRIES}}
      start_period: {{HEALTH_START}}
    stop_grace_period: {{STOP_GRACE}}

volumes:
  leftoff-data:
`
)

// serverBundle writes a folder to build and run the server image with:
// the leftoff program, a Dockerfile and compose.yaml.
func serverBundle(args []string) error {
	fs := flag.NewFlagSet("bundle", flag.ContinueOnError)
	binary := fs.String("binary", "", "the Linux leftoff program to put in the image (default: this one, on Linux)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: leftoff server bundle [-binary <linux leftoff>] <folder>")
	}
	out := fs.Arg(0)
	src := *binary
	if src == "" {
		if runtime.GOOS != "linux" {
			return errors.New("the image needs the Linux build of leftoff; pass it with -binary")
		}
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		src = exe
	}
	arch, err := staticLinux(src)
	if err != nil {
		return err
	}
	_, port, err := net.SplitHostPort(ServerAddr)
	if err != nil {
		return err
	}
	fill := strings.NewReplacer("{{USER}}", ImageUser, "{{PORT}}", port, "{{TAG}}", imageTag(version),
		"{{HEALTH_EVERY}}", HealthEvery, "{{HEALTH_TIMEOUT}}", (healthTimeout + time.Second).String(),
		"{{HEALTH_RETRIES}}", strconv.Itoa(HealthRetries), "{{HEALTH_START}}", HealthStartPeriod, "{{STOP_GRACE}}", ImageStopGrace)
	if err := os.MkdirAll(filepath.Join(out, "data"), 0o755); err != nil {
		return err
	}
	if err := copyFile(src, filepath.Join(out, "leftoff"), 0o755); err != nil {
		return err
	}
	files := map[string]string{
		"Dockerfile":    fill.Replace(bundleDockerfile),
		"compose.yaml":  fill.Replace(bundleCompose),
		"data/.keep":    "",
		".dockerignore": "*\n!leftoff\n!data\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(out, name), []byte(content), 0o644); err != nil {
			return err
		}
	}
	fmt.Printf("Wrote the leftoff server image files to %s (for linux/%s Docker machines).\n"+
		"Copy that folder to the Docker machine and run there:\n\n"+
		"  docker compose up -d --build\n\n"+
		"Then open https://<that machine's address>:%s to set it up.\n", out, arch, port)
	return nil
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// staticLinux checks that path is a Linux program that needs no system
// libraries (the image has none) and returns its architecture.
func staticLinux(path string) (string, error) {
	f, err := elf.Open(path)
	if err != nil {
		return "", fmt.Errorf("%s isn't a Linux program; pass the Linux build of leftoff with -binary", path)
	}
	defer f.Close()
	for _, p := range f.Progs {
		if p.Type == elf.PT_INTERP {
			return "", fmt.Errorf("%s needs system libraries and won't start in the image; use a build made with CGO_ENABLED=0", path)
		}
	}
	switch f.Machine {
	case elf.EM_X86_64:
		return "amd64", nil
	case elf.EM_AARCH64:
		return "arm64", nil
	}
	return f.Machine.String(), nil
}

// imageTag turns a version into a valid Docker tag ([A-Za-z0-9_.-], at
// most maxTagLen characters, not starting with . or -).
func imageTag(v string) string {
	var b strings.Builder
	for _, r := range v {
		if r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '.' || r == '-') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	tag := strings.TrimLeft(b.String(), ".-")
	if tag == "" {
		tag = "latest"
	}
	if len(tag) > maxTagLen {
		tag = tag[:maxTagLen]
	}
	return tag
}
