# Vaultory Plan 1 — Foundation Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Server Go yang bisa dijalankan: config, SQLite + migrasi (skema lengkap), master key + enkripsi rahasia, setup/login/logout admin, dan `/api/v1/health`.

**Architecture:** Paket kecil dengan satu tanggung jawab (`config`, `database`, `secret`, `auth`, `api`, `app`). Akses data memakai `database/sql` dan repository eksplisit. Semua endpoint di bawah `/api/v1` dengan envelope JSON seragam.

**Tech Stack:** Go 1.25, chi v5, modernc.org/sqlite, yaml.v3, golang.org/x/crypto (argon2), google/uuid.

**Spec:** `docs/superpowers/specs/2026-12-18-vaultory-backup-design.md`

**Konvensi:** semua perintah dijalankan dari `D:\Development\vaultory` memakai Git Bash (`cd /d/Development/vaultory`). Nama module `vaultory`.

---

## File Structure

| File | Tanggung jawab |
|---|---|
| `cmd/vaultory/main.go` | flag, signal, memanggil `app.Run` |
| `internal/config/config.go` | struct config, default, load YAML + env, validasi |
| `internal/domain/timefmt.go` | format waktu UTC tetap-lebar untuk SQLite |
| `internal/database/sqlite.go` | `Open`, `Migrate` |
| `internal/database/migrations/0001_init.sql` | skema lengkap |
| `internal/database/dbtest/dbtest.go` | helper DB sementara untuk test |
| `internal/secret/secret.go` | `ResolveKey`, `Box` (AES-256-GCM) |
| `internal/auth/password.go` | Argon2id |
| `internal/auth/ratelimit.go` | limiter login |
| `internal/auth/store.go` | users & sessions repository |
| `internal/auth/service.go` | setup/login/logout/authenticate |
| `internal/api/envelope.go` | respons JSON seragam |
| `internal/api/middleware.go` | CSRF, auth, cookie |
| `internal/api/handlers_auth.go` | handler auth |
| `internal/api/router.go` | `NewRouter` |
| `internal/app/app.go` | wiring & graceful shutdown |

---

### Task 0: Inisialisasi repo dan module

**Files:**
- Create: `.gitignore`, `go.mod`, `cmd/vaultory/main.go`

- [ ] **Step 1: Init git dan module**

```bash
cd /d/Development/vaultory
git init
go mod init vaultory
```
Expected: `go: creating new go.mod: module vaultory`

- [ ] **Step 2: Buat `.gitignore`**

```gitignore
/data/
/dist/
*.exe
*.db
*.db-wal
*.db-shm
master.key
web/node_modules/
web/dist/
.env
```

- [ ] **Step 3: Buat `cmd/vaultory/main.go` sementara**

```go
package main

import "fmt"

var version = "dev"

func main() {
	fmt.Println("vaultory", version)
}
```

- [ ] **Step 4: Verifikasi build**

Run: `go run ./cmd/vaultory`
Expected: `vaultory dev`

- [ ] **Step 5: Commit**

```bash
git add .gitignore go.mod cmd docs
git commit -m "chore: init module and project skeleton"
```

---

### Task 1: Config

**Files:**
- Create: `internal/config/config.go`
- Test: `internal/config/config_test.go`

- [ ] **Step 1: Tambah dependensi**

Run: `go get gopkg.in/yaml.v3`

- [ ] **Step 2: Tulis test yang gagal**

`internal/config/config_test.go`:
```go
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
```

- [ ] **Step 3: Jalankan test, pastikan gagal**

Run: `go test ./internal/config/ -v`
Expected: FAIL (`undefined: Load`)

- [ ] **Step 4: Implementasi**

`internal/config/config.go`:
```go
package config

import (
	"fmt"
	"net"
	"os"
	"path/filepath"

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
	Listen string `yaml:"listen"`
}

type WorkerConfig struct {
	MaxConcurrentJobs        int `yaml:"max_concurrent_jobs"`
	RetryAttempts            int `yaml:"retry_attempts"`
	RetryInitialDelaySeconds int `yaml:"retry_initial_delay_seconds"`
	RetryMaxDelaySeconds     int `yaml:"retry_max_delay_seconds"`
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
	if c.Worker.MaxConcurrentJobs < 1 {
		return fmt.Errorf("worker.max_concurrent_jobs must be >= 1")
	}
	if c.Worker.RetryAttempts < 0 {
		return fmt.Errorf("worker.retry_attempts must be >= 0")
	}
	if c.Health.MaxConcurrent < 1 {
		return fmt.Errorf("health.max_concurrent must be >= 1")
	}
	return nil
}

func (c *Config) DBPath() string      { return filepath.Join(c.DataDir, "vaultory.db") }
func (c *Config) StagingDir() string  { return filepath.Join(c.DataDir, "staging") }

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
```

- [ ] **Step 5: Format dan jalankan test**

Run: `gofmt -w internal/config && go test ./internal/config/ -v`
Expected: PASS semua

- [ ] **Step 6: Commit**

```bash
git add internal/config go.mod go.sum
git commit -m "feat(config): load yaml config with defaults, env override, validation"
```

---

### Task 2: SQLite, migrasi, dan skema

**Files:**
- Create: `internal/domain/timefmt.go`, `internal/database/sqlite.go`, `internal/database/migrations/0001_init.sql`, `internal/database/dbtest/dbtest.go`
- Test: `internal/domain/timefmt_test.go`, `internal/database/sqlite_test.go`

- [ ] **Step 1: Dependensi**

Run: `go get modernc.org/sqlite github.com/google/uuid`

- [ ] **Step 2: Test format waktu (gagal dulu)**

`internal/domain/timefmt_test.go`:
```go
package domain

import (
	"testing"
	"time"
)

func TestTimeRoundTripAndOrdering(t *testing.T) {
	a := time.Date(2026, 1, 2, 3, 4, 5, 999, time.FixedZone("X", 7*3600))
	s := FormatTime(a)
	if s != "2026-01-01T20:04:05Z" { // 03:04:05 +07:00 = 20:04:05 UTC hari sebelumnya
		t.Fatalf("unexpected format %q", s)
	}
	got, err := ParseTime(s)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Equal(a.Truncate(time.Second)) {
		t.Errorf("round trip mismatch: %v vs %v", got, a)
	}
	early, late := FormatTime(a), FormatTime(a.Add(time.Hour))
	if !(early < late) {
		t.Errorf("string order must match time order: %q %q", early, late)
	}
}
```
- [ ] **Step 3: Jalankan, pastikan gagal**

Run: `go test ./internal/domain/ -v`
Expected: FAIL (`undefined: FormatTime`)

- [ ] **Step 4: Implementasi `timefmt.go`**

`internal/domain/timefmt.go`:
```go
package domain

import "time"

// TimeLayout: UTC, lebar tetap, sehingga urutan string = urutan waktu (aman untuk perbandingan SQL).
const TimeLayout = "2006-01-02T15:04:05Z"

func FormatTime(t time.Time) string { return t.UTC().Format(TimeLayout) }

func ParseTime(s string) (time.Time, error) { return time.Parse(TimeLayout, s) }
```
Run: `go test ./internal/domain/ -v`
Expected: PASS

