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
	if err := d.Finish(ctx, id, "", "example.com/m", nil, []string{"go"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if m, _ := d.goModule(ctx, "/p"); m != "example.com/m" {
		t.Fatalf("module: %q", m)
	}
}

// Upgrading to the build that reads JavaScript and TypeScript: a project's
// files new in them are no change; Go and Python ones still are.
func TestUpgradeRecordsOnlyLanguagesRead(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	old, err := sql.Open("sqlite", filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	for v := 0; v < 3; v++ {
		if _, err := old.Exec(migrations[v]); err != nil {
			t.Fatal(err)
		}
	}
	old.Exec(`PRAGMA user_version = 3`)
	old.Exec(`INSERT INTO projects (key, root, indexed_at) VALUES ('/p', '/p', 1)`)
	old.Close()

	d, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	id, _ := d.Project(ctx, "/p", "/p")
	record, err := d.Recorded(ctx, id)
	if err != nil || len(record) != 2 || !record["go"] || !record["python"] {
		t.Fatalf("after the upgrade: %v %v", record, err)
	}
	sym := []Symbol{{Kind: "function", Name: "f", Qname: "f", Parent: -1, StartLine: 1, EndLine: 1, Hash: "h"}}
	err = d.Apply(ctx, id, []FileUpdate{{Path: "a.go", Lang: "go", Symbols: sym}, {Path: "b.js", Lang: "javascript", Symbols: sym}}, nil, record, Attribution{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	rows, _ := d.db.Query(`SELECT path FROM changes`)
	for rows.Next() {
		var p string
		rows.Scan(&p)
		paths = append(paths, p)
	}
	rows.Close()
	if len(paths) != 1 || paths[0] != "a.go" {
		t.Fatalf("changes recorded: %v", paths)
	}
	// deleted before its language was read in full: no change either
	if err := d.Apply(ctx, id, nil, []string{"b.js"}, record, Attribution{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	var n int
	d.db.QueryRow(`SELECT count(*) FROM changes`).Scan(&n)
	if n != 1 {
		t.Fatalf("%d changes after deleting b.js", n)
	}
	if err := d.Finish(ctx, id, "", "", nil, []string{"go", "python", "javascript"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if record, _ := d.Recorded(ctx, id); !record["javascript"] {
		t.Fatalf("after a full read: %v", record)
	}
}

// A code map from the build with four schema steps gets the packages
// column added when opened.
func TestUpgradeAddsPackages(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	old, err := sql.Open("sqlite", filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	for v := 0; v < 4; v++ {
		if _, err := old.Exec(migrations[v]); err != nil {
			t.Fatal(err)
		}
	}
	old.Exec(`PRAGMA user_version = 4`)
	old.Close()
	d, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	id, _ := d.Project(ctx, "/p", "/p")
	if err := d.Finish(ctx, id, "", "", []JSPackage{{Name: "lib", Dir: "."}}, []string{"javascript"}, time.Now()); err != nil {
		t.Fatal(err)
	}
}
