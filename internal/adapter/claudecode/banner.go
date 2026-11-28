package claudecode

import (
	"fmt"
	"os"
	"strings"

	"github.com/arminmacx/leftoff/internal/adapter"
)

// EnvEntrypoint is set by Claude Code for its hooks; it is "cli" when
// Claude Code runs in a terminal (verified with 2.1.332). Colours are only
// drawn there: the Desktop app and the IDE extensions may show the escape
// codes as text.
const (
	EnvEntrypoint = "CLAUDE_CODE_ENTRYPOINT"
	entryTerminal = "cli"
)

func inTerminal() bool { return os.Getenv(EnvEntrypoint) == entryTerminal }

// logoPixels is the leftoff mark (the hexagon with the bookmark) as 14×8
// pixels, drawn two by two with quadrant characters: 7 columns, 4 lines.
// v is the hexagon, w the bookmark, . empty.
var logoPixels = [...]string{
	".....vvvv.....",
	"..vvvvvvvvvv..",
	"vvvvvvvvvvvvvv",
	"vvvvvwwwwvvvvv",
	"vvvvvwwwwvvvvv",
	"vvvvvwvvwvvvvv",
	"..vvvvvvvvvv..",
	".....vvvv.....",
}

type rgb struct{ r, g, b int }

// The hexagon fades from logoTop to logoBottom like the dashboard's mark;
// logoText colours the name.
var (
	logoTop    = rgb{0x9d, 0x8f, 0xff}
	logoBottom = rgb{0x4a, 0x3c, 0xd0}
	logoMark   = rgb{0xff, 0xff, 0xff}
	logoText   = rgb{0x9d, 0x8f, 0xff}
)

// quadrants maps the filled quarters (top-left, top-right, bottom-left,
// bottom-right as bits 8, 4, 2, 1) to a character.
var quadrants = [16]string{" ", "▗", "▖", "▄", "▝", "▐", "▞", "▟", "▘", "▚", "▌", "▙", "▀", "▜", "▛", "█"}

func pixel(row, col int) (rgb, bool) {
	switch logoPixels[row][col] {
	case 'w':
		return logoMark, true
	case 'v':
		t := float64(row) / float64(len(logoPixels)-1)
		mix := func(a, b int) int { return a + int(float64(b-a)*t+0.5) }
		return rgb{mix(logoTop.r, logoBottom.r), mix(logoTop.g, logoBottom.g), mix(logoTop.b, logoBottom.b)}, true
	}
	return rgb{}, false
}

func fg(c rgb) string { return fmt.Sprintf("\x1b[38;2;%d;%d;%dm", c.r, c.g, c.b) }
func bg(c rgb) string { return fmt.Sprintf("\x1b[48;2;%d;%d;%dm", c.r, c.g, c.b) }

const (
	ansiBold  = "\x1b[1m"
	ansiDim   = "\x1b[2m"
	logoSpace = "  " // between the mark and the text
)

// logoLines draws the mark: one string per text line.
func logoLines() []string {
	var out []string
	for r := 0; r < len(logoPixels); r += 2 {
		var b strings.Builder
		for c := 0; c < len(logoPixels[r]); c += 2 {
			var px [4]rgb
			var on [4]bool
			px[0], on[0] = pixel(r, c)
			px[1], on[1] = pixel(r, c+1)
			px[2], on[2] = pixel(r+1, c)
			px[3], on[3] = pixel(r+1, c+1)
			// One cell holds two colours at most: the bookmark (or the
			// first filled pixel) in front, the other behind.
			front, back, hasBack := rgb{}, rgb{}, false
			found := false
			for i := range px {
				if on[i] && (px[i] == logoMark || !found) {
					front, found = px[i], true
				}
			}
			if !found {
				b.WriteString(" ")
				continue
			}
			bits := 0
			for i := range px {
				switch {
				case on[i] && px[i] == front:
					bits |= 8 >> i
				case on[i]:
					back, hasBack = px[i], true
				}
			}
			b.WriteString(fg(front))
			if hasBack {
				b.WriteString(bg(back))
			}
			b.WriteString(quadrants[bits] + ansiReset)
		}
		out = append(out, b.String())
	}
	return out
}

// StartBanner is what the user sees when a session starts: the leftoff
// mark beside the card's gist in a terminal, plain lines elsewhere. It is
// empty when the card has neither an earlier session nor a status.
func StartBanner(card string, color bool) string {
	g, ok := adapter.CardGist(card)
	if !ok {
		return ""
	}
	if !color {
		lines := []string{savedMark + savedLabel + " · " + g.Head}
		for _, l := range []string{g.Stopped, g.Open, g.Status, g.Update} {
			if l != "" {
				lines = append(lines, "  "+l)
			}
		}
		return strings.Join(lines, "\n")
	}
	text := []string{"", ansiBold + fg(logoText) + savedLabel + ansiReset + " · " + g.Head}
	for _, l := range []string{g.Stopped, g.Open} {
		if l != "" {
			text = append(text, ansiDim+l+ansiReset)
		}
	}
	for _, l := range wrap(g.Status, adapter.GistWidth) {
		text = append(text, l)
	}
	indent := strings.Repeat(" ", len(logoPixels[0])/2) + logoSpace // lined up with the text
	var b strings.Builder
	b.WriteString("\n") // Claude Code puts its own label first; the mark starts below it
	for i, l := range logoLines() {
		b.WriteString(l)
		if i < len(text) && text[i] != "" {
			b.WriteString(logoSpace + text[i])
		}
		if i < len(logoPixels)/2-1 {
			b.WriteString("\n")
		}
	}
	for i := len(logoPixels) / 2; i < len(text); i++ { // what didn't fit beside the mark
		b.WriteString("\n" + indent + text[i])
	}
	if g.Update != "" { // below the mark
		b.WriteString("\n" + indent + ansiBold + fg(logoText) + g.Update + ansiReset)
	}
	return b.String()
}

// wrap cuts s into lines of at most width characters, at spaces (a longer
// word, such as a long address, is cut too).
func wrap(s string, width int) []string {
	var lines []string
	line := ""
	var words []string
	for _, w := range strings.Fields(s) {
		for r := []rune(w); ; r = r[width:] {
			if len(r) <= width {
				words = append(words, string(r))
				break
			}
			words = append(words, string(r[:width]))
		}
	}
	for _, w := range words {
		if line != "" && len([]rune(line))+1+len([]rune(w)) > width {
			lines = append(lines, line)
			line = ""
		}
		if line != "" {
			line += " "
		}
		line += w
	}
	if line != "" {
		lines = append(lines, line)
	}
	return lines
}
