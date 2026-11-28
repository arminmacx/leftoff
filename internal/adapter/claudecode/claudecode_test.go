package claudecode

import (
	"strings"
	"testing"
	"time"

	"github.com/arminmacx/leftoff/internal/event"
)

// Payloads below are trimmed copies of what Claude Code 2.1.330 sent to a
// recording hook (SPEC.md §5.3b).
var recorded = map[string]string{
	"SessionStart":     `{"session_id":"401d","cwd":"/w/p","hook_event_name":"SessionStart","source":"startup"}`,
	"UserPromptSubmit": `{"session_id":"401d","cwd":"/w/p","prompt_id":"016","hook_event_name":"UserPromptSubmit","prompt":"create hello.txt; my password=hunter2hunter2"}`,
	"Write":            `{"session_id":"401d","cwd":"/w/p","prompt_id":"016","hook_event_name":"PostToolUse","tool_name":"Write","tool_input":{"file_path":"/w/p/hello.txt","content":"hi\n"},"tool_response":{"type":"create","filePath":"/w/p/hello.txt"}}`,
	"BashFail":         `{"session_id":"401d","cwd":"/w/p","prompt_id":"016","hook_event_name":"PostToolUseFailure","tool_name":"Bash","tool_input":{"command":"ls nonexistent-dir","description":"x"},"error":"Exit code 2\nls: cannot access 'nonexistent-dir': No such file or directory","is_interrupt":false}`,
	"TaskCreate":       `{"session_id":"401d","cwd":"/w/p","prompt_id":"016","hook_event_name":"PostToolUse","tool_name":"TaskCreate","tool_input":{"subject":"Create hello.txt","description":"d"},"tool_response":{"task":{"id":"1","subject":"Create hello.txt","description":"d"}}}`,
	"TaskUpdate":       `{"session_id":"401d","cwd":"/w/p","prompt_id":"016","hook_event_name":"PostToolUse","tool_name":"TaskUpdate","tool_input":{"taskId":"1","status":"completed"},"tool_response":{"success":true,"taskId":"1"}}`,
	// Shape of a real AskUserQuestion result (transcript of 2026-11-24): a
	// picked option, a typed answer with a note, and an unanswered question.
	"Ask": `{"session_id":"401d","cwd":"/w/p","prompt_id":"016","hook_event_name":"PostToolUse","tool_name":"AskUserQuestion","tool_use_id":"toolu_1",` +
		`"tool_input":{"questions":[{"question":"Commit it?","header":"Logo","options":[{"label":"Approve","description":"d"}],"multiSelect":false},{"question":"Where does Docker run?","header":"Docker","options":[{"label":"Here","description":"d"}],"multiSelect":false},{"question":"Unanswered?","header":"Skip","options":[],"multiSelect":false}]},` +
		`"tool_response":{"questions":[{"question":"Commit it?","header":"Logo","options":[{"label":"Approve","description":"d"}],"multiSelect":false},{"question":"Where does Docker run?","header":"Docker","options":[{"label":"Here","description":"d"}],"multiSelect":false},{"question":"Unanswered?","header":"Skip","options":[],"multiSelect":false}],` +
		`"answers":{"Commit it?":"Approve","Where does Docker run?":"on my other machine in the lan"},"annotations":{"Where does Docker run?":{"notes":"I can give you ssh access"}}}}`,
	// A hook answered it: the answers are only in the input.
	"AskByHook": `{"session_id":"401d","cwd":"/w/p","hook_event_name":"PostToolUse","tool_name":"AskUserQuestion","tool_use_id":"toolu_2","tool_input":{"questions":[{"question":"Which framework?","header":"Framework","options":[{"label":"React","description":"c"}],"multiSelect":false}],"answers":{"Which framework?":"React"}},"tool_response":"ok"}`,
	// Odd shapes: a list answer, a note that isn't text, a repeated
	// question, and no tool_use_id.
	"AskOdd": `{"session_id":"401d","cwd":"/w/p","prompt_id":"016","hook_event_name":"PostToolUse","tool_name":"AskUserQuestion",` +
		`"tool_input":{"questions":[]},"tool_response":{"questions":[{"question":"Which?","header":"Pick","multiSelect":true},{"question":"Which?","header":"Again"},{"question":"Go?","header":"Go"}],` +
		`"answers":{"Which?":["A","B"],"Go?":"Yes"},"annotations":{"Which?":{"notes":5}}}}`,
	"ToolSearch": `{"session_id":"401d","cwd":"/w/p","hook_event_name":"PostToolUse","tool_name":"ToolSearch","tool_input":{"query":"x"},"tool_response":{}}`,
	"Stop":       `{"session_id":"401d","cwd":"/w/p","prompt_id":"016","hook_event_name":"Stop","stop_hook_active":false,"last_assistant_message":"I created hello.txt with hi. Done."}`,
	"SessionEnd": `{"session_id":"401d","cwd":"/w/p","prompt_id":"016","hook_event_name":"SessionEnd","reason":"other"}`,
}

func parse(t *testing.T, name, projectDir string) []event.Event {
	t.Helper()
	in, err := ReadInput(strings.NewReader(recorded[name]))
	if err != nil {
		t.Fatal(err)
	}
	return in.Events(projectDir, time.Unix(0, 0))
}

