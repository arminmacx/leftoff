// Package antigravity turns Antigravity CLI (agy) hook input into common
// events. Field and tool names were checked against payloads recorded from
// agy 1.5.16 and antigravity.google/docs/hooks (SPEC.md §5.3e).
package antigravity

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
const Tool = "antigravity"

// Hook events this adapter handles. agy has no prompt or session-end hook:
// a turn starts with the first model call (PreInvocation, invocationNum 0).
var Events = []string{"SessionStart", "PreInvocation", "PostToolUse", "Stop"}

// ToolEvents are the events configured with a tool matcher.
var ToolEvents = map[string]bool{"PostToolUse": true}

// Input is the subset of hook stdin we use (camelCase in agy).
type Input struct {
	ConversationID string   `json:"conversationId"`
	Cwd            string   `json:"cwd"`
	WorkspacePaths []string `json:"workspacePaths"`
	LastUserInput  string   `json:"lastUserInput"`
	TranscriptPath string   `json:"transcriptPath"`
	InvocationNum  *int     `json:"invocationNum"`
	StepIdx        int      `json:"stepIdx"`
	ToolCall       struct {
		Name string          `json:"name"`
		Args json.RawMessage `json:"args"`
	} `json:"toolCall"`
	Error string `json:"error"`
}

// toolArgs covers the tools seen in agy 1.5.16 sessions: read_file {Path},
// edit_file {Path, Target, Replacement}, write_file {Path, Content},
// run_command {CommandLine}.
type toolArgs struct {
	Path        string `json:"Path"`
	CommandLine string `json:"CommandLine"`
}

// Adapter is the Antigravity CLI adapter for the hook command.
type Adapter struct{}

// ID implements adapter.Adapter.
func (Adapter) ID() string { return Tool }

// Read implements adapter.Adapter. The project is the first workspace
// path, else the payload's cwd (hooks run in agy's config folder, so the
// process's own working directory says nothing).
func (Adapter) Read(hookEvent string, stdin io.Reader, _ func(string) string, now time.Time) (adapter.Call, error) {
	var in Input
	data, err := io.ReadAll(io.LimitReader(stdin, claudecode.MaxInputBytes))
	if err != nil {
		return adapter.Call{}, err
	}
	if err := json.Unmarshal(data, &in); err != nil {
		return adapter.Call{}, fmt.Errorf("antigravity hook input: %w", err)
	}
	project := in.Cwd
	if len(in.WorkspacePaths) > 0 && in.WorkspacePaths[0] != "" {
		project = in.WorkspacePaths[0]
	}
	newPrompt := hookEvent == "PreInvocation" && in.InvocationNum != nil && *in.InvocationNum == 0
	call := adapter.Call{
		Session: in.ConversationID,
		Cwd:     in.Cwd,
		Start:   hookEvent == "SessionStart",
		// SessionStart fires only for a new conversation (not on resume),
		// so the card never describes the one just starting.
		ResumeExclude: in.ConversationID,
		Prompt:        newPrompt,
		TurnEnd:       hookEvent == "Stop",
	}
	if in.ConversationID == "" || project == "" {
		return call, nil
	}
	e := event.Event{Tool: Tool, Session: in.ConversationID, Project: project, At: now.UTC()}

	switch {
	case hookEvent == "SessionStart":
		e.Kind = event.SessionStart
	case newPrompt:
		if strings.TrimSpace(in.LastUserInput) == "" {
			return call, nil
		}
		e.Kind = event.UserPrompt
		e.Text = privacy.Truncate(privacy.Clean(in.LastUserInput), claudecode.MaxPromptRunes)
	case hookEvent == "Stop":
		// No reply text in the payload: the helper reads it from the
		// transcript (ReplyText) when it ingests.
		e.Kind = event.AssistantMessage
		if info, err := os.Stat(in.TranscriptPath); err == nil {
			e.Transcript, e.TranscriptSize = in.TranscriptPath, info.Size()
		}
	case hookEvent == "PostToolUse":
		return call, in.toolEvent(&call, e)
	default:
		return call, nil
	}
	call.Events = []event.Event{e}
	return call, nil
}

func (in Input) toolEvent(call *adapter.Call, e event.Event) error {
	var args toolArgs
	_ = json.Unmarshal(in.ToolCall.Args, &args) // other shapes simply yield empty fields
	e.ToolName = in.ToolCall.Name
	failed := in.Error != ""
	switch in.ToolCall.Name {
	case "read_file", "edit_file", "write_file":
		if failed || args.Path == "" || len(args.Path) > claudecode.MaxPathBytes {
			return nil
		}
		e.Kind, e.Path = event.FileEdit, args.Path
		if in.ToolCall.Name == "read_file" {
			e.Kind = event.FileRead
		}
	case "run_command":
		if args.CommandLine == "" {
			return nil
		}
		e.Kind = event.ToolCall
		e.Command = privacy.Truncate(privacy.Clean(args.CommandLine), claudecode.MaxCommandRunes)
		if failed {
			ok := false
			e.OK, e.Text = &ok, privacy.Tail(privacy.Clean(in.Error), claudecode.MaxErrorRunes)
		} else if in.TranscriptPath != "" && in.StepIdx > 0 {
			// A command that exits non-zero still comes with an empty
			// error; its exit code is in the transcript step of the same
			// index. The helper reads it there (CommandOutcome).
			e.Transcript, e.TranscriptRef = in.TranscriptPath, strconv.Itoa(in.StepIdx)
			if info, err := os.Stat(in.TranscriptPath); err == nil {
				e.TranscriptSize = info.Size()
			}
		}
		call.Events = append([]event.Event{e}, adapter.ShellReadEvents(e, args.CommandLine, in.Cwd)...)
		return nil
	default:
		return nil
	}
	call.Events = []event.Event{e}
	return nil
}

