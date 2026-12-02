package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/arminmacx/leftoff/internal/adapter/antigravity"
	"github.com/arminmacx/leftoff/internal/adapter/codex"
)

// Codex and Antigravity hand a hook command to a shell as one string.
// Each command leftoff writes must reach leftoff with its arguments intact
// when run the way each tool runs it on Windows.
func TestWindowsHookCommandsReachLeftoff(t *testing.T) {
	// Stands in for leftoffw.exe: writes the arguments it got to a file.
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "go.mod"), []byte("module recorder\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "main.go"), []byte(`package main

import (
	"encoding/json"
	"os"
)

func main() {
	b, _ := json.Marshal(os.Args[1:])
	os.WriteFile(os.Getenv("LEFTOFF_TEST_ARGS"), b, 0o644)
}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	for _, c := range []struct{ name, bin, data string }{
		{"plain folders", filepath.Join(root, "bin"), filepath.Join(root, "data")},
		{"space and apostrophe", filepath.Join(root, "leftoff's bin"), filepath.Join(root, "my data")},
	} {
		exe := filepath.Join(c.bin, windowlessName)
		build := exec.Command("go", "build", "-o", exe, ".")
		build.Dir = src
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("building the stand-in: %v %s", err, out)
		}
		plain := !strings.ContainsAny(c.bin+c.data, " '")
		for _, run := range []struct {
			tool, how string
			ps        bool
			cmd       func(command string) *exec.Cmd
		}{
			// Codex: its shell is PowerShell, run as
			// powershell -NoProfile -Command <command + exit-code lines>.
			{codex.Tool, "PowerShell", true, func(command string) *exec.Cmd {
				return exec.Command("powershell", "-NoProfile", "-Command",
					command+"\nif ($?) { exit 0 }\nif ($LASTEXITCODE) { exit $LASTEXITCODE }\nexit 1")
			}},
			// Codex without a shell: cmd.exe /C "<command>".
			{codex.Tool, "cmd.exe fallback", true, func(command string) *exec.Cmd {
				return rawCmd(`cmd.exe /C "` + command + `"`)
			}},
			// Antigravity: cmd.exe, the command exactly as written.
			{antigravity.Tool, "cmd.exe", false, func(command string) *exec.Cmd {
				return rawCmd(`cmd.exe /d /s /c "` + command + `"`)
			}},
		} {
			if run.how == "cmd.exe fallback" && !plain {
				continue // PowerShell's quoting there; Codex picks PowerShell when Windows has it
			}
			command := hookPrefix(exe, c.data, true, run.ps) + " hook " + run.tool + " Stop"
			if plain && strings.ContainsAny(command, `"'&`) {
				t.Errorf("%s: plain paths should stay bare: %s", c.name, command)
			}
			got := filepath.Join(t.TempDir(), "args.json")
			cmd := run.cmd(command)
			cmd.Env = append(os.Environ(), "LEFTOFF_TEST_ARGS="+got)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("%s, %s %s: %v\n%s\n%s", c.name, run.tool, run.how, err, command, out)
				continue
			}
			var args []string
			if b, err := os.ReadFile(got); err != nil {
				t.Errorf("%s, %s %s: leftoff didn't run: %v\n%s", c.name, run.tool, run.how, err, command)
				continue
			} else if err := json.Unmarshal(b, &args); err != nil {
				t.Fatal(err)
			}
			if want := []string{"-data-dir", c.data, "hook", run.tool, "Stop"}; !slices.Equal(args, want) {
				t.Errorf("%s, %s %s: leftoff got %q, want %q\n%s", c.name, run.tool, run.how, args, want, command)
			}
		}
	}
}

// rawCmd runs a command line as given, without Go's argument quoting.
func rawCmd(line string) *exec.Cmd {
	cmd := exec.Command(os.Getenv("ComSpec"))
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: line}
	return cmd
}

// The MCP command leftoff prints to paste into PowerShell, and a word
// PowerShell would change (a leading ~) quoted.
func TestWindowsPasteLineAndTilde(t *testing.T) {
	if got, want := pasteLine("codex", "mcp", "add", "leftoff", "--", `C:\a b\leftoffw.exe`, "mcp"), `codex mcp add leftoff -- 'C:\a b\leftoffw.exe' mcp`; got != want {
		t.Errorf("pasteLine = %s, want %s", got, want)
	}
	if got, want := hookPrefix(`C:\x\leftoffw.exe`, `~data`, true, true), `& C:\x\leftoffw.exe -data-dir '~data'`; got != want {
		t.Errorf("hookPrefix = %s, want %s", got, want)
	}
}
