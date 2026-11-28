// Package copilot turns GitHub Copilot CLI hook input into common events.
// Field names were checked against payloads recorded from Copilot CLI
// 1.0.115 and docs.github.com/en/copilot/reference/copilot-cli-reference/cli-hooks-reference
// (SPEC.md §5.3d).
package copilot

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/arminmacx/leftoff/internal/adapter"
	"github.com/arminmacx/leftoff/internal/adapter/claudecode"
	"github.com/arminmacx/leftoff/internal/event"
	"github.com/arminmacx/leftoff/internal/privacy"
)

// Tool is this adapter's tool ID.
const Tool = "copilot-cli"

// Hook event names this adapter handles (Copilot's camelCase names, whose
// payloads use camelCase fields).
var Events = []string{"sessionStart", "userPromptSubmitted", "postToolUse", "postToolUseFailure", "agentStop", "sessionEnd"}

// Input is the subset of hook stdin we use.
type Input struct {
	SessionID      string          `json:"sessionId"`
	Cwd            string          `json:"cwd"`
	Source         string          `json:"source"`
	Reason         string          `json:"reason"`
	Prompt         string          `json:"prompt"`
	ToolName       string          `json:"toolName"`
	ToolArgs       json.RawMessage `json:"toolArgs"` // an object, or a string (apply_patch)
	ToolResult     toolResult      `json:"toolResult"`
	Error          json.RawMessage `json:"error"` // a string on postToolUseFailure
	TranscriptPath string          `json:"transcriptPath"`
}

type toolResult struct {
	ResultType string `json:"resultType"`
	Text       string `json:"textResultForLlm"`
}

// toolArgs covers the file and shell tools. Names and arguments were read
// from Copilot CLI 1.0.115's own tool definitions: view {path}; edit and
// str_replace {path, old_str, new_str}; create {path, file_text};
// str_replace_editor {command: view|create|str_replace|insert, path};
// bash {command}.
type toolArgs struct {
	Path    string `json:"path"`
	Command string `json:"command"`
}

// exitCodeLine is how Copilot reports a finished shell command at the end of
// its output: a failed command still arrives as postToolUse with resultType
// "success", so this is the only place the exit code shows.
var exitCodeLine = regexp.MustCompile(`\n?<shellId: [^>]* completed with exit code (-?\d+)>\s*$`)

// Adapter is the Copilot CLI adapter for the hook command.
type Adapter struct{}

// ID implements adapter.Adapter.
func (Adapter) ID() string { return Tool }

// Read implements adapter.Adapter. The project is COPILOT_PROJECT_DIR when
// set, else the payload's cwd.
func (Adapter) Read(hookEvent string, stdin io.Reader, getenv func(string) string, now time.Time) (adapter.Call, error) {
	var in Input
	data, err := io.ReadAll(io.LimitReader(stdin, claudecode.MaxInputBytes))
	if err != nil {
		return adapter.Call{}, err
	}
	if err := json.Unmarshal(data, &in); err != nil {
		return adapter.Call{}, fmt.Errorf("copilot hook input: %w", err)
	}
	call := adapter.Call{
		Session: in.SessionID,
		Cwd:     in.Cwd,
		Start:   hookEvent == "sessionStart",
		Prompt:  hookEvent == "userPromptSubmitted",
		TurnEnd: hookEvent == "agentStop",
	}
	if in.Source != "resume" {
		call.ResumeExclude = in.SessionID // a new session excludes itself
	}
	project := getenv("COPILOT_PROJECT_DIR")
	if project == "" {
		project = in.Cwd
	}
	if in.SessionID == "" || project == "" {
		return call, nil
	}
	base := event.Event{Tool: Tool, Session: in.SessionID, Project: project, At: now.UTC()}
	one := func(kind string, mod func(*event.Event)) []event.Event {
		e := base
		e.Kind = kind
		mod(&e)
		return []event.Event{e}
	}

	switch hookEvent {
	case "sessionStart":
		call.Events = one(event.SessionStart, func(e *event.Event) { e.Reason = in.Source })
	case "sessionEnd":
		call.Events = one(event.SessionEnd, func(e *event.Event) { e.Reason = in.Reason })
	case "userPromptSubmitted":
		call.Events = one(event.UserPrompt, func(e *event.Event) {
			e.Text = privacy.Truncate(privacy.Clean(in.Prompt), claudecode.MaxPromptRunes)
		})
	case "agentStop":
		// The payload has no reply text, and Copilot runs this hook before
		// it has flushed the reply to its event log (seen in 1.0.115). So
		// the hook only notes where the log ended; the helper reads the
		// reply from there when it ingests (ReplyText).
		if in.TranscriptPath == "" {
			return call, nil
		}
		info, err := os.Stat(in.TranscriptPath)
		if err != nil {
			// Without the size the turn can't be found in the log later; the
			// turn note then falls back to the files edited.
			call.Events = one(event.AssistantMessage, func(*event.Event) {})
			return call, nil
		}
		call.Events = one(event.AssistantMessage, func(e *event.Event) {
			e.Transcript, e.TranscriptSize = in.TranscriptPath, info.Size()
		})
		call.ReplyLater = true
	case "postToolUse":
		call.Events = in.toolEvents(base, true)
	case "postToolUseFailure":
		call.Events = in.toolEvents(base, false)
	}
	return call, nil
}

