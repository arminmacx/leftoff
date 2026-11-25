package remote

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestSavedCardsKeepTheNewest(t *testing.T) {
	dir := t.TempDir()
	start := time.Now().Add(-time.Hour)
	for i := 0; i <= MaxCards; i++ {
		if err := SaveCard(dir, "https://s", fmt.Sprintf("/p/%d", i), "claude-code", "card", start); err != nil {
			t.Fatal(err)
		}
		os.Chtimes(cardPath(dir, "https://s", fmt.Sprintf("/p/%d", i), "claude-code"), start.Add(time.Duration(i)*time.Second), start.Add(time.Duration(i)*time.Second))
	}
	SaveCard(dir, "https://s", "/p/last", "claude-code", "card", start) // triggers pruning
	entries, _ := os.ReadDir(filepath.Join(dir, CardsDir))
	if len(entries) != MaxCards {
		t.Fatalf("%d cards kept, want %d", len(entries), MaxCards)
	}
	if _, _, ok := LoadCard(dir, "https://s", "/p/0", "claude-code"); ok {
		t.Fatal("the oldest card survived")
	}
	if text, _, ok := LoadCard(dir, "https://s", "/p/last", "claude-code"); !ok || text != "card" {
		t.Fatal("the newest card is missing")
	}
	if info, _ := os.Stat(cardPath(dir, "https://s", "/p/last", "claude-code")); runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("card file mode %v", info.Mode())
	}
	if _, _, ok := LoadCard(dir, "https://other", "/p/last", "claude-code"); ok {
		t.Fatal("a card from one server showed up for another")
	}
	DeleteCard(dir, "https://s", "/p/last", "claude-code")
	if _, _, ok := LoadCard(dir, "https://s", "/p/last", "claude-code"); ok {
		t.Fatal("deleted card still there")
	}
	if ClearCards(dir) != nil || func() bool { _, err := os.Stat(filepath.Join(dir, CardsDir)); return err == nil }() {
		t.Fatal("cards not cleared")
	}
}
