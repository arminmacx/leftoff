// Package claudecode turns Claude Code hook input into common events.
// Field names were verified against Claude Code 2.1.330 (SPEC.md §5.3b).
package claudecode

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/arminmacx/leftoff/internal/adapter"
	"github.com/arminmacx/leftoff/internal/event"
	"github.com/arminmacx/leftoff/internal/privacy"
)

// Tool is this adapter's tool ID.
const Tool = "claude-code"

// Hook event names this adapter handles, in the order they are registered.
var Events = []string{"SessionStart", "UserPromptSubmit", "PostToolUse", "PostToolUseFailure", "Stop", "SessionEnd"}

// TaskReportPrefix starts the "prompt" Claude Code passes to
// UserPromptSubmit when a background task reports back; its docs say the
// hook also runs on turns Claude Code starts itself, with no field to tell
// them apart. Seen in real hook input from Claude Code 2.1.332.
const TaskReportPrefix = "<task-notification>"

// Limits applied before anything is written to disk.
const (
	MaxInputBytes   = 8 << 20 // hook stdin read at most
	MaxPromptRunes  = 2000
	MaxMessageRunes = 4000
	MaxErrorRunes   = 1500 // kept from the end, where errors are
	MaxCommandRunes = 500
	MaxHeaderRunes  = 60 // a question's short label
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
	ToolUseID            string          `json:"tool_use_id"`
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
		if strings.HasPrefix(strings.TrimSpace(in.Prompt), TaskReportPrefix) {
			// Claude Code reporting a background task, not the user asking:
			// only where the turn began is kept.
			return with(event.TurnStart, nil)
		}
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
	case "AskUserQuestion":
		if !ok {
			return nil
		}
		return in.answerEvents(e)
	default:
		return nil
	}
	return []event.Event{e}
}

// questionsResult is AskUserQuestion's input and result: the questions,
// the answers by question text, and notes the user added to an answer.
// Each part is decoded on its own, so one odd field never loses the rest.
type questionsResult struct {
	Questions   json.RawMessage            `json:"questions"`
	Answers     map[string]json.RawMessage `json:"answers"`
	Annotations map[string]json.RawMessage `json:"annotations"`
}

type question struct {
	Question string `json:"question"`
	Header   string `json:"header"`
}

// answerText reads an answer given as text or as a list of choices.
func answerText(raw json.RawMessage) string {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return strings.TrimSpace(one)
	}
	var many []string
	if json.Unmarshal(raw, &many) == nil {
		return strings.TrimSpace(strings.Join(many, ", "))
	}
	return ""
}

