package claudecode

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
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
