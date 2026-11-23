package store

import (
	"context"
	"math"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/arminmacx/leftoff-mem/internal/event"
)

// Project map limits and weights (SPEC.md §9.2). About 4 characters per
// token, so the default budget is roughly 300 tokens.
const (
	MaxMapChars   = 1200
	MaxMapFiles   = 12
	mapCandidates = 40 // most-used files considered before checking they still exist
	mapEditWeight = 3.0
	mapReadWeight = 1.0
	mapHalfLife   = 14 * 24 * time.Hour // a file's activity counts half after this long
)

// mapNoise are files and folders that never belong in the map.
var (
	mapNoiseNames = map[string]bool{
		"go.sum": true, "package-lock.json": true, "yarn.lock": true, "pnpm-lock.yaml": true, "Cargo.lock": true,
		"poetry.lock": true, "uv.lock": true, "composer.lock": true, "Gemfile.lock": true, ".DS_Store": true,
	}
	// Never source code, at any depth.
	mapNoiseAnyDepth = []string{".git/", "node_modules/", "__pycache__/", ".venv/", ".next/"}
	// Build output only at the project root; deeper folders with these
	// names are often real packages (internal/build, cmd/dist).
	mapNoiseRoot = []string{"vendor/", "dist/", "build/", "target/"}
)

type mapFile struct {
	abs, rel     string
	edits, reads int
	score        float64
	desc         string
}

// projectMap lists the files that mattered most in this tool's sessions,
// with one line on what each is. Lines are sorted by path so the block
// stays the same between sessions unless the set of files changes.
func (s *Store) projectMap(ctx context.Context, userID, projectID int64, project, tool string, now time.Time,
	describe func(abs string) (string, bool)) (string, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT e.path,
       sum(CASE WHEN e.kind = ? THEN 1 ELSE 0 END),
       sum(CASE WHEN e.kind = ? THEN 1 ELSE 0 END),
       max(e.at)
FROM events e JOIN sessions s ON s.id = e.session_id
WHERE s.user_id = ? AND s.project_id = ? AND (? = '' OR s.tool = ?) AND e.kind IN (?, ?) AND e.path <> ''
GROUP BY e.path`, event.FileEdit, event.FileRead, userID, projectID, tool, tool, event.FileEdit, event.FileRead)
	if err != nil {
		return "", err
	}
	var files []mapFile
	root := strings.TrimRight(project, "/") + "/"
	for rows.Next() {
		var f mapFile
		var last int64
		if err := rows.Scan(&f.abs, &f.edits, &f.reads, &last); err != nil {
			rows.Close()
			return "", err
		}
		if !strings.HasPrefix(f.abs, root) {
			continue // outside the project
		}
		f.rel = strings.TrimPrefix(f.abs, root)
		if isMapNoise(f.rel) {
			continue
		}
		age := now.Sub(time.UnixMilli(last))
		if age < 0 {
			age = 0
		}
		decay := math.Pow(0.5, float64(age)/float64(mapHalfLife))
		f.score = (float64(f.edits)*mapEditWeight + float64(f.reads)*mapReadWeight) * decay
		files = append(files, f)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", err
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].score != files[j].score {
			return files[i].score > files[j].score
		}
		return files[i].rel < files[j].rel
	})
	if len(files) > mapCandidates {
		files = files[:mapCandidates]
	}

	var picked []mapFile
	for _, f := range files {
		if len(picked) == MaxMapFiles {
			break
		}
		if describe != nil {
			desc, exists := describe(filepath.FromSlash(f.abs))
			if !exists {
				continue // deleted or renamed since
			}
			f.desc = desc
		}
		picked = append(picked, f)
	}
	if len(picked) == 0 {
		return "", nil
	}
	// No counts in the lines: they change every session and would make the
	// block differ each time. Over budget: drop the least used files first.
	line := func(f mapFile) string {
		if f.desc != "" {
			return "- " + f.rel + " — " + f.desc
		}
		return "- " + f.rel
	}
	const header = "Key files in this project:"
	for {
		total := len(header) + 1
		for _, f := range picked {
			total += len(line(f)) + 1
		}
		if total <= MaxMapChars || len(picked) == 1 {
			break
		}
		picked = picked[:len(picked)-1]
	}
	sort.Slice(picked, func(i, j int) bool { return picked[i].rel < picked[j].rel })
	var b strings.Builder
	b.WriteString(header + "\n")
	for _, f := range picked {
		b.WriteString(line(f) + "\n")
	}
	return b.String(), nil
}

func isMapNoise(rel string) bool {
	if mapNoiseNames[path.Base(rel)] {
		return true
	}
	for _, d := range mapNoiseAnyDepth {
		if strings.HasPrefix(rel, d) || strings.Contains(rel, "/"+d) {
			return true
		}
	}
	for _, d := range mapNoiseRoot {
		if strings.HasPrefix(rel, d) {
			return true
		}
	}
	return false
}
