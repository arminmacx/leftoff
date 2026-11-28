// Package event defines the common format every tool adapter produces
// (SPEC.md §5.2).
package event

import "time"

// Version is the spool line format version.
const Version = 1

// Kinds of events.
const (
	SessionStart     = "session_start"
	SessionEnd       = "session_end"
	UserPrompt       = "user_prompt"
	AssistantMessage = "assistant_message"
	ToolCall         = "tool_call"
	FileRead         = "file_read"
	FileEdit         = "file_edit"
	TaskUpdate       = "task_update"
	UserAnswer       = "user_answer" // the user's answer to a question the agent asked
	TurnStart        = "turn_start"  // a turn the tool started itself (no prompt to remember)
)

// Event is one thing that happened in an AI tool session.
type Event struct {
	V       int       `json:"v"`
	Tool    string    `json:"tool"`    // adapter ID, e.g. "claude-code"
	Session string    `json:"session"` // the tool's own session ID
	Project string    `json:"project"` // project folder
	Kind    string    `json:"kind"`
	At      time.Time `json:"at"`
	Turn    string    `json:"turn,omitempty"` // the tool's ID for the current user turn, if it has one

	Text        string `json:"text,omitempty"`    // prompt, agent message or error text
	Path        string `json:"path,omitempty"`    // file for file_read / file_edit
	Command     string `json:"command,omitempty"` // shell command for tool_call
	ToolName    string `json:"tool_name,omitempty"`
	OK          *bool  `json:"ok,omitempty"` // tool_call outcome
	TaskID      string `json:"task_id,omitempty"`
	TaskSubject string `json:"task_subject,omitempty"`
	TaskStatus  string `json:"task_status,omitempty"`
	Reason      string `json:"reason,omitempty"` // why a session started or ended

	// Question and Header, on a user_answer, are the question asked and its
	// short label; Text is the answer. AnswerKey tells answers apart.
	Question  string `json:"question,omitempty"`
	Header    string `json:"header,omitempty"`
	AnswerKey string `json:"answer_key,omitempty"`

	// Changed lists uncommitted files and their modification times, taken
	// when the agent finished a turn. It catches edits made through shell
	// commands, which file_edit events don't see.
	Changed []ChangedFile `json:"changed,omitempty"`

	// Transcript is the tool's session log, set on an assistant_message
	// whose hook carried no reply text. The helper reads the reply from it
	// when ingesting, because the tool may not have written the reply yet
	// when the hook runs. TranscriptSize is the log's size at that moment.
	Transcript     string `json:"transcript,omitempty"`
	TranscriptSize int64  `json:"transcript_size,omitempty"`
	// TranscriptRef, on a tool_call whose hook didn't say whether the
	// command succeeded, names the entry in Transcript that holds its
	// outcome (tool-specific: a step index, a call ID).
	TranscriptRef string `json:"transcript_ref,omitempty"`

	// Deps lists dependencies added to package manifests that are
	// uncommitted at the end of a turn.
	Deps []Dependency `json:"deps,omitempty"`

	// Commits are recent commits of the project's repository, read by the
	// helper at the end of a turn or session (SPEC.md §5.3h).
	Commits []Commit `json:"commits,omitempty"`
}

// Commit is one commit read from git log.
type Commit struct {
	Hash    string    `json:"hash"`
	At      time.Time `json:"at"` // committer time
	Message string    `json:"message"`
	Files   []string  `json:"files,omitempty"` // absolute
}

// Dependency is one package added to a manifest.
type Dependency struct {
	Manifest string `json:"manifest"` // absolute path
	Name     string `json:"name"`
}

// ChangedFile is one uncommitted file seen at the end of a turn.
type ChangedFile struct {
	Path    string    `json:"path"` // absolute
	ModTime time.Time `json:"mod_time"`
}

// Task statuses we record.
const (
	TaskPending   = "pending"
	TaskCompleted = "completed"
)
