package antigravity

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/arminmacx/leftoff/internal/adapter"
	"github.com/arminmacx/leftoff/internal/event"
)

// Payloads and transcript lines below are shaped like ones recorded from
// agy 1.5.16 (paths shortened, fields we don't use dropped).

const common = `"conversationId":"c1","cwd":"/w/proj","workspacePaths":["/w/proj"],"lastUserInput":"Read notes.txt","modelName":"gemini-3.8-flash-high"`

func read(t *testing.T, hookEvent, payload string) adapter.Call {
	t.Helper()
	call, err := Adapter{}.Read(hookEvent, strings.NewReader(payload), func(string) string { return "" }, time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	return call
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSessionAndPrompts(t *testing.T) {
	c := read(t, "SessionStart", `{`+common+`,"hookEventName":"SessionStart"}`)
	if !c.Start || c.ResumeExclude != "c1" || len(c.Events) != 1 || c.Events[0].Kind != event.SessionStart || c.Events[0].Project != "/w/proj" || c.Events[0].Tool != Tool {
		t.Fatalf("SessionStart: %+v", c)
	}
	// A turn starts with the first model call; later calls in the turn
	// carry the same lastUserInput and must not add prompts.
	c = read(t, "PreInvocation", `{`+common+`,"hookEventName":"PreInvocation","invocationNum":0,"initialNumSteps":1}`)
	if !c.Prompt || len(c.Events) != 1 || c.Events[0].Kind != event.UserPrompt || c.Events[0].Text != "Read notes.txt" {
		t.Fatalf("first PreInvocation: %+v", c)
	}
	if c = read(t, "PreInvocation", `{`+common+`,"hookEventName":"PreInvocation","invocationNum":1}`); c.Prompt || len(c.Events) != 0 {
		t.Fatalf("later PreInvocation: %+v", c)
	}
}

func TestTools(t *testing.T) {
	tool := func(name, args, errText string) []event.Event {
		return read(t, "PostToolUse", `{`+common+`,"transcriptPath":"/w/t.jsonl","hookEventName":"PostToolUse","stepIdx":5,"error":"`+errText+`","toolCall":{"args":`+args+`,"id":"call_1","name":"`+name+`"}}`).Events
	}
	if ev := tool("read_file", `{"Path":"/w/proj/notes.txt"}`, ""); len(ev) != 1 || ev[0].Kind != event.FileRead || ev[0].Path != "/w/proj/notes.txt" {
		t.Errorf("read_file: %+v", ev)
	}
	if ev := tool("edit_file", `{"Path":"/w/proj/notes.txt","Replacement":"a","Target":"b"}`, ""); len(ev) != 1 || ev[0].Kind != event.FileEdit {
		t.Errorf("edit_file: %+v", ev)
	}
	if ev := tool("write_file", `{"Content":"plan\n","Path":"/w/proj/plan.txt"}`, ""); len(ev) != 1 || ev[0].Kind != event.FileEdit || ev[0].Path != "/w/proj/plan.txt" {
		t.Errorf("write_file: %+v", ev)
	}
	if ev := tool("edit_file", `{"Path":"/w/proj/notes.txt"}`, "target not found"); len(ev) != 0 {
		t.Errorf("failed edit recorded: %+v", ev)
	}
	// A command's outcome isn't in the hook: it points at its transcript step.
	ev := tool("run_command", `{"CommandLine":"ls /nonexistent","WaitMsBeforeAsync":5000,"toolSummary":"x"}`, "")
	if len(ev) != 1 || ev[0].Kind != event.ToolCall || ev[0].Command != "ls /nonexistent" || ev[0].OK != nil || ev[0].Transcript != "/w/t.jsonl" || ev[0].TranscriptRef != "5" {
		t.Errorf("run_command: %+v", ev)
	}
	if ev := tool("run_command", `{"CommandLine":"make"}`, "sandbox refused"); len(ev) != 1 || ev[0].OK == nil || *ev[0].OK || ev[0].Text != "sandbox refused" {
		t.Errorf("run_command with error: %+v", ev)
	}
}

func line(t *testing.T, step int, typ, content string) string {
	b, err := json.Marshal(map[string]any{"step_index": step, "source": "MODEL", "type": typ, "status": "DONE", "content": content})
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

func TestTranscript(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript_full.jsonl")
	turn1 := line(t, 0, "USER_INPUT", "<USER_REQUEST>\nRead notes.txt\n</USER_REQUEST>") +
		line(t, 2, "PLANNER_RESPONSE", "") +
		line(t, 5, "GENERIC", "Created At: x\nCompleted At: x\nCommand exited with code 2.\n\nCommand output:\nls: cannot access '/nonexistent': No such file or directory\r\n") +
		line(t, 11, "GENERIC", "Created At: x\nCommand exited with code 0.\n\nNo output from the command.")
	write(t, path, turn1)

	if ok, out, found := CommandOutcome(path, "5", 0); !found || ok == nil || *ok || !strings.Contains(out, "No such file") || strings.Contains(out, "Command output") {
		t.Errorf("failed command: %v %q %v", ok, out, found)
	}
	if ok, _, found := CommandOutcome(path, "11", 0); !found || ok == nil || !*ok {
		t.Errorf("ok command: %v %v", ok, found)
	}
	if _, _, found := CommandOutcome(path, "15", 0); found {
		t.Error("a step not written yet was found")
	}

	// Stop: the hook notes the size; the reply arrives after it.
	c := read(t, "Stop", `{`+common+`,"transcriptPath":"`+js(path)+`","hookEventName":"Stop","terminationReason":"NO_TOOL_CALL","fullyIdle":true}`)
	if !c.TurnEnd || len(c.Events) != 1 || c.Events[0].Kind != event.AssistantMessage || c.Events[0].TranscriptSize != int64(len(turn1)) {
		t.Fatalf("Stop: %+v", c)
	}
	write(t, path, turn1+line(t, 12, "PLANNER_RESPONSE", "I read notes.txt and ran ls.")+line(t, 13, "USER_INPUT", "next")+line(t, 14, "PLANNER_RESPONSE", "Next answer."))
	if r := ReplyText(path, c.Events[0].TranscriptSize); r != "I read notes.txt and ran ls." {
		t.Fatalf("reply: %q", r)
	}
}

func TestStartOutput(t *testing.T) {
	out, _ := Adapter{}.StartOutput("card", true)
	if string(out) != `{"injectSteps":[{"systemMessage":{"systemMessage":"card"}}]}` {
		t.Fatalf("start output: %s", out)
	}
}

func TestCommandOutcomeRealLine(t *testing.T) {
	// A line copied from a real agy 1.5.16 transcript (path shortened).
	path := filepath.Join("testdata", "failed_command_step.jsonl")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var l transcriptLine
	if err := json.Unmarshal(data, &l); err != nil {
		t.Fatal(err)
	}
	ok, out, found := CommandOutcome(path, strconv.Itoa(l.StepIndex), 0)
	if !found || ok == nil || *ok || !strings.Contains(out, "No such file or directory") {
		t.Fatalf("real line: %v %q %v", ok, out, found)
	}
}

func TestCommandOutcomeStepWrittenTwice(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript_full.jsonl")
	write(t, path, line(t, 7, "GENERIC", "Created At: x\nRunning…")+line(t, 7, "GENERIC", "Created At: x\nCommand exited with code 1.\n\nCommand output:\nboom"))
	if ok, out, found := CommandOutcome(path, "7", 0); !found || ok == nil || *ok || out != "boom" {
		t.Fatalf("finished on its second line: %v %q %v", ok, out, found)
	}
}

func TestShellReadsBecomeFileReads(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a.go"), "package a\n")
	ev := read(t, "PostToolUse", `{"conversationId":"c1","cwd":"`+js(dir)+`","workspacePaths":["`+js(dir)+`"],"hookEventName":"PostToolUse","stepIdx":3,"error":"","toolCall":{"args":{"CommandLine":"cat a.go"},"name":"run_command"}}`).Events
	if len(ev) != 2 || ev[1].Kind != event.FileRead || ev[1].Path != filepath.Join(dir, "a.go") {
		t.Fatalf("events: %+v", ev)
	}
}

// js escapes s for use inside a JSON string (Windows paths have backslashes).
func js(s string) string { b, _ := json.Marshal(s); return string(b[1 : len(b)-1]) }
