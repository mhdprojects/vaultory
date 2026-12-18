package objstore

import (
	"testing"

	"vaultory/internal/storage"
)

func keys() storage.Secrets { return storage.Secrets{AccessKey: "AK", SecretKey: "SK"} }

func TestFullKey(t *testing.T) {
	cases := []struct{ prefix, key, want string }{
		{"", "a/b.zip", "a/b.zip"},
		{"backups", "a/b.zip", "backups/a/b.zip"},
		{"/backups/", "a.zip", "backups/a.zip"},
	}
	for _, c := range cases {
		p := &Provider{prefix: storage.JoinKey(c.prefix)}
		if got := p.fullKey(c.key); got != c.want {
			t.Errorf("fullKey(%q,%q) = %q, want %q", c.prefix, c.key, got, c.want)
		}
	}
}

func TestStripPrefix(t *testing.T) {
	p := &Provider{prefix: "backups"}
	if got := p.stripPrefix("backups/a/b.zip"); got != "a/b.zip" {
		t.Errorf("got %q", got)
	}
	p2 := &Provider{}
	if got := p2.stripPrefix("a.zip"); got != "a.zip" {
		t.Errorf("got %q", got)
	}
}

func TestNewS3Validation(t *testing.T) {
	ok := S3Config{Region: "ap-southeast-1", Bucket: "b"}
	if _, err := NewS3(ok, keys()); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	bad := []struct {
		name string
		cfg  S3Config
		sec  storage.Secrets
	}{
		{"no bucket", S3Config{Region: "r"}, keys()},
		{"no region and no endpoint", S3Config{Bucket: "b"}, keys()},
		{"no keys", ok, storage.Secrets{}},
		{"bad endpoint", S3Config{Region: "r", Bucket: "b", Endpoint: "ftp://x"}, keys()},
		{"credentials in endpoint", S3Config{Region: "r", Bucket: "b", Endpoint: "https://u:p@host"}, keys()},
		{"user only in endpoint", S3Config{Region: "r", Bucket: "b", Endpoint: "https://u@host"}, keys()},
		{"control char in endpoint", S3Config{Region: "r", Bucket: "b", Endpoint: "https://host\n.evil"}, keys()},
		{"query in endpoint", S3Config{Region: "r", Bucket: "b", Endpoint: "https://host/?x=1"}, keys()},
		{"fragment in endpoint", S3Config{Region: "r", Bucket: "b", Endpoint: "https://host/#x"}, keys()},
		{"traversal prefix", S3Config{Region: "r", Bucket: "b", Prefix: "../x"}, keys()},
	}
	for _, c := range bad {
		if _, err := NewS3(c.cfg, c.sec); err == nil {
			t.Errorf("%s: expected error", c.name)
		}
	}
	// endpoint kustom (MinIO) tanpa region diperbolehkan
	if _, err := NewS3(S3Config{Bucket: "b", Endpoint: "http://127.0.0.1:9000", PathStyle: true}, keys()); err != nil {
		t.Errorf("custom endpoint without region must be allowed: %v", err)
	}
}

func TestNewR2(t *testing.T) {
	p, err := NewR2(R2Config{AccountID: "abc123", Bucket: "b"}, keys())
	if err != nil {
		t.Fatal(err)
	}
	if p.endpoint != "https://abc123.r2.cloudflarestorage.com" {
		t.Fatalf("endpoint = %s", p.endpoint)
	}
	for _, id := range []string{"", "bad/id", "a b", "a.b"} {
		if _, err := NewR2(R2Config{AccountID: id, Bucket: "b"}, keys()); err == nil {
			t.Errorf("account id %q must be rejected", id)
		}
	}
	if _, err := NewR2(R2Config{AccountID: "abc", Bucket: ""}, keys()); err == nil {
		t.Error("missing bucket must be rejected")
	}
}

func TestInvalidKeysRejectedBeforeNetwork(t *testing.T) {
	p, err := NewS3(S3Config{Region: "r", Bucket: "b", Endpoint: "http://127.0.0.1:1"}, keys())
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if _, err := p.Stat(ctx, "../x"); err == nil {
		t.Error("stat must reject traversal")
	}
	if err := p.Delete(ctx, "/abs"); err == nil {
		t.Error("delete must reject absolute")
	}
	if _, err := p.List(ctx, "../x"); err == nil {
		t.Error("list must reject traversal")
	}
}
