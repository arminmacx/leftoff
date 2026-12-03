package settings

import (
	"testing"
	"time"
)

func TestRoundTripAndIgnore(t *testing.T) {
	d := t.TempDir()
	s, err := Load(d)
	if err != nil || s.HideSavedLine || len(s.Ignored) != 0 {
		t.Fatalf("defaults: %+v %v", s, err)
	}
	if err := Save(d, Settings{HideSavedLine: true, Ignored: []string{"/home/u/secret/", " /home/u/secret", "/work/client-x"}}); err != nil {
		t.Fatal(err)
	}
	s, _ = Load(d)
	if !s.HideSavedLine || len(s.Ignored) != 2 {
		t.Fatalf("loaded %+v", s)
	}
	for p, want := range map[string]bool{"/home/u/secret": true, "/home/u/secret/api": true, "/home/u/secretive": false, "/work/client-x/a": true, "/home/u/app": false} {
		if got := s.IsIgnored(p); got != want {
			t.Errorf("IsIgnored(%q) = %v", p, got)
		}
	}
	if err := Save(d, Settings{Ignored: []string{"relative/path"}}); err == nil {
		t.Error("relative path accepted")
	}
	if err := Save(d, Settings{Ignored: []string{"/"}}); err == nil {
		t.Error("root accepted")
	}
	// Different spellings of the same folder match.
	Save(d, Settings{Ignored: []string{"/home/u//secret/."}})
	s, _ = Load(d)
	if !s.IsIgnored("/home/u/secret/api") || !s.IsIgnored("/home/u/./secret") || s.IsIgnored("/home/u/secretive") {
		t.Errorf("normalization: %+v", s.Ignored)
	}
}

func TestHelperIdle(t *testing.T) {
	for minutes, want := range map[int]time.Duration{0: 0, 5: 5 * time.Minute, -1: 0} {
		if got := (Settings{HelperIdleMinutes: minutes}).HelperIdle(); got != want {
			t.Errorf("%d minutes: %v, want %v", minutes, got, want)
		}
	}
}

// A paired server's private folders count where the helper can't be asked.
func TestLoadWithServer(t *testing.T) {
	dir := t.TempDir()
	if err := Save(dir, Settings{Ignored: []string{"/mine"}}); err != nil {
		t.Fatal(err)
	}
	if s, err := LoadWithServer(dir); err != nil || !s.IsIgnored("/mine/x") || s.IsIgnored("/theirs") {
		t.Fatalf("without the server's list: %+v %v", s, err)
	}
	if err := SaveServerIgnored(dir, []string{"/theirs"}); err != nil {
		t.Fatal(err)
	}
	s, err := LoadWithServer(dir)
	if err != nil || !s.IsIgnored("/mine") || !s.IsIgnored("/theirs/y") {
		t.Fatalf("with it: %+v %v", s, err)
	}
	if l, _ := Load(dir); l.IsIgnored("/theirs") {
		t.Fatal("Load mixed in the server's list")
	}
}