- [ ] **Step 5: Skema `0001_init.sql`**

`internal/database/migrations/0001_init.sql`:
```sql
CREATE TABLE users (
    id            TEXT PRIMARY KEY,
    username      TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    created_at    TEXT NOT NULL
);

CREATE TABLE sessions (
    id         TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash TEXT NOT NULL UNIQUE,
    expires_at TEXT NOT NULL,
    created_at TEXT NOT NULL
);
CREATE INDEX idx_sessions_expires ON sessions(expires_at);

CREATE TABLE settings (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);

CREATE TABLE database_connections (
    id                      TEXT PRIMARY KEY,
    name                    TEXT NOT NULL UNIQUE,
    db_type                 TEXT NOT NULL CHECK (db_type IN ('postgres','mysql','mariadb')),
    host                    TEXT NOT NULL,
    port                    INTEGER NOT NULL,
    username                TEXT NOT NULL,
    password_enc            TEXT NOT NULL,
    database_name           TEXT NOT NULL,
    tls_mode                TEXT NOT NULL DEFAULT 'disable' CHECK (tls_mode IN ('disable','require','verify-full')),
    tool_dir                TEXT NOT NULL DEFAULT '',
    health_enabled          INTEGER NOT NULL DEFAULT 1,
    health_interval_seconds INTEGER NOT NULL DEFAULT 300,
    created_at              TEXT NOT NULL,
    updated_at              TEXT NOT NULL
);

CREATE TABLE health_checks (
    id             TEXT PRIMARY KEY,
    connection_id  TEXT NOT NULL REFERENCES database_connections(id) ON DELETE CASCADE,
    status         TEXT NOT NULL CHECK (status IN ('healthy','degraded','unhealthy')),
    latency_ms     INTEGER NOT NULL DEFAULT 0,
    server_version TEXT NOT NULL DEFAULT '',
    tool_version   TEXT NOT NULL DEFAULT '',
    message        TEXT NOT NULL DEFAULT '',
    checked_at     TEXT NOT NULL
);
CREATE INDEX idx_health_conn_time ON health_checks(connection_id, checked_at DESC);

CREATE TABLE storage_accounts (
    id                TEXT PRIMARY KEY,
    name              TEXT NOT NULL UNIQUE,
    provider          TEXT NOT NULL CHECK (provider IN ('local','ftp','sftp','gdrive','s3','r2')),
    config_json       TEXT NOT NULL DEFAULT '{}',
    secrets_enc       TEXT NOT NULL DEFAULT '',
    created_at        TEXT NOT NULL,
    updated_at        TEXT NOT NULL,
    last_test_at      TEXT,
    last_test_ok      INTEGER,
    last_test_message TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_storage_provider ON storage_accounts(provider);

CREATE TABLE backup_jobs (
    id                   TEXT PRIMARY KEY,
    name                 TEXT NOT NULL UNIQUE,
    description          TEXT NOT NULL DEFAULT '',
    job_type             TEXT NOT NULL CHECK (job_type IN ('database','files')),
    connection_id        TEXT REFERENCES database_connections(id) ON DELETE RESTRICT,
    files_config_json    TEXT NOT NULL DEFAULT '',
    zip_level            INTEGER NOT NULL DEFAULT 6 CHECK (zip_level BETWEEN 0 AND 9),
    schedule_cron        TEXT,
    timezone             TEXT NOT NULL DEFAULT 'UTC',
    allow_overlap        INTEGER NOT NULL DEFAULT 0,
    retention_keep_last  INTEGER,
    retention_keep_days  INTEGER,
    enabled              INTEGER NOT NULL DEFAULT 1,
    created_at           TEXT NOT NULL,
    updated_at           TEXT NOT NULL,
    CHECK ((job_type = 'database' AND connection_id IS NOT NULL) OR
           (job_type = 'files'    AND files_config_json <> ''))
);

CREATE TABLE backup_job_destinations (
    job_id     TEXT NOT NULL REFERENCES backup_jobs(id) ON DELETE CASCADE,
    account_id TEXT NOT NULL REFERENCES storage_accounts(id) ON DELETE RESTRICT,
    remote_dir TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (job_id, account_id)
);

CREATE TABLE backup_executions (
    id              TEXT PRIMARY KEY,
    job_id          TEXT NOT NULL REFERENCES backup_jobs(id) ON DELETE CASCADE,
    trigger_type    TEXT NOT NULL CHECK (trigger_type IN ('manual','schedule','retry')),
    status          TEXT NOT NULL CHECK (status IN ('queued','running','succeeded','partial','failed','cancelled','interrupted')),
    stage           TEXT NOT NULL DEFAULT '' CHECK (stage IN ('','dumping','archiving','validating','uploading')),
    attempt         INTEGER NOT NULL DEFAULT 1,
    queued_at       TEXT NOT NULL,
    started_at      TEXT,
    finished_at     TEXT,
    error_message   TEXT NOT NULL DEFAULT '',
    files_count     INTEGER NOT NULL DEFAULT 0,
    bytes_processed INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX idx_exec_job ON backup_executions(job_id, queued_at DESC);
CREATE INDEX idx_exec_status ON backup_executions(status, queued_at);

CREATE TABLE backup_artifacts (
    id           TEXT PRIMARY KEY,
    execution_id TEXT NOT NULL UNIQUE REFERENCES backup_executions(id) ON DELETE CASCADE,
    file_name    TEXT NOT NULL,
    size_bytes   INTEGER NOT NULL,
    sha256       TEXT NOT NULL,
    staging_path TEXT,
    created_at   TEXT NOT NULL
);

CREATE TABLE execution_destinations (
    id             TEXT PRIMARY KEY,
    execution_id   TEXT NOT NULL REFERENCES backup_executions(id) ON DELETE CASCADE,
    account_id     TEXT NOT NULL REFERENCES storage_accounts(id) ON DELETE RESTRICT,
    object_key     TEXT NOT NULL,
    status         TEXT NOT NULL CHECK (status IN ('pending','uploading','succeeded','failed','skipped')),
    attempts       INTEGER NOT NULL DEFAULT 0,
    next_retry_at  TEXT,
    bytes_uploaded INTEGER NOT NULL DEFAULT 0,
    error_message  TEXT NOT NULL DEFAULT '',
    started_at     TEXT,
    finished_at    TEXT,
    deleted_at     TEXT,
    UNIQUE (execution_id, account_id)
);
CREATE INDEX idx_execdest_status ON execution_destinations(status, next_retry_at);

CREATE TABLE backup_logs (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    execution_id TEXT NOT NULL REFERENCES backup_executions(id) ON DELETE CASCADE,
    ts           TEXT NOT NULL,
    level        TEXT NOT NULL,
    stage        TEXT NOT NULL DEFAULT '',
    message      TEXT NOT NULL
);
CREATE INDEX idx_logs_exec ON backup_logs(execution_id, id);
```

