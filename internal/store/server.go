package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

// Server-mode limits (SPEC.md §3a).
const (
	SessionLifetime    = 30 * 24 * time.Hour
	DeviceSeenEvery    = time.Minute // last_seen_at is written at most this often
	MaxDeviceNameRunes = 64
	MaxDevices         = 200
	AdminName          = "admin"
	adminUserID        = LocalUserID
)

// ErrClaimed means the server already has an admin.
var ErrClaimed = errors.New("this server is already set up")

// Device is one paired machine.
type Device struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	CreatedAt  time.Time  `json:"created_at"`
	LastSeenAt *time.Time `json:"last_seen_at"`
	RevokedAt  *time.Time `json:"revoked_at"`
}

// DeviceName cleans a device name, or says why it's refused.
func DeviceName(name string) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" {
		return "", invalid("give the device a name")
	}
	if utf8.RuneCountInString(name) > MaxDeviceNameRunes {
		return "", invalid("the device name is longer than %d characters", MaxDeviceNameRunes)
	}
	return name, nil
}

// Claimed reports whether the server has an admin password yet.
func (s *Store) Claimed(ctx context.Context) (bool, error) {
	var h string
	err := s.db.QueryRowContext(ctx, `SELECT password_hash FROM users WHERE id = ?`, adminUserID).Scan(&h)
	return h != "", err
}

// Claim sets the first admin password and recovery code and pairs the
// claiming device, all at once. It fails with ErrClaimed if an admin exists.
func (s *Store) Claim(ctx context.Context, passwordHash, recoveryDigest, deviceName, keyDigest string) (Device, error) {
	name, err := DeviceName(deviceName)
	if err != nil {
		return Device{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Device{}, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE users SET password_hash = ?, recovery_hash = ? WHERE id = ? AND password_hash = ''`,
		passwordHash, recoveryDigest, adminUserID)
	if err != nil {
		return Device{}, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return Device{}, err
	} else if n == 0 {
		return Device{}, ErrClaimed
	}
	d, err := addDevice(ctx, tx, name, keyDigest)
	if err != nil {
		return Device{}, err
	}
	if err := tx.Commit(); err != nil {
		return Device{}, err
	}
	s.markDirty()
	return d, nil
}

// AdminHashes returns the stored password hash and recovery-code digest.
func (s *Store) AdminHashes(ctx context.Context) (passwordHash, recoveryDigest string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT password_hash, recovery_hash FROM users WHERE id = ?`, adminUserID).Scan(&passwordHash, &recoveryDigest)
	return
}

// SetAdminPassword replaces the admin password and ends every browser
// session except keepSession (a session digest; empty ends them all).
// A non-empty recoveryDigest also replaces the recovery code.
func (s *Store) SetAdminPassword(ctx context.Context, passwordHash, recoveryDigest, keepSession string) error {
	return setAdmin(ctx, s.db, passwordHash, recoveryDigest, keepSession, s.markDirty)
}

// ResetAdmin sets a new admin password and recovery code directly in the
// database file of a data folder, for `leftoff server reset-admin`. It
// works while the server runs: SQLite serializes the two writers.
func ResetAdmin(ctx context.Context, dir, passwordHash, recoveryDigest string) error {
	path := filepath.Join(dir, DBFileName)
	if _, err := os.Stat(path); err != nil {
		// Opening would create an empty database here: say so instead.
		return fmt.Errorf("no leftoff database in %s; run this on the server, with the server's data folder", dir)
	}
	db, err := sql.Open("sqlite", writeDSN(path))
	if err != nil {
		return err
	}
	defer db.Close()
	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	if version < 7 {
		return fmt.Errorf("the database in %s has no server data yet (schema %d); start the server once first", dir, version)
	}
	return setAdmin(ctx, db, passwordHash, recoveryDigest, "", func() {})
}

func setAdmin(ctx context.Context, db *sql.DB, passwordHash, recoveryDigest, keepSession string, dirty func()) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := `UPDATE users SET password_hash = ? WHERE id = ?`
	args := []any{passwordHash, adminUserID}
	if recoveryDigest != "" {
		q = `UPDATE users SET password_hash = ?, recovery_hash = ? WHERE id = ?`
		args = []any{passwordHash, recoveryDigest, adminUserID}
	}
	if _, err := tx.ExecContext(ctx, q, args...); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM web_sessions WHERE user_id = ? AND token_hash <> ?`, adminUserID, keepSession); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	dirty()
	return nil
}

// CreateSession stores a browser session (by its digest) for the admin and
// clears expired ones.
func (s *Store) CreateSession(ctx context.Context, digest string, now time.Time) error {
	ms := now.UTC().UnixMilli()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM web_sessions WHERE expires_at <= ?`, ms); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO web_sessions (token_hash, user_id, created_at, expires_at) VALUES (?, ?, ?, ?)`,
		digest, adminUserID, ms, now.Add(SessionLifetime).UTC().UnixMilli())
	return err
}

// SessionValid reports whether a session digest belongs to a live session.
func (s *Store) SessionValid(ctx context.Context, digest string, now time.Time) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM web_sessions WHERE token_hash = ? AND expires_at > ?`,
		digest, now.UTC().UnixMilli()).Scan(&n)
	return n > 0, err
}

