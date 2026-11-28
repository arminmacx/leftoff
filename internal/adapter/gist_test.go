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
