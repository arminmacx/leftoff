// Package claudecode turns Claude Code hook input into common events.
// Field names were verified against Claude Code 2.1.330 (SPEC.md §5.3b).
package claudecode

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/arminmacx/leftoff-mem/internal/adapter"
	"github.com/arminmacx/leftoff-mem/internal/event"
	"github.com/arminmacx/leftoff-mem/internal/privacy"
)

// Tool is this adapter's tool ID.
const Tool = "claude-code"

// Hook event names this adapter handles, in the order they are registered.
var Events = []string{"SessionStart", "UserPromptSubmit", "PostToolUse", "PostToolUseFailure", "Stop", "SessionEnd"}

// Limits applied before anything is written to disk.
const (
	MaxInputBytes   = 8 << 20 // hook stdin read at most
	MaxPromptRunes  = 2000
	MaxMessageRunes = 4000
	MaxErrorRunes   = 1500 // kept from the end, where errors are
	MaxCommandRunes = 500
	MaxPathBytes    = adapter.MaxPathBytes
)

// Input is the subset of hook stdin we use.
type Input struct {
	SessionID            string          `json:"session_id"`
	Cwd                  string          `json:"cwd"`
	HookEventName        string          `json:"hook_event_name"`
	PromptID             string          `json:"prompt_id"`
	Prompt               string          `json:"prompt"`
	Source               string          `json:"source"`
	Reason               string          `json:"reason"`
	LastAssistantMessage string          `json:"last_assistant_message"`
	StopHookActive       bool            `json:"stop_hook_active"`
	ToolName             string          `json:"tool_name"`
	ToolInput            json.RawMessage `json:"tool_input"`
	ToolResponse         json.RawMessage `json:"tool_response"`
	Error                string          `json:"error"`
}

// ReadInput parses hook stdin.
func ReadInput(r io.Reader) (Input, error) {
	var in Input
	data, err := io.ReadAll(io.LimitReader(r, MaxInputBytes))
	if err != nil {
		return in, err
	}
	if err := json.Unmarshal(data, &in); err != nil {
		return in, fmt.Errorf("claude-code hook input: %w", err)
	}
	return in, nil
}

// Events maps one hook call to zero or more events. projectDir is
// CLAUDE_PROJECT_DIR when set; otherwise the hook's cwd is the project.
func (in Input) Events(projectDir string, now time.Time) []event.Event {
	project := projectDir
	if project == "" {
		project = in.Cwd
	}
	if in.SessionID == "" || project == "" {
		return nil
	}
	base := event.Event{Tool: Tool, Session: in.SessionID, Project: project, At: now.UTC(), Turn: in.PromptID}
	with := func(kind string, mod func(*event.Event)) []event.Event {
		e := base
		e.Kind = kind
		if mod != nil {
			mod(&e)
		}
		return []event.Event{e}
	}

	switch in.HookEventName {
	case "SessionStart":
		return with(event.SessionStart, func(e *event.Event) { e.Reason = in.Source })
	case "SessionEnd":
		return with(event.SessionEnd, func(e *event.Event) { e.Reason = in.Reason })
	case "UserPromptSubmit":
		return with(event.UserPrompt, func(e *event.Event) {
			e.Text = privacy.Truncate(privacy.Clean(in.Prompt), MaxPromptRunes)
		})
	case "Stop":
		if in.LastAssistantMessage == "" {
			return nil
		}
		return with(event.AssistantMessage, func(e *event.Event) {
			e.Text = privacy.Truncate(privacy.Clean(in.LastAssistantMessage), MaxMessageRunes)
		})
	case "PostToolUse":
		return in.toolEvents(base, true)
	case "PostToolUseFailure":
		return in.toolEvents(base, false)
	}
	return nil
}

type toolInput struct {
	FilePath     string `json:"file_path"`
	NotebookPath string `json:"notebook_path"`
	Command      string `json:"command"`
	TaskID       string `json:"taskId"`
	Status       string `json:"status"`
	Subject      string `json:"subject"`
}

type taskCreateResponse struct {
	Task struct {
		ID      string `json:"id"`
		Subject string `json:"subject"`
	} `json:"task"`
}

