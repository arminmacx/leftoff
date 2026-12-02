package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestProgressText(t *testing.T) {
	for _, c := range []struct {
		done, total int64
		want        string
	}{
		{0, 26 << 20, "[░░░░░░░░░░░░░░░░░░░░░░░░]   0%  0.0 of 26.0 MB"},
		{13 << 20, 26 << 20, "[████████████░░░░░░░░░░░░]  50%  13.0 of 26.0 MB"},
		{26 << 20, 26 << 20, "[████████████████████████] 100%  26.0 of 26.0 MB"},
		{5 << 20, -1, "5.0 MB"}, // the server didn't say how much
	} {
		if got := progressText(c.done, c.total, true); got != c.want {
			t.Errorf("progressText(%d, %d) = %q, want %q", c.done, c.total, got, c.want)
		}
	}
}

// Each redraw goes back to the line's start and covers a longer earlier
// line; the end leaves the full bar on its own line.
func TestProgressBarLine(t *testing.T) {
	var out bytes.Buffer
	bar := &progressBar{out: &out, label: "Downloading leftoff 1.2.3"}
	bar.start()
	bar.update(1<<20, 2<<20)
	bar.update(2<<20, 2<<20)
	bar.finish()
	lines := strings.Split(out.String(), "\r")
	last := lines[len(lines)-1]
	if !strings.HasPrefix(last, "Downloading leftoff 1.2.3  [████████████████████████] 100%  2.0 of 2.0 MB") || !strings.HasSuffix(last, "\n") {
		t.Fatalf("last line %q", last)
	}
	if strings.Count(out.String(), "\n") != 1 {
		t.Fatalf("more than one line: %q", out.String())
	}
}

// A terminal too narrow for the bar gets the numbers only.
func TestProgressBarNarrow(t *testing.T) {
	var out bytes.Buffer
	bar := &progressBar{out: &out, label: "Downloading leftoff 1.2.3", cols: 60}
	bar.update(1<<20, 2<<20)
	if got := strings.TrimPrefix(out.String(), "\r"); got != "Downloading leftoff 1.2.3   50%  1.0 of 2.0 MB" {
		t.Fatalf("narrow line %q", got)
	}
}
