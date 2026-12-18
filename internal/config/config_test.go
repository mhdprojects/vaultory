package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefaults(t *testing.T) {
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Listen != "127.0.0.1:8080" {
		t.Errorf("listen = %q", cfg.Server.Listen)
	}
	if cfg.Worker.MaxConcurrentJobs != 2 {
		t.Errorf("max_concurrent_jobs = %d", cfg.Worker.MaxConcurrentJobs)
	}
	if got, want := cfg.MasterKeyFile, filepath.Join(cfg.DataDir, "master.key"); got != want {
		t.Errorf("master key file = %q, want %q", got, want)
	}
	if got, want := cfg.DBPath(), filepath.Join(cfg.DataDir, "vaultory.db"); got != want {
		t.Errorf("db path = %q, want %q", got, want)
	}
}

func TestLoadYAMLKeepsUnsetDefaults(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte("data_dir: /tmp/v\nworker:\n  max_concurrent_jobs: 5\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Worker.MaxConcurrentJobs != 5 {
		t.Errorf("max_concurrent_jobs = %d", cfg.Worker.MaxConcurrentJobs)
	}
	if cfg.Worker.RetryAttempts != 3 {
		t.Errorf("retry_attempts default lost: %d", cfg.Worker.RetryAttempts)
	}
	if cfg.Server.Listen != "127.0.0.1:8080" {
		t.Errorf("listen default lost: %q", cfg.Server.Listen)
	}
}

func TestEnvOverride(t *testing.T) {
	t.Setenv("VAULTORY_LISTEN", "127.0.0.1:9999")
	t.Setenv("VAULTORY_DATA_DIR", "/srv/v")
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Listen != "127.0.0.1:9999" || cfg.DataDir != "/srv/v" {
		t.Errorf("env not applied: %+v", cfg)
	}
}

func TestMissingFileIsError(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "nope.yaml")); err == nil {
		t.Fatal("expected error for missing config file")
	}
}

func TestValidation(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.yaml")
	os.WriteFile(p, []byte("worker:\n  max_concurrent_jobs: 0\n"), 0o600)
	if _, err := Load(p); err == nil {
		t.Fatal("expected validation error for max_concurrent_jobs=0")
	}
	os.WriteFile(p, []byte("server:\n  listen: nonsense\n"), 0o600)
	if _, err := Load(p); err == nil {
		t.Fatal("expected validation error for bad listen")
	}
}

func TestIsLoopback(t *testing.T) {
	cases := map[string]bool{
		"127.0.0.1:8080": true,
		"localhost:8080": true,
		"[::1]:8080":     true,
		"0.0.0.0:8080":   false,
		":8080":          false,
		"10.0.0.5:8080":  false,
	}
	for listen, want := range cases {
		c := Default()
		c.Server.Listen = listen
		if got := c.IsLoopback(); got != want {
			t.Errorf("IsLoopback(%q) = %v, want %v", listen, got, want)
		}
	}
}
