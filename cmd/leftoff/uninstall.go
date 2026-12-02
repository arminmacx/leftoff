package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/arminmacx/leftoff/internal/adapter/antigravity"
	"github.com/arminmacx/leftoff/internal/adapter/claudecode"
	"github.com/arminmacx/leftoff/internal/adapter/codex"
	"github.com/arminmacx/leftoff/internal/adapter/copilot"
	"github.com/arminmacx/leftoff/internal/helper"
	"github.com/arminmacx/leftoff/internal/proc"
	"github.com/arminmacx/leftoff/internal/remote"
)

// connectedTools lists the tools whose config has leftoff in it.
func connectedTools(dir string) []tool {
	var out []tool
	for _, t := range installTools {
		var on bool
		switch t.id {
		case claudecode.Tool:
			if p, err := claudecode.SettingsPath(); err == nil {
				on = claudecode.Connected(p) || claudecode.HasPlugin(p) // turned off counts: it is still there
			}
		case copilot.Tool:
			if p, err := copilot.ConnectedHooksDir(dir); err == nil {
				on = copilot.Connected(p)
			}
		case antigravity.Tool:
			if p, err := antigravity.ConnectedHooksFile(dir); err == nil {
				on = antigravity.Connected(p)
			}
		case codex.Tool:
			if p, err := codex.ConnectedHooksFile(dir); err == nil {
				on = codex.Connected(p)
			}
		}
		if on {
			out = append(out, t)
		}
	}
	return out
}