func (in Input) toolEvents(base event.Event, ok bool) []event.Event {
	var args toolArgs
	_ = json.Unmarshal(in.ToolArgs, &args) // other shapes simply yield empty fields
	e := base
	e.ToolName = in.ToolName

	file := func(kind string) []event.Event {
		if !ok || args.Path == "" || len(args.Path) > claudecode.MaxPathBytes {
			return nil
		}
		e.Kind, e.Path = kind, args.Path
		return []event.Event{e}
	}
	switch in.ToolName {
	case "view":
		return file(event.FileRead)
	case "edit", "str_replace", "create":
		return file(event.FileEdit)
	case "str_replace_editor":
		switch args.Command {
		case "view":
			return file(event.FileRead)
		case "create", "str_replace", "insert":
			return file(event.FileEdit)
		}
		return nil
	case "apply_patch":
		if !ok {
			return nil
		}
		var patch string
		if json.Unmarshal(in.ToolArgs, &patch) != nil {
			return nil
		}
		var out []event.Event
		for _, p := range adapter.PatchFiles(patch, in.Cwd) {
			f := e
			f.Kind, f.Path = event.FileEdit, p
			out = append(out, f)
		}
		return out
	case "bash":
		if args.Command == "" {
			return nil
		}
		e.Kind = event.ToolCall
		e.Command = privacy.Truncate(privacy.Clean(args.Command), claudecode.MaxCommandRunes)
		output := in.ToolResult.Text
		if !ok {
			output = errorText(in.Error)
		} else if m := exitCodeLine.FindStringSubmatch(output); m != nil {
			if code, err := strconv.Atoi(m[1]); err == nil && code != 0 {
				ok = false
				output = exitCodeLine.ReplaceAllString(output, "")
			}
		}
		e.OK = &ok
		if !ok {
			e.Text = privacy.Tail(privacy.Clean(output), claudecode.MaxErrorRunes)
		}
		// Reads count even when the command line failed overall: its exit
		// status is only the last part's, and only existing files are kept.
		return append([]event.Event{e}, adapter.ShellReadEvents(e, args.Command, in.Cwd)...)
	}
	return nil
}

func errorText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var obj struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(raw, &obj)
	return obj.Message
}

// ReplyText is the agent's reply for the turn that ended when Copilot's
// session event log (events.jsonl) at path was size bytes long, cleaned
// and cut to length, or "".
func ReplyText(path string, size int64) string {
	return privacy.Truncate(privacy.Clean(ReplyAt(path, size)), claudecode.MaxMessageRunes)
}

