package store

import (
	"context"
	"testing"

	"github.com/arminmacx/leftoff-mem/internal/event"
)

func TestExcerptStripsTitleOnlyAtWordBoundary(t *testing.T) {
	cases := []struct{ body, title, want string }{
		{"Update deps to the latest versions", "Update dep", "Update deps to the latest versions"},
		{"Fixture data added", "Fix", "Fixture data added"},
		{"Fix the login loop. Sessions now refresh.", "Fix the login loop", "Sessions now refresh."},
		{"Moved the cache", "Moved the cache", ""},
		{"Long title cut here and the rest", "Long title cut…", "here and the rest"},
		{"", "Anything", ""},
	}
	for _, c := range cases {
		if got := excerpt(c.body, c.title); got != c.want {
			t.Errorf("excerpt(%q, %q) = %q, want %q", c.body, c.title, got, c.want)
		}
	}
}

func TestStoppedAtSkipsEmptyLastMessage(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	b := newEvb("s1")
	ingest(t, s, "b1",
		b.e(event.UserPrompt, func(e *event.Event) { e.Text = "move the cache" }),
		b.e(event.AssistantMessage, func(e *event.Event) { e.Text = "Moved the cache into its own package." }),
		b.e(event.AssistantMessage, func(e *event.Event) { e.Text = "  " }))
	ps, err := s.ListProjects(context.Background(), LocalUserID)
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 1 || ps[0].StoppedAt != "Moved the cache into its own package." {
		t.Fatalf("stopped_at = %+v", ps)
	}
}
