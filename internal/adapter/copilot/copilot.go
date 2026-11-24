// Package copilot turns GitHub Copilot CLI hook input into common events.
// Field names were checked against payloads recorded from Copilot CLI
// 1.0.115 and docs.github.com/en/copilot/reference/copilot-cli-reference/cli-hooks-reference
// (SPEC.md §5.3d).
package copilot

import (
	"bufio"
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
const Tool = "copilot-cli"

// Hook event names this adapter handles (Copilot's camelCase names, whose
// payloads use camelCase fields).
var Events = []string{"sessionStart", "userPromptSubmitted", "postToolUse", "postToolUseFailure", "agentStop", "sessionEnd"}

// Limits for reading Copilot's session event log.
const (
	// MaxTranscriptTail is how much of the log before the point where a
	// turn ended is read to find the agent's reply.
	MaxTranscriptTail = 1 << 20
	// MaxTranscriptLine: longer lines (big tool outputs) are skipped.
	MaxTranscriptLine = 1 << 20
	// transcriptReadBuffer is the read buffer; longer lines are read in parts.
	transcriptReadBuffer = 64 << 10
)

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
		for _, p := range PatchFiles(patch, in.Cwd) {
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
		return []event.Event{e}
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

// Patch header lines that name a file the patch changes.
var patchFileHeaders = []string{"*** Update File: ", "*** Add File: ", "*** Delete File: ", "*** Move to: "}

// PatchFiles lists the files an apply_patch patch changes, made absolute
// against cwd, each once.
func PatchFiles(patch, cwd string) []string {
	var files []string
	seen := map[string]bool{}
	for _, line := range strings.Split(patch, "\n") {
		for _, h := range patchFileHeaders {
			if !strings.HasPrefix(line, h) {
				continue
			}
			p := strings.TrimSpace(strings.TrimPrefix(line, h))
			if p != "" && !filepath.IsAbs(p) && cwd != "" {
				p = filepath.Join(cwd, p)
			}
			if p != "" && len(p) <= claudecode.MaxPathBytes && !seen[p] {
				seen[p] = true
				files = append(files, p)
			}
		}
	}
	return files
}

// ReplyText is the agent's reply for the turn that ended when Copilot's
// session event log (events.jsonl) at path was size bytes long, cleaned
// and cut to length, or "".
func ReplyText(path string, size int64) string {
	return privacy.Truncate(privacy.Clean(ReplyAt(path, size)), claudecode.MaxMessageRunes)
}

// ReplyAt returns the last non-empty agent message of the turn that ended
// when the log was size bytes long: messages after the last user prompt
// before that point, up to the next user prompt after it.
func ReplyAt(path string, size int64) string {
	if path == "" {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	var offset int64
	if size > MaxTranscriptTail {
		offset = size - MaxTranscriptTail
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return ""
		}
	}
	type line struct {
		Type string `json:"type"`
		Data struct {
			Content string `json:"content"`
		} `json:"data"`
	}
	reply := ""
	r := bufio.NewReaderSize(f, transcriptReadBuffer)
	for {
		b, n, readErr := nextLine(r, MaxTranscriptLine)
		at := offset
		offset += n
		if readErr != nil && len(b) == 0 {
			return reply
		}
		// Cheap filter before decoding: most lines are other event types.
		if !bytes.Contains(b, []byte(`"assistant.message"`)) && !bytes.Contains(b, []byte(`"user.message"`)) {
			continue
		}
		var l line
		if json.Unmarshal(b, &l) != nil { // includes a line cut by the seek
			continue
		}
		switch l.Type {
		case "user.message":
			if at >= size {
				return reply // the next turn began
			}
			reply = "" // a later turn began before the end point
		case "assistant.message":
			if strings.TrimSpace(l.Data.Content) != "" {
				reply = l.Data.Content
			}
		}
	}
}

// nextLine reads one line without its newline. A line longer than max is
// consumed but returned as nil. n counts every byte read.
func nextLine(r *bufio.Reader, max int) (line []byte, n int64, err error) {
	tooLong := false
	for {
		chunk, err := r.ReadSlice('\n')
		n += int64(len(chunk))
		if !tooLong {
			if len(line)+len(chunk) > max {
				tooLong, line = true, nil
			} else {
				line = append(line, chunk...)
			}
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if tooLong {
			return nil, n, err
		}
		return bytes.TrimSuffix(line, []byte("\n")), n, err
	}
}

// StartOutput implements adapter.Adapter: Copilot adds sessionStart's
// "additionalContext" to the session.
func (Adapter) StartOutput(card string) ([]byte, error) {
	return json.Marshal(map[string]string{"additionalContext": card})
}

// SavedOutput implements adapter.Adapter. Copilot's agentStop output has no
// field shown to the user, so nothing is printed.
func (Adapter) SavedOutput(string) ([]byte, error) { return nil, nil }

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
	path := filepath.Join(dataDir, rememberedHooksDirFile)
	if hooksDir == "" {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(hooksDir), 0o600)
}

// ConnectedHooksDir is the hooks folder leftoff was connected in, or the
// default folder when it hasn't been recorded.
func ConnectedHooksDir(dataDir string) (string, error) {
	if b, err := os.ReadFile(filepath.Join(dataDir, rememberedHooksDirFile)); err == nil && len(b) > 0 {
		return string(b), nil
	}
	return HooksDir()
}