- [ ] **Step 6: Test database (gagal dulu)**

`internal/database/sqlite_test.go`:
```go
package database_test

import (
	"database/sql"
	"path/filepath"
	"testing"

	"vaultory/internal/database"
)

func open(t *testing.T) *sql.DB {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestMigrateCreatesTablesAndIsIdempotent(t *testing.T) {
	db := open(t)
	for i := 0; i < 2; i++ {
		if err := database.Migrate(db); err != nil {
			t.Fatalf("migrate run %d: %v", i, err)
		}
	}
	want := []string{"users", "sessions", "settings", "database_connections", "health_checks",
		"storage_accounts", "backup_jobs", "backup_job_destinations", "backup_executions",
		"backup_artifacts", "execution_destinations", "backup_logs", "schema_migrations"}
	for _, name := range want {
		var n int
		err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n)
		if err != nil || n != 1 {
			t.Errorf("table %s missing (n=%d err=%v)", name, n, err)
		}
	}
	var v int
	if err := db.QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&v); err != nil || v != 1 {
		t.Errorf("schema_migrations rows = %d, err=%v", v, err)
	}
}

func TestForeignKeysEnforced(t *testing.T) {
	db := open(t)
	if err := database.Migrate(db); err != nil {
		t.Fatal(err)
	}
	_, err := db.Exec(`INSERT INTO backup_job_destinations(job_id, account_id) VALUES('nope','nope')`)
	if err == nil {
		t.Fatal("expected foreign key violation")
	}
}

func TestMultipleAccountsSameProvider(t *testing.T) {
	db := open(t)
	if err := database.Migrate(db); err != nil {
		t.Fatal(err)
	}
	ins := `INSERT INTO storage_accounts(id,name,provider,created_at,updated_at) VALUES(?,?,?,?,?)`
	for i, name := range []string{"gdrive-1", "gdrive-2", "ftp-nas", "ftp-vps"} {
		prov := "gdrive"
		if name[0] == 'f' {
			prov = "ftp"
		}
		if _, err := db.Exec(ins, string(rune('a'+i)), name, prov, "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z"); err != nil {
			t.Fatalf("insert %s: %v", name, err)
		}
	}
	if _, err := db.Exec(ins, "z", "gdrive-1", "gdrive", "x", "x"); err == nil {
		t.Fatal("duplicate account name must be rejected")
	}
}

func TestJobTypeConstraint(t *testing.T) {
	db := open(t)
	if err := database.Migrate(db); err != nil {
		t.Fatal(err)
	}
	_, err := db.Exec(`INSERT INTO backup_jobs(id,name,job_type,created_at,updated_at) VALUES('1','j','database','x','x')`)
	if err == nil {
		t.Fatal("database job without connection_id must be rejected")
	}
}
```

- [ ] **Step 7: Jalankan, pastikan gagal**

Run: `go test ./internal/database/ -v`
Expected: FAIL (`undefined: database.Open`)

- [ ] **Step 8: Implementasi `sqlite.go`**

`internal/database/sqlite.go`:
```go
package database

import (
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"vaultory/internal/domain"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Open membuka SQLite dengan foreign key, busy timeout, dan WAL aktif pada setiap koneksi.
func Open(path string) (*sql.DB, error) {
	dsn := path + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(4)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}
	return db, nil
}

// Migrate menerapkan migrasi yang belum tercatat, masing-masing dalam satu transaksi.
func Migrate(db *sql.DB) error {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (
		version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}
	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".sql") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for _, name := range names {
		version, err := strconv.Atoi(strings.SplitN(name, "_", 2)[0])
		if err != nil {
			return fmt.Errorf("migration %s: bad version prefix", name)
		}
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM schema_migrations WHERE version=?`, version).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			continue
		}
		body, err := migrationsFS.ReadFile("migrations/" + name)
		if err != nil {
			return err
		}
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(string(body)); err != nil {
			tx.Rollback()
			return fmt.Errorf("apply %s: %w", name, err)
		}
		if _, err := tx.Exec(`INSERT INTO schema_migrations(version, applied_at) VALUES(?,?)`,
			version, domain.FormatTime(time.Now())); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}
```

- [ ] **Step 9: Helper `dbtest`**

`internal/database/dbtest/dbtest.go`:
```go
// Package dbtest menyediakan SQLite sementara yang sudah termigrasi untuk test.
package dbtest

import (
	"database/sql"
	"path/filepath"
	"testing"

	"vaultory/internal/database"
)

func New(t testing.TB) *sql.DB {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := database.Migrate(db); err != nil {
		t.Fatal(err)
	}
	return db
}
```

- [ ] **Step 10: Jalankan test**

Run: `gofmt -w internal && go test ./internal/database/... ./internal/domain/ -v`
Expected: PASS. Bila `TestForeignKeysEnforced` gagal, pragma `foreign_keys` tidak ikut DSN pada Windows; perbaiki dengan menjalankan `PRAGMA foreign_keys=ON` lewat `sql.OpenDB` + connector hook sebelum lanjut (jangan lewati tes ini).

- [ ] **Step 11: Commit**

```bash
git add internal go.mod go.sum
git commit -m "feat(database): sqlite open, migration runner, initial schema"
```

---

### Task 3: Master key dan enkripsi rahasia

**Files:**
- Create: `internal/secret/secret.go`
- Test: `internal/secret/secret_test.go`

- [ ] **Step 1: Test (gagal dulu)**

`internal/secret/secret_test.go`:
```go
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
```

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/secret/ -v`
Expected: FAIL (`undefined: NewBox`)

- [ ] **Step 3: Implementasi**

`internal/secret/secret.go`:
```go
// Package secret mengelola master key dan enkripsi rahasia (AES-256-GCM).
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const keyLen = 32
const prefix = "v1:"

// ResolveKey mengambil master key dari env (base64) bila ada, jika tidak dari file;
// file dibuat dengan key acak (mode 0600) jika belum ada.
func ResolveKey(envValue, path string) ([]byte, error) {
	if envValue != "" {
		return decodeKey(envValue)
	}
	data, err := os.ReadFile(path)
	if err == nil {
		return decodeKey(string(data))
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read master key: %w", err)
	}
	key := make([]byte, keyLen)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create master key: %w", err)
	}
	defer f.Close()
	if _, err := f.WriteString(base64.StdEncoding.EncodeToString(key) + "\n"); err != nil {
		return nil, err
	}
	return key, nil
}

func decodeKey(s string) ([]byte, error) {
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil {
		return nil, fmt.Errorf("master key is not valid base64: %w", err)
	}
	if len(key) != keyLen {
		return nil, fmt.Errorf("master key must be %d bytes, got %d", keyLen, len(key))
	}
	return key, nil
}

type Box struct{ aead cipher.AEAD }

func NewBox(key []byte) (*Box, error) {
	if len(key) != keyLen {
		return nil, fmt.Errorf("key must be %d bytes", keyLen)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead}, nil
}

// Encrypt menghasilkan "v1:" + base64(nonce || ciphertext) dengan nonce acak per panggilan.
func (b *Box) Encrypt(plain []byte) (string, error) {
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	out := b.aead.Seal(nonce, nonce, plain, nil)
	return prefix + base64.StdEncoding.EncodeToString(out), nil
}

func (b *Box) Decrypt(s string) ([]byte, error) {
	if !strings.HasPrefix(s, prefix) {
		return nil, errors.New("secret: unknown format")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(s, prefix))
	if err != nil {
		return nil, fmt.Errorf("secret: bad encoding: %w", err)
	}
	ns := b.aead.NonceSize()
	if len(raw) < ns+b.aead.Overhead() {
		return nil, errors.New("secret: ciphertext too short")
	}
	plain, err := b.aead.Open(nil, raw[:ns], raw[ns:], nil)
	if err != nil {
		return nil, errors.New("secret: decryption failed (wrong key or corrupted data)")
	}
	return plain, nil
}
```

