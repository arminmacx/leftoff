package codemap

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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

// JavaScript files read before modules were marked are read again; others
// aren't.
func TestUpgradeRereadsJS(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	old, err := sql.Open("sqlite", filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	for v := 0; v < 5; v++ {
		if _, err := old.Exec(migrations[v]); err != nil {
			t.Fatal(err)
		}
	}
	old.Exec(`INSERT INTO projects (id, key, root) VALUES (1, '/p', '/p')`)
	old.Exec(`INSERT INTO files (project_id, path, lang, size, mtime_ns, hash, indexed_at) VALUES (1, 'a.js', 'javascript', 1, 5, 'h', 1), (1, 'b.go', 'go', 1, 5, 'h', 1)`)
	old.Exec(`PRAGMA user_version = 5`)
	old.Close()
	if d, err := Open(ctx, dir); err != nil {
		t.Fatal(err)
	} else if files, _ := d.Files(ctx, 1); files["a.js"].Hash != "h" {
		t.Fatal("a reader ran a step")
	} else {
		d.Close()
	}
	d, err := OpenToWrite(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	files, err := d.Files(ctx, 1)
	if err != nil || files["a.js"].Hash != "" || files["b.go"].Hash != "h" {
		t.Fatalf("%+v %v", files, err)
	}
	// Once: a file read again since keeps its state.
	d.db.Exec(`UPDATE files SET hash = 'h2' WHERE path = 'a.js'`)
	d.Close()
	if d, err = OpenToWrite(ctx, dir); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if files, err = d.Files(ctx, 1); err != nil || files["a.js"].Hash != "h2" {
		t.Fatalf("step done twice: %+v %v", files, err)
	}
	var v int
	d.db.QueryRow(`PRAGMA user_version`).Scan(&v)
	if v != len(migrations) {
		t.Fatalf("schema version %d", v)
	}
}

// A code map from a newer leftoff is left as it is when read (an AI
// session started before an update), and started over by the indexer (an
// older leftoff installed again).
func TestOpenNewer(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	newer, err := sql.Open("sqlite", filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	newer.Exec(`CREATE TABLE kept (x)`)
	newer.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, len(migrations)+1))
	newer.Close()
	if _, err := Open(ctx, dir); !errors.Is(err, ErrNewer) {
		t.Fatalf("read: %v", err)
	}
	check, _ := sql.Open("sqlite", filepath.Join(dir, FileName))
	var n int
	err = check.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name = 'kept'`).Scan(&n)
	check.Close()
	if err != nil || n != 1 {
		t.Fatalf("the newer code map was changed: %d %v", n, err)
	}
	d, err := OpenToWrite(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
}

// A folder made private leaves the code map also when a newer leftoff
// wrote it.
func TestForgetInNewer(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	d, err := OpenToWrite(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := d.Project(ctx, "/private", "/private")
	d.db.Exec(`INSERT INTO files (project_id, path, lang, size, mtime_ns, hash, indexed_at) VALUES (?, 'a.go', 'go', 1, 1, 'h', 1)`, id)
	d.Project(ctx, "/other", "/other")
	d.db.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, len(migrations)+1))
	d.Close()
	if err := Forget(ctx, dir, "/private"); err != nil {
		t.Fatal(err)
	}
	db, _ := sql.Open("sqlite", filepath.Join(dir, FileName))
	defer db.Close()
	var projects, files int
	db.QueryRow(`SELECT count(*) FROM projects`).Scan(&projects)
	db.QueryRow(`SELECT count(*) FROM files`).Scan(&files)
	if projects != 1 || files != 0 {
		t.Fatalf("projects %d, files %d", projects, files)
	}
}

// Forget writes only when the project is there: with the indexer writing,
// a hook in a private folder never read doesn't wait.
func TestForgetAbsentDoesNotWait(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	d, err := OpenToWrite(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	conn, err := d.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	defer conn.ExecContext(ctx, `ROLLBACK`)
	start := time.Now()
	if err := Forget(ctx, dir, "/never-read"); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > BusyTimeout/2 {
		t.Fatalf("waited %v", took)
	}
}
