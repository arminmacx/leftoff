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

// CardStatus starts a line saying what stands in the way of the memory, or
// that there is none yet: the hook and the paired computer's helper add it.
// It is shown whole at session start, and the AI reads it too.
const CardStatus = "Status: "

// NoEarlierSession is the status of a folder's first session.
const NoEarlierSession = "no earlier session with this AI tool here yet"

// WithStatus adds a status line to card, starting the card with project's
// head line when it has none.
func WithStatus(card, project, status string) string {
	if !strings.Contains(card, cardHead) {
		card = strings.TrimSpace(cardHead + project + "\n" + card)
	}
	return strings.TrimRight(card, "\n") + "\n" + CardStatus + status
}

// GistWidth is the longest line, in characters, of what a tool shows the
// user at session start; longer lines end in "…".
const GistWidth = 72

// Gist is what the user sees of a resume card at session start: the
// project and when its last session was, where it stopped (or, without
// that, what was asked), and the open tasks. Lines that the card lacks
// are empty.
type Gist struct{ Head, Stopped, Open, Update, Status string }

// CardGist picks the gist out of a card. ok is false when the card has
// neither an earlier session to report nor a status line.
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
	if head < 0 {
		return Gist{}, false
	}
	// leftoff writes the status first (a card saved for outages) or last,
	// before an update notice (the hook); a project's own text elsewhere
	// may start the same way.
	last := len(lines) - 1
	for last > 0 && (strings.TrimSpace(lines[last]) == "" || strings.HasPrefix(lines[last], cardUpdate)) {
		last--
	}
	for _, l := range []string{lines[0], lines[last]} {
		if strings.HasPrefix(l, CardStatus) {
			g.Status = strings.TrimSpace(strings.TrimPrefix(l, CardStatus)) // whole: it says what to do
			break
		}
	}
	if !strings.Contains(lines[head], cardLast) && g.Status == "" {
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
