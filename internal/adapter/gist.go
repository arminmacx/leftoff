package adapter

import "strings"

// Labels of the resume card's lines (internal/store/resume.go).
const (
	cardHead    = "leftoff memory · "
	cardLast    = "last session"
	cardStopped = "Stopped at: "
	cardAsked   = "Asked: "
	cardOpen    = "Open tasks: "
	cardUpdate  = "Update: " // added by the hook (internal/update)
)

// GistWidth is the longest line, in characters, of what a tool shows the
// user at session start; longer lines end in "…".
const GistWidth = 72

// Gist is what the user sees of a resume card at session start: the
// project and when its last session was, where it stopped (or, without
// that, what was asked), and the open tasks. Lines that the card lacks
// are empty.
type Gist struct{ Head, Stopped, Open, Update string }

// CardGist picks the gist out of a card. ok is false when the card has no
// earlier session to report, so a project's first session shows nothing.
func CardGist(card string) (g Gist, ok bool) {
	lines := strings.Split(card, "\n")
	// The project's key files may come before the head line.
	head := -1
	for i, l := range lines {
		if strings.HasPrefix(l, cardHead) {
			head = i
			break
		}
	}
	if head < 0 || !strings.Contains(lines[head], cardLast) {
		return Gist{}, false
	}
	g.Head = clip(strings.TrimPrefix(lines[head], cardHead))
	asked := ""
	for _, l := range lines[head+1:] {
		switch {
		case strings.HasPrefix(l, cardStopped) && g.Stopped == "":
			g.Stopped = clip(l)
		case strings.HasPrefix(l, cardAsked) && asked == "":
			asked = clip(l)
		case strings.HasPrefix(l, cardOpen) && g.Open == "":
			g.Open = clip(l)
		case strings.HasPrefix(l, cardUpdate) && g.Update == "":
			g.Update = strings.TrimSpace(strings.TrimPrefix(l, cardUpdate)) // whole: it holds the command
		}
	}
	if g.Stopped == "" {
		g.Stopped = asked
	}
	return g, true
}

func clip(s string) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= GistWidth {
		return string(r)
	}
	return strings.TrimSpace(string(r[:GistWidth-1])) + "…"
}
