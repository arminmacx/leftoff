package copilot

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/arminmacx/leftoff/internal/adapter"
	"github.com/arminmacx/leftoff/internal/event"
)

// Payloads below are shaped exactly like ones recorded from Copilot CLI
// 1.0.115 (paths shortened).

func read(t *testing.T, hookEvent, payload string, env map[string]string) []event.Event {
	t.Helper()
	call, err := Adapter{}.Read(hookEvent, strings.NewReader(payload), func(k string) string { return env[k] }, time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	return call.Events
}

func TestSessionAndPrompt(t *testing.T) {
	ev := read(t, "sessionStart", `{"sessionId":"s1","timestamp":1795530986774,"cwd":"/w/proj","source":"new","initialPrompt":"Do it"}`, nil)
	if len(ev) != 1 || ev[0].Kind != event.SessionStart || ev[0].Project != "/w/proj" || ev[0].Tool != Tool || ev[0].Reason != "new" {
		t.Fatalf("sessionStart: %+v", ev)
	}
	ev = read(t, "userPromptSubmitted", `{"sessionId":"s1","timestamp":1,"cwd":"/w/proj/sub","prompt":"Read notes.txt"}`, map[string]string{"COPILOT_PROJECT_DIR": "/w/proj"})
	if len(ev) != 1 || ev[0].Kind != event.UserPrompt || ev[0].Text != "Read notes.txt" || ev[0].Project != "/w/proj" {
		t.Fatalf("prompt: %+v", ev)
	}
}

func TestResumeExclude(t *testing.T) {
	for source, want := range map[string]string{"new": "s1", "startup": "s1", "resume": ""} {
		call, _ := Adapter{}.Read("sessionStart", strings.NewReader(`{"sessionId":"s1","cwd":"/w","source":"`+source+`"}`), func(string) string { return "" }, time.Now())
		if call.ResumeExclude != want || !call.Start {
			t.Errorf("source %s: exclude %q, start %v", source, call.ResumeExclude, call.Start)
		}
	}
}

func TestTools(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("written with Unix paths and bash quoting; Windows paths are tested separately")
	}
	ev := read(t, "postToolUse", `{"sessionId":"s1","cwd":"/w/proj","toolName":"view","toolArgs":{"path":"/w/proj/notes.txt"},"toolResult":{"resultType":"success","textResultForLlm":"first line\n"}}`, nil)
	if len(ev) != 1 || ev[0].Kind != event.FileRead || ev[0].Path != "/w/proj/notes.txt" {
		t.Fatalf("view: %+v", ev)
	}

	// A failed command arrives as a "success" with the exit code in the text.
	ev = read(t, "postToolUse", `{"sessionId":"s1","cwd":"/w/proj","toolName":"bash","toolArgs":{"command":"ls /nonexistent","description":"x"},"toolResult":{"resultType":"success","textResultForLlm":"ls: cannot access '/nonexistent': No such file or directory\n<shellId: 0 completed with exit code 2>"}}`, nil)
	if len(ev) != 1 || ev[0].Kind != event.ToolCall || ev[0].OK == nil || *ev[0].OK || ev[0].Command != "ls /nonexistent" ||
		!strings.Contains(ev[0].Text, "No such file") || strings.Contains(ev[0].Text, "shellId") {
		t.Fatalf("failed bash: %+v", ev)
	}
	ev = read(t, "postToolUse", `{"sessionId":"s1","cwd":"/w/proj","toolName":"bash","toolArgs":{"command":"echo shell >> notes.txt"},"toolResult":{"resultType":"success","textResultForLlm":"\n<shellId: 1 completed with exit code 0>"}}`, nil)
	if len(ev) != 1 || ev[0].OK == nil || !*ev[0].OK || ev[0].Text != "" {
		t.Fatalf("ok bash: %+v", ev)
	}
	ev = read(t, "postToolUseFailure", `{"sessionId":"s1","cwd":"/w/proj","toolName":"bash","toolArgs":{"command":"make"},"error":"make: *** No rule"}`, nil)
	if len(ev) != 1 || *ev[0].OK || ev[0].Text != "make: *** No rule" {
		t.Fatalf("bash failure hook: %+v", ev)
	}

	ev = read(t, "postToolUse", `{"sessionId":"s1","cwd":"/w/proj","toolName":"apply_patch","toolArgs":"*** Begin Patch\n*** Update File: /w/proj/notes.txt\n@@\n first line\n+edited\n*** Add File: docs/new.md\n+hi\n*** Update File: /w/proj/notes.txt\n*** End Patch\n","toolResult":{"resultType":"success","textResultForLlm":"Modified 1 file(s)"}}`, nil)
	if len(ev) != 2 || ev[0].Kind != event.FileEdit || ev[0].Path != "/w/proj/notes.txt" || ev[1].Path != "/w/proj/docs/new.md" {
		t.Fatalf("apply_patch: %+v", ev)
	}

	if ev = read(t, "postToolUse", `{"sessionId":"s1","cwd":"/w","toolName":"sql","toolArgs":{"query":"INSERT INTO todos"}}`, nil); len(ev) != 0 {
		t.Fatalf("unknown tool recorded: %+v", ev)
	}
}

