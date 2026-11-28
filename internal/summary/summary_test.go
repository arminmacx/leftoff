package summary

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTitle(t *testing.T) {
	cases := map[string]string{
		"I fixed the login redirect loop. The token check now runs first.":           "I fixed the login redirect loop.",
		"## Summary\n\n**Moved** the cache to `internal/cache.go` and updated tests": "Moved the cache to `internal/cache.go` and updated tests",
		"```go\ncode\n```\nUpdated v1.2 config in main.go! Done":                     "Updated v1.2 config in main.go!",
		"- Added retries to the uploader":                                            "Added retries to the uploader",
		"   \n\n":                                                                    "",
	}
	for in, want := range cases {
		if got := Title(in); got != want {
			t.Errorf("Title(%q) = %q, want %q", in, got, want)
		}
	}
	long := strings.Repeat("word ", 40)
	got := Title(long)
	if utf8.RuneCountInString(got) > MaxTitleRunes || !strings.HasSuffix(got, "…") || strings.Contains(got, "wor…") {
		t.Errorf("long title %q", got)
	}
}

func TestWorthyAndEditedTitle(t *testing.T) {
	if Worthy("Done.", 0) || !Worthy("Done.", 1) || !Worthy("Refactored the parser into two files", 0) {
		t.Error("Worthy thresholds wrong")
	}
	if got := EditedTitle([]string{"/a/b/x.go", "y.go", "z.go", "w.go"}); got != "Edited x.go, y.go, z.go and more" {
		t.Errorf("EditedTitle = %q", got)
	}
}

func TestSmallTalkReply(t *testing.T) {
	if !SmallTalkReply("Hello! The repo is still empty, with no commits yet. What would you like to build or work on?") ||
		SmallTalkReply(strings.Repeat("a", SmallTalkReplyRunes)) {
		t.Fatal("reply length rule")
	}
}

func TestSmallTalkPrompt(t *testing.T) {
	for p, want := range map[string]bool{
		"hello": true, " hi ": true, "thanks!": true, "": false, "   ": false,
		"Explain in two plain sentences what a README file is for.": false,
		strings.Repeat("a", SmallTalkPromptRunes-1):                 true,
		strings.Repeat("a", SmallTalkPromptRunes):                   false,
	} {
		if got := SmallTalkPrompt(p); got != want {
			t.Errorf("SmallTalkPrompt(%q) = %v, want %v", p, got, want)
		}
	}
}
