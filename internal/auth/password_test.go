package auth

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestHashAndVerify(t *testing.T) {
	h, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$m=65536,t=3,p=2$") {
		t.Fatalf("unexpected format: %s", h)
	}
	ok, err := VerifyPassword("correct horse battery", h)
	if err != nil || !ok {
		t.Fatalf("verify correct: ok=%v err=%v", ok, err)
	}
	ok, err = VerifyPassword("wrong password!", h)
	if err != nil || ok {
		t.Fatalf("verify wrong: ok=%v err=%v", ok, err)
	}
}

func TestHashesAreSalted(t *testing.T) {
	a, _ := HashPassword("same-password-1")
	b, _ := HashPassword("same-password-1")
	if a == b {
		t.Fatal("hashes must differ by salt")
	}
}

func TestVerifyMalformed(t *testing.T) {
	for _, bad := range []string{"", "plain", "$argon2id$v=19$m=1,t=1,p=1$!!$!!", "$bcrypt$x$y$z$w"} {
		if _, err := VerifyPassword("x", bad); err == nil {
			t.Errorf("expected error for %q", bad)
		}
	}
}

func TestVerifyRejectsUnsafeParams(t *testing.T) {
	salt := base64.RawStdEncoding.EncodeToString(make([]byte, 16))
	key := base64.RawStdEncoding.EncodeToString(make([]byte, 32))
	mk := func(params, salt, key string) string {
		return "$argon2id$v=19$" + params + "$" + salt + "$" + key
	}
	cases := map[string]string{
		"t=0":           mk("m=65536,t=0,p=2", salt, key),
		"p=0":           mk("m=65536,t=3,p=0", salt, key),
		"m below 8*p":   mk("m=8,t=3,p=2", salt, key),
		"huge m":        mk("m=4294967295,t=3,p=2", salt, key),
		"huge t":        mk("m=65536,t=4294967295,p=2", salt, key),
		"p too large":   mk("m=65536,t=3,p=17", salt, key),
		"empty salt":    mk("m=65536,t=3,p=2", "", key),
		"short salt":    mk("m=65536,t=3,p=2", base64.RawStdEncoding.EncodeToString(make([]byte, 7)), key),
		"empty key":     mk("m=65536,t=3,p=2", salt, ""),
		"oversize key":  mk("m=65536,t=3,p=2", salt, base64.RawStdEncoding.EncodeToString(make([]byte, 65))),
		"oversize salt": mk("m=65536,t=3,p=2", base64.RawStdEncoding.EncodeToString(make([]byte, 65)), key),
	}
	for name, bad := range cases {
		ok, err := VerifyPassword("x", bad)
		if err == nil || ok {
			t.Errorf("%s: expected error/false, got ok=%v err=%v", name, ok, err)
		}
	}
}
