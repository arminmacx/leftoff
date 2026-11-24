// Package pairing reads and writes the pairing code a user copies from the
// server into a device's installer (SPEC.md §3a): the server's address,
// its certificate fingerprint and a one-time token, in one string.
package pairing

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
)

// Prefix starts every pairing code; the digit is the format version.
const Prefix = "leftoff1-"

// MaxCodeBytes caps a pasted code.
const MaxCodeBytes = 2048

// Code is what a pairing code carries.
type Code struct {
	URL         string `json:"u"` // https://host:port
	Fingerprint string `json:"f"` // SHA-256 of the server certificate, hex
	Token       string `json:"t"` // one-time pairing token
}

// Encode returns the code as one copyable string.
func (c Code) Encode() string {
	b, _ := json.Marshal(c) // three strings: can't fail
	return Prefix + base64.RawURLEncoding.EncodeToString(b)
}

// Decode reads a pasted code; surrounding spaces and line breaks are ignored.
func Decode(s string) (Code, error) {
	s = strings.Join(strings.Fields(s), "")
	if len(s) > MaxCodeBytes || !strings.HasPrefix(s, Prefix) {
		return Code{}, errors.New("this isn't a leftoff pairing code (it starts with " + Prefix + ")")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(s, Prefix))
	if err != nil {
		return Code{}, errors.New("the pairing code is damaged; copy it again")
	}
	var c Code
	if err := json.Unmarshal(raw, &c); err != nil {
		return Code{}, errors.New("the pairing code is damaged; copy it again")
	}
	u, err := url.Parse(c.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" || len(c.Fingerprint) != 64 || c.Token == "" {
		return Code{}, errors.New("the pairing code is incomplete; copy it again")
	}
	return c, nil
}
