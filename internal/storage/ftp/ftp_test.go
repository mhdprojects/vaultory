package ftp

import (
	"strings"
	"testing"

	"vaultory/internal/storage"
)

func TestConfigValidation(t *testing.T) {
	pw := storage.Secrets{Password: "x"}
	good := Config{Host: "ftp.local", Port: 21, Username: "u", RemoteDir: "/backups", TLSMode: "explicit"}
	if _, err := New(good, pw); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	cases := map[string]func(*Config, *storage.Secrets){
		"no host":          func(c *Config, _ *storage.Secrets) { c.Host = "" },
		"bad port":         func(c *Config, _ *storage.Secrets) { c.Port = 70000 },
		"no user":          func(c *Config, _ *storage.Secrets) { c.Username = "" },
		"relative dir":     func(c *Config, _ *storage.Secrets) { c.RemoteDir = "backups" },
		"bad tls mode":     func(c *Config, _ *storage.Secrets) { c.TLSMode = "starttls" },
		"no password":      func(_ *Config, s *storage.Secrets) { s.Password = "" },
		"crlf in user":     func(c *Config, _ *storage.Secrets) { c.Username = "u\r\nDELE x" },
		"crlf in password": func(_ *Config, s *storage.Secrets) { s.Password = "x\r\nDELE y" },
		"crlf in dir":      func(c *Config, _ *storage.Secrets) { c.RemoteDir = "/a\nb" },
		"nul in host":      func(c *Config, _ *storage.Secrets) { c.Host = "h\x00" },
		"skip verify with none": func(c *Config, _ *storage.Secrets) {
			c.TLSMode = "none"
			c.TLSInsecureSkipVerify = true
		},
	}
	for name, mut := range cases {
		c, s := good, pw
		mut(&c, &s)
		if _, err := New(c, s); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
	plain := good
	plain.TLSMode = "none"
	if _, err := New(plain, pw); err != nil {
		t.Fatalf("plain FTP must be allowed (with warning in UI): %v", err)
	}
	if got, _ := New(plain, pw); !got.Insecure() {
		t.Fatal("tls_mode none must report Insecure()")
	}
	if got, _ := New(good, pw); got.Insecure() {
		t.Fatal("verified explicit tls must not report Insecure()")
	}
	skip := good
	skip.TLSInsecureSkipVerify = true
	if got, err := New(skip, pw); err != nil || !got.Insecure() {
		t.Fatalf("skip verify must be accepted and report Insecure(): %v", err)
	}
}

func TestRemotePath(t *testing.T) {
	p, _ := New(Config{Host: "h", Port: 21, Username: "u", RemoteDir: "/backups/", TLSMode: "none"}, storage.Secrets{Password: "x"})
	got, err := p.remote("db-a/x.zip")
	if err != nil || got != "/backups/db-a/x.zip" {
		t.Fatalf("remote = %q %v", got, err)
	}
	for _, bad := range []string{"../x", "/abs", "a/../../x", "a\r\nDELE b", "x.partial", "x.old", ".vaultory-probe-1", "a/b.partial"} {
		if _, err := p.remote(bad); err == nil {
			t.Errorf("%q must be rejected", bad)
		}
	}
}

func TestDirsToCreate(t *testing.T) {
	got := dirChain("/backups", "/backups/db-a/job/x.zip")
	want := []string{"/backups", "/backups/db-a", "/backups/db-a/job"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestSecretsNeverInConfigErrors(t *testing.T) {
	_, err := New(Config{Host: "h", Port: 21, Username: "u", RemoteDir: "/a", TLSMode: "none"}, storage.Secrets{Password: "s3cr3t\r\n"})
	if err == nil || strings.Contains(err.Error(), "s3cr3t") {
		t.Fatalf("error must exist and not leak the password: %v", err)
	}
}
