package store

import (
	"context"
	"testing"
)

func TestNormalizeWindowsProject(t *testing.T) {
	cases := map[string]string{
		`C:\Users\sam\app`:       "C:/Users/sam/app",
		`c:\Users\sam\app\`:      "c:/Users/sam/app",
		"C:/Users/sam/app":       "C:/Users/sam/app",
		`D:\New folder\x\..\app`: "D:/New folder/app",
		`C:\`:                    "C:",
		"/home/sam/app/":         "/home/sam/app",
		"/home/sam/C:/app":       "/home/sam/C:/app",
	}
	for in, want := range cases {
		if got := NormalizeProject(in); got != want {
			t.Errorf("NormalizeProject(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRelativeWindowsPath(t *testing.T) {
	if got := RelativePath("C:/Users/sam/app", `C:\Users\sam\app\cmd\main.go`); got != "cmd/main.go" {
		t.Fatalf("got %q", got)
	}
}

// A server on Linux kept Windows keys with backslashes (schema 8). The
// upgrade respells them, names them after their folder, and merges two
// spellings of one folder into one project.
func TestUpgradeRespellsWindowsProjects(t *testing.T) {
	dir := testDir(t)
	s := openTest(t, dir)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO projects (id, user_id, key, name, created_at, shared) VALUES
		(10, 1, 'C:\Users\sam\app', 'C:\Users\sam\app', 1, 1),
		(11, 1, 'C:/Users/sam/app', 'app', 2, 0),
		(12, 1, 'd:\work\New folder\', 'd:\work\New folder\', 3, 0),
		(13, 1, '/home/sam/site', 'site', 4, 0)`)
	for i, p := range []int{10, 11, 12, 13} {
		exec(`INSERT INTO notes (user_id, project_id, tool, type, title, source, created_at, updated_at)
			VALUES (1, ?, 't', 'note', ?, 'explicit', 1, 1)`, p, "note "+string(rune('a'+i)))
		exec(`INSERT INTO sessions (user_id, project_id, tool, tool_session, started_at, last_at)
			VALUES (1, ?, 't', ?, 1, 1)`, p, "s"+string(rune('a'+i)))
	}
	exec(`INSERT INTO notes (user_id, project_id, tool, type, title, source, created_at, updated_at, rule_key) VALUES
		(1, 10, 't', 'note', 'Uses react', 'harvest', 1, 1, 'dep:react'),
		(1, 11, 't', 'note', 'Uses react', 'harvest', 2, 2, 'dep:react')`)
	exec(`INSERT INTO events (session_id, kind, at, path) VALUES
		((SELECT id FROM sessions WHERE tool_session = 'sa'), 'file_edit', 1, 'C:\Users\sam\app\main.go')`)
	exec(`INSERT INTO events (session_id, kind, at, text) VALUES
		((SELECT id FROM sessions WHERE tool_session = 'sa'), 'user_prompt', 1, '<task-notification>
<task-id>x</task-id>'),
		((SELECT id FROM sessions WHERE tool_session = 'sa'), 'user_prompt', 2, 'fix the login')`)
	exec("PRAGMA user_version = 8")
	s.Close()

	s = openTest(t, dir)
	defer s.Close()
	type proj struct {
		key, name string
		shared    bool
		notes     int
		sessions  int
	}
	got := map[int64]proj{}
	rows, err := s.db.QueryContext(ctx, `SELECT p.id, p.key, p.name, p.shared,
		(SELECT count(*) FROM notes n WHERE n.project_id = p.id),
		(SELECT count(*) FROM sessions x WHERE x.project_id = p.id) FROM projects p`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		var p proj
		if err := rows.Scan(&id, &p.key, &p.name, &p.shared, &p.notes, &p.sessions); err != nil {
			t.Fatal(err)
		}
		got[id] = p
	}
	rows.Close()
	want := map[int64]proj{
		11: {"C:/Users/sam/app", "app", true, 3, 2},
		12: {"d:/work/New folder", "New folder", false, 1, 1},
		13: {"/home/sam/site", "site", false, 1, 1},
	}
	if len(got) != len(want) {
		t.Fatalf("projects after upgrade: %+v", got)
	}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("project %d = %+v, want %+v", id, got[id], w)
		}
	}
	var prompts []string
	var path string
	s.db.QueryRowContext(ctx, `SELECT path FROM events WHERE kind = 'file_edit'`).Scan(&path)
	if path != "C:/Users/sam/app/main.go" {
		t.Errorf("file path after upgrade: %q", path)
	}
	var marks int
	s.db.QueryRowContext(ctx, `SELECT count(*) FROM events WHERE kind = 'turn_start' AND text = ''`).Scan(&marks)
	if marks != 1 {
		t.Fatalf("the task report should stay as a turn start: %d", marks)
	}
	rows, err = s.db.QueryContext(ctx, `SELECT text FROM events WHERE kind = 'user_prompt'`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var p string
		rows.Scan(&p)
		prompts = append(prompts, p)
	}
	rows.Close()
	if len(prompts) != 1 || prompts[0] != "fix the login" {
		t.Fatalf("prompts after upgrade: %q", prompts)
	}
	var broken int
	s.db.QueryRowContext(ctx, `SELECT count(*) FROM pragma_foreign_key_check`).Scan(&broken)
	if broken != 0 {
		t.Fatalf("%d rows point at a missing project", broken)
	}
}
