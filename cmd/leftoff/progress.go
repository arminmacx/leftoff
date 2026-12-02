package main

import (
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"
)

// How the download bar looks and how often it's redrawn.
const (
	progressCells  = 24
	progressRedraw = 100 * time.Millisecond
)

// progressBar draws a download on one terminal line:
//
//	Downloading leftoff 0.28.1  [████████████░░░░░░░░░░░░]  52%  13.6 of 26.0 MB
type progressBar struct {
	out         io.Writer
	label       string
	done, total int64
	shown       time.Time
	width       int // longest line drawn, so a shorter one still covers it
	cols        int // the terminal's width; 0 when unknown
}

// start shows the label before the first bytes arrive.
func (p *progressBar) start() { p.draw(p.label + "…") }

// update takes the download's progress (total -1 when unknown).
func (p *progressBar) update(done, total int64) {
	p.done, p.total = done, total
	if done != total && time.Since(p.shown) < progressRedraw {
		return
	}
	p.shown = time.Now()
	p.draw(p.line())
}

// finish draws the last state and ends the line.
func (p *progressBar) finish() {
	if p.done > 0 {
		p.draw(p.line())
	}
	fmt.Fprintln(p.out)
}

// line drops the bar when it wouldn't fit: a line wider than the terminal
// wraps, and each redraw would then add a row.
func (p *progressBar) line() string {
	line := p.label + "  " + progressText(p.done, p.total, true)
	if p.cols > 0 && utf8.RuneCountInString(line) >= p.cols {
		line = p.label + "  " + progressText(p.done, p.total, false)
	}
	return line
}

func (p *progressBar) draw(line string) {
	n := utf8.RuneCountInString(line)
	pad := max(p.width-n, 0)
	p.width = max(p.width, n)
	fmt.Fprint(p.out, "\r"+line+strings.Repeat(" ", pad))
}

func progressText(done, total int64, bar bool) string {
	mb := func(n int64) string { return fmt.Sprintf("%.1f", float64(n)/(1<<20)) }
	if total <= 0 {
		return mb(done) + " MB"
	}
	done = min(done, total)
	text := fmt.Sprintf("%3d%%  %s of %s MB", done*100/total, mb(done), mb(total))
	if !bar {
		return text
	}
	filled := int(done * progressCells / total)
	return "[" + strings.Repeat("█", filled) + strings.Repeat("░", progressCells-filled) + "] " + text
}
