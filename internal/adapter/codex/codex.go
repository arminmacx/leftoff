// Package codex turns OpenAI Codex CLI hook input into common events.
// Field names were checked against Codex's own hook schemas
// (codex-rs/hooks/schema/generated) and payloads recorded from Codex CLI
// 0.172.0 (SPEC.md §5.3f).
package codex

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/arminmacx/leftoff-mem/internal/adapter"
	"github.com/arminmacx/leftoff-mem/internal/adapter/claudecode"
	"github.com/arminmacx/leftoff-mem/internal/event"
	"github.com/arminmacx/leftoff-mem/internal/privacy"
)

// Tool is this adapter's tool ID.
const Tool = "codex"

// Hook event names this adapter handles, in the order they are registered.
var Events = []string{"SessionStart", "UserPromptSubmit", "PostToolUse", "Stop", "SessionEnd"}

// Input is the subset of hook stdin we use.
type Input struct {
	SessionID            string          `json:"session_id"`
	Cwd                  string          `json:"cwd"`
	TurnID               string          `json:"turn_id"`
	Source               string          `json:"source"`
	Reason               string          `json:"reason"`
	Prompt               string          `json:"prompt"`
	LastAssistantMessage *string         `json:"last_assistant_message"`
	ToolName             string          `json:"tool_name"`
	ToolInput            json.RawMessage `json:"tool_input"`
	ToolResponse         json.RawMessage `json:"tool_response"`
	ToolUseID            string          `json:"tool_use_id"`
	TranscriptPath       *string         `json:"transcript_path"`
}

// Adapter is the Codex CLI adapter for the hook command.
type Adapter struct{}

// ID implements adapter.Adapter.
func (Adapter) ID() string { return Tool }

// patchExitCode is how Codex starts an apply_patch result.
var patchExitCode = regexp.MustCompile(`^Exit code: (-?\d+)`)

// Read implements adapter.Adapter. The project is the payload's cwd.
func (Adapter) Read(hookEvent string, stdin io.Reader, _ func(string) string, now time.Time) (adapter.Call, error) {
	var in Input
	data, err := io.ReadAll(io.LimitReader(stdin, claudecode.MaxInputBytes))
	if err != nil {
		return adapter.Call{}, err
	}
	if err := json.Unmarshal(data, &in); err != nil {
		return adapter.Call{}, fmt.Errorf("codex hook input: %w", err)
	}
	call := adapter.Call{
		Session: in.SessionID,
		Cwd:     in.Cwd,
		Start:   hookEvent == "SessionStart",
		Prompt:  hookEvent == "UserPromptSubmit",
		TurnEnd: hookEvent == "Stop",
	}
	switch in.Source {
	case "resume", "compact": // same session continues: the card describes it
	default:
		call.ResumeExclude = in.SessionID
	}
	if in.LastAssistantMessage != nil {
		call.Reply = *in.LastAssistantMessage
	}
	if in.SessionID == "" || in.Cwd == "" {
		return call, nil
	}
	e := event.Event{Tool: Tool, Session: in.SessionID, Project: in.Cwd, At: now.UTC(), Turn: in.TurnID}

	switch hookEvent {
	case "SessionStart":
		e.Kind, e.Reason = event.SessionStart, in.Source
	case "SessionEnd":
		e.Kind, e.Reason = event.SessionEnd, in.Reason
	case "UserPromptSubmit":
		e.Kind = event.UserPrompt
		e.Text = privacy.Truncate(privacy.Clean(in.Prompt), claudecode.MaxPromptRunes)
	case "Stop":
		if strings.TrimSpace(call.Reply) == "" {
			return call, nil
		}
		e.Kind = event.AssistantMessage
		e.Text = privacy.Truncate(privacy.Clean(call.Reply), claudecode.MaxMessageRunes)
	case "PostToolUse":
		call.Events = in.toolEvents(e)
		return call, nil
	default:
		return call, nil
	}
	call.Events = []event.Event{e}
	return call, nil
}

func (in Input) toolEvents(e event.Event) []event.Event {
	var ti struct {
		Command string `json:"command"`
	}
	_ = json.Unmarshal(in.ToolInput, &ti) // other shapes simply yield empty fields
	e.ToolName = in.ToolName
	base := e
	switch in.ToolName {
	case "Bash": // every shell tool is reported as Bash
		if ti.Command == "" {
			return nil
		}
		e.Kind = event.ToolCall
		e.Command = privacy.Truncate(privacy.Clean(ti.Command), claudecode.MaxCommandRunes)
		// The hook's tool_response is the output only, without the exit
		// code. The session log has it; the helper reads it there
		// (CommandOutcome).
		if in.TranscriptPath != nil && *in.TranscriptPath != "" && in.ToolUseID != "" {
			e.Transcript, e.TranscriptRef = *in.TranscriptPath, in.ToolUseID
			if info, err := os.Stat(*in.TranscriptPath); err == nil {
				e.TranscriptSize = info.Size()
			}
		}
		// Codex has no file-reading tool: reads happen through the shell.
		return append([]event.Event{e}, adapter.ShellReadEvents(base, ti.Command, in.Cwd)...)
	case "apply_patch":
		var resp string
		_ = json.Unmarshal(in.ToolResponse, &resp)
		if m := patchExitCode.FindStringSubmatch(resp); m != nil && m[1] != "0" {
			return nil // the patch was not applied
		}
		var out []event.Event
		for _, p := range adapter.PatchFiles(ti.Command, in.Cwd) {
			f := e
			f.Kind, f.Path = event.FileEdit, p
			out = append(out, f)
		}
		return out
	}
	return nil
}

