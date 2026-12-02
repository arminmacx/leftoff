package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/arminmacx/leftoff/internal/adapter/antigravity"
	"github.com/arminmacx/leftoff/internal/adapter/claudecode"
	"github.com/arminmacx/leftoff/internal/adapter/codex"
	"github.com/arminmacx/leftoff/internal/adapter/copilot"
	"github.com/arminmacx/leftoff/internal/helper"
	"github.com/arminmacx/leftoff/internal/remote"
	"github.com/arminmacx/leftoff/internal/settings"
	"github.com/arminmacx/leftoff/internal/store"
	"golang.org/x/term"
)

// The server image and how the installer runs it (SPEC.md §3c, §4).
const (
	ServerImage         = "ghcr.io/arminmacx/leftoff-server"
	ServerContainer     = "leftoff-server"
	ServerVolume        = "leftoff-data"
	serverStartWait     = 90 * time.Second // container start (the image is pulled before) until it answers
	serverPoll          = time.Second
	serverProbeTimeout  = 5 * time.Second // one check while waiting for the server
	dockerCheckTimeout  = 15 * time.Second
	dockerDesktopWait   = 5 * time.Minute // waiting for Docker Desktop after installing or starting it
	dockerDesktopURL    = "https://www.docker.com/products/docker-desktop/"
	dockerEngineDocsURL = "https://docs.docker.com/engine/install/"
)

// installer asks the questions and runs the steps of `leftoff install`.
// Everything it touches outside leftoff goes through these fields, so
// tests can drive it.
type installer struct {
	in          *bufio.Reader
	out         io.Writer
	goos        string
	yes         bool // take the recommended answer everywhere
	interact    bool
	dir         string
	explicitDir bool
	lookPath    func(string) (string, error)
	run         func(name string, args ...string) (string, error) // captured output
	runLive     func(name string, args ...string) error           // attached to the terminal (password prompts)
	docker      []string                                          // "docker", or "sudo docker"
}

type option struct{ label, about string }

// ask shows numbered options and returns the chosen index; Enter takes def.
func (ins *installer) ask(question string, opts []option, def int) (int, error) {
	if ins.yes {
		return def, nil
	}
	if !ins.interact {
		return 0, fmt.Errorf("%s: answer with a flag (see leftoff install -h) when not run in a terminal", question)
	}
	fmt.Fprintf(ins.out, "\n%s\n", question)
	for i, o := range opts {
		mark := " "
		if i == def {
			mark = "*"
		}
		fmt.Fprintf(ins.out, "  %s %d) %s\n", mark, i+1, o.label)
		if o.about != "" {
			fmt.Fprintf(ins.out, "       %s\n", o.about)
		}
	}
	for {
		fmt.Fprintf(ins.out, "Choose 1-%d [%d]: ", len(opts), def+1)
		line, err := ins.in.ReadString('\n')
		line = strings.TrimSpace(line)
		if line == "" {
			if err != nil {
				return 0, errors.New("no answer")
			}
			return def, nil
		}
		if n, convErr := strconv.Atoi(line); convErr == nil && n >= 1 && n <= len(opts) {
			return n - 1, nil
		}
		fmt.Fprintf(ins.out, "Type a number from 1 to %d.\n", len(opts))
		if err != nil {
			return 0, errors.New("no answer")
		}
	}
}

// confirm asks a yes/no question; Enter takes def.
func (ins *installer) confirm(question string, def bool) (bool, error) {
	if ins.yes {
		return def, nil
	}
	if !ins.interact {
		return false, fmt.Errorf("%s: answer with a flag (see leftoff install -h) when not run in a terminal", question)
	}
	hint := "[Y/n]"
	if !def {
		hint = "[y/N]"
	}
	fmt.Fprintf(ins.out, "\n%s %s ", question, hint)
	line, err := ins.in.ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "":
		if err != nil && err != io.EOF {
			return false, err
		}
		return def, nil
	case "y", "yes":
		return true, nil
	default:
		return false, nil
	}
}

// text asks for one line of text.
func (ins *installer) text(prompt string) (string, error) {
	if !ins.interact {
		return "", fmt.Errorf("%s: pass it with a flag (see leftoff install -h) when not run in a terminal", prompt)
	}
	fmt.Fprintf(ins.out, "\n%s: ", prompt)
	line, err := ins.in.ReadString('\n')
	line = strings.TrimSpace(line)
	if line == "" && err != nil {
		return "", errors.New("no answer")
	}
	return line, nil
}