func TestReplyFromTranscript(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	before := strings.Join([]string{
		`{"type":"user.message","data":{"content":"first prompt"}}`,
		`{"type":"assistant.message","data":{"content":"Old turn answer."}}`,
		`{"type":"user.message","data":{"content":"second prompt"}}`,
		`{"type":"assistant.message","data":{"content":"","toolRequests":[{"toolCallId":"c1"}]}}`,
		`{"type":"tool.execution_complete","data":{"result":{"content":"assistant.message lookalike"}}}`,
	}, "\n") + "\n"
	write(t, path, before)

	// The hook only notes the log and its size: in Copilot 1.0.115 the reply
	// is not yet in the file when agentStop runs.
	call, err := Adapter{}.Read("agentStop", strings.NewReader(`{"sessionId":"s1","cwd":"/w","transcriptPath":"`+js(path)+`","stopReason":"end_turn","stop_hook_active":false}`), func(string) string { return "" }, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !call.TurnEnd || !call.ReplyLater || len(call.Events) != 1 || call.Events[0].Kind != event.AssistantMessage ||
		call.Events[0].Transcript != path || call.Events[0].TranscriptSize != int64(len(before)) || call.Events[0].Text != "" {
		t.Fatalf("agentStop: %+v", call.Events)
	}
	size := call.Events[0].TranscriptSize
	if r := ReplyAt(path, size); r != "" {
		t.Fatalf("reply before it was written: %q", r)
	}

	// Later the reply is flushed, and the user may already be on the next turn.
	after := before + strings.Join([]string{
		`{"type":"assistant.message","data":{"content":"I read notes.txt and added both lines."}}`,
		`{"type":"assistant.message","data":{"content":""}}`,
		`{"type":"assistant.turn_end","data":{"turnId":"5"}}`,
		`{"type":"user.message","data":{"content":"third prompt"}}`,
		`{"type":"assistant.message","data":{"content":"Third turn answer."}}`,
	}, "\n") + "\n"
	write(t, path, after)
	if r := ReplyText(path, size); r != "I read notes.txt and added both lines." {
		t.Fatalf("reply: %q", r)
	}
	if r := ReplyAt(path, int64(len(after))); r != "Third turn answer." {
		t.Fatalf("latest turn: %q", r)
	}
	if r := ReplyAt(filepath.Join(t.TempDir(), "missing"), 10); r != "" {
		t.Fatalf("missing file: %q", r)
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestEditTools(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("written with Unix paths and bash quoting; Windows paths are tested separately")
	}
	for _, c := range []struct{ tool, args, kind string }{
		{"edit", `{"path":"/w/a.go","old_str":"x","new_str":"y"}`, event.FileEdit},
		{"str_replace", `{"path":"/w/a.go","old_str":"x","new_str":"y"}`, event.FileEdit},
		{"create", `{"path":"/w/a.go","file_text":"package a"}`, event.FileEdit},
		{"str_replace_editor", `{"command":"create","path":"/w/a.go","file_text":"x"}`, event.FileEdit},
		{"str_replace_editor", `{"command":"insert","path":"/w/a.go","insert_line":1,"new_str":"x"}`, event.FileEdit},
		{"str_replace_editor", `{"command":"view","path":"/w/a.go"}`, event.FileRead},
	} {
		ev := read(t, "postToolUse", `{"sessionId":"s1","cwd":"/w","toolName":"`+c.tool+`","toolArgs":`+c.args+`,"toolResult":{"resultType":"success","textResultForLlm":"ok"}}`, nil)
		if len(ev) != 1 || ev[0].Kind != c.kind || ev[0].Path != "/w/a.go" {
			t.Errorf("%s %s: %+v", c.tool, c.args, ev)
		}
	}
	if ev := read(t, "postToolUseFailure", `{"sessionId":"s1","cwd":"/w","toolName":"edit","toolArgs":{"path":"/w/a.go"},"error":"no match"}`, nil); len(ev) != 0 {
		t.Errorf("failed edit recorded: %+v", ev)
	}
	if got := adapter.PatchFiles("*** Begin Patch\n*** Delete File: old.go\n*** End Patch\n", "/w"); len(got) != 1 || got[0] != "/w/old.go" {
		t.Errorf("deleted file: %v", got)
	}
}

func TestReplyAfterHugeLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	huge := `{"type":"tool.execution_complete","data":{"result":{"content":"` + strings.Repeat("x", 2*adapter.MaxTranscriptLine) + `"}}}`
	content := `{"type":"user.message","data":{"content":"read the big file"}}` + "\n" + huge + "\n" +
		`{"type":"assistant.message","data":{"content":"The file is a log dump."}}` + "\n"
	write(t, path, content)
	if r := ReplyAt(path, int64(len(content))); r != "The file is a log dump." {
		t.Fatalf("reply after a huge line: %q", r)
	}
}

func TestUnreadableTranscript(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "gone.jsonl")
	ev := read(t, "agentStop", `{"sessionId":"s1","cwd":"/w","transcriptPath":"`+js(missing)+`"}`, nil)
	if len(ev) != 1 || ev[0].Kind != event.AssistantMessage || ev[0].Transcript != "" {
		t.Fatalf("agentStop without a readable log: %+v", ev)
	}
}