- [ ] **Step 4: Jalankan test**

Run: `gofmt -w internal/secret && go test ./internal/secret/ -v`
Expected: PASS semua

- [ ] **Step 5: Commit**

```bash
git add internal/secret
git commit -m "feat(secret): master key resolution and AES-256-GCM box"
```

---

### Task 4: Hash password (Argon2id)

**Files:**
- Create: `internal/auth/password.go`
- Test: `internal/auth/password_test.go`

- [ ] **Step 1: Dependensi**

Run: `go get golang.org/x/crypto`

- [ ] **Step 2: Test (gagal dulu)**

`internal/auth/password_test.go`:
```go
package auth

import (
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
```

- [ ] **Step 3: Jalankan, pastikan gagal**

Run: `go test ./internal/auth/ -run 'Hash|Verify' -v`
Expected: FAIL (`undefined: HashPassword`)

- [ ] **Step 4: Implementasi**

`internal/auth/password.go`:
```go
package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"
)

const (
	argonTime    = 3
	argonMemory  = 64 * 1024
	argonThreads = 2
	argonKeyLen  = 32
	saltLen      = 16
)

func HashPassword(password string) (string, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMemory, argonTime, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key)), nil
}

func VerifyPassword(password, encoded string) (bool, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false, errors.New("auth: unsupported hash format")
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return false, errors.New("auth: bad hash version")
	}
	var m uint32
	var t uint32
	var p uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil {
		return false, errors.New("auth: bad hash parameters")
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return false, errors.New("auth: bad salt")
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(want) == 0 {
		return false, errors.New("auth: bad hash")
	}
	got := argon2.IDKey([]byte(password), salt, t, m, p, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}
```

- [ ] **Step 5: Jalankan test**

Run: `gofmt -w internal/auth && go test ./internal/auth/ -run 'Hash|Verify' -v`
Expected: PASS

- [ ] **Step 6: Commit**

```bash
git add internal/auth go.mod go.sum
git commit -m "feat(auth): argon2id password hashing"
```

---

### Task 5: Rate limiter login

**Files:**
- Create: `internal/auth/ratelimit.go`
- Test: `internal/auth/ratelimit_test.go`

- [ ] **Step 1: Test (gagal dulu)**

`internal/auth/ratelimit_test.go`:
```go
package auth

import (
	"testing"
	"time"
)

func TestLimiterBlocksAfterMaxFailuresThenExpires(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := NewLimiter(3, 15*time.Minute)
	l.now = func() time.Time { return now }

	for i := 0; i < 3; i++ {
		if !l.Allowed("1.2.3.4") {
			t.Fatalf("should be allowed before failure %d", i)
		}
		l.Fail("1.2.3.4")
	}
	if l.Allowed("1.2.3.4") {
		t.Fatal("must be blocked after 3 failures")
	}
	if !l.Allowed("5.6.7.8") {
		t.Fatal("other key must be unaffected")
	}
	now = now.Add(16 * time.Minute)
	if !l.Allowed("1.2.3.4") {
		t.Fatal("must be allowed after window passes")
	}
}

func TestLimiterReset(t *testing.T) {
	l := NewLimiter(1, time.Hour)
	l.Fail("k")
	l.Reset("k")
	if !l.Allowed("k") {
		t.Fatal("reset must clear failures")
	}
}
```

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/auth/ -run Limiter -v`
Expected: FAIL (`undefined: NewLimiter`)

- [ ] **Step 3: Implementasi**

`internal/auth/ratelimit.go`:
```go
package auth

import (
	"sync"
	"time"
)

// Limiter membatasi percobaan login gagal per kunci (mis. IP) dalam jendela waktu.
type Limiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	now    func() time.Time
	fails  map[string][]time.Time
}

func NewLimiter(max int, window time.Duration) *Limiter {
	return &Limiter{max: max, window: window, now: time.Now, fails: map[string][]time.Time{}}
}

func (l *Limiter) prune(key string) []time.Time {
	cutoff := l.now().Add(-l.window)
	kept := l.fails[key][:0]
	for _, t := range l.fails[key] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		delete(l.fails, key)
		return nil
	}
	l.fails[key] = kept
	return kept
}

func (l *Limiter) Allowed(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.prune(key)) < l.max
}

func (l *Limiter) Fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.fails[key] = append(l.prune(key), l.now())
}

func (l *Limiter) Reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.fails, key)
}
```

- [ ] **Step 4: Jalankan test**

Run: `gofmt -w internal/auth && go test ./internal/auth/ -run Limiter -v`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/auth
git commit -m "feat(auth): login rate limiter"
```

---

### Task 6: Store dan Service auth

**Files:**
- Create: `internal/auth/store.go`, `internal/auth/service.go`
- Test: `internal/auth/store_test.go`, `internal/auth/service_test.go`

- [ ] **Step 1: Test store (gagal dulu)**

