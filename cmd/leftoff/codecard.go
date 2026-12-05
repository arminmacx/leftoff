package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/arminmacx/leftoff/internal/codemap"
	"github.com/arminmacx/leftoff/internal/settings"
	"github.com/arminmacx/leftoff/internal/store"
)

// How many definitions the session-start note names in each line.
const codeCardNames = 5

// codeCardPart is the code map's part of the session-start note: what the
// tool's last session in the project changed, where those definitions are
// now, and what changed since outside that session. "" without a code map.
func codeCardPart(ctx context.Context, dir, project, tool, session string) string {
	if _, err := os.Stat(filepath.Join(dir, codemap.FileName)); err != nil {
		return "" // no code map yet: the hook doesn't create one
	}
	prefs, err := settings.LoadWithServer(dir)
	if err != nil {
		return ""
	}
	key := store.NormalizeProject(project)
	if prefs.IsIgnored(project) {
		codemap.Forget(ctx, dir, key) // made private: its code map goes
		return ""
	}
	db, err := codemap.Open(ctx, dir)
	if err != nil {
		return ""
	}
	defer db.Close()
	last, firstAt, mine, err := db.LastSession(ctx, key, tool, session, codeCardNames+1)
	if err != nil || last == "" {
		return ""
	}
	others, err := db.ChangedSince(ctx, key, firstAt, tool, last, codeCardNames+1) // from that session's start on
	if err != nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("Code the last session changed: " + codeNames(ctx, db, key, mine, false))
	if len(others) > 0 {
		b.WriteString("\nChanged since, outside that session: " + codeNames(ctx, db, key, others, true))
	}
	b.WriteString("\n(Ask leftoff's code tool about any of them.)")
	return b.String()
}

// codeNames lists changed definitions with where they start now.
func codeNames(ctx context.Context, db *codemap.DB, key string, cs []codemap.Change, who bool) string {
	var parts []string
	for i, c := range cs {
		if i == codeCardNames {
			parts = append(parts, "and more")
			break
		}
		p := c.Qname
		if line, err := db.Line(ctx, key, c.Path, c.Qname); err == nil && line > 0 {
			p += fmt.Sprintf(" (%s:%d)", c.Path, line)
		} else {
			p += fmt.Sprintf(" (removed from %s)", c.Path)
		}
		if who {
			if c.Tool == "" {
				p += " outside an AI session"
			} else {
				p += " by " + c.Tool
			}
		}
		parts = append(parts, p)
	}
	return strings.Join(parts, ", ")
}
