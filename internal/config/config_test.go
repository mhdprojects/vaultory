package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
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

func TestPublicURLFromYAML(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.yaml")
	os.WriteFile(p, []byte("server:\n  public_url: https://backup.example.com/\n"), 0o600)
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.PublicURL != "https://backup.example.com/" {
		t.Fatalf("public_url = %q", cfg.Server.PublicURL)
	}
	if got := cfg.OAuthRedirectURL(); got != "https://backup.example.com/api/v1/oauth/gdrive/callback" {
		t.Fatalf("redirect = %q", got)
	}
}

func TestOAuthRedirectURLDefaultsFromListen(t *testing.T) {
	for listen, want := range map[string]string{
		"127.0.0.1:8080": "http://127.0.0.1:8080/api/v1/oauth/gdrive/callback",
		"0.0.0.0:9000":   "http://localhost:9000/api/v1/oauth/gdrive/callback",
		":9000":          "http://localhost:9000/api/v1/oauth/gdrive/callback",
		"[::1]:8080":     "http://[::1]:8080/api/v1/oauth/gdrive/callback",
	} {
		c := Default()
		c.Server.Listen = listen
		if got := c.OAuthRedirectURL(); got != want {
			t.Errorf("%s: got %q want %q", listen, got, want)
		}
	}
}

func TestPublicURLValidation(t *testing.T) {
	for _, bad := range []string{"backup.example.com", "ftp://x", "https://", "https://x/?q=1"} {
		c := Default()
		c.Server.PublicURL = bad
		if err := c.validate(); err == nil {
			t.Errorf("public_url %q must be rejected", bad)
		}
	}
}

func TestTempDir(t *testing.T) {
	c := Default()
	c.DataDir = filepath.Join("x", "data")
	if got, want := c.TempDir(), filepath.Join("x", "data", "tmp"); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestWorkerPollDefault(t *testing.T) {
	if got := Default().Worker.PollIntervalMillis; got != 2000 {
		t.Fatalf("default poll interval = %d, want 2000", got)
	}
}

func TestWorkerPollValidated(t *testing.T) {
	cfg := Default()
	cfg.Worker.PollIntervalMillis = 5
	if err := cfg.validate(); err == nil {
		t.Fatal("poll interval below 10ms must be rejected")
	}
}

func TestStagingRetentionDefault(t *testing.T) {
	if got := Default().Worker.StagingRetentionDays; got != 7 {
		t.Fatalf("default staging retention = %d, want 7", got)
	}
}

func TestStagingRetentionFromYAML(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(p, []byte("worker:\n  staging_retention_days: 30\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Worker.StagingRetentionDays != 30 {
		t.Fatalf("got %d want 30", cfg.Worker.StagingRetentionDays)
	}
	if cfg.StagingMaxAge() != 30*24*time.Hour {
		t.Fatalf("StagingMaxAge = %v", cfg.StagingMaxAge())
	}
}

func TestStagingRetentionValidated(t *testing.T) {
	for _, d := range []int{0, -1, 36501} {
		cfg := Default()
		cfg.Worker.StagingRetentionDays = d
		if err := cfg.validate(); err == nil {
			t.Fatalf("staging_retention_days=%d must be rejected", d)
		}
	}
}
