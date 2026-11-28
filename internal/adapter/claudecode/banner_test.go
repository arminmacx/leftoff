package claudecode

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/arminmacx/leftoff/internal/adapter"
)

const testCard = "leftoff memory · billing-api · last session 2 h ago\nAsked: move the cache\nStopped at: Moved the Redis cache into its own package.\nOpen tasks: Switch the invoice list to the new cache\n"

func TestStartOutputShowsBanner(t *testing.T) {
	t.Setenv(EnvEntrypoint, entryTerminal)
	out, err := Adapter{}.StartOutput(testCard, true)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		SystemMessage string `json:"systemMessage"`
		Hook          struct {
			Event   string `json:"hookEventName"`
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if got.Hook.Event != "SessionStart" || got.Hook.Context != testCard {
		t.Fatalf("the card must still reach Claude: %+v", got.Hook)
	}
	m := got.SystemMessage
	if strings.Count(m, "\n") != len(logoPixels)/2 || !strings.Contains(m, "billing-api · last session 2 h ago") ||
		!strings.Contains(m, "Stopped at: Moved the Redis cache") || !strings.Contains(m, "▀") || !strings.Contains(m, "\x1b[38;2;") {
		t.Fatalf("banner: %q", m)
	}
	if path := os.Getenv("LEFTOFF_WRITE_BANNER"); path != "" { // for a look in a real terminal
		os.WriteFile(path, out, 0o600)
	}
}

func TestStartOutputPlainOutsideTerminal(t *testing.T) {
	t.Setenv(EnvEntrypoint, "claude-desktop")
	out, _ := Adapter{}.StartOutput(testCard, true)
	if strings.Contains(string(out), `\u001b`) || !strings.Contains(string(out), "◆ leftoff · billing-api") {
		t.Fatalf("no colour codes outside a terminal: %s", out)
	}
	if line, _ := SavedLine("x"); strings.Contains(string(line), `\u001b`) {
		t.Fatalf("saved line has colour codes outside a terminal: %s", line)
	}
}

func TestStartOutputQuiet(t *testing.T) {
	t.Setenv(EnvEntrypoint, entryTerminal)
	if out, _ := (Adapter{}).StartOutput(testCard, false); string(out) != testCard {
		t.Fatalf("switched off: %s", out)
	}
	first := "leftoff memory · app\nDetails: leftoff MCP tools (search, get, timeline).\n"
	if out, _ := (Adapter{}).StartOutput(first, true); string(out) != first {
		t.Fatalf("first session: %s", out)
	}
}

func TestBannerShowsUpdate(t *testing.T) {
	card := testCard + "\nUpdate: leftoff 0.21.0 is out (you have 0.20.0). Run `leftoff update` in a terminal."
	for _, color := range []bool{true, false} {
		b := StartBanner(card, color)
		if !strings.Contains(b, "Run `leftoff update`") || !strings.HasSuffix(strings.TrimRight(b, "\x1b[0m"), "in a terminal.") {
			t.Fatalf("color %v: %q", color, b)
		}
	}
}

// The mark shows at every start: a first session says so, and a long
// problem continues below the mark, whole, lined up with the text.
func TestBannerShowsStatus(t *testing.T) {
	first := adapter.WithStatus("", "app", adapter.NoEarlierSession)
	for _, color := range []bool{true, false} {
		if b := StartBanner(first, color); !strings.Contains(b, "app") || !strings.Contains(b, adapter.NoEarlierSession) {
			t.Fatalf("first session, color %v: %q", color, b)
		}
	}
	problem := "another program on this computer is opening leftoff's connection to your server, so leftoff refuses it " +
		"(often antivirus HTTPS scanning, such as Avast's Web Shield): add an exception for 192.168.0.111 there. " +
		"If the server was set up again, pair this computer again with `leftoff pair`"
	b := StartBanner(adapter.WithStatus("", "app", problem), true)
	lines := strings.Split(b, "\n")
	if len(lines) <= 1+len(logoPixels)/2 {
		t.Fatalf("long status not continued below the mark: %q", b)
	}
	if !strings.HasPrefix(lines[len(lines)-1], strings.Repeat(" ", len(logoPixels[0])/2)+logoSpace) {
		t.Fatalf("continuation not lined up: %q", lines[len(lines)-1])
	}
	plain := strings.Join(strings.Fields(strings.ReplaceAll(b, "\x1b", " ")), " ")
	for _, w := range []string{"exception", "192.168.0.111", "`leftoff", "pair`"} {
		if !strings.Contains(plain, w) {
			t.Fatalf("lost %q: %q", w, b)
		}
	}
	for _, l := range lines[1:] {
		if n := len([]rune(stripANSI(l))); n > len(logoPixels[0])/2+len(logoSpace)+adapter.GistWidth {
			t.Fatalf("line too long (%d): %q", n, l)
		}
	}
}

func stripANSI(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b {
			for i < len(s) && s[i] != 'm' {
				i++
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func TestWrapCutsLongWords(t *testing.T) {
	long := "https://" + strings.Repeat("a", 100) + ".example:47475"
	for _, l := range wrap("the leftoff server at "+long+" can't be reached right now", 72) {
		if n := len([]rune(l)); n > 72 {
			t.Fatalf("line of %d: %q", n, l)
		}
	}
	if got := strings.Join(wrap("one two", 72), "|"); got != "one two" {
		t.Fatalf("short text: %q", got)
	}
}
