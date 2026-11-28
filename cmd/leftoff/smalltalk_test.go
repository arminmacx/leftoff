package main

import (
	"testing"

	"github.com/arminmacx/leftoff/internal/event"
)

func TestSmallTalkMark(t *testing.T) {
	d := t.TempDir()
	step := func(kind, text string) {
		t.Helper()
		if err := noteTurn(d, "claude-code", "s1", []event.Event{{Kind: kind, Text: text}}); err != nil {
			t.Fatal(err)
		}
	}
	step(event.UserPrompt, "hello")
	step(event.AssistantMessage, "Hi! What would you like to work on?")
	if !isSmallTalk(d, "claude-code", "s1") {
		t.Fatal("greeting turn not marked")
	}
	if isSmallTalk(d, "claude-code", "s2") || isSmallTalk(d, "copilot-cli", "s1") {
		t.Fatal("mark leaked to another session or tool")
	}
	step(event.ToolCall, "")
	if isSmallTalk(d, "claude-code", "s1") {
		t.Fatal("tool use kept the mark")
	}
	step(event.UserPrompt, "thanks")
	step(event.UserPrompt, "Explain in two plain sentences what a README file is for.")
	if isSmallTalk(d, "claude-code", "s1") {
		t.Fatal("long prompt kept the mark")
	}
	step(event.UserPrompt, "hi")
	endSmallTalk(d, "claude-code", "s1")
	if isSmallTalk(d, "claude-code", "s1") {
		t.Fatal("turn end kept the mark")
	}
	step(event.UserPrompt, "hi")
	step(event.SessionEnd, "")
	if isSmallTalk(d, "claude-code", "s1") {
		t.Fatal("session end kept the mark")
	}
}
