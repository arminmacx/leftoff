package store

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestClaimOnceAndAdmin(t *testing.T) {
	dir := testDir(t)
	s := openTest(t, dir)
	defer s.Close()
	ctx := context.Background()
	if c, err := s.Claimed(ctx); err != nil || c {
		t.Fatalf("new store claimed=%v %v", c, err)
	}
	d, err := s.Claim(ctx, "$argon2id$first", "rec1", "  work   laptop ", "key1")
	if err != nil || d.Name != "work laptop" || d.ID == 0 {
		t.Fatalf("claim: %+v %v", d, err)
	}
	if _, err := s.Claim(ctx, "$argon2id$second", "rec2", "other", "key2"); !errors.Is(err, ErrClaimed) {
		t.Fatalf("second claim: %v", err)
	}
	if _, err := s.DeviceByKey(ctx, "key2", time.Now()); !errors.Is(err, ErrNotFound) {
		t.Fatal("refused claim still paired a device")
	}
	if pw, rec, _ := s.AdminHashes(ctx); pw != "$argon2id$first" || rec != "rec1" {
		t.Fatalf("hashes %q %q", pw, rec)
	}

	now := time.Now()
	s.CreateSession(ctx, "sessA", now)
	s.CreateSession(ctx, "sessB", now)
	if ok, _ := s.SessionValid(ctx, "sessA", now.Add(SessionLifetime-time.Minute)); !ok {
		t.Fatal("session not valid before expiry")
	}
	if ok, _ := s.SessionValid(ctx, "sessA", now.Add(SessionLifetime+time.Minute)); ok {
		t.Fatal("session valid after expiry")
	}
	// Changing the password keeps only the current session.
	if err := s.SetAdminPassword(ctx, "$argon2id$new", "", "sessA"); err != nil {
		t.Fatal(err)
	}
	if a, _ := s.SessionValid(ctx, "sessA", now); !a {
		t.Fatal("current session ended")
	}
	if b, _ := s.SessionValid(ctx, "sessB", now); b {
		t.Fatal("other session survived a password change")
	}
	if _, rec, _ := s.AdminHashes(ctx); rec != "rec1" {
		t.Fatal("recovery code changed without being asked")
	}
	s.DeleteSession(ctx, "sessA")
	if a, _ := s.SessionValid(ctx, "sessA", now); a {
		t.Fatal("deleted session still valid")
	}
	s.Close()

	// The terminal reset works on the folder directly and ends all sessions.
	s = openTest(t, dir)
	s.CreateSession(ctx, "sessC", now)
	if err := ResetAdmin(ctx, dir, "$argon2id$reset", "rec3"); err != nil {
		t.Fatal(err)
	}
	if pw, rec, _ := s.AdminHashes(ctx); pw != "$argon2id$reset" || rec != "rec3" {
		t.Fatalf("after reset %q %q", pw, rec)
	}
	if c, _ := s.SessionValid(ctx, "sessC", now); c {
		t.Fatal("session survived reset")
	}
	s.Close()
}

func TestDevices(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	ctx := context.Background()
	a, _ := s.AddDevice(ctx, "desk", "ka")
	b, _ := s.AddDevice(ctx, "laptop", "kb")
	if _, err := s.AddDevice(ctx, "  ", "kc"); err == nil {
		t.Fatal("empty name accepted")
	}
	if _, err := s.AddDevice(ctx, "dup", "ka"); err == nil {
		t.Fatal("duplicate key accepted")
	}
	now := time.Now()
	d, err := s.DeviceByKey(ctx, "ka", now)
	if err != nil || d.ID != a.ID || d.LastSeenAt == nil {
		t.Fatalf("by key: %+v %v", d, err)
	}
	// Seen again within DeviceSeenEvery: no new write, same time reported.
	if d2, _ := s.DeviceByKey(ctx, "ka", now.Add(time.Second)); !d2.LastSeenAt.Equal(*d.LastSeenAt) {
		t.Fatal("last seen rewritten too often")
	}
	if err := s.RevokeDevice(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeviceByKey(ctx, "kb", now); !errors.Is(err, ErrNotFound) {
		t.Fatal("revoked key still works")
	}
	if err := s.RevokeDevice(ctx, b.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal("double revoke")
	}
	if list, _ := s.ListDevices(ctx); len(list) != 1 || list[0].Name != "desk" {
		t.Fatalf("list %+v", list)
	}
}

func TestResetAdminNeedsADatabase(t *testing.T) {
	dir := t.TempDir()
	if err := ResetAdmin(context.Background(), dir, "h", "r"); err == nil {
		t.Fatal("reset in an empty folder succeeded")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("reset left files behind: %v", entries)
	}
}

func TestImportKeepsRuleKeysAndCounts(t *testing.T) {
	s := openTest(t, testDir(t))
	defer s.Close()
	ctx := context.Background()
	now := time.Now().UTC()
	notes := []ExportNote{
		{Note: Note{ID: 1, Project: "/w/app", Tool: "claude-code", Type: "commit", Title: "Add cache", Source: "rule:commit", Confidence: 1, CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour)}, RuleKey: "commit:abc123"},
		{Note: Note{ID: 2, Project: "/w/app", Tool: "claude-code", Type: "note", Title: strings.Repeat("long ", 30), Source: "explicit", Confidence: 1}},
		{Note: Note{ID: 3, Project: "/w/app", Tool: "claude-code", Type: "nonsense", Title: "x", Source: "explicit", Confidence: 1}},
		{Note: Note{ID: 4, Project: "/w/secret", Tool: "claude-code", Type: "note", Title: "y", Source: "explicit", Confidence: 1}},
	}
	private := func(p string) bool { return p == "/w/secret" }
	res, err := s.ImportNotes(ctx, LocalUserID, "c1", notes, private)
	if err != nil || res != (ImportResult{Imported: 2, Invalid: 1, Private: 1}) {
		t.Fatalf("first import: %+v %v", res, err)
	}
	var key string
	var created int64
	s.db.QueryRow(`SELECT rule_key, created_at FROM notes WHERE title = 'Add cache'`).Scan(&key, &created)
	if key != "commit:abc123" || created != now.Add(-time.Hour).UnixMilli() {
		t.Fatalf("rule key %q, created %d", key, created)
	}
	// Again from the same computer: nothing new.
	if res, _ := s.ImportNotes(ctx, LocalUserID, "c1", notes[:2], private); res.Already != 2 || res.Imported != 0 {
		t.Fatalf("again: %+v", res)
	}
	// The same fact from another computer (same commit) isn't duplicated.
	if res, _ := s.ImportNotes(ctx, LocalUserID, "c2", notes[:1], private); res.Already != 1 {
		t.Fatalf("same fact elsewhere: %+v", res)
	}
}