func TestRecordedPayloads(t *testing.T) {
	one := func(name string) event.Event {
		evs := parse(t, name, "")
		if len(evs) != 1 {
			t.Fatalf("%s: %d events", name, len(evs))
		}
		e := evs[0]
		if e.Tool != Tool || e.Session != "401d" || e.Project != "/w/p" {
			t.Fatalf("%s: base fields %+v", name, e)
		}
		return e
	}
	if e := one("SessionStart"); e.Kind != event.SessionStart || e.Reason != "startup" {
		t.Errorf("SessionStart %+v", e)
	}
	if e := one("UserPromptSubmit"); e.Kind != event.UserPrompt || e.Turn != "016" || strings.Contains(e.Text, "hunter2") {
		t.Errorf("prompt %+v (secret must be redacted)", e)
	}
	report := `{"session_id":"401d","cwd":"/w/p","hook_event_name":"UserPromptSubmit","prompt":"<task-notification>\n<task-id>b2nf7kgi8</task-id>\n<status>completed</status>"}`
	if in, err := ReadInput(strings.NewReader(report)); err != nil {
		t.Error(err)
	} else if evs := in.Events("", time.Unix(0, 0)); len(evs) != 1 || evs[0].Kind != event.TurnStart || evs[0].Text != "" {
		t.Errorf("a background task's report is not a prompt, only a turn start: %+v", evs)
	}
	if e := one("Write"); e.Kind != event.FileEdit || e.Path != "/w/p/hello.txt" {
		t.Errorf("Write %+v", e)
	}
	if e := one("BashFail"); e.Kind != event.ToolCall || e.OK == nil || *e.OK || e.Command != "ls nonexistent-dir" || !strings.Contains(e.Text, "cannot access") {
		t.Errorf("BashFail %+v", e)
	}
	if e := one("TaskCreate"); e.Kind != event.TaskUpdate || e.TaskID != "1" || e.TaskSubject != "Create hello.txt" || e.TaskStatus != event.TaskPending {
		t.Errorf("TaskCreate %+v", e)
	}
	if e := one("TaskUpdate"); e.TaskID != "1" || e.TaskStatus != event.TaskCompleted {
		t.Errorf("TaskUpdate %+v", e)
	}
	if e := one("Stop"); e.Kind != event.AssistantMessage || !strings.HasPrefix(e.Text, "I created hello.txt") {
		t.Errorf("Stop %+v", e)
	}
	if e := one("SessionEnd"); e.Kind != event.SessionEnd || e.Reason != "other" {
		t.Errorf("SessionEnd %+v", e)
	}
	ask := parse(t, "Ask", "")
	if len(ask) != 2 || ask[0].Kind != event.UserAnswer || ask[0].Header != "Logo" || ask[0].Question != "Commit it?" ||
		ask[0].Text != "Approve" || ask[0].AnswerKey != "toolu_1:0" || ask[0].Turn != "016" {
		t.Errorf("Ask %+v", ask)
	} else if ask[1].Text != "on my other machine in the lan\nNote: I can give you ssh access" || ask[1].AnswerKey != "toolu_1:1" {
		t.Errorf("Ask typed answer %+v", ask[1])
	}
	if evs := parse(t, "AskByHook", ""); len(evs) != 1 || evs[0].Text != "React" || evs[0].Header != "Framework" {
		t.Errorf("AskByHook %+v", evs)
	}
	odd := parse(t, "AskOdd", "")
	if len(odd) != 2 || odd[0].Text != "A, B" || odd[0].Header != "Pick" || odd[1].Text != "Yes" || odd[0].AnswerKey == "" || odd[0].AnswerKey == odd[1].AnswerKey {
		t.Errorf("AskOdd %+v", odd)
	}
	in, _ := ReadInput(strings.NewReader(recorded["AskOdd"]))
	if later := in.Events("", time.Unix(99, 0)); later[0].AnswerKey != odd[0].AnswerKey {
		t.Errorf("key without tool_use_id changes with time: %q vs %q", later[0].AnswerKey, odd[0].AnswerKey)
	}
	if evs := parse(t, "ToolSearch", ""); len(evs) != 0 {
		t.Errorf("unrelated tool produced events: %+v", evs)
	}
	// CLAUDE_PROJECT_DIR wins over cwd.
	if evs := parse(t, "SessionStart", "/w/root"); evs[0].Project != "/w/root" {
		t.Errorf("project dir not used: %+v", evs[0])
	}
}

func TestResumeExclude(t *testing.T) {
	for source, want := range map[string]string{"startup": "s", "clear": "s", "compact": "", "resume": ""} {
		if got := (Input{SessionID: "s", Source: source}).ResumeExclude(); got != want {
			t.Errorf("source %s: exclude %q, want %q", source, got, want)
		}
	}
}

func TestSavedLine(t *testing.T) {
	t.Setenv(EnvEntrypoint, entryTerminal) // colours only in a terminal
	b, _ := SavedLine("Fixed the login loop")
	if string(b) != `{"systemMessage":"\u001b[32m◆ leftoff · saved: Fixed the login loop\u001b[0m"}` {
		t.Errorf("SavedLine = %s", b)
	}
}
