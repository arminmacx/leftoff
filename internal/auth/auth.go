// Package auth hashes the admin password and makes the server's secrets:
// random passwords, recovery codes, pairing tokens and device keys
// (SPEC.md §3a).
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// Argon2id cost: OWASP's recommended setting (19 MiB, 2 passes, 1 lane).
const (
	ArgonMemoryKiB = 19 * 1024
	ArgonTime      = 2
	ArgonThreads   = 1
	argonKeyLen    = 32
	saltLen        = 16
)

// Password rules. At least 8 characters (owner, 2026-11-25: 15 was too
// many). NIST SP 800-63B-4 §3.1.1.2 asks 15 for a password used alone and
// 8 only with a second factor; here the login throttle (5 free attempts,
// then 1 → 15 min per address) keeps online guessing to about a hundred a
// day. At least 64 must be allowed; no composition rules.
const (
	MinPasswordRunes = 8
	MaxPasswordRunes = 128
)

// Generated secrets.
const (
	RandomPasswordLen = 20 // characters from the 32-letter alphabet: 100 bits
	RecoveryCodeLen   = 24 // shown in groups of four: 120 bits
	DeviceKeyPrefix   = "lo_"
	secretBytes       = 32
)

// alphabet is Crockford's base32: digits and capitals without I, L, O, U.
const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// ErrMismatch means a password didn't match its hash.
var ErrMismatch = errors.New("auth: wrong password")

// CheckPassword returns why a new password is refused, or nil.
func CheckPassword(pw string) error {
	n := utf8.RuneCountInString(pw)
	switch {
	case !utf8.ValidString(pw):
		return errors.New("the password isn't valid text")
	case n < MinPasswordRunes:
		return fmt.Errorf("use at least %d characters (you typed %d); longer is safer, and a few ordinary words in a row work well", MinPasswordRunes, n)
	case n > MaxPasswordRunes:
		return fmt.Errorf("use at most %d characters", MaxPasswordRunes)
	case strings.Count(pw, string([]rune(pw)[0])) == n:
		return errors.New("the password is one character repeated")
	}
	return nil
}

// HashPassword returns an Argon2id hash in PHC string form.
func HashPassword(pw string) (string, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(pw), salt, ArgonTime, ArgonMemoryKiB, ArgonThreads, argonKeyLen)
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, ArgonMemoryKiB, ArgonTime, ArgonThreads, b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

// VerifyPassword checks pw against a hash made by HashPassword, using the
// cost stored in the hash (so older hashes keep working if the cost rises).
func VerifyPassword(hash, pw string) error {
	parts := strings.Split(hash, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return errors.New("auth: unknown password hash format")
	}
	var version int
	var mem, iters uint32
	var threads uint8
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return errors.New("auth: unsupported argon2 version")
	}
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &mem, &iters, &threads); err != nil || iters == 0 || threads == 0 {
		return errors.New("auth: bad argon2 parameters")
	}
	b64 := base64.RawStdEncoding
	salt, err := b64.DecodeString(parts[4])
	if err != nil {
		return errors.New("auth: bad salt")
	}
	want, err := b64.DecodeString(parts[5])
	if err != nil || len(want) == 0 {
		return errors.New("auth: bad hash")
	}
	got := argon2.IDKey([]byte(pw), salt, iters, mem, threads, uint32(len(want)))
	if subtle.ConstantTimeCompare(got, want) != 1 {
		return ErrMismatch
	}
	return nil
}

// RandomPassword returns a password made of RandomPasswordLen characters.
func RandomPassword() (string, error) { return randomText(RandomPasswordLen) }

// RecoveryCode returns a one-time code in groups of four, e.g. ABCD-EFGH-….
func RecoveryCode() (string, error) {
	s, err := randomText(RecoveryCodeLen)
	if err != nil {
		return "", err
	}
	var groups []string
	for i := 0; i < len(s); i += 4 {
		groups = append(groups, s[i:i+4])
	}
	return strings.Join(groups, "-"), nil
}

// NormalizeRecoveryCode makes a typed recovery code comparable: dashes,
// spaces and letter case don't matter, and O, I, L read as 0, 1, 1
// (Crockford's decoding rule).
func NormalizeRecoveryCode(code string) string {
	return strings.NewReplacer("-", "", " ", "", "O", "0", "I", "1", "L", "1").Replace(strings.ToUpper(strings.TrimSpace(code)))
}

// Token returns 32 random bytes in base64url (session cookies, pairing).
func Token() (string, error) {
	b := make([]byte, secretBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// DeviceKey returns a new device key.
func DeviceKey() (string, error) {
	t, err := Token()
	return DeviceKeyPrefix + t, err
}

// Digest is how high-entropy secrets (tokens, keys, recovery codes) are
// stored: their SHA-256 in hex. A slow hash adds nothing for 128+ bits.
func Digest(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func randomText(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	out := make([]byte, n)
	for i, v := range b {
		out[i] = alphabet[v&31] // 256 is a multiple of 32: no bias
	}
	return string(out), nil
}