// uninstallCommand runs `leftoff uninstall`: removes leftoff from each AI
// tool, stops it, and asks before deleting the memory and the program
// (SPEC.md §4).
func uninstallCommand(dir string, args []string) error {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	yes := fs.Bool("yes", false, "take the recommended answer to every question (keeps your memory)")
	deleteData := fs.Bool("delete-data", false, "also delete leftoff's data folder: your memory, snapshots and settings")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ins := &installer{in: bufio.NewReader(os.Stdin), out: os.Stdout, goos: runtime.GOOS, yes: *yes, interact: stdinIsTerminal(), dir: dir, lookPath: exec.LookPath, run: runCaptured}
	if !ins.interact && !ins.yes {
		return errors.New("uninstall asks two questions: run it in a terminal, or pass -yes (keeps your memory, removes the program) and -delete-data to also delete the memory")
	}
	fmt.Println("Close your AI tools first: an open session can start leftoff again while it's being removed.")

	// 1. Tools first, so no hook starts leftoff again while it's removed.
	tools := connectedTools(dir)
	if len(tools) == 0 {
		fmt.Println("No AI tool has leftoff's hooks.")
	}
	var failed []string
	for _, t := range tools {
		fmt.Printf("Removing leftoff from %s…\n", t.name)
		if err := disconnectCommand(dir, []string{t.id}); err != nil {
			fmt.Printf("Couldn't remove it from %s: %v\n", t.name, err)
			failed = append(failed, t.name)
		}
	}
	// Claude Code's MCP entry, even when its hooks were already gone.
	if claude, err := exec.LookPath("claude"); err == nil {
		if exec.Command(claude, "mcp", "remove", "--scope", "user", mcpName).Run() == nil {
			fmt.Println("Removed leftoff's memory tools from Claude Code.")
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("leftoff is still in %s; fix that (see the message above) and run leftoff uninstall again. Nothing else was removed", strings.Join(failed, ", "))
	}

	// 2. Stop the helper; nothing is deleted while it still runs.
	if stopHelper() {
		fmt.Println("Stopped the leftoff helper.")
	}
	if helper.Listening(helper.Addr()) {
		return errors.New("leftoff is still running (an AI session may still be open, or it's an older version that can't be stopped this way). Close your AI tools, or stop it, and run leftoff uninstall again; your memory and the program are untouched")
	}

	// 3. A server pairing.
	if cfg, paired, err := remote.Load(dir); err == nil && paired {
		if err := remote.Remove(dir); err != nil {
			return err
		}
		remote.ClearCards(dir)
		fmt.Printf("Forgot the server %s. To remove this computer from its list too, open its Settings → Devices.\n", cfg.URL)
	}

	// 4. A server container on this computer stays; say how to remove it.
	if _, err := exec.LookPath("docker"); err == nil {
		out, err := ins.run("docker", "inspect", "-f", "{{.State.Status}}", ServerContainer)
		sudo := ""
		if err != nil && strings.Contains(strings.ToLower(out), "permission denied") {
			sudo = "sudo " // set up through sudo: the check couldn't see it
			fmt.Printf("\nCouldn't check for a leftoff server container (Docker needs sudo for this user).")
		}
		if (err == nil && strings.TrimSpace(out) != "") || sudo != "" {
			fmt.Printf("\nA leftoff server container (%s) on this computer keeps running. To remove it:\n"+
				"  %sdocker rm -f %s\n"+
				"and to delete the memory it holds as well (can't be undone):\n"+
				"  %sdocker volume rm %s\n", ServerContainer, sudo, ServerContainer, sudo, ServerVolume)
		}
	}

	// 5. The memory: kept unless asked.
	del := *deleteData
	if !del {
		var err error
		if del, err = ins.confirm(fmt.Sprintf("Delete leftoff's data folder %s too? It holds your memory, snapshots and settings, and can't be undone.", dir), false); err != nil {
			return err
		}
	}
	if del {
		if err := os.RemoveAll(dir); err != nil {
			return fmt.Errorf("deleting %s: %w", dir, err)
		}
		fmt.Println("Deleted", dir)
	} else {
		fmt.Println("Your memory stays in", dir, "— installing leftoff again picks it up.")
	}

	// 6. The program.
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	remove, err := ins.confirm(fmt.Sprintf("Remove the leftoff program (%s)?", exe), true)
	if err != nil {
		return err
	}
	if remove && runtime.GOOS == "windows" {
		// A running program can't delete itself on Windows: a hidden
		// PowerShell does it once this command has ended.
		if err := proc.Hide(removeProgramCommand(os.Getpid(), filepath.Dir(exe))).Start(); err != nil {
			return fmt.Errorf("removing %s: %w", exe, err)
		}
		ins.removeFromPath(filepath.Dir(exe))
		fmt.Println("The leftoff program is deleted as soon as this command ends.")
	} else if remove {
		if err := os.Remove(exe); err != nil {
			return fmt.Errorf("removing %s: %w", exe, err)
		}
		fmt.Println("Removed", exe)
		if x := filepath.Join(filepath.Dir(exe), indexerName(runtime.GOOS)); fileExists(x) {
			if err := os.Remove(x); err != nil {
				return fmt.Errorf("removing %s: %w", x, err)
			}
			fmt.Println("Removed", x)
		}
		if home, err := os.UserHomeDir(); err == nil {
			for _, f := range removeFromProfiles(home) {
				fmt.Println("Removed leftoff's PATH line from", f)
			}
		}
	}
	fmt.Println("\nleftoff is uninstalled.")
	return nil
}

// removeProgramCommand deletes leftoff's programs on Windows (leftoff.exe,
// leftoffw.exe, leftoff-index.exe and copies moved aside by updates) from dir once process
// pid has ended, then the folder if nothing else is in it.
func removeProgramCommand(pid int, dir string) *exec.Cmd {
	script := fmt.Sprintf(`$ErrorActionPreference = 'SilentlyContinue'; Wait-Process -Id %d -Timeout %d; $d = %s; `+
		`foreach ($i in 1..%d) { $left = @(Get-ChildItem -LiteralPath $d -File | Where-Object { $_.Name -match '^leftoff(w|-index)?(\.old-.+)?\.exe$' }); `+
		`if ($left.Count -eq 0) { break }; $left | Remove-Item -Force; Start-Sleep -Milliseconds 500 }; `+
		`if (@(Get-ChildItem -LiteralPath $d -Force).Count -eq 0) { Remove-Item -LiteralPath $d -Force }`,
		pid, int(programRemoveWait/time.Second), psQuote(dir), programRemoveTries)
	return exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", script)
}

// How long the Windows clean-up waits for uninstall to end, and how many
// times (half a second apart) it tries a program file that's still in use.
const (
	programRemoveWait  = time.Minute
	programRemoveTries = 10
)

// stopHelper asks a running helper to stop; it reports whether one did.
func stopHelper() bool {
	addr := helper.Addr()
	if !helper.Listening(addr) {
		return false
	}
	req, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/api/v1/shutdown", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: helperStopTimeout, Transport: &http.Transport{Proxy: nil}}).Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		return false
	}
	// Give it a moment to let go of the data folder before anything is deleted.
	for i := 0; i < int(helperStopTimeout/helper.PollEvery) && helper.Listening(addr); i++ {
		time.Sleep(helper.PollEvery)
	}
	return true
}