// ReplyAt returns the last non-empty agent message of the turn that ended
// when the log was size bytes long (see adapter.TurnReply).
func ReplyAt(path string, size int64) string {
	return adapter.TurnReply(path, size, replyMarkers, func(b []byte) (adapter.LineKind, string) {
		var l struct {
			Type string `json:"type"`
			Data struct {
				Content string `json:"content"`
			} `json:"data"`
		}
		if json.Unmarshal(b, &l) != nil {
			return adapter.OtherLine, ""
		}
		switch l.Type {
		case "user.message":
			return adapter.PromptLine, ""
		case "assistant.message":
			return adapter.ReplyLine, l.Data.Content
		}
		return adapter.OtherLine, ""
	})
}

var replyMarkers = [][]byte{[]byte(`"assistant.message"`), []byte(`"user.message"`)}

// StartOutput implements adapter.Adapter: Copilot adds sessionStart's
// "additionalContext" to the session. With show, a progress line first
// tells the user which session was picked up.
func (Adapter) StartOutput(card string, show bool) ([]byte, error) {
	out, err := json.Marshal(map[string]string{"additionalContext": card})
	if err != nil || !show {
		return out, err
	}
	if g, ok := adapter.CardGist(card); ok {
		lines := progress(savedMark + "leftoff · " + g.Head)
		for _, l := range []string{g.Status, g.Update} {
			if l != "" {
				lines = append(lines, progress(savedMark+"leftoff · "+l)...)
			}
		}
		return append(lines, out...), nil
	}
	return out, nil
}

// SavedOutput implements adapter.Adapter: Copilot's hook outputs have no
// field shown to the user, but a progress line is shown in its timeline.
// Copilot writes the reply after agentStop (seen in 1.0.115: the log
// ended 3 KB before it), so that line can't name the note: it says the
// turn was recorded (a note follows only for a turn worth one).
func (Adapter) SavedOutput(title string) ([]byte, error) {
	if title == "" {
		return progress(savedMark + "leftoff · recorded this turn"), nil
	}
	return progress(savedMark + "leftoff · saved: " + title), nil
}

// savedMark starts leftoff's lines, as in Claude Code.
const savedMark = "◆ "

// progress is a Copilot CLI hook progress line: printed on its own line
// before the hook's output, shown in the CLI's timeline, never given to
// the model ("Command hooks can emit progress status lines", Copilot's
// hooks reference).
func progress(message string) []byte {
	b, _ := json.Marshal(map[string]string{"type": "progress", "message": message})
	return append(b, '\n')
}

// HookMarker identifies leftoff's own hook commands.
const HookMarker = " hook " + Tool + " "

// HooksDir is Copilot CLI's user-level hooks folder ($COPILOT_HOME/hooks,
// default ~/.copilot/hooks).
func HooksDir() (string, error) {
	if h := os.Getenv("COPILOT_HOME"); h != "" {
		return filepath.Join(h, "hooks"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".copilot", "hooks"), nil
}

// HooksFileName is leftoff's own file in the hooks folder.
const HooksFileName = "leftoff.json"

// Connected reports whether leftoff's hooks file is in place.
func Connected(hooksDir string) bool {
	data, err := os.ReadFile(filepath.Join(hooksDir, HooksFileName))
	return err == nil && strings.Contains(string(data), HookMarker)
}

// rememberedHooksDirFile, in leftoff's data folder, holds the hooks folder
// "leftoff connect copilot-cli" wrote to. The helper checks that folder
// rather than its own COPILOT_HOME, which may differ from the user's shell
// (it is often started by another tool's hook).
const rememberedHooksDirFile = "copilot-hooks-dir"

// RememberHooksDir records hooksDir as the folder leftoff is connected in;
// "" forgets it.
func RememberHooksDir(dataDir, hooksDir string) error {
	return adapter.RememberPath(dataDir, rememberedHooksDirFile, hooksDir)
}

// ConnectedHooksDir is the hooks folder leftoff was connected in, or the
// default folder when it hasn't been recorded.
func ConnectedHooksDir(dataDir string) (string, error) {
	if d := adapter.RememberedPath(dataDir, rememberedHooksDirFile); d != "" {
		return d, nil
	}
	return HooksDir()
}
