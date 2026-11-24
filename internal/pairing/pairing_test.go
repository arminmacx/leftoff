package pairing

import (
	"strings"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	c := Code{URL: "https://192.168.0.111:47474", Fingerprint: strings.Repeat("ab", 32), Token: "tok"}
	s := c.Encode()
	// Pasted with a line break in the middle and spaces around.
	got, err := Decode("  " + s[:20] + "\n" + s[20:] + " ")
	if err != nil || got != c {
		t.Fatalf("decode: %+v %v", got, err)
	}
	for _, bad := range []string{"", "hello", Prefix + "!!!", Prefix + "e30", (Code{URL: "http://x", Fingerprint: c.Fingerprint, Token: "t"}).Encode()} {
		if _, err := Decode(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