`internal/auth/store_test.go`:
```go
package auth

import (
	"context"
	"errors"
	"testing"
	"time"

	"vaultory/internal/database/dbtest"
)

func TestStoreCreateFirstUserOnly(t *testing.T) {
	s := NewStore(dbtest.New(t))
	ctx := context.Background()
	u, err := s.CreateFirstUser(ctx, "admin", "hash1")
	if err != nil || u.Username != "admin" || u.ID == "" {
		t.Fatalf("first user: %+v %v", u, err)
	}
	if _, err := s.CreateFirstUser(ctx, "other", "hash2"); !errors.Is(err, ErrSetupDone) {
		t.Fatalf("second user must fail with ErrSetupDone, got %v", err)
	}
	n, _ := s.CountUsers(ctx)
	if n != 1 {
		t.Fatalf("count = %d", n)
	}
}

func TestStoreUserByUsername(t *testing.T) {
	s := NewStore(dbtest.New(t))
	ctx := context.Background()
	s.CreateFirstUser(ctx, "admin", "H")
	u, hash, err := s.UserByUsername(ctx, "admin")
	if err != nil || u.Username != "admin" || hash != "H" {
		t.Fatalf("got %+v %q %v", u, hash, err)
	}
	if _, _, err := s.UserByUsername(ctx, "ghost"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestStoreSessionLifecycle(t *testing.T) {
	s := NewStore(dbtest.New(t))
	ctx := context.Background()
	u, _ := s.CreateFirstUser(ctx, "admin", "H")

	tok, err := s.CreateSession(ctx, u.ID, time.Hour)
	if err != nil || tok == "" {
		t.Fatalf("create session: %v", err)
	}
	got, err := s.UserBySession(ctx, tok)
	if err != nil || got.ID != u.ID {
		t.Fatalf("lookup: %+v %v", got, err)
	}
	// hanya hash yang disimpan
	var stored string
	s.db.QueryRow(`SELECT token_hash FROM sessions`).Scan(&stored)
	if stored == tok {
		t.Fatal("raw token must not be stored")
	}
	if err := s.DeleteSession(ctx, tok); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UserBySession(ctx, tok); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted session must be gone, got %v", err)
	}
}

func TestStoreExpiredSession(t *testing.T) {
	s := NewStore(dbtest.New(t))
	ctx := context.Background()
	u, _ := s.CreateFirstUser(ctx, "admin", "H")
	tok, _ := s.CreateSession(ctx, u.ID, time.Hour)
	s.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if _, err := s.UserBySession(ctx, tok); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired session must not resolve, got %v", err)
	}
	if err := s.PurgeExpired(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	s.db.QueryRow(`SELECT count(*) FROM sessions`).Scan(&n)
	if n != 0 {
		t.Fatalf("expired session not purged: %d", n)
	}
}
```

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/auth/ -run Store -v`
Expected: FAIL (`undefined: NewStore`)

- [ ] **Step 3: Implementasi store**

`internal/auth/store.go`:
```go
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"time"

	"github.com/google/uuid"

	"vaultory/internal/domain"
)

var (
	ErrNotFound  = errors.New("auth: not found")
	ErrSetupDone = errors.New("auth: setup already completed")
)

type User struct {
	ID       string `json:"id"`
	Username string `json:"username"`
}

type Store struct {
	db  *sql.DB
	now func() time.Time
}

func NewStore(db *sql.DB) *Store { return &Store{db: db, now: time.Now} }

func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM users`).Scan(&n)
	return n, err
}

// CreateFirstUser membuat user hanya bila tabel users masih kosong (atomik).
func (s *Store) CreateFirstUser(ctx context.Context, username, passwordHash string) (User, error) {
	id := uuid.NewString()
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO users(id, username, password_hash, created_at)
		 SELECT ?, ?, ?, ? WHERE NOT EXISTS (SELECT 1 FROM users)`,
		id, username, passwordHash, domain.FormatTime(s.now()))
	if err != nil {
		return User{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return User{}, ErrSetupDone
	}
	return User{ID: id, Username: username}, nil
}