// transcriptLine is one line of agy's transcript_full.jsonl.
type transcriptLine struct {
	StepIndex int    `json:"step_index"`
	Type      string `json:"type"`
	Content   string `json:"content"`
}

var replyMarkers = [][]byte{[]byte(`"USER_INPUT"`), []byte(`"PLANNER_RESPONSE"`)}

// ReplyText is the agent's reply for the turn that ended when the
// transcript at path was size bytes long, cleaned and cut to length.
func ReplyText(path string, size int64) string {
	reply := adapter.TurnReply(path, size, replyMarkers, func(b []byte) (adapter.LineKind, string) {
		var l transcriptLine
		if json.Unmarshal(b, &l) != nil {
			return adapter.OtherLine, ""
		}
		switch l.Type {
		case "USER_INPUT":
			return adapter.PromptLine, ""
		case "PLANNER_RESPONSE":
			return adapter.ReplyLine, l.Content
		}
		return adapter.OtherLine, ""
	})
	return privacy.Truncate(privacy.Clean(reply), claudecode.MaxMessageRunes)
}

// exitCode is how agy's transcript reports a finished command.
var exitCode = regexp.MustCompile(`Command exited with code (-?\d+)\.`)

// commandOutputMark starts the command's output in the same step.
const commandOutputMark = "Command output:\n"

// CommandOutcome reads whether the command in transcript step ref (its
// step_index) succeeded, and its output tail when it failed, reading from
// near size. found is false while the step isn't in the transcript yet (or
// has no exit code).
func CommandOutcome(path, ref string, size int64) (ok *bool, output string, found bool) {
	step, err := strconv.Atoi(ref)
	if err != nil {
		return nil, "", false
	}
	f, err := adapter.OpenNear(path, size)
	if err != nil {
		return nil, "", false
	}
	defer f.Close()
	r := adapter.NewLineReader(f)
	// Cheap filter before decoding (agy writes compact JSON, but key order
	// and spacing are not relied on: the line is decoded to check).
	marker := []byte(strconv.Itoa(step))
	for {
		b, _, readErr := adapter.NextLine(r, adapter.MaxTranscriptLine)
		if len(b) > 0 && bytes.Contains(b, []byte(`"step_index"`)) && bytes.Contains(b, marker) {
			var l transcriptLine
			// A line without an exit code isn't finished; a later line may be.
			if json.Unmarshal(b, &l) == nil && l.StepIndex == step {
				if ok, out, found := stepOutcome(l.Content); found {
					return &ok, out, true
				}
			}
		}
		if readErr != nil {
			return nil, "", false
		}
	}
}

// stepOutcome reads a command step's exit code and, when it failed, the
// tail of its output.
func stepOutcome(content string) (ok bool, output string, found bool) {
	m := exitCode.FindStringSubmatch(content)
	if m == nil {
		return false, "", false
	}
	if code, _ := strconv.Atoi(m[1]); code == 0 {
		return true, "", true
	}
	out := content
	if i := strings.Index(out, commandOutputMark); i >= 0 {
		out = out[i+len(commandOutputMark):]
	}
	return false, privacy.Tail(privacy.Clean(strings.TrimSpace(out)), claudecode.MaxErrorRunes), true
}

// StartOutput implements adapter.Adapter: agy adds a SessionStart
// "systemMessage" step to the conversation (seen reaching the model).
func (Adapter) StartOutput(card string) ([]byte, error) {
	return json.Marshal(map[string]any{"injectSteps": []any{
		map[string]any{"systemMessage": map[string]string{"systemMessage": card}},
	}})
}

// SavedOutput implements adapter.Adapter. agy's Stop output has no field
// shown to the user, so nothing is printed.
func (Adapter) SavedOutput(string) ([]byte, error) { return nil, nil }

// HookName is leftoff's entry in agy's hooks file, and HookMarker
// identifies its commands.
const (
	HookName   = "leftoff"
	HookMarker = " hook " + Tool + " "
)

// HooksFile is agy's global hooks file.
func HooksFile() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".gemini", "config", "hooks.json"), nil
}

// Connected reports whether leftoff's hooks are in the hooks file.
func Connected(hooksFile string) bool {
	data, err := os.ReadFile(hooksFile)
	return err == nil && strings.Contains(string(data), HookMarker)
}

// rememberedHooksFile, in leftoff's data folder, holds the hooks file
// "leftoff connect antigravity" wrote to (see adapter.RememberPath).
const rememberedHooksFile = "antigravity-hooks-file"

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
