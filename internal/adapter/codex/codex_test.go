package codex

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

// Payloads below are shaped exactly like ones recorded from Codex CLI
// 0.172.0 (paths shortened, model/permission fields dropped).

func read(t *testing.T, hookEvent, payload string) adapter.Call {
	t.Helper()
	call, err := Adapter{}.Read(hookEvent, strings.NewReader(payload), func(string) string { return "" }, time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	return call
}

func TestSessionPromptReply(t *testing.T) {
	c := read(t, "SessionStart", `{"session_id":"s1","cwd":"/w/proj","hook_event_name":"SessionStart","source":"startup","transcript_path":null}`)
	if !c.Start || c.ResumeExclude != "s1" || len(c.Events) != 1 || c.Events[0].Kind != event.SessionStart || c.Events[0].Project != "/w/proj" || c.Events[0].Tool != Tool {
		t.Fatalf("SessionStart: %+v", c)
	}
	if c = read(t, "SessionStart", `{"session_id":"s1","cwd":"/w/proj","source":"resume"}`); c.ResumeExclude != "" {
		t.Fatalf("resume excludes itself: %+v", c)
	}
	c = read(t, "UserPromptSubmit", `{"session_id":"s1","turn_id":"t1","cwd":"/w/proj","hook_event_name":"UserPromptSubmit","prompt":"Read notes.txt"}`)
	if !c.Prompt || len(c.Events) != 1 || c.Events[0].Text != "Read notes.txt" || c.Events[0].Turn != "t1" {
		t.Fatalf("prompt: %+v", c)
	}
	c = read(t, "Stop", `{"session_id":"s1","turn_id":"t1","cwd":"/w/proj","hook_event_name":"Stop","stop_hook_active":false,"last_assistant_message":"I added a line to notes.txt."}`)
	if !c.TurnEnd || c.Reply != "I added a line to notes.txt." || len(c.Events) != 1 || c.Events[0].Kind != event.AssistantMessage {
		t.Fatalf("Stop: %+v", c)
	}
	if c = read(t, "Stop", `{"session_id":"s1","cwd":"/w/proj","last_assistant_message":null}`); len(c.Events) != 0 {
		t.Fatalf("Stop without a message: %+v", c)
	}
	if c = read(t, "SessionEnd", `{"session_id":"s1","cwd":"/w/proj","hook_event_name":"SessionEnd","reason":"other"}`); len(c.Events) != 1 || c.Events[0].Kind != event.SessionEnd {
		t.Fatalf("SessionEnd: %+v", c)
	}
}

func TestTools(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("written with Unix paths and bash quoting; Windows paths are tested separately")
	}
	ev := read(t, "PostToolUse", `{"session_id":"s1","turn_id":"t1","cwd":"/w/proj","transcript_path":"/w/rollout.jsonl","tool_name":"Bash","tool_input":{"command":"ls /nonexistent-dir-xyz"},"tool_response":"ls: cannot access '/nonexistent-dir-xyz': No such file or directory\n","tool_use_id":"c2"}`).Events
	if len(ev) != 1 || ev[0].Kind != event.ToolCall || ev[0].OK != nil || ev[0].Command != "ls /nonexistent-dir-xyz" || ev[0].Transcript != "/w/rollout.jsonl" || ev[0].TranscriptRef != "c2" {
		t.Fatalf("Bash: %+v", ev)
	}
	ev = read(t, "PostToolUse", `{"session_id":"s1","cwd":"/w/proj","tool_name":"apply_patch","tool_input":{"command":"*** Begin Patch\n*** Update File: notes.txt\n@@\n first line\n+edited by tool\n*** End Patch\n"},"tool_response":"Exit code: 0\nWall time: 0 seconds\nOutput:\nSuccess. Updated the following files:\nM notes.txt\n","tool_use_id":"c3"}`).Events
	if len(ev) != 1 || ev[0].Kind != event.FileEdit || ev[0].Path != "/w/proj/notes.txt" {
		t.Fatalf("apply_patch: %+v", ev)
	}
	if ev = read(t, "PostToolUse", `{"session_id":"s1","cwd":"/w/proj","tool_name":"apply_patch","tool_input":{"command":"*** Begin Patch\n*** Update File: a.go\n*** End Patch\n"},"tool_response":"Exit code: 1\nOutput:\nverification failed"}`).Events; len(ev) != 0 {
		t.Fatalf("failed patch recorded: %+v", ev)
	}
	if ev = read(t, "PostToolUse", `{"session_id":"s1","cwd":"/w/proj","tool_name":"mcp__fs__read","tool_input":{}}`).Events; len(ev) != 0 {
		t.Fatalf("unknown tool recorded: %+v", ev)
	}
}

func TestCommandOutcomeFromRealRollout(t *testing.T) {
	// function_call_output lines copied from a real Codex 0.172.0 session log.
	path := filepath.Join("testdata", "rollout_outputs.jsonl")
	if ok, _, found := CommandOutcome(path, "c1", 0); !found || ok == nil || !*ok {
		t.Errorf("c1 (cat, exit 0): ok=%v found=%v", ok, found)
	}
	ok, out, found := CommandOutcome(path, "c2", 0)
	if !found || ok == nil || *ok || out != "ls: cannot access '/nonexistent-dir-xyz': No such file or directory" {
		t.Errorf("c2 (ls, exit 2): ok=%v out=%q found=%v", ok, out, found)
	}
	if _, _, found := CommandOutcome(path, "c9", 0); found {
		t.Error("a call not in the log was found")
	}
}

func TestStartOutput(t *testing.T) {
	out, _ := Adapter{}.StartOutput("card", true)
	if string(out) != `{"hookSpecificOutput":{"additionalContext":"card","hookEventName":"SessionStart"}}` {
		t.Fatalf("start output: %s", out)
	}
}

func TestStillRunningCommandHasNoOutcome(t *testing.T) {
	ok, _, found := outcome("Chunk ID: a1\nWall time: 10.0 seconds\nProcess running with session ID 42\nOutput:\nPASS so far\n")
	if !found || ok != nil {
		t.Fatalf("still running: ok=%v found=%v", ok, found)
	}
}

func TestShellReadsBecomeFileReads(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ev := read(t, "PostToolUse", `{"session_id":"s1","turn_id":"t1","cwd":"`+js(dir)+`","tool_name":"Bash","tool_input":{"command":"sed -n '1,200p' main.go"},"tool_response":"package main\n","tool_use_id":"c1"}`).Events
	if len(ev) != 2 || ev[0].Kind != event.ToolCall || ev[1].Kind != event.FileRead || ev[1].Path != filepath.Join(dir, "main.go") || ev[1].Turn != "t1" || ev[1].Session != "s1" {
		t.Fatalf("events: %+v", ev)
	}
}

// js escapes s for use inside a JSON string (Windows paths have backslashes).
func js(s string) string { b, _ := json.Marshal(s); return string(b[1 : len(b)-1]) }