func TestOutputs(t *testing.T) {
	out, _ := Adapter{}.StartOutput("card text", true)
	if string(out) != `{"additionalContext":"card text"}` {
		t.Fatalf("start output without an earlier session: %s", out)
	}
	card := "leftoff memory · app · last session 2 h ago\nStopped at: x"
	out, _ = Adapter{}.StartOutput(card, true)
	want := `{"message":"◆ leftoff · app · last session 2 h ago","type":"progress"}` + "\n" + `{"additionalContext":"leftoff memory · app · last session 2 h ago\nStopped at: x"}`
	if string(out) != want {
		t.Fatalf("start output:\n%s\nwant\n%s", out, want)
	}
	if out, _ := (Adapter{}).StartOutput(card, false); strings.Contains(string(out), "progress") {
		t.Fatalf("hidden line still shown: %s", out)
	}
	if out, _ := (Adapter{}).SavedOutput(""); string(out) != `{"message":"◆ leftoff · recorded this turn","type":"progress"}`+"\n" {
		t.Errorf("noted line %q", out)
	}
	if out, _ := (Adapter{}).SavedOutput("x"); string(out) != `{"message":"◆ leftoff · saved: x","type":"progress"}`+"\n" {
		t.Fatalf("saved output: %s", out)
	}
}

func TestShellReadsBecomeFileReads(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a.go"), "package a\n")
	ev := read(t, "postToolUse", `{"sessionId":"s1","cwd":"`+js(dir)+`","toolName":"bash","toolArgs":{"command":"head -n 20 a.go"},"toolResult":{"resultType":"success","textResultForLlm":"package a\n<shellId: 0 completed with exit code 0>"}}`, nil)
	if len(ev) != 2 || ev[1].Kind != event.FileRead || ev[1].Path != filepath.Join(dir, "a.go") || ev[1].Tool != Tool {
		t.Fatalf("events: %+v", ev)
	}
	// The same rule as the other tools: a failed command line (its status
	// is the last part's) still read the files.
	ev = read(t, "postToolUse", `{"sessionId":"s1","cwd":"`+js(dir)+`","toolName":"bash","toolArgs":{"command":"cat a.go | grep missing"},"toolResult":{"resultType":"success","textResultForLlm":"\n<shellId: 0 completed with exit code 1>"}}`, nil)
	if len(ev) != 2 || *ev[0].OK || ev[1].Kind != event.FileRead {
		t.Fatalf("failed command: %+v", ev)
	}
}

// js escapes s for use inside a JSON string (Windows paths have backslashes).
func js(s string) string { b, _ := json.Marshal(s); return string(b[1 : len(b)-1]) }
