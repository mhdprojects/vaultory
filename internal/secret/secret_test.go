package secret

import (
	"bytes"
	"encoding/base64"
	"path/filepath"
	"strings"
	"testing"
)

func newBox(t *testing.T) *Box {
	t.Helper()
	key := bytes.Repeat([]byte{7}, 32)
	b, err := NewBox(key)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRoundTrip(t *testing.T) {
	b := newBox(t)
	enc, err := b.Encrypt([]byte("s3cr3t-password"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(enc, "v1:") || strings.Contains(enc, "s3cr3t") {
		t.Fatalf("bad ciphertext format: %q", enc)
	}
	got, err := b.Decrypt(enc)
	if err != nil || string(got) != "s3cr3t-password" {
		t.Fatalf("decrypt = %q, %v", got, err)
	}
}

func TestNonceUnique(t *testing.T) {
	b := newBox(t)
	a, _ := b.Encrypt([]byte("same"))
	c, _ := b.Encrypt([]byte("same"))
	if a == c {
		t.Fatal("two encryptions of same plaintext must differ")
	}
}

func TestTamperAndWrongKey(t *testing.T) {
	b := newBox(t)
	enc, _ := b.Encrypt([]byte("data"))
	raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(enc, "v1:"))
	raw[len(raw)-1] ^= 0xFF
	if _, err := b.Decrypt("v1:" + base64.StdEncoding.EncodeToString(raw)); err == nil {
		t.Error("tampered ciphertext must fail")
	}
	other, _ := NewBox(bytes.Repeat([]byte{9}, 32))
	if _, err := other.Decrypt(enc); err == nil {
		t.Error("wrong key must fail")
	}
	if _, err := b.Decrypt("garbage"); err == nil {
		t.Error("bad format must fail")
	}
}

func TestNewBoxRejectsBadKeyLength(t *testing.T) {
	if _, err := NewBox([]byte("short")); err == nil {
		t.Fatal("expected error for short key")
	}
}

func TestResolveKeyGeneratesThenReuses(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "master.key")
	k1, err := ResolveKey("", p)
	if err != nil || len(k1) != 32 {
		t.Fatalf("generate: %v len=%d", err, len(k1))
	}
	k2, err := ResolveKey("", p)
	if err != nil || !bytes.Equal(k1, k2) {
		t.Fatalf("reuse mismatch: %v", err)
	}
}

func TestResolveKeyEnvWins(t *testing.T) {
	want := bytes.Repeat([]byte{3}, 32)
	env := base64.StdEncoding.EncodeToString(want)
	got, err := ResolveKey(env, filepath.Join(t.TempDir(), "unused.key"))
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("env key: %v", err)
	}
	if _, err := ResolveKey(base64.StdEncoding.EncodeToString([]byte("short")), "x"); err == nil {
		t.Fatal("env key with bad length must fail")
	}
}
