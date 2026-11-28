package adapter

import (
	"strings"
	"testing"
)

func TestCardGist(t *testing.T) {
	card := "leftoff memory · billing-api · last session 2 h ago\nAsked: move the cache\nStopped at: Moved the Redis cache.\nOpen tasks: Switch the invoice list\nEdited: a.go\n"
	g, ok := CardGist(card)
	if !ok || g.Head != "billing-api · last session 2 h ago" || g.Stopped != "Stopped at: Moved the Redis cache." || g.Open != "Open tasks: Switch the invoice list" {
		t.Fatalf("%+v %v", g, ok)
	}
	if g, ok := CardGist("leftoff memory · app · last session just now\nAsked: fix the login\n"); !ok || g.Stopped != "Asked: fix the login" || g.Open != "" {
		t.Fatalf("asked instead of stopped: %+v", g)
	}
	if _, ok := CardGist("leftoff memory · app\nDetails: leftoff MCP tools\n"); ok {
		t.Fatal("a card without an earlier session has no gist")
	}
	long := "leftoff memory · app · last session 1 h ago\nStopped at: " + strings.Repeat("x", 200)
	if g, _ := CardGist(long); len([]rune(g.Stopped)) != GistWidth || !strings.HasSuffix(g.Stopped, "…") {
		t.Fatalf("long line not clipped: %d runes", len([]rune(g.Stopped)))
	}
}

// A project's key files come before the head line on a real card.
func TestCardGistAfterKeyFiles(t *testing.T) {
	card := "Key files in this project:\n- cmd/main.go — the command\n\nleftoff memory · app · last session 1 h ago\nStopped at: Fixed the login.\n"
	if g, ok := CardGist(card); !ok || g.Head != "app · last session 1 h ago" || g.Stopped != "Stopped at: Fixed the login." {
		t.Fatalf("%+v %v", g, ok)
	}
}

func TestCardGistUpdate(t *testing.T) {
	card := "leftoff memory · app · last session 1 h ago\nStopped at: Fixed it.\nDetails: leftoff MCP tools\nUpdate: leftoff 0.21.0 is out (you have 0.20.0). Run `leftoff update` in a terminal."
	if g, _ := CardGist(card); g.Update != "leftoff 0.21.0 is out (you have 0.20.0). Run `leftoff update` in a terminal." {
		t.Fatalf("%+v", g)
	}
}

func TestCardGistStatus(t *testing.T) {
	// A folder's first session, and a card that couldn't be read.
	g, ok := CardGist(WithStatus("", "app", NoEarlierSession))
	if !ok || g.Head != "app" || g.Status != NoEarlierSession {
		t.Fatalf("first session: %+v %v", g, ok)
	}
	// A card saved for outages starts with the status.
	card := CardStatus + "the leftoff server at https://s:1 can't be reached right now; this is the memory saved 5 minutes ago\n" +
		"leftoff memory · app · last session 2 hours ago\nStopped at: Fixed the cache"
	if g, ok := CardGist(card); !ok || !strings.HasPrefix(g.Status, "the leftoff server") || g.Stopped != "Stopped at: Fixed the cache" {
		t.Fatalf("saved card: %+v %v", g, ok)
	}
	if got := WithStatus(card, "app", "x"); strings.Count(got, cardHead) != 1 {
		t.Fatalf("head added twice: %q", got)
	}
	if _, ok := CardGist(cardHead + "app\nAlso here: copilot-cli worked on this 1 hour ago"); ok {
		t.Fatal("no session and no status still gave a gist")
	}
}

// Only the status lines leftoff writes count: first, or last before an
// update notice; a project's own "Status: draft" line elsewhere doesn't.
func TestCardGistStatusPlace(t *testing.T) {
	own := "src/a.go: Status: draft\nStatus: draft\n" + cardHead + "app\nAlso here: copilot-cli worked on this 1 hour ago\nDetails: leftoff MCP tools."
	if _, ok := CardGist(own); ok {
		t.Fatal("a project's own Status line counted")
	}
	hooked := WithStatus(cardHead+"app", "app", "x") + "\n" + cardUpdate + "leftoff 9.9.9 is out"
	if g, ok := CardGist(hooked); !ok || g.Status != "x" || g.Update == "" {
		t.Fatalf("status before an update notice: %+v %v", g, ok)
	}
}