// DeleteSession ends one browser session.
func (s *Store) DeleteSession(ctx context.Context, digest string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM web_sessions WHERE token_hash = ?`, digest)
	return err
}

// AddDevice pairs a new device by its key digest.
func (s *Store) AddDevice(ctx context.Context, name, keyDigest string) (Device, error) {
	name, err := DeviceName(name)
	if err != nil {
		return Device{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Device{}, err
	}
	defer tx.Rollback()
	d, err := addDevice(ctx, tx, name, keyDigest)
	if err != nil {
		return Device{}, err
	}
	if err := tx.Commit(); err != nil {
		return Device{}, err
	}
	s.markDirty()
	return d, nil
}

func addDevice(ctx context.Context, tx *sql.Tx, name, keyDigest string) (Device, error) {
	var live int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM devices WHERE user_id = ? AND revoked_at IS NULL`, adminUserID).Scan(&live); err != nil {
		return Device{}, err
	}
	if live >= MaxDevices {
		return Device{}, invalid("at most %d devices can be paired; remove one first", MaxDevices)
	}
	now := time.Now().UTC()
	res, err := tx.ExecContext(ctx, `INSERT INTO devices (user_id, name, key_hash, created_at) VALUES (?, ?, ?, ?)`,
		adminUserID, name, keyDigest, now.UnixMilli())
	if err != nil {
		return Device{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Device{}, err
	}
	return Device{ID: id, Name: name, CreatedAt: time.UnixMilli(now.UnixMilli()).UTC()}, nil
}

// ListDevices returns paired devices, newest first; removed ones are left out.
func (s *Store) ListDevices(ctx context.Context) ([]Device, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, name, created_at, last_seen_at FROM devices WHERE user_id = ? AND revoked_at IS NULL ORDER BY id DESC`, adminUserID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Device{}
	for rows.Next() {
		var d Device
		var created int64
		var seen sql.NullInt64
		if err := rows.Scan(&d.ID, &d.Name, &created, &seen); err != nil {
			return nil, err
		}
		d.CreatedAt = time.UnixMilli(created).UTC()
		if seen.Valid {
			t := time.UnixMilli(seen.Int64).UTC()
			d.LastSeenAt = &t
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// RevokeDevice removes a device; its key stops working at once.
func (s *Store) RevokeDevice(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE devices SET revoked_at = ? WHERE id = ? AND user_id = ? AND revoked_at IS NULL`,
		time.Now().UTC().UnixMilli(), id, adminUserID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	s.markDirty()
	return nil
}

// DeviceByKey finds the live device a key digest belongs to and records
// that it was seen (at most once per DeviceSeenEvery).
func (s *Store) DeviceByKey(ctx context.Context, keyDigest string, now time.Time) (Device, error) {
	var d Device
	var created int64
	var seen sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT id, name, created_at, last_seen_at FROM devices WHERE key_hash = ? AND revoked_at IS NULL`,
		keyDigest).Scan(&d.ID, &d.Name, &created, &seen)
	if errors.Is(err, sql.ErrNoRows) {
		return Device{}, ErrNotFound
	}
	if err != nil {
		return Device{}, err
	}
	d.CreatedAt = time.UnixMilli(created).UTC()
	ms := now.UTC().UnixMilli()
	if !seen.Valid || ms-seen.Int64 >= DeviceSeenEvery.Milliseconds() {
		// last_seen_at has no change-counter trigger, so this never forces a snapshot.
		if _, err := s.db.ExecContext(ctx, `UPDATE devices SET last_seen_at = ? WHERE id = ?`, ms, d.ID); err != nil {
			return Device{}, err
		}
		seen = sql.NullInt64{Int64: ms, Valid: true}
	}
	t := time.UnixMilli(seen.Int64).UTC()
	d.LastSeenAt = &t
	return d, nil
}