func (s *Store) UserByUsername(ctx context.Context, username string) (User, string, error) {
	var u User
	var hash string
	err := s.db.QueryRowContext(ctx,
		`SELECT id, username, password_hash FROM users WHERE username = ?`, username).
		Scan(&u.ID, &u.Username, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, "", ErrNotFound
	}
	return u, hash, err
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// CreateSession mengembalikan token mentah (untuk cookie); yang disimpan hanya hash-nya.
func (s *Store) CreateSession(ctx context.Context, userID string, ttl time.Duration) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	now := s.now()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO sessions(id, user_id, token_hash, expires_at, created_at) VALUES(?,?,?,?,?)`,
		uuid.NewString(), userID, hashToken(token), domain.FormatTime(now.Add(ttl)), domain.FormatTime(now))
	if err != nil {
		return "", err
	}
	return token, nil
}

func (s *Store) UserBySession(ctx context.Context, token string) (User, error) {
	var u User
	err := s.db.QueryRowContext(ctx,
		`SELECT u.id, u.username FROM sessions s JOIN users u ON u.id = s.user_id
		 WHERE s.token_hash = ? AND s.expires_at > ?`,
		hashToken(token), domain.FormatTime(s.now())).Scan(&u.ID, &u.Username)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	return u, err
}

func (s *Store) DeleteSession(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, hashToken(token))
	return err
}

func (s *Store) PurgeExpired(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, domain.FormatTime(s.now()))
	return err
}
```

- [ ] **Step 4: Jalankan test store**

Run: `gofmt -w internal/auth && go test ./internal/auth/ -run Store -v`
Expected: PASS

- [ ] **Step 5: Test service (gagal dulu)**

`internal/auth/service_test.go`:
```go
package auth

import (
	"context"
	"errors"
	"testing"
	"time"

	"vaultory/internal/database/dbtest"
)

func newService(t *testing.T) *Service {
	t.Helper()
	return NewService(NewStore(dbtest.New(t)), NewLimiter(3, time.Minute), time.Hour)
}

func TestSetupThenLogin(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()

	need, err := svc.NeedsSetup(ctx)
	if err != nil || !need {
		t.Fatalf("needs setup: %v %v", need, err)
	}
	u, tok, err := svc.Setup(ctx, "admin", "a-long-password")
	if err != nil || tok == "" || u.Username != "admin" {
		t.Fatalf("setup: %+v %v", u, err)
	}
	if need, _ := svc.NeedsSetup(ctx); need {
		t.Fatal("setup must be done")
	}
	if _, _, err := svc.Setup(ctx, "x-admin", "another-long-pass"); !errors.Is(err, ErrSetupDone) {
		t.Fatalf("second setup: %v", err)
	}
	_, tok2, err := svc.Login(ctx, "1.1.1.1", "admin", "a-long-password")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	got, err := svc.Authenticate(ctx, tok2)
	if err != nil || got.Username != "admin" {
		t.Fatalf("authenticate: %+v %v", got, err)
	}
	svc.Logout(ctx, tok2)
	if _, err := svc.Authenticate(ctx, tok2); err == nil {
		t.Fatal("token must be invalid after logout")
	}
}

func TestSetupValidation(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()
	if _, _, err := svc.Setup(ctx, "ab", "a-long-password"); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("short username: %v", err)
	}
	if _, _, err := svc.Setup(ctx, "admin", "short"); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("short password: %v", err)
	}
}

func TestLoginFailuresAndRateLimit(t *testing.T) {
	svc := newService(t)
	ctx := context.Background()
	svc.Setup(ctx, "admin", "a-long-password")

	if _, _, err := svc.Login(ctx, "9.9.9.9", "admin", "wrong-password"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong password: %v", err)
	}
	if _, _, err := svc.Login(ctx, "9.9.9.9", "ghost", "whatever-pass"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("unknown user must look the same: %v", err)
	}
	svc.Login(ctx, "9.9.9.9", "admin", "wrong-password")
	if _, _, err := svc.Login(ctx, "9.9.9.9", "admin", "a-long-password"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("expected rate limit even with correct password, got %v", err)
	}
	if _, _, err := svc.Login(ctx, "8.8.8.8", "admin", "a-long-password"); err != nil {
		t.Fatalf("different IP must still work: %v", err)
	}
}
```

- [ ] **Step 6: Jalankan, pastikan gagal**

Run: `go test ./internal/auth/ -run 'Setup|Login' -v`
Expected: FAIL (`undefined: NewService`)

- [ ] **Step 7: Implementasi service**

`internal/auth/service.go`:
```go
package auth

import (
	"context"
	"errors"
	"strings"
	"time"
)

var (
	ErrInvalidCredentials = errors.New("auth: invalid credentials")
	ErrRateLimited        = errors.New("auth: too many failed attempts")
	ErrInvalidInput       = errors.New("auth: invalid input")
)

const (
	minUsername = 3
	maxUsername = 64
	minPassword = 10
)

type Service struct {
	store     *Store
	limiter   *Limiter
	ttl       time.Duration
	dummyHash string // dipakai agar waktu login user tak dikenal mirip user valid
}

func NewService(store *Store, limiter *Limiter, ttl time.Duration) *Service {
	dummy, _ := HashPassword("vaultory-dummy-password")
	return &Service{store: store, limiter: limiter, ttl: ttl, dummyHash: dummy}
}

func (s *Service) TTL() time.Duration { return s.ttl }

func (s *Service) NeedsSetup(ctx context.Context) (bool, error) {
	n, err := s.store.CountUsers(ctx)
	return n == 0, err
}

func (s *Service) Setup(ctx context.Context, username, password string) (User, string, error) {
	username = strings.TrimSpace(username)
	if l := len(username); l < minUsername || l > maxUsername {
		return User{}, "", ErrInvalidInput
	}
	if len(password) < minPassword {
		return User{}, "", ErrInvalidInput
	}
	hash, err := HashPassword(password)
	if err != nil {
		return User{}, "", err
	}
	u, err := s.store.CreateFirstUser(ctx, username, hash)
	if err != nil {
		return User{}, "", err
	}
	tok, err := s.store.CreateSession(ctx, u.ID, s.ttl)
	return u, tok, err
}

func (s *Service) Login(ctx context.Context, ip, username, password string) (User, string, error) {
	if !s.limiter.Allowed(ip) {
		return User{}, "", ErrRateLimited
	}
	u, hash, err := s.store.UserByUsername(ctx, strings.TrimSpace(username))
	if errors.Is(err, ErrNotFound) {
		VerifyPassword(password, s.dummyHash)
		s.limiter.Fail(ip)
		return User{}, "", ErrInvalidCredentials
	}
	if err != nil {
		return User{}, "", err
	}
	ok, err := VerifyPassword(password, hash)
	if err != nil || !ok {
		s.limiter.Fail(ip)
		return User{}, "", ErrInvalidCredentials
	}
	s.limiter.Reset(ip)
	tok, err := s.store.CreateSession(ctx, u.ID, s.ttl)
	return u, tok, err
}

func (s *Service) Logout(ctx context.Context, token string) error {
	return s.store.DeleteSession(ctx, token)
}

func (s *Service) Authenticate(ctx context.Context, token string) (User, error) {
	return s.store.UserBySession(ctx, token)
}
```

- [ ] **Step 8: Jalankan semua test auth**

Run: `gofmt -w internal/auth && go test ./internal/auth/ -v`
Expected: PASS semua (Argon2 membuat test beberapa ratus ms; wajar)

- [ ] **Step 9: Commit**

```bash
git add internal/auth
git commit -m "feat(auth): user/session store and auth service"
```

---

### Task 7: HTTP API (envelope, middleware, handler auth, health)

**Files:**
- Create: `internal/api/envelope.go`, `internal/api/middleware.go`, `internal/api/handlers_auth.go`, `internal/api/router.go`
- Test: `internal/api/router_test.go`

- [ ] **Step 1: Dependensi**

Run: `go get github.com/go-chi/chi/v5`

- [ ] **Step 2: Test (gagal dulu)**

`internal/api/router_test.go`:
```go
package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"vaultory/internal/auth"
	"vaultory/internal/database/dbtest"
)

type testEnv struct {
	srv *httptest.Server
}

func newEnv(t *testing.T) *testEnv {
	t.Helper()
	svc := auth.NewService(auth.NewStore(dbtest.New(t)), auth.NewLimiter(5, time.Minute), time.Hour)
	srv := httptest.NewServer(NewRouter(Deps{Auth: svc, Version: "test"}))
	t.Cleanup(srv.Close)
	return &testEnv{srv: srv}
}

type resp struct {
	Code    int
	Body    map[string]any
	Cookies []*http.Cookie
}

func (e *testEnv) do(t *testing.T, method, path, body string, csrf bool, cookies ...*http.Cookie) resp {
	t.Helper()
	req, _ := http.NewRequest(method, e.srv.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if csrf {
		req.Header.Set("X-Vaultory-CSRF", "1")
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var m map[string]any
	json.Unmarshal(raw, &m)
	return resp{Code: res.StatusCode, Body: m, Cookies: res.Cookies()}
}

func sessionCookie(r resp) *http.Cookie {
	for _, c := range r.Cookies {
		if c.Name == "vaultory_session" {
			return c
		}
	}
	return nil
}

func errCode(r resp) string {
	if e, ok := r.Body["error"].(map[string]any); ok {
		s, _ := e["code"].(string)
		return s
	}
	return ""
}

func TestHealthIsPublic(t *testing.T) {
	e := newEnv(t)
	r := e.do(t, "GET", "/api/v1/health", "", false)
	if r.Code != 200 {
		t.Fatalf("code %d", r.Code)
	}
	data := r.Body["data"].(map[string]any)
	if data["status"] != "ok" || data["version"] != "test" {
		t.Fatalf("data %v", data)
	}
	if r.Body["request_id"] == "" || r.Body["request_id"] == nil {
		t.Fatal("request_id missing")
	}
}

func TestAuthStatusReportsSetupRequired(t *testing.T) {
	e := newEnv(t)
	r := e.do(t, "GET", "/api/v1/auth/status", "", false)
	if r.Body["data"].(map[string]any)["setup_required"] != true {
		t.Fatalf("body %v", r.Body)
	}
}

func TestCSRFHeaderRequiredForWrites(t *testing.T) {
	e := newEnv(t)
	r := e.do(t, "POST", "/api/v1/auth/setup", `{"username":"admin","password":"a-long-password"}`, false)
	if r.Code != 403 || errCode(r) != "csrf" {
		t.Fatalf("code %d err %q", r.Code, errCode(r))
	}
}

func TestSetupLoginMeLogoutFlow(t *testing.T) {
	e := newEnv(t)

	r := e.do(t, "POST", "/api/v1/auth/setup", `{"username":"admin","password":"a-long-password"}`, true)
	if r.Code != 200 {
		t.Fatalf("setup code %d body %v", r.Code, r.Body)
	}
	c := sessionCookie(r)
	if c == nil || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
		t.Fatalf("session cookie flags wrong: %+v", c)
	}

	if r := e.do(t, "POST", "/api/v1/auth/setup", `{"username":"x-admin","password":"a-long-password"}`, true); r.Code != 409 {
		t.Fatalf("second setup code %d", r.Code)
	}

	if r := e.do(t, "GET", "/api/v1/auth/me", "", false); r.Code != 401 {
		t.Fatalf("me without cookie: %d", r.Code)
	}
	r = e.do(t, "GET", "/api/v1/auth/me", "", false, c)
	if r.Code != 200 || r.Body["data"].(map[string]any)["username"] != "admin" {
		t.Fatalf("me: %d %v", r.Code, r.Body)
	}

	if r := e.do(t, "POST", "/api/v1/auth/logout", "", true, c); r.Code != 200 {
		t.Fatalf("logout: %d", r.Code)
	}
	if r := e.do(t, "GET", "/api/v1/auth/me", "", false, c); r.Code != 401 {
		t.Fatalf("me after logout: %d", r.Code)
	}
}

func TestLoginErrors(t *testing.T) {
	e := newEnv(t)
	e.do(t, "POST", "/api/v1/auth/setup", `{"username":"admin","password":"a-long-password"}`, true)

	if r := e.do(t, "POST", "/api/v1/auth/login", `{"username":"admin","password":"nope-nope-nope"}`, true); r.Code != 401 {
		t.Errorf("wrong password: %d", r.Code)
	}
	if r := e.do(t, "POST", "/api/v1/auth/login", `{"username":"admin","password":"a-long-password"}`, true); r.Code != 200 || sessionCookie(r) == nil {
		t.Errorf("good login: %d", r.Code)
	}
	if r := e.do(t, "POST", "/api/v1/auth/login", `{bad json`, true); r.Code != 400 {
		t.Errorf("bad json: %d", r.Code)
	}
}

func TestSetupValidationReturns422(t *testing.T) {
	e := newEnv(t)
	r := e.do(t, "POST", "/api/v1/auth/setup", `{"username":"admin","password":"short"}`, true)
	if r.Code != 422 {
		t.Fatalf("code %d", r.Code)
	}
}
```

- [ ] **Step 3: Jalankan, pastikan gagal**

Run: `go test ./internal/api/ -v`
Expected: FAIL (`undefined: NewRouter`)

- [ ] **Step 4: Implementasi envelope**

`internal/api/envelope.go`:
```go
package api

import (
	"encoding/json"
	"net/http"

	chimw "github.com/go-chi/chi/v5/middleware"
)

type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type envelope struct {
	Data      any       `json:"data"`
	Error     *apiError `json:"error"`
	RequestID string    `json:"request_id"`
}

func writeJSON(w http.ResponseWriter, r *http.Request, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(envelope{Data: data, RequestID: chimw.GetReqID(r.Context())})
}

func writeError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(envelope{
		Error:     &apiError{Code: code, Message: message},
		RequestID: chimw.GetReqID(r.Context()),
	})
}

// decodeJSON membatasi body 1 MiB dan menolak field tak dikenal.
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return false
	}
	return true
}
```

- [ ] **Step 5: Implementasi middleware**

`internal/api/middleware.go`:
```go
package api

import (
	"context"
	"net/http"
	"time"

	"vaultory/internal/auth"
)

const (
	sessionCookieName = "vaultory_session"
	csrfHeader        = "X-Vaultory-CSRF"
)

type ctxKey struct{}

// requireCSRF: metode non-aman wajib membawa header kustom (tidak bisa dikirim lintas-origin tanpa preflight).
func requireCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
		default:
			if r.Header.Get(csrfHeader) != "1" {
				writeError(w, r, http.StatusForbidden, "csrf", "missing "+csrfHeader+" header")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func requireAuth(svc *auth.Service) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := r.Cookie(sessionCookieName)
			if err != nil || c.Value == "" {
				writeError(w, r, http.StatusUnauthorized, "unauthorized", "authentication required")
				return
			}
			u, err := svc.Authenticate(r.Context(), c.Value)
			if err != nil {
				writeError(w, r, http.StatusUnauthorized, "unauthorized", "authentication required")
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, u)))
		})
	}
}

func userFrom(r *http.Request) auth.User {
	u, _ := r.Context().Value(ctxKey{}).(auth.User)
	return u
}

func isSecure(r *http.Request) bool {
	return r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
}

func setSessionCookie(w http.ResponseWriter, r *http.Request, token string, ttl time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookieName, Value: token, Path: "/",
		MaxAge: int(ttl.Seconds()), HttpOnly: true, Secure: isSecure(r), SameSite: http.SameSiteStrictMode,
	})
}

func clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookieName, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: isSecure(r), SameSite: http.SameSiteStrictMode,
	})
}
```

- [ ] **Step 6: Implementasi handler auth**

`internal/api/handlers_auth.go`:
```go
package api

import (
	"errors"
	"net"
	"net/http"

	"vaultory/internal/auth"
)

type credentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type authHandlers struct{ svc *auth.Service }

func (h authHandlers) status(w http.ResponseWriter, r *http.Request) {
	need, err := h.svc.NeedsSetup(r.Context())
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"setup_required": need})
}

func (h authHandlers) setup(w http.ResponseWriter, r *http.Request) {
	var in credentials
	if !decodeJSON(w, r, &in) {
		return
	}
	u, tok, err := h.svc.Setup(r.Context(), in.Username, in.Password)
	switch {
	case errors.Is(err, auth.ErrInvalidInput):
		writeError(w, r, http.StatusUnprocessableEntity, "validation",
			"username must be 3-64 characters and password at least 10 characters")
	case errors.Is(err, auth.ErrSetupDone):
		writeError(w, r, http.StatusConflict, "setup_done", "initial setup already completed")
	case err != nil:
		writeError(w, r, http.StatusInternalServerError, "internal", "internal error")
	default:
		setSessionCookie(w, r, tok, h.svc.TTL())
		writeJSON(w, r, http.StatusOK, u)
	}
}

func (h authHandlers) login(w http.ResponseWriter, r *http.Request) {
	var in credentials
	if !decodeJSON(w, r, &in) {
		return
	}
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		ip = r.RemoteAddr
	}
	u, tok, err := h.svc.Login(r.Context(), ip, in.Username, in.Password)
	switch {
	case errors.Is(err, auth.ErrRateLimited):
		writeError(w, r, http.StatusTooManyRequests, "rate_limited", "too many failed attempts, try again later")
	case errors.Is(err, auth.ErrInvalidCredentials):
		writeError(w, r, http.StatusUnauthorized, "invalid_credentials", "invalid username or password")
	case err != nil:
		writeError(w, r, http.StatusInternalServerError, "internal", "internal error")
	default:
		setSessionCookie(w, r, tok, h.svc.TTL())
		writeJSON(w, r, http.StatusOK, u)
	}
}

func (h authHandlers) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookieName); err == nil {
		h.svc.Logout(r.Context(), c.Value)
	}
	clearSessionCookie(w, r)
	writeJSON(w, r, http.StatusOK, map[string]any{"ok": true})
}

func (h authHandlers) me(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, r, http.StatusOK, userFrom(r))
}
```

- [ ] **Step 7: Implementasi router**

`internal/api/router.go`:
```go
package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"

	"vaultory/internal/auth"
)

type Deps struct {
	Auth    *auth.Service
	Version string
}

func NewRouter(d Deps) http.Handler {
	r := chi.NewRouter()
	r.Use(chimw.RequestID, chimw.Recoverer)

	ah := authHandlers{svc: d.Auth}
	r.Route("/api/v1", func(r chi.Router) {
		r.Use(requireCSRF)

		r.Get("/health", func(w http.ResponseWriter, req *http.Request) {
			writeJSON(w, req, http.StatusOK, map[string]any{"status": "ok", "version": d.Version})
		})

		r.Route("/auth", func(r chi.Router) {
			r.Get("/status", ah.status)
			r.Post("/setup", ah.setup)
			r.Post("/login", ah.login)
			r.Group(func(r chi.Router) {
				r.Use(requireAuth(d.Auth))
				r.Post("/logout", ah.logout)
				r.Get("/me", ah.me)
			})
		})

		// Rute terautentikasi lain didaftarkan di plan berikutnya.
		r.Group(func(r chi.Router) {
			r.Use(requireAuth(d.Auth))
		})
	})

	r.NotFound(func(w http.ResponseWriter, req *http.Request) {
		writeError(w, req, http.StatusNotFound, "not_found", "resource not found")
	})
	return r
}
```

- [ ] **Step 8: Jalankan test**

Run: `gofmt -w internal/api && go test ./internal/api/ -v`
Expected: PASS semua. Catatan: `logout` ada di grup `requireAuth`, sehingga logout tanpa sesi valid → 401 (sesuai).

- [ ] **Step 9: Commit**

```bash
git add internal/api go.mod go.sum
git commit -m "feat(api): router, envelope, csrf/auth middleware, auth handlers, health"
```

---

### Task 8: Wiring aplikasi dan main

**Files:**
- Create: `internal/app/app.go`
- Modify: `cmd/vaultory/main.go` (ganti isi sementara)

- [ ] **Step 1: Implementasi `app.go`**

`internal/app/app.go`:
```go
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"

	"vaultory/internal/api"
	"vaultory/internal/auth"
	"vaultory/internal/config"
	"vaultory/internal/database"
	"vaultory/internal/secret"
)

// Run menyiapkan semua dependensi lalu melayani HTTP sampai ctx dibatalkan.
func Run(ctx context.Context, cfg *config.Config, version string, log *slog.Logger) error {
	for _, dir := range []string{cfg.DataDir, cfg.StagingDir()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("create %s: %w", dir, err)
		}
	}

	db, err := database.Open(cfg.DBPath())
	if err != nil {
		return err
	}
	defer db.Close()
	if err := database.Migrate(db); err != nil {
		return err
	}

	key, err := secret.ResolveKey(os.Getenv("VAULTORY_MASTER_KEY"), cfg.MasterKeyFile)
	if err != nil {
		return err
	}
	if _, err := secret.NewBox(key); err != nil { // gagal cepat bila key tidak valid
		return err
	}

	authSvc := auth.NewService(auth.NewStore(db), auth.NewLimiter(5, 15*time.Minute), 12*time.Hour)

	if !cfg.IsLoopback() {
		log.Warn("listening on a non-loopback address; put Vaultory behind HTTPS (reverse proxy)", "listen", cfg.Server.Listen)
	}

	srv := &http.Server{
		Addr:              cfg.Server.Listen,
		Handler:           api.NewRouter(api.Deps{Auth: authSvc, Version: version}),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("vaultory started", "listen", cfg.Server.Listen, "version", version)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}
```

- [ ] **Step 2: Ganti `main.go`**

`cmd/vaultory/main.go`:
```go
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"vaultory/internal/app"
	"vaultory/internal/config"
)

var version = "dev"

func main() {
	configPath := flag.String("config", "", "path ke config.yaml (opsional)")
	showVersion := flag.Bool("version", false, "tampilkan versi lalu keluar")
	flag.Parse()

	if *showVersion {
		fmt.Println("vaultory", version)
		return
	}

	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))

	cfg, err := config.Load(*configPath)
	if err != nil {
		log.Error("load config", "error", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := app.Run(ctx, cfg, version, log); err != nil {
		log.Error("fatal", "error", err)
		os.Exit(1)
	}
}
```

- [ ] **Step 3: Build dan test seluruh paket**

Run: `gofmt -l . ; go vet ./... && go test ./...`
Expected: `gofmt -l` tidak mencetak apa pun; `go vet` bersih; semua test PASS.

- [ ] **Step 4: Smoke test manual**

```bash
export VAULTORY_DATA_DIR="$(mktemp -d)"
go run ./cmd/vaultory &
sleep 2
curl -s localhost:8080/api/v1/health
curl -s -X POST localhost:8080/api/v1/auth/setup -H 'Content-Type: application/json' -H 'X-Vaultory-CSRF: 1' -d '{"username":"admin","password":"a-long-password"}' -i | head -20
kill %1
ls "$VAULTORY_DATA_DIR"
```
Expected: health → `{"data":{"status":"ok","version":"dev"},"error":null,"request_id":"..."}`; setup → `200` dengan `Set-Cookie: vaultory_session=...; HttpOnly; SameSite=Strict`; direktori data berisi `master.key`, `vaultory.db`, `staging/`.

- [ ] **Step 5: Verifikasi tidak ada rahasia di DB**

Run: `go test ./... -count=1` lalu cek manual bahwa kolom `password_hash` berformat `$argon2id$...` (sudah dicakup test password).

- [ ] **Step 6: Commit**

```bash
git add cmd internal
git commit -m "feat(app): wire config, database, secrets, auth, http server with graceful shutdown"
```

---

## Self-Review (Plan 1)

- **Spec coverage:** §2 stack (config/sqlite/chi/argon2) ✔; §4 skema penuh termasuk `storage_accounts` multi-akun dan `health_checks` ✔ (diuji: 2 akun GDrive + 2 FTP bisa hidup berdampingan); §11 master key, AES-GCM, Argon2id, cookie flags, CSRF header, rate limit, loopback warning ✔; §12 envelope + `/health` + `/auth/*` ✔. Item lain (health check logic, provider, worker, dll.) sengaja ada di Plan 2–5.
- **Placeholder scan:** tidak ada TBD; semua langkah berisi kode/perintah. Satu koreksi inline di Task 2 Step 2/6 (test waktu dan file test database diberi versi final); implementer memakai versi final yang disebut.
- **Konsistensi tipe:** `auth.Store` (`CreateFirstUser`, `UserByUsername`, `CreateSession`, `UserBySession`, `DeleteSession`, `PurgeExpired`, `CountUsers`), `auth.Service` (`NeedsSetup`, `Setup`, `Login`, `Logout`, `Authenticate`, `TTL`), `ErrSetupDone/ErrNotFound/ErrInvalidInput/ErrInvalidCredentials/ErrRateLimited`, `domain.FormatTime`, `dbtest.New` dipakai konsisten di semua task.
- **Risiko yang diverifikasi saat eksekusi:** perilaku DSN pragma modernc di Windows (Task 2 Step 10 punya fallback eksplisit).
