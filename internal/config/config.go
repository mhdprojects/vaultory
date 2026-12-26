package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Server        ServerConfig `yaml:"server"`
	DataDir       string       `yaml:"data_dir"`
	MasterKeyFile string       `yaml:"master_key_file"`
	Worker        WorkerConfig `yaml:"worker"`
	Health        HealthConfig `yaml:"health"`
}

type ServerConfig struct {
	Listen    string `yaml:"listen"`
	PublicURL string `yaml:"public_url"` // opsional; basis redirect URI OAuth (wajib di belakang reverse proxy)
}

const oauthCallbackPath = "/api/v1/oauth/gdrive/callback"

// OAuthRedirectURL: redirect URI Google Drive yang tetap. Dihitung dari konfigurasi saja.
func (c *Config) OAuthRedirectURL() string {
	if base := strings.TrimRight(strings.TrimSpace(c.Server.PublicURL), "/"); base != "" {
		return base + oauthCallbackPath
	}
	host, port, err := net.SplitHostPort(c.Server.Listen)
	if err != nil {
		return "" // tidak terjadi setelah validate(); Service menolak authorize bila kosong
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "localhost"
	}
	return "http://" + net.JoinHostPort(host, port) + oauthCallbackPath
}

type WorkerConfig struct {
	MaxConcurrentJobs        int `yaml:"max_concurrent_jobs"`
	RetryAttempts            int `yaml:"retry_attempts"`
	RetryInitialDelaySeconds int `yaml:"retry_initial_delay_seconds"`
	RetryMaxDelaySeconds     int `yaml:"retry_max_delay_seconds"`
	PollIntervalMillis       int `yaml:"poll_interval_ms"`       // interval polling antrean oleh worker (default 2000)
	StagingRetentionDays     int `yaml:"staging_retention_days"` // lama file artifact di staging disimpan sebelum dihapus (default 7)
}

const maxStagingRetentionDays = 36500

// StagingMaxAge: usia maksimum artifact staging dari eksekusi yang sudah berakhir.
func (c *Config) StagingMaxAge() time.Duration {
	return time.Duration(c.Worker.StagingRetentionDays) * 24 * time.Hour
}

type HealthConfig struct {
	MaxConcurrent int `yaml:"max_concurrent"`
	RetentionDays int `yaml:"retention_days"`
}

func Default() Config {
	return Config{
		Server:  ServerConfig{Listen: "127.0.0.1:8080"},
		DataDir: "data",
		Worker: WorkerConfig{
			MaxConcurrentJobs:        2,
			RetryAttempts:            3,
			RetryInitialDelaySeconds: 30,
			RetryMaxDelaySeconds:     900,
			PollIntervalMillis:       2000,
			StagingRetentionDays:     7,
		},
		Health: HealthConfig{MaxConcurrent: 4, RetentionDays: 7},
	}
}

// Load membaca YAML (jika path tidak kosong), menerapkan override env, lalu memvalidasi.
func Load(path string) (*Config, error) {
	cfg := Default()
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read config: %w", err)
		}
		if err := yaml.Unmarshal(data, &cfg); err != nil {
			return nil, fmt.Errorf("parse config: %w", err)
		}
	}
	if v := os.Getenv("VAULTORY_LISTEN"); v != "" {
		cfg.Server.Listen = v
	}
	if v := os.Getenv("VAULTORY_DATA_DIR"); v != "" {
		cfg.DataDir = v
	}
	if cfg.MasterKeyFile == "" {
		cfg.MasterKeyFile = filepath.Join(cfg.DataDir, "master.key")
	}
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func (c *Config) validate() error {
	if _, _, err := net.SplitHostPort(c.Server.Listen); err != nil {
		return fmt.Errorf("server.listen %q: %w", c.Server.Listen, err)
	}
	if c.Server.PublicURL != "" {
		u, err := url.Parse(c.Server.PublicURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("server.public_url %q must be an http(s) URL without query or fragment", c.Server.PublicURL)
		}
	}
	if c.Worker.MaxConcurrentJobs < 1 {
		return fmt.Errorf("worker.max_concurrent_jobs must be >= 1")
	}
	if c.Worker.RetryAttempts < 0 {
		return fmt.Errorf("worker.retry_attempts must be >= 0")
	}
	if c.Worker.PollIntervalMillis < 10 {
		return fmt.Errorf("worker.poll_interval_ms must be >= 10")
	}
	if c.Worker.StagingRetentionDays < 1 || c.Worker.StagingRetentionDays > maxStagingRetentionDays {
		return fmt.Errorf("worker.staging_retention_days must be between 1 and %d", maxStagingRetentionDays)
	}
	if c.Health.MaxConcurrent < 1 {
		return fmt.Errorf("health.max_concurrent must be >= 1")
	}
	return nil
}

func (c *Config) DBPath() string     { return filepath.Join(c.DataDir, "vaultory.db") }
func (c *Config) StagingDir() string { return filepath.Join(c.DataDir, "staging") }
func (c *Config) TempDir() string    { return filepath.Join(c.DataDir, "tmp") }

// IsLoopback true bila listen hanya menjangkau mesin lokal.
func (c *Config) IsLoopback() bool {
	host, _, err := net.SplitHostPort(c.Server.Listen)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