func (in Input) toolEvents(base event.Event, ok bool) []event.Event {
	var ti toolInput
	_ = json.Unmarshal(in.ToolInput, &ti) // unknown tool shapes simply yield empty fields
	e := base
	e.ToolName = in.ToolName

	switch in.ToolName {
	case "Write", "Edit", "MultiEdit", "NotebookEdit":
		if !ok {
			return nil
		}
		p := ti.FilePath
		if p == "" {
			p = ti.NotebookPath
		}
		if p == "" || len(p) > MaxPathBytes {
			return nil
		}
		e.Kind, e.Path = event.FileEdit, p
	case "Read":
		if !ok || ti.FilePath == "" || len(ti.FilePath) > MaxPathBytes {
			return nil
		}
		e.Kind, e.Path = event.FileRead, ti.FilePath
	case "Bash":
		if ti.Command == "" {
			return nil
		}
		e.Kind = event.ToolCall
		e.Command = privacy.Truncate(privacy.Clean(ti.Command), MaxCommandRunes)
		e.OK = &ok
		if !ok {
			e.Text = privacy.Tail(privacy.Clean(in.Error), MaxErrorRunes)
		}
	case "TaskCreate":
		if !ok {
			return nil
		}
		var r taskCreateResponse
		if json.Unmarshal(in.ToolResponse, &r) != nil || r.Task.ID == "" {
			return nil
		}
		e.Kind, e.TaskID, e.TaskStatus = event.TaskUpdate, r.Task.ID, event.TaskPending
		e.TaskSubject = privacy.Truncate(privacy.Clean(r.Task.Subject), MaxPromptRunes)
	case "TaskUpdate":
		if !ok || ti.TaskID == "" {
			return nil
		}
		e.Kind, e.TaskID, e.TaskStatus = event.TaskUpdate, ti.TaskID, ti.Status
		e.TaskSubject = privacy.Truncate(privacy.Clean(ti.Subject), MaxPromptRunes)
	default:
		return nil
	}
	return []event.Event{e}
}

// ResumeExclude is the session the start-of-session card must not treat as
// "the last session". A brand-new session excludes itself. After compaction
// or a resume Claude Code keeps the same session ID, and the card should
// describe exactly that session, so nothing is excluded.
func (in Input) ResumeExclude() string {
	switch in.Source {
	case "compact", "resume":
		return ""
	}
	return in.SessionID
}

// HookMarker identifies leftoff's own hook commands in Claude Code settings.
const HookMarker = " hook " + Tool + " "

// SettingsPath is Claude Code's user settings file.
func SettingsPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".claude", "settings.json"), nil
}

// Connected reports whether leftoff's hooks are in the settings file.
func Connected(settingsPath string) bool {
	data, err := os.ReadFile(settingsPath)
	return err == nil && strings.Contains(string(data), HookMarker)
}

// Saved-line styling: the whole line in green, starting with a symbol that
// stands out even without colour. Claude Code renders these colour codes in
// systemMessage (confirmed by the owner 2026-11-23; see SPEC.md §12).
const (
	savedMark  = "◆ "
	ansiGreen  = "\x1b[32m"
	ansiReset  = "\x1b[0m"
	savedLabel = "leftoff"
)

// SavedLine is the Stop hook's output: one short line shown to the user.
// Claude Code shows "systemMessage" to the user, not to the model.
func SavedLine(title string) ([]byte, error) {
	return json.Marshal(map[string]string{"systemMessage": ansiGreen + savedMark + savedLabel + " · saved: " + title + ansiReset})
}

// Adapter is the Claude Code adapter for the hook command.
type Adapter struct{}

// ID implements adapter.Adapter.
func (Adapter) ID() string { return Tool }

// Read implements adapter.Adapter. The project is CLAUDE_PROJECT_DIR when
// set, else the hook's cwd.
func (Adapter) Read(hookEvent string, stdin io.Reader, getenv func(string) string, now time.Time) (adapter.Call, error) {
	in, err := ReadInput(stdin)
	if err != nil {
		return adapter.Call{}, err
	}
	in.HookEventName = hookEvent // trust our own registration over the payload
	return adapter.Call{
		Events:        in.Events(getenv("CLAUDE_PROJECT_DIR"), now),
		Session:       in.SessionID,
		Cwd:           in.Cwd,
		Start:         hookEvent == "SessionStart",
		ResumeExclude: in.ResumeExclude(),
		Prompt:        hookEvent == "UserPromptSubmit",
		TurnEnd:       hookEvent == "Stop",
		Reply:         in.LastAssistantMessage,
	}, nil
}

// StartOutput implements adapter.Adapter: plain stdout of a SessionStart
// hook goes into the model's context.
func (Adapter) StartOutput(card string) ([]byte, error) { return []byte(card), nil }

// SavedOutput implements adapter.Adapter.
func (Adapter) SavedOutput(title string) ([]byte, error) {
	line, err := SavedLine(title)
	if err != nil {
		return nil, err
	}
	return append(line, '\n'), nil
}