// installCommand runs `leftoff install` (SPEC.md §4).
func installCommand(dir string, explicitDir bool, args []string) error {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	mode := fs.String("mode", "", "local or server")
	serverWay := fs.String("server", "", "with -mode server: code (a server already runs), here (run it on this computer with Docker) or remote (another machine)")
	code := fs.String("code", "", "the pairing code from the server's page")
	tools := fs.String("tools", "", "tools to connect: all (detected), none, or a list like claude-code,codex")
	move := fs.String("move", "", "with a server: yes or no to sending this computer's existing notes there")
	name := fs.String("name", "", "this computer's name on the server (default: its host name)")
	image := fs.String("image", "", "server image to run (default "+ServerImage+":<this version>)")
	installDocker := fs.Bool("install-docker", false, "allow installing Docker when it's missing (otherwise you're asked)")
	yes := fs.Bool("yes", false, "take the recommended answer to every question")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ins := &installer{
		in: bufio.NewReader(os.Stdin), out: os.Stdout, goos: runtime.GOOS, yes: *yes, interact: stdinIsTerminal(),
		dir: dir, explicitDir: explicitDir, lookPath: exec.LookPath, run: runCaptured, runLive: runAttached, docker: []string{"docker"},
	}
	if os.Getenv(envRelaunched) == "" {
		fmt.Fprintln(ins.out, "leftoff keeps a memory for your AI coding tools, so a new session starts where the last one stopped.")
	}

	// Run from a download folder? Copy leftoff to its permanent place
	// first and continue from there, so the tools' hooks point at a file
	// that stays (SPEC.md §4).
	if os.Getenv(envRelaunched) == "" {
		dest, moved, err := ins.settle()
		if err != nil {
			return err
		}
		if moved {
			cmd := exec.Command(dest, os.Args[1:]...)
			cmd.Env = append(os.Environ(), envRelaunched+"=1")
			cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
			if err := cmd.Run(); err != nil {
				var exit *exec.ExitError
				if errors.As(err, &exit) {
					os.Exit(exit.ExitCode())
				}
				return err
			}
			return nil
		}
	}
	// Started again from its permanent place (by settle or the install
	// script): that folder must be on the PATH too.
	if os.Getenv(envRelaunched) != "" {
		if exe, err := executable(); err == nil && !onPath(filepath.Dir(exe)) {
			ins.addToPath(filepath.Dir(exe))
		}
	}
	// A helper started by an earlier version keeps running that version
	// until it stops; stop it so the new one takes its place (local mode
	// starts it again below, a hook does in server mode).
	if stopHelper() {
		fmt.Fprintln(ins.out, "Stopped the running leftoff helper so this version takes its place.")
	}
	if exe, err := executable(); err == nil && ins.goos == "windows" {
		removeOldCopies(filepath.Dir(exe))
	}

	m := *mode
	if m == "" {
		i, err := ins.ask("Where should the memory live?", []option{
			{"On this computer", "For one computer. Nothing else to run."},
			{"On a leftoff server", "Several computers share one memory. The server runs in Docker, here or on another machine."},
		}, 0)
		if err != nil {
			return err
		}
		m = []string{"local", "server"}[i]
	}
	switch m {
	case "local":
		if err := ins.local(); err != nil {
			return err
		}
	case "server":
		img := *image
		if img == "" {
			img = ServerImage + ":" + imageTag(version)
			if version == "dev" {
				img = ""
			}
		}
		if err := ins.server(*serverWay, *code, *name, img, *installDocker); err != nil {
			return err
		}
	default:
		return fmt.Errorf("-mode must be local or server, not %q", m)
	}
	if err := ins.connectTools(*tools); err != nil {
		return err
	}
	if m == "server" {
		if *move != "" && *move != "yes" && *move != "no" {
			return fmt.Errorf("-move must be yes or no, not %q", *move)
		}
		if err := ins.moveMemory(*move); err != nil {
			return err
		}
	}
	fmt.Fprintln(ins.out, "\nDone. Start a new session in a connected AI tool; leftoff records it and the next session picks up from there.")
	return nil
}

// envRelaunched marks an installer started again from leftoff's permanent place.
const envRelaunched = "LEFTOFF_INSTALL_RELAUNCHED"

