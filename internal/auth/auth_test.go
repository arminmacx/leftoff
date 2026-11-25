package auth

import (
	"strings"
	"testing"
	"time"
)

func TestHashAndVerify(t *testing.T) {
	h, err := HashPassword("correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Fatalf("hash form: %s", h)
	}
	if err := VerifyPassword(h, "correct horse battery staple"); err != nil {
		t.Fatalf("right password refused: %v", err)
	}
	if err := VerifyPassword(h, "correct horse battery stapl"); err != ErrMismatch {
		t.Fatalf("wrong password: %v", err)
	}
	if h2, _ := HashPassword("correct horse battery staple"); h2 == h {
		t.Fatal("same salt twice")
	}
	if err := VerifyPassword("$bcrypt$x", "a"); err == nil {
		t.Fatal("unknown format accepted")
	}
	start := time.Now()
	VerifyPassword(h, "x")
	t.Logf("one verify: %v", time.Since(start))
}

func TestCheckPassword(t *testing.T) {
	for pw, ok := range map[string]bool{
		"short":                    false,
		"fifteen chars!!":          true,
		"8 chars!":                 true,
		"7 chars":                  false,
		"aaaaaaaaaaaaaaaaaaaa":     false,
		"éééééééééééééééé":         false,
		strings.Repeat("ab", 70):   false,
		"pässwörter mit ümläuten!": true,
	} {
		if err := CheckPassword(pw); (err == nil) != ok {
			t.Errorf("%q: %v", pw, err)
		}
	}
}

func TestSecrets(t *testing.T) {
	p, _ := RandomPassword()
	if len(p) != RandomPasswordLen || CheckPassword(p) != nil {
		t.Fatalf("random password %q", p)
	}
	c, _ := RecoveryCode()
	if len(c) != RecoveryCodeLen+RecoveryCodeLen/4-1 || strings.Count(c, "-") != 5 {
		t.Fatalf("recovery code %q", c)
	}
	if NormalizeRecoveryCode(" "+strings.ToLower(c)+" ") != strings.ReplaceAll(c, "-", "") {
		t.Fatalf("normalize %q", c)
	}
	if NormalizeRecoveryCode("oil-0") != "0110" {
		t.Fatal("Crockford look-alikes")
	}
	k, _ := DeviceKey()
	if !strings.HasPrefix(k, DeviceKeyPrefix) || len(k) != len(DeviceKeyPrefix)+43 {
		t.Fatalf("device key %q", k)
	}
	if Digest("x") == Digest("y") || len(Digest("x")) != 64 {
		t.Fatal("digest")
	}
}
