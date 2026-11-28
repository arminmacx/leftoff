// Package summary turns text an AI tool already wrote into short note
// titles. No model is involved (SPEC.md §6).
package summary

import (
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxTitleRunes matches the note title limit.
const MaxTitleRunes = 80

// MinTurnSummaryRunes: shorter agent messages ("Done.", "OK") are not worth
// a note unless files were edited in that turn.
const MinTurnSummaryRunes = 20

// A turn is small talk, not worth a note, when it used no tools, edited no
// files, the prompt is shorter than SmallTalkPromptRunes ("hi", "thanks")
// and the reply shorter than SmallTalkReplyRunes (greetings back measured
// 96–118; a real answer to a short question is longer).
const (
	SmallTalkPromptRunes = 32
	SmallTalkReplyRunes  = 200
)

// SmallTalkPrompt reports whether a prompt is that short. An empty prompt
// (unknown, or all of it private) isn't.
func SmallTalkPrompt(prompt string) bool {
	n := utf8.RuneCountInString(strings.TrimSpace(prompt))
	return n > 0 && n < SmallTalkPromptRunes
}

// SmallTalkReply reports whether a reply is short enough for small talk.
func SmallTalkReply(reply string) bool {
	return utf8.RuneCountInString(strings.TrimSpace(reply)) < SmallTalkReplyRunes
}

// Title returns the first sentence of text as a title of at most
// MaxTitleRunes characters, cut at a word boundary.
func Title(text string) string {
	line := firstContentLine(text)
	if line == "" {
		return ""
	}
	sentence := firstSentence(line)
	return Shorten(sentence, MaxTitleRunes)
}

// Shorten cuts s to at most n characters at a word boundary, adding "…".
func Shorten(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)[:n-1]
	cut := string(r)
	if i := strings.LastIndexFunc(cut, unicode.IsSpace); i > n/2 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,;:-") + "…"
}

// Worthy reports whether a turn deserves a note.
func Worthy(text string, editedFiles int) bool {
	return editedFiles > 0 || utf8.RuneCountInString(strings.TrimSpace(text)) >= MinTurnSummaryRunes
}

// editedNames is how many file names EditedTitle lists.
const editedNames = 3

// EditedTitle names a turn that edited files but said nothing useful.
func EditedTitle(files []string) string {
	names := make([]string, 0, editedNames)
	for i, f := range files {
		if i == editedNames {
			break
		}
		names = append(names, filepath.Base(f))
	}
	t := "Edited " + strings.Join(names, ", ")
	if len(files) > editedNames {
		t += " and more"
	}
	return Shorten(t, MaxTitleRunes)
}

// firstContentLine skips blank lines, headings, list bullets,
// quotes and code fences.
func firstContentLine(text string) string {
	inFence := false
	for _, line := range strings.Split(text, "\n") {
		l := strings.TrimSpace(line)
		if strings.HasPrefix(l, "```") {
			inFence = !inFence
			continue
		}
		if inFence || l == "" || strings.HasPrefix(l, "#") { // headings are labels, not content
			continue
		}
		l = strings.TrimLeft(l, ">*-+ \t")
		l = strings.TrimSpace(strings.ReplaceAll(l, "**", ""))
		if l != "" {
			return l
		}
	}
	return ""
}

// firstSentence ends at the first ". ", "! " or "? " (not inside a file
// name or version such as "main.go" or "v1.2").
func firstSentence(line string) string {
	for i := 0; i < len(line)-1; i++ {
		switch line[i] {
		case '.', '!', '?':
			if line[i+1] == ' ' {
				return line[:i+1]
			}
		}
	}
	return line
}