// processExitCode is how Codex reports a finished command to the model
// (and in its session log): a header line before "Output:".
var processExitCode = regexp.MustCompile(`(?m)^Process exited with code (-?\d+)$`)

// commandOutputMark starts the command's output after the header.
const commandOutputMark = "\nOutput:\n"

// CommandOutcome reads whether the command with call ID ref succeeded from
// Codex's session log (rollout JSONL: a response_item whose payload is the
// function_call_output for that call_id), reading from near size. found is
// false while it isn't in the log yet, or if the log's format has changed
// (Codex documents it as not a stable interface; the command is then
// recorded without an outcome). A command that outlived its first wait has
// no exit code in its own output: found is true and ok nil.
func CommandOutcome(path, ref string, size int64) (ok *bool, output string, found bool) {
	f, err := adapter.OpenNear(path, size)
	if err != nil {
		return nil, "", false
	}
	defer f.Close()
	r := adapter.NewLineReader(f)
	callID := []byte(strconv.Quote(ref))
	for {
		b, _, readErr := adapter.NextLine(r, adapter.MaxTranscriptLine)
		if len(b) > 0 && bytes.Contains(b, []byte(`"function_call_output"`)) && bytes.Contains(b, callID) {
			var l struct {
				Payload struct {
					Type   string          `json:"type"`
					CallID string          `json:"call_id"`
					Output json.RawMessage `json:"output"`
				} `json:"payload"`
			}
			if json.Unmarshal(b, &l) == nil && l.Payload.Type == "function_call_output" && l.Payload.CallID == ref {
				var text string
				if json.Unmarshal(l.Payload.Output, &text) == nil {
					if ok, out, found := outcome(text); found {
						return ok, out, true
					}
				}
			}
		}
		if readErr != nil {
			return nil, "", false
		}
	}
}

// processRunning is the header line of a command still running when Codex
// handed its output to the model; its exit code comes later under another
// call ID.
var processRunning = regexp.MustCompile(`(?m)^Process running with session ID `)

func outcome(text string) (ok *bool, output string, found bool) {
	m := processExitCode.FindStringSubmatch(text)
	if m == nil {
		return nil, "", processRunning.MatchString(text)
	}
	if code, _ := strconv.Atoi(m[1]); code == 0 {
		t := true
		return &t, "", true
	}
	if i := strings.Index(text, commandOutputMark); i >= 0 {
		text = text[i+len(commandOutputMark):]
	}
	f := false
	return &f, privacy.Tail(privacy.Clean(strings.TrimSpace(text)), claudecode.MaxErrorRunes), true
}

// StartOutput implements adapter.Adapter: Codex adds SessionStart's
// additionalContext as developer context.
func (Adapter) StartOutput(card string) ([]byte, error) {
	return json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName": "SessionStart", "additionalContext": card,
	}})
}

// SavedOutput implements adapter.Adapter. Codex shows a Stop hook's
// systemMessage as a warning, which would misread as a problem, so nothing
// is printed (exit 0 with no output is a plain success).
func (Adapter) SavedOutput(string) ([]byte, error) { return nil, nil }

// HookMarker identifies leftoff's own hook commands.
const HookMarker = " hook " + Tool + " "

// Home is Codex's home folder ($CODEX_HOME, default ~/.codex).
func Home() (string, error) {
	if h := os.Getenv("CODEX_HOME"); h != "" {
		return h, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".codex"), nil
}

// HooksFile is Codex's user hooks file ($CODEX_HOME/hooks.json).
func HooksFile() (string, error) {
	home, err := Home()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "hooks.json"), nil
}

// rememberedHooksFile, in leftoff's data folder, holds the hooks file
// "leftoff connect codex" wrote to (see adapter.RememberPath).
const rememberedHooksFile = "codex-hooks-file"

// RememberHooksFile records the hooks file leftoff is connected in; ""
// forgets it.
func RememberHooksFile(dataDir, path string) error {
	return adapter.RememberPath(dataDir, rememberedHooksFile, path)
}

// ConnectedHooksFile is the hooks file leftoff was connected in, or the
// default one when it hasn't been recorded.
func ConnectedHooksFile(dataDir string) (string, error) {
	if p := adapter.RememberedPath(dataDir, rememberedHooksFile); p != "" {
		return p, nil
	}
	return HooksFile()
}

// Connected reports whether leftoff's hooks are in the hooks file.
func Connected(hooksFile string) bool {
	data, err := os.ReadFile(hooksFile)
	return err == nil && strings.Contains(string(data), HookMarker)
}
