package codemap

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// A code map made by an older build is upgraded in place when opened.
func TestOpenUpgradesOlderSchema(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	old, err := sql.Open("sqlite", filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(migrations[0] + "; PRAGMA user_version = 1"); err != nil {
		t.Fatal(err)
	}
	old.Exec(`INSERT INTO projects (key, root) VALUES ('/p', '/p')`)
	old.Close()

	d, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if m, err := d.goModule(ctx, "/p"); err != nil || m != "" {
		t.Fatalf("after the upgrade: %q %v", m, err)
	}
	id, _ := d.Project(ctx, "/p", "/p")
	if err := d.Finish(ctx, id, "", "example.com/m", time.Now()); err != nil {
		t.Fatal(err)
	}
	if m, _ := d.goModule(ctx, "/p"); m != "example.com/m" {
		t.Fatalf("module: %q", m)
	}
}