// answerEvents gives one user_answer per answered question.
func (in Input) answerEvents(base event.Event) []event.Event {
	var r questionsResult
	if json.Unmarshal(in.ToolResponse, &r) != nil || len(r.Answers) == 0 {
		// A hook may have answered it: the answers are then in the input.
		r = questionsResult{}
		if json.Unmarshal(in.ToolInput, &r) != nil {
			return nil
		}
	}
	var qs []json.RawMessage
	_ = json.Unmarshal(r.Questions, &qs)
	seen := map[string]bool{}
	var out []event.Event
	for i, raw := range qs {
		var q question
		if json.Unmarshal(raw, &q) != nil || seen[q.Question] {
			continue // answers are keyed by question text, so a repeat can't be told apart
		}
		seen[q.Question] = true
		answer := answerText(r.Answers[q.Question])
		if answer == "" {
			continue
		}
		e := base
		e.Kind = event.UserAnswer
		e.Question = privacy.Truncate(privacy.Clean(q.Question), MaxPromptRunes)
		e.Header = privacy.Truncate(privacy.Clean(q.Header), MaxHeaderRunes)
		e.Text = privacy.Truncate(privacy.Clean(answer), MaxPromptRunes)
		var ann struct {
			Notes string `json:"notes"`
		}
		if json.Unmarshal(r.Annotations[q.Question], &ann) == nil {
			if note := strings.TrimSpace(ann.Notes); note != "" {
				e.Text += "\nNote: " + privacy.Truncate(privacy.Clean(note), MaxPromptRunes)
			}
		}
		if in.ToolUseID != "" {
			e.AnswerKey = fmt.Sprintf("%s:%d", in.ToolUseID, i)
		} else {
			// No call ID: the same answer to the same question in the same
			// turn always gets the same key.
			sum := sha256.Sum256([]byte(in.SessionID + "\x00" + in.PromptID + "\x00" + q.Question + "\x00" + answer))
			e.AnswerKey = hex.EncodeToString(sum[:8])
		}
		out = append(out, e)
	}
	return out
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

// PluginID is leftoff's plugin in Claude Code ("name@marketplace").
const PluginID = "leftoff@leftoff"

// HasPlugin reports whether the settings file names leftoff's plugin at
// all, turned on or off (for removing it).
func HasPlugin(settingsPath string) bool {
	data, err := os.ReadFile(settingsPath)
	if err != nil {
		return false
	}
	var s map[string]any
	if json.Unmarshal(data, &s) != nil {
		return false
	}
	plugins, _ := s["enabledPlugins"].(map[string]any)
	markets, _ := s["extraKnownMarketplaces"].(map[string]any)
	_, enabled := plugins[PluginID] // nil maps read as empty
	_, market := markets["leftoff"]
	return enabled || market
}

// Connected reports whether leftoff is on in the settings file: its
// plugin turned on, or (before it was a plugin) its hooks.
func Connected(settingsPath string) bool {
	data, err := os.ReadFile(settingsPath)
	if err != nil {
		return false
	}
	if strings.Contains(string(data), HookMarker) {
		return true // the older shell form
	}
	// Read loosely: other tools' hook entries may have any shape.
	var s map[string]any
	if json.Unmarshal(data, &s) != nil {
		return false
	}
	if plugins, ok := s["enabledPlugins"].(map[string]any); ok {
		if on, _ := plugins[PluginID].(bool); on {
			return true
		}
	}
	events, _ := s["hooks"].(map[string]any)
	for _, groups := range events {
		list, _ := groups.([]any)
		for _, g := range list {
			gm, _ := g.(map[string]any)
			handlers, _ := gm["hooks"].([]any)
			for _, h := range handlers {
				hm, _ := h.(map[string]any)
				args, _ := hm["args"].([]any)
				words := make([]string, 0, len(args))
				for _, a := range args {
					w, _ := a.(string)
					words = append(words, w)
				}
				if strings.Contains(" "+strings.Join(words, " ")+" ", HookMarker) {
					return true
				}
			}
		}
	}
	return false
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
func SavedLine(title string) ([]byte, error) { return NoticeLine("saved: " + title) }

// Welcome is shown once when leftoff's plugin is turned on in a session
// that is already running: leftoff records from the next session. The
// plugin's install can't ask questions (Claude Code runs it without a
// terminal), so it keeps the memory on this computer and says how to use
// a server instead.
const Welcome = "installed. Your next session starts recording: start a new one, or type /clear. Your memory stays on this computer; to share it with your other computers through a leftoff server, run leftoff install in a terminal."

// NoticeLine is one line shown to the user in the saved line's style.
func NoticeLine(text string) ([]byte, error) {
	line := savedMark + savedLabel + " · " + text
	if inTerminal() {
		line = ansiGreen + line + ansiReset
	}
	return json.Marshal(map[string]string{"systemMessage": line})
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
//
// With show, the user also sees StartBanner ("systemMessage"); the card
// then goes to Claude as "additionalContext". Both in one answer verified
// with Claude Code 2.1.332.
func (Adapter) StartOutput(card string, show bool) ([]byte, error) {
	banner := ""
	if show {
		banner = StartBanner(card, inTerminal())
	}
	if banner == "" {
		return []byte(card), nil
	}
	return json.Marshal(map[string]any{
		"systemMessage":      banner,
		"hookSpecificOutput": map[string]string{"hookEventName": "SessionStart", "additionalContext": card},
	})
}

// SavedOutput implements adapter.Adapter.
func (Adapter) SavedOutput(title string) ([]byte, error) {
	line, err := SavedLine(title)
	if err != nil {
		return nil, err
	}
	return append(line, '\n'), nil
}