// installDir is where leftoff lives for good: the folder the install
// scripts use.
func installDir(goos string) (string, error) {
	if goos == "windows" {
		if d := os.Getenv("LOCALAPPDATA"); d != "" {
			return filepath.Join(d, "Programs", "leftoff"), nil
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if goos == "windows" {
		return filepath.Join(home, "AppData", "Local", "Programs", "leftoff"), nil
	}
	return filepath.Join(home, ".local", "bin"), nil
}

// onPath reports whether dir is one of the folders on the PATH.
func onPath(dir string) bool {
	for _, p := range filepath.SplitList(os.Getenv("PATH")) {
		if p != "" && sameDir(p, dir) {
			return true
		}
	}
	return false
}

func sameDir(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// settle copies the running leftoff to installDir when it runs from a
// folder that isn't on the PATH (a download or unpacked archive). It
// reports where it put it.
func (ins *installer) settle() (string, bool, error) {
	exe, err := executable()
	if err != nil {
		return "", false, err
	}
	here := filepath.Dir(exe)
	dir, err := installDir(ins.goos)
	if err != nil {
		return "", false, err
	}
	name := "leftoff"
	if ins.goos == "windows" {
		name = "leftoff.exe"
	}
	// Already where it belongs: in a PATH folder (also through a link,
	// as package managers install it), or in leftoff's own folder.
	if found, err := exec.LookPath(name); err == nil {
		if real, err := filepath.EvalSymlinks(found); err == nil && sameDir(real, exe) {
			return exe, false, nil
		}
	}
	if onPath(here) || sameDir(here, dir) {
		if !onPath(here) { // put there by the install script, or an earlier PATH change failed
			ins.addToPath(here)
		}
		return exe, false, nil
	}
	dest := filepath.Join(dir, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", false, err
	}
	if ins.goos == "windows" {
		moveAsideRunning(dir, name)
	}
	if err := copyFile(exe, dest, 0o755); err != nil {
		return "", false, fmt.Errorf("copying leftoff to %s: %w", dir, err)
	}
	if w := filepath.Join(here, windowlessName); ins.goos == "windows" && fileExists(w) {
		moveAsideRunning(dir, windowlessName)
		if err := copyFile(w, filepath.Join(dir, windowlessName), 0o755); err != nil {
			return "", false, fmt.Errorf("copying %s to %s: %w", windowlessName, dir, err)
		}
	}
	if x := filepath.Join(here, indexerName(ins.goos)); fileExists(x) { // the code map's reader
		if ins.goos == "windows" {
			moveAsideRunning(dir, indexerName(ins.goos))
		}
		if err := copyFile(x, filepath.Join(dir, indexerName(ins.goos)), 0o755); err != nil {
			return "", false, fmt.Errorf("copying %s to %s: %w", indexerName(ins.goos), dir, err)
		}
	}
	fmt.Fprintf(ins.out, "\nCopied leftoff to %s, so it stays when you delete the download.\n", dir)
	return dest, true, nil // the copy started from there puts it on the PATH
}

// moveAsideRunning renames dir/name (leftoff.exe, leftoffw.exe, leftoff-index.exe) out of
// the way: a running program can't be replaced on Windows, but it can be
// renamed. Copies left by earlier runs are removed when no longer in use.
func moveAsideRunning(dir, name string) {
	base := strings.TrimSuffix(name, ".exe")
	old, _ := filepath.Glob(filepath.Join(dir, base+".old-*.exe"))
	for _, f := range old {
		os.Remove(f)
	}
	if dest := filepath.Join(dir, name); fileExists(dest) {
		os.Rename(dest, filepath.Join(dir, fmt.Sprintf("%s.old-%d.exe", base, time.Now().UnixNano())))
	}
}

// removeOldCopies deletes the copies moveAsideRunning left in dir, now
// that the helper that ran from them has stopped. A copy still in use
// stays until a later install.
func removeOldCopies(dir string) {
	for _, name := range []string{"leftoff.exe", windowlessName, indexerName("windows")} {
		old, _ := filepath.Glob(filepath.Join(dir, strings.TrimSuffix(name, ".exe")+".old-*.exe"))
		for _, f := range old {
			os.Remove(f)
		}
	}
}

// addToPath puts dir on the user's PATH, so leftoff runs from any
// terminal: the user's Path on Windows (as the install script does), one
// marked line in the shell's startup file elsewhere.
func (ins *installer) addToPath(dir string) {
	if ins.goos != "windows" {
		home, err := os.UserHomeDir()
		file := ""
		if err == nil {
			var changed bool
			file, changed, err = addToProfile(ins.goos, os.Getenv("SHELL"), home, dir)
			if err == nil && changed {
				fmt.Fprintln(ins.out, pathHint(file)+".")
			} else if err == nil {
				fmt.Fprintf(ins.out, "leftoff's folder is on your PATH in new terminals (%s); this one was opened before.\n", file)
			}
		}
		if err != nil {
			fmt.Fprintf(ins.out, "%s isn't on your PATH yet (%v). Add this line to your shell's startup file:\n  export PATH=\"%s:$PATH\"\n", dir, err, dir)
		}
		return
	}
	script := fmt.Sprintf(`$d = %s; $p = [string][Environment]::GetEnvironmentVariable('Path','User'); `+
		`if (-not ($p -split ';' | Where-Object { $_ -eq $d })) { [Environment]::SetEnvironmentVariable('Path', ($(if ($p) { $p.TrimEnd(';') + ';' } else { '' }) + $d), 'User'); 'added' }`, psQuote(dir))
	out, err := ins.run("powershell", "-NoProfile", "-NonInteractive", "-Command", script)
	if err != nil {
		fmt.Fprintf(ins.out, "Couldn't add %s to your PATH (%v); add it in Settings → System → About → Advanced system settings → Environment Variables.\n", dir, err)
		return
	}
	if !strings.Contains(out, "added") {
		fmt.Fprintln(ins.out, "leftoff's folder is on your PATH for terminals started from now on. To use it in this one, close the terminal app completely (every window, also VS Code) and start it again.")
		return
	}
	fmt.Fprintln(ins.out, pathHint(dir)+". Close your terminal app completely (every window, also VS Code) and start it again.")
}

// removeFromPath takes dir off the user's Path on Windows, where
// addToPath or the install script put it.
func (ins *installer) removeFromPath(dir string) {
	script := fmt.Sprintf(`$d = %s.TrimEnd('\'); $p = [string][Environment]::GetEnvironmentVariable('Path','User'); `+
		`$k = @($p -split ';' | Where-Object { $_ -and $_.TrimEnd('\') -ne $d }); `+
		`if ($k.Count -lt @($p -split ';' | Where-Object { $_ }).Count) { [Environment]::SetEnvironmentVariable('Path', ($k -join ';'), 'User'); 'removed' }`, psQuote(dir))
	out, err := ins.run("powershell", "-NoProfile", "-NonInteractive", "-Command", script)
	if err != nil {
		fmt.Fprintf(ins.out, "Couldn't take %s off your PATH (%v); remove it in Settings → System → About → Advanced system settings → Environment Variables.\n", dir, err)
		return
	}
	if strings.Contains(out, "removed") {
		fmt.Fprintln(ins.out, "Took leftoff's folder off your PATH.")
	}
}

// stdinIsTerminal reports whether a person can answer questions; a file
// check isn't enough (/dev/null is a character device too).
func stdinIsTerminal() bool { return term.IsTerminal(int(os.Stdin.Fd())) }

func runCaptured(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), dockerCheckTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	return string(out), err
}

func runAttached(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// local sets up local mode.
func (ins *installer) local() error {
	if cfg, paired, err := remote.Load(ins.dir); err != nil {
		return err
	} else if paired {
		ok, err := ins.confirm(fmt.Sprintf("This computer uses the leftoff server at %s. Use a memory on this computer instead?", cfg.URL), false)
		if err != nil || !ok {
			return err
		}
		if err := unpairCommand(ins.dir); err != nil {
			return err
		}
	}
	addr := helper.Addr()
	if err := helper.Ensure(context.Background(), ins.dir, addr, uiStartWait); err != nil {
		return err
	}
	fmt.Fprintf(ins.out, "\nleftoff runs on this computer. Its dashboard: http://%s/ (or run: leftoff ui)\n", addr)
	return nil
}

// server sets up server mode: pair with a running server, or start one.
func (ins *installer) server(way, code, name, image string, installDocker bool) error {
	if cfg, paired, err := remote.Load(ins.dir); err != nil {
		return err
	} else if paired && code == "" {
		keep, err := ins.confirm(fmt.Sprintf("This computer already uses the leftoff server at %s. Keep it?", cfg.URL), true)
		if err != nil {
			return err
		}
		if keep {
			return nil // go on with tools and memory
		}
	}
	if way == "" && code != "" {
		way = "code"
	}
	if way == "" {
		i, err := ins.ask("Where is the leftoff server?", []option{
			{"It already runs; I have a pairing code", "Copied from the server's page (first set-up) or its Settings → Devices."},
			{"Run it on this computer", "With Docker; other computers on your network can use it too."},
			{"Run it on another machine", "A computer or server with Docker on your network; you start it there with one command."},
		}, 0)
		if err != nil {
			return err
		}
		way = []string{"code", "here", "remote"}[i]
	}
	switch way {
	case "code":
		return ins.pairWithCode(code, name)
	case "remote":
		if image == "" {
			return errors.New("this is a development build of leftoff; pass the server image with -image")
		}
		ins.remoteInstructions(image)
		return ins.pairWithCode(code, name)
	case "here":
		if image == "" {
			return errors.New("this is a development build of leftoff; pass the server image with -image")
		}
		return ins.serverHere(image, code, name, installDocker)
	}
	return fmt.Errorf("-server must be code, here or remote, not %q", way)
}

func (ins *installer) pairWithCode(code, name string) error {
	if code == "" {
		var err error
		if code, err = ins.text("Paste the pairing code (it starts with leftoff1-)"); err != nil {
			return err
		}
	}
	return pairWith(ins.dir, code, name)
}

// runLine is the one `docker run` command that starts the server.
func runLine(image, port string) string {
	return fmt.Sprintf("docker run -d --name %s --restart unless-stopped -p %s:%s -v %s:/data %s", ServerContainer, port, port, ServerVolume, image)
}

func serverPort() string {
	_, port, _ := net.SplitHostPort(ServerAddr)
	return port
}

// remoteInstructions tells how to start the server on another machine.
func (ins *installer) remoteInstructions(image string) {
	port := serverPort()
	fmt.Fprintf(ins.out, `
On the machine that will run the server (it needs Docker), run:

  %s

Or, in a Docker web interface (Portainer, Dockhand, …), add a stack with this compose file:

services:
  leftoff:
    image: %s
    restart: unless-stopped
    ports:
      - "%s:%s"
    volumes:
      - %s:/data
volumes:
  %s:

Then open https://<that machine's address>:%s in a browser. Your browser warns once about
the certificate (the server makes its own); continue, and copy the pairing code it shows.
This computer must be able to reach port %s on that machine (check its firewall).
`, runLine(image, port), image, port, port, ServerVolume, ServerVolume, port, port)
}

// serverHere starts the server on this computer and pairs with it.
func (ins *installer) serverHere(image, code, name string, installDocker bool) error {
	if err := ins.ensureDocker(installDocker); err != nil {
		return err
	}
	port := serverPort()
	status, _ := ins.dockerOut("inspect", "-f", "{{.State.Running}}", ServerContainer)
	switch strings.TrimSpace(status) {
	case "true":
		fmt.Fprintf(ins.out, "\nThe leftoff server container (%s) already runs here.\n", ServerContainer)
	case "false":
		fmt.Fprintf(ins.out, "\nStarting the existing leftoff server container (%s)…\n", ServerContainer)
		if out, err := ins.dockerOut("start", ServerContainer); err != nil {
			return fmt.Errorf("docker start %s failed: %s", ServerContainer, strings.TrimSpace(out))
		}
	default:
		fmt.Fprintf(ins.out, "\nStarting the leftoff server (Docker downloads the image the first time):\n  %s\n", strings.Join(append(append([]string{}, ins.docker...), strings.Fields(runLine(image, port))[1:]...), " "))
		args := append(ins.docker[1:], strings.Fields(runLine(image, port))[1:]...)
		if err := ins.runLive(ins.docker[0], args...); err != nil {
			return fmt.Errorf("starting the server container failed: %w", err)
		}
	}
	info, err := waitForServer("https://127.0.0.1:"+port, serverStartWait)
	if err != nil {
		return err
	}
	if lan := lanAddresses(); len(lan) > 0 {
		fmt.Fprintf(ins.out, "\nOther computers on your network reach it at https://<this computer's address>:%s — this computer's addresses: %s\n", port, strings.Join(lan, ", "))
	}
	if info.Claimed {
		if code == "" {
			fmt.Fprintf(ins.out, "\nThis server is already set up. Sign in to it, make a pairing code in Settings → Devices, and paste it here.\n")
		}
		return ins.pairWithCode(code, name)
	}
	// Unclaimed: this computer claims it, with the code the server shows.
	return pairWith(ins.dir, info.PairingCode, name)
}

func (ins *installer) dockerOut(args ...string) (string, error) {
	return ins.run(ins.docker[0], append(ins.docker[1:], args...)...)
}

type serverAnswer struct {
	Claimed     bool   `json:"claimed"`
	PairingCode string `json:"pairing_code"`
}

// waitForServer polls the server on this computer until it answers. The
// connection is loopback, so its certificate isn't checked here; pairing
// then pins the fingerprint the server reports.
func waitForServer(base string, wait time.Duration) (serverAnswer, error) {
	client := &http.Client{Timeout: serverProbeTimeout, Transport: &http.Transport{Proxy: nil, TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	deadline := time.Now().Add(wait)
	var last error
	for time.Now().Before(deadline) {
		resp, err := client.Get(base + "/api/v1/server")
		if err == nil {
			var a serverAnswer
			err = json.NewDecoder(resp.Body).Decode(&a)
			resp.Body.Close()
			if err == nil && resp.StatusCode == http.StatusOK {
				return a, nil
			}
			if err == nil {
				err = fmt.Errorf("it answered %s", resp.Status)
			}
		}
		last = err
		time.Sleep(serverPoll)
	}
	return serverAnswer{}, fmt.Errorf("the server at %s didn't answer within %s (%v); see: docker logs %s", base, wait, last, ServerContainer)
}

// virtualInterfaces are interface name prefixes of container and VPN
// networks, which other computers can't use to reach this one.
var virtualInterfaces = []string{"docker", "br-", "veth", "virbr", "vmnet", "vboxnet", "cni", "flannel", "tun", "tap", "wg", "zt", "tailscale", "utun"}

// lanAddresses lists this computer's IPv4 addresses on real network interfaces.
func lanAddresses() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 || isVirtual(iface.Name) {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil && !ipn.IP.IsLinkLocalUnicast() {
				out = append(out, ipn.IP.String())
			}
		}
	}
	return out
}

func isVirtual(name string) bool {
	for _, p := range virtualInterfaces {
		if strings.HasPrefix(strings.ToLower(name), p) {
			return true
		}
	}
	return false
}

// ensureDocker makes sure Docker answers here, offering to install it.
func (ins *installer) ensureDocker(allowInstall bool) error {
	if _, err := ins.lookPath("docker"); err != nil {
		if err := ins.installDocker(allowInstall); err != nil {
			return err
		}
	}
	return ins.dockerAnswers()
}

// dockerAnswers checks the Docker daemon, helping with the usual problems.
func (ins *installer) dockerAnswers() error {
	deadline := time.Now().Add(dockerDesktopWait)
	asked := false
	for {
		out, err := ins.dockerOut("version", "--format", "{{.Server.Version}}")
		if err == nil {
			fmt.Fprintf(ins.out, "\nDocker %s answers.\n", strings.TrimSpace(out))
			return nil
		}
		low := strings.ToLower(out)
		switch {
		case strings.Contains(low, "permission denied") && ins.goos == "linux" && ins.docker[0] != "sudo":
			fmt.Fprintln(ins.out, "\nYour user isn't allowed to use Docker yet. leftoff can run its Docker commands with sudo (you type your password).\n"+
				"To use Docker without sudo later: sudo usermod -aG docker $USER, then log out and in again. (Docker's docs: the docker group grants root-level privileges.)")
			ok, cerr := ins.confirm("Use sudo for leftoff's Docker commands now?", true)
			if cerr != nil || !ok {
				return errors.New("Docker can't be used by this user; stopped")
			}
			// Ask for the password once, untimed; the checks after it are timed.
			if err := ins.runLive("sudo", "-v"); err != nil {
				return fmt.Errorf("sudo failed: %w", err)
			}
			ins.docker = []string{"sudo", "docker"}
			continue
		case ins.goos == "linux" && !asked:
			fmt.Fprintf(ins.out, "\nDocker is installed but its service doesn't answer:\n%s\n", strings.TrimSpace(out))
			ok, cerr := ins.confirm("Start it now (sudo systemctl start docker)?", true)
			if cerr != nil || !ok {
				return errors.New("Docker isn't running; start it and run leftoff install again")
			}
			asked = true
			if err := ins.runLive("sudo", "systemctl", "start", "docker"); err != nil {
				return fmt.Errorf("starting Docker failed: %w", err)
			}
			continue
		case ins.goos != "linux" && !asked:
			fmt.Fprintln(ins.out, "\nDocker Desktop isn't running. Open Docker Desktop (the first start can take a minute and may ask you to accept its terms); leftoff waits for it.")
			asked = true
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("Docker didn't answer: %s", strings.TrimSpace(out))
		}
		time.Sleep(3 * serverPoll)
	}
}

// installDocker offers this system's way to install Docker (SPEC.md §4).
func (ins *installer) installDocker(allowed bool) error {
	fmt.Fprintln(ins.out, "\nThe server runs in Docker, which isn't installed on this computer.")
	var cmds [][]string
	var after string
	switch ins.goos {
	case "linux":
		if _, err := ins.lookPath("curl"); err != nil {
			return fmt.Errorf("install Docker Engine following %s, then run leftoff install again", dockerEngineDocsURL)
		}
		// A fresh private folder: a fixed name in the shared temp folder
		// could be swapped by another user before it runs as root.
		tmp, err := os.MkdirTemp("", "leftoff-docker-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		script := filepath.Join(tmp, "get-docker.sh")
		cmds = [][]string{{"curl", "-fsSL", "https://get.docker.com", "-o", script}, {"sudo", "sh", script}}
		fmt.Fprintf(ins.out, "Docker's official install script can install Docker Engine (free). Docker recommends it for development\n"+
			"machines; for other set-ups see %s.\n", dockerEngineDocsURL)
	case "darwin":
		if _, err := ins.lookPath("brew"); err != nil {
			return fmt.Errorf("install Docker Desktop from %s, open it once, then run leftoff install again", dockerDesktopURL)
		}
		cmds = [][]string{{"brew", "install", "--cask", "docker-desktop"}}
		after = "Open Docker Desktop once (Applications → Docker) and accept its terms."
	case "windows":
		if _, err := ins.lookPath("winget"); err != nil {
			return fmt.Errorf("install Docker Desktop from %s, open it once, then run leftoff install again", dockerDesktopURL)
		}
		cmds = [][]string{{"winget", "install", "-e", "--id", "Docker.DockerDesktop"}}
		after = "Docker Desktop uses WSL 2; Windows may ask to restart. Then open Docker Desktop once and accept its terms."
	default:
		return fmt.Errorf("install Docker for this system (%s), then run leftoff install again", dockerEngineDocsURL)
	}
	fmt.Fprintln(ins.out, "It runs:")
	for _, c := range cmds {
		fmt.Fprintf(ins.out, "  %s\n", strings.Join(c, " "))
	}
	ok := allowed
	if !ok {
		var err error
		if ok, err = ins.confirm("Install Docker now?", true); err != nil {
			return err
		}
	}
	if !ok {
		return errors.New("Docker is needed for a server on this computer; install it and run leftoff install again")
	}
	for _, c := range cmds {
		if err := ins.runLive(c[0], c[1:]...); err != nil {
			return fmt.Errorf("%s failed: %w", strings.Join(c, " "), err)
		}
	}
	if after != "" {
		fmt.Fprintln(ins.out, after)
	}
	return nil
}

// tool is one AI tool the installer can connect.
type tool struct {
	id, name, command string
	home              func() (string, error) // its config folder
}

var installTools = []tool{
	{claudecode.Tool, "Claude Code", "claude", func() (string, error) {
		p, err := claudecode.SettingsPath()
		return filepath.Dir(p), err
	}},
	{codex.Tool, "Codex CLI", "codex", codex.Home},
	{copilot.Tool, "GitHub Copilot CLI", "copilot", func() (string, error) {
		p, err := copilot.HooksDir()
		return filepath.Dir(p), err
	}},
	{antigravity.Tool, "Antigravity CLI", "agy", func() (string, error) {
		p, err := antigravity.HooksFile()
		return filepath.Dir(filepath.Dir(p)), err
	}},
}

// detected reports whether a tool seems installed: its command is on the
// PATH or its config folder exists.
func (ins *installer) detected(t tool) bool {
	if _, err := ins.lookPath(t.command); err == nil {
		return true
	}
	if home, err := t.home(); err == nil {
		if info, err := os.Stat(home); err == nil && info.IsDir() {
			return true
		}
	}
	return false
}

// connectTools connects the chosen tools (SPEC.md §4 step 5).
func (ins *installer) connectTools(choice string) error {
	var found []tool
	for _, t := range installTools {
		if ins.detected(t) {
			found = append(found, t)
		}
	}
	var chosen []tool
	switch {
	case choice == "none":
	case choice == "all" || (choice == "" && ins.yes):
		chosen = found
	case choice != "":
		for _, id := range strings.Split(choice, ",") {
			id = strings.TrimSpace(id)
			ok := false
			for _, t := range installTools {
				if t.id == id {
					chosen, ok = append(chosen, t), true
				}
			}
			if !ok {
				return fmt.Errorf("unknown tool %q in -tools (known: claude-code, codex, copilot-cli, antigravity)", id)
			}
		}
	default:
		if len(found) == 0 {
			fmt.Fprintln(ins.out, "\nNo supported AI tool was found here (Claude Code, Codex CLI, GitHub Copilot CLI, Antigravity CLI).\n"+
				"After installing one, run: leftoff connect <tool>")
			return nil
		}
		if !ins.interact {
			return errors.New("which tools to connect: pass -tools all, none or a list")
		}
		fmt.Fprintln(ins.out, "\nAI tools found on this computer:")
		for i, t := range found {
			fmt.Fprintf(ins.out, "  %d) %s\n", i+1, t.name)
		}
		for {
			fmt.Fprint(ins.out, "Connect which? Enter for all, numbers like 1,3, or none: ")
			line, err := ins.in.ReadString('\n')
			line = strings.TrimSpace(strings.ToLower(line))
			picked, perr := pickTools(line, found)
			if perr == nil {
				chosen = picked
				break
			}
			fmt.Fprintln(ins.out, perr)
			if err != nil {
				return errors.New("no answer")
			}
		}
	}
	for _, t := range chosen {
		fmt.Fprintf(ins.out, "\nConnecting %s…\n", t.name)
		args := []string{t.id}
		if ins.yes && t.id == claudecode.Tool {
			args = append(args, "-local") // from GitHub, Claude Code would ask to accept its command
		}
		if err := connectCommand(ins.dir, ins.explicitDir, args); err != nil {
			fmt.Fprintf(ins.out, "Couldn't connect %s: %v\n", t.name, err)
		}
	}
	return nil
}

// pickTools reads an answer like "", "none" or "1,3".
func pickTools(line string, found []tool) ([]tool, error) {
	switch line {
	case "", "all":
		return found, nil
	case "none", "0":
		return nil, nil
	}
	var out []tool
	for _, part := range strings.Split(line, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil || n < 1 || n > len(found) {
			return nil, fmt.Errorf("type numbers from 1 to %d, separated by commas", len(found))
		}
		out = append(out, found[n-1])
	}
	return out, nil
}

// moveMemory offers to send this computer's earlier notes to the server
// (SPEC.md §4 step 6).
func (ins *installer) moveMemory(answer string) error {
	ctx := context.Background()
	cfg, paired, err := remote.Load(ins.dir)
	if err != nil || !paired {
		return err
	}
	var all []store.ExportNote
	projects := map[string]bool{}
	for after := int64(0); ; {
		page, err := store.ExportNotes(ctx, ins.dir, after, store.MaxImportNotes)
		if err != nil {
			return fmt.Errorf("reading this computer's notes: %w", err)
		}
		if len(page) == 0 {
			break
		}
		for _, n := range page {
			projects[n.Project] = true
		}
		all = append(all, page...)
		after = page[len(page)-1].ID
	}
	if len(all) == 0 {
		return nil
	}
	send := answer == "yes"
	if answer == "" {
		if send, err = ins.confirm(fmt.Sprintf("This computer has %d notes in %d projects in its own memory. Send them to the server, so you don't start empty?", len(all), len(projects)), true); err != nil {
			return err
		}
	}
	if !send {
		return nil
	}
	prefs, err := settings.Load(ins.dir)
	if err != nil {
		return err
	}
	computer, err := remote.ComputerID(ins.dir)
	if err != nil {
		return err
	}
	rc, err := remote.New(cfg)
	if err != nil {
		return err
	}
	var total store.ImportResult
	for start := 0; start < len(all); start += store.MaxImportNotes {
		var page []store.ExportNote
		for _, n := range all[start:min(start+store.MaxImportNotes, len(all))] {
			if prefs.IsIgnored(n.Project) {
				total.Private++
				continue
			}
			page = append(page, n)
		}
		res, err := rc.ImportNotes(ctx, computer, page)
		var re *remote.Error
		if errors.As(err, &re) && re.Status == http.StatusNotFound {
			return errors.New("the server runs an older leftoff that can't take notes yet; update it (pull the image of this version and recreate the container), then run leftoff install again")
		}
		if err != nil {
			return fmt.Errorf("sending notes to the server: %w (run leftoff install again to retry; notes already sent aren't sent twice)", err)
		}
		total.Imported += res.Imported
		total.Already += res.Already
		total.Private += res.Private
		total.Invalid += res.Invalid
	}
	fmt.Fprintf(ins.out, "\nSent %d notes to the server.", total.Imported)
	if total.Already > 0 {
		fmt.Fprintf(ins.out, " %d were already there.", total.Already)
	}
	if total.Private > 0 {
		fmt.Fprintf(ins.out, " %d stayed here because their folders are private.", total.Private)
	}
	if total.Invalid > 0 {
		fmt.Fprintf(ins.out, " %d couldn't be stored by the server (an unknown note type or source).", total.Invalid)
	}
	fmt.Fprintln(ins.out, " This computer's own copy stays as it was.")
	return nil
}
