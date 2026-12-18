# Vaultory Plan 4a — Data Layer (State Machine, Connections, Jobs, Executions, Retention) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Lapisan data dan aturan bisnis yang dibutuhkan runtime: state machine eksekusi, CRUD koneksi database (password terenkripsi), CRUD job (jadwal, retensi, destinasi multi-akun), store eksekusi/antrean persisten/artifact/status per-destination/log, kebijakan retention per destinasi, dan settings.

**Architecture:** Semua store memakai `database/sql` eksplisit, tanpa saling mengimpor kecuali yang perlu (`retention` mengimpor `executions`, `jobs`, `accounts`). Pemeriksaan lintas-tabel (mis. akun ada, koneksi ada) memakai SQL langsung agar tidak ada siklus impor. Antrean = baris `backup_executions` berstatus `queued`; klaim atomik lewat satu `UPDATE ... RETURNING`.

**Tech Stack:** Go stdlib, `github.com/robfig/cron/v3` (hanya untuk validasi ekspresi), `time/tzdata` (agar zona waktu tersedia di Windows).

**Prasyarat:** Plan 1–3 selesai.

**Spec:** `docs/superpowers/specs/2026-12-18-vaultory-backup-design.md` §4, §5, §9, §10.

**Keputusan yang ditetapkan di plan ini:**
1. Retry upload manual dan pemulihan startup memakai **eksekusi yang sama**: status `partial`/`failed`/`interrupted` → `queued`; worker yang mengklaim eksekusi yang sudah punya artifact di staging langsung masuk fase upload (tanpa dump ulang).
2. Retention selalu **melindungi objek sukses terbaru per job per destinasi** (minimal satu salinan tersisa di setiap destinasi); ini lebih konservatif daripada aturan "satu-satunya salinan di semua destinasi" pada spec §9.
3. Setiap store punya `SetClock(func() time.Time)` untuk test deterministik.

**Konvensi:** perintah dari `D:\Development\vaultory`, Git Bash.

---

## File Structure

| File | Tanggung jawab |
|---|---|
| `internal/domain/execution.go` | `Status`, `DestStatus`, `Trigger`, `CanTransition` |
| `internal/settings/settings.go` | key/value settings |
| `internal/connections/model.go`, `store.go` | koneksi database + `Target`, `ListMonitored` |
| `internal/jobs/model.go`, `validate.go`, `store.go` | job + destinasi, validasi cron/tz/files/retention |
| `internal/executions/model.go`, `store.go`, `artifacts.go`, `destinations.go`, `logs.go` | antrean, siklus hidup, artifact, status destinasi, log |
| `internal/retention/select.go`, `service.go` | pemilihan objek yang dihapus + penerapan |

---

### Task 0: State machine dan tipe eksekusi

**Files:**
- Create: `internal/domain/execution.go`
- Test: `internal/domain/execution_test.go`

- [ ] **Step 1: Test (gagal dulu)**

`internal/domain/execution_test.go`:
```go
package domain

import "testing"

func TestCanTransition(t *testing.T) {
	ok := [][2]Status{
		{StatusQueued, StatusRunning}, {StatusQueued, StatusCancelled}, {StatusQueued, StatusFailed},
		{StatusRunning, StatusSucceeded}, {StatusRunning, StatusPartial}, {StatusRunning, StatusFailed},
		{StatusRunning, StatusCancelled}, {StatusRunning, StatusInterrupted},
		{StatusPartial, StatusQueued}, {StatusFailed, StatusQueued}, {StatusInterrupted, StatusQueued},
	}
	for _, p := range ok {
		if !CanTransition(p[0], p[1]) {
			t.Errorf("%s -> %s must be allowed", p[0], p[1])
		}
	}
	bad := [][2]Status{
		{StatusSucceeded, StatusQueued}, {StatusSucceeded, StatusRunning}, {StatusCancelled, StatusQueued},
		{StatusQueued, StatusSucceeded}, {StatusQueued, StatusPartial}, {StatusRunning, StatusQueued},
		{StatusFailed, StatusRunning}, {StatusPartial, StatusSucceeded},
	}
	for _, p := range bad {
		if CanTransition(p[0], p[1]) {
			t.Errorf("%s -> %s must be rejected", p[0], p[1])
		}
	}
}

func TestTerminalAndValid(t *testing.T) {
	for _, s := range []Status{StatusSucceeded, StatusPartial, StatusFailed, StatusCancelled, StatusInterrupted} {
		if !s.Terminal() {
			t.Errorf("%s must be terminal", s)
		}
	}
	for _, s := range []Status{StatusQueued, StatusRunning} {
		if s.Terminal() {
			t.Errorf("%s must not be terminal", s)
		}
	}
	if !StatusQueued.Valid() || Status("weird").Valid() {
		t.Error("Valid wrong")
	}
	if !TriggerManual.Valid() || Trigger("x").Valid() {
		t.Error("Trigger.Valid wrong")
	}
}
```

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/domain/ -run 'CanTransition|Terminal' -v`
Expected: FAIL (`undefined: Status`)

- [ ] **Step 3: Implementasi**

`internal/domain/execution.go`:
```go
package domain

type Status string

const (
	StatusQueued      Status = "queued"
	StatusRunning     Status = "running"
	StatusSucceeded   Status = "succeeded"
	StatusPartial     Status = "partial"
	StatusFailed      Status = "failed"
	StatusCancelled   Status = "cancelled"
	StatusInterrupted Status = "interrupted"
)

func (s Status) Valid() bool {
	switch s {
	case StatusQueued, StatusRunning, StatusSucceeded, StatusPartial, StatusFailed, StatusCancelled, StatusInterrupted:
		return true
	}
	return false
}

// Terminal: eksekusi tidak akan berjalan lagi kecuali di-requeue (retry upload).
func (s Status) Terminal() bool { return s.Valid() && s != StatusQueued && s != StatusRunning }

// Transisi valid. partial/failed/interrupted → queued dipakai untuk retry upload (artifact di staging dipakai ulang).
var allowed = map[Status][]Status{
	StatusQueued:      {StatusRunning, StatusCancelled, StatusFailed},
	StatusRunning:     {StatusSucceeded, StatusPartial, StatusFailed, StatusCancelled, StatusInterrupted},
	StatusPartial:     {StatusQueued},
	StatusFailed:      {StatusQueued},
	StatusInterrupted: {StatusQueued},
}

func CanTransition(from, to Status) bool {
	for _, s := range allowed[from] {
		if s == to {
			return true
		}
	}
	return false
}

type Trigger string

const (
	TriggerManual   Trigger = "manual"
	TriggerSchedule Trigger = "schedule"
	TriggerRetry    Trigger = "retry"
)

func (t Trigger) Valid() bool {
	return t == TriggerManual || t == TriggerSchedule || t == TriggerRetry
}

type DestStatus string

const (
	DestPending   DestStatus = "pending"
	DestUploading DestStatus = "uploading"
	DestSucceeded DestStatus = "succeeded"
	DestFailed    DestStatus = "failed"
	DestSkipped   DestStatus = "skipped"
)
```

- [ ] **Step 4: Jalankan test, commit**

Run: `gofmt -w internal/domain && go test ./internal/domain/ -v`
Expected: PASS

```bash
git add internal/domain
git commit -m "feat(domain): execution status state machine, triggers, destination statuses"
```

---

### Task 1: Settings

**Files:**
- Create: `internal/settings/settings.go`
- Test: `internal/settings/settings_test.go`

- [ ] **Step 1: Test (gagal dulu)**

`internal/settings/settings_test.go`:
```go
package settings

import (
	"context"
	"testing"

	"vaultory/internal/database/dbtest"
)

func TestGetSetDefault(t *testing.T) {
	s := New(dbtest.New(t))
	ctx := context.Background()
	if got, _ := s.Get(ctx, "missed_run_policy", "run_once"); got != "run_once" {
		t.Fatalf("default = %q", got)
	}
	if err := s.Set(ctx, "missed_run_policy", "skip"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, "missed_run_policy", "run_once"); got != "skip" {
		t.Fatalf("after set = %q", got)
	}
	if err := s.Set(ctx, "missed_run_policy", "run_once"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, "missed_run_policy", "skip"); got != "run_once" {
		t.Fatalf("overwrite = %q", got)
	}
}
```

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/settings/ -v`
Expected: FAIL (`undefined: New`)

- [ ] **Step 3: Implementasi**

`internal/settings/settings.go`:
```go
// Package settings menyimpan pengaturan aplikasi sederhana (key/value) di SQLite.
package settings

import (
	"context"
	"database/sql"
	"errors"
)

const (
	KeyMissedRunPolicy = "missed_run_policy" // "run_once" (default) | "skip"
	KeyTimezone        = "default_timezone"
)

type Store struct{ db *sql.DB }

func New(db *sql.DB) *Store { return &Store{db: db} }

func (s *Store) Get(ctx context.Context, key, def string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return def, nil
	}
	return v, err
}

func (s *Store) Set(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO settings(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}
```

- [ ] **Step 4: Jalankan test, commit**

Run: `gofmt -w internal/settings && go test ./internal/settings/ -v`
Expected: PASS

```bash
git add internal/settings
git commit -m "feat(settings): key/value settings store"
```

---

### Task 2: Koneksi database (CRUD, password terenkripsi)

**Files:**
- Create: `internal/connections/model.go`, `internal/connections/store.go`
- Test: `internal/connections/store_test.go`

- [ ] **Step 1: Test (gagal dulu)**

`internal/connections/store_test.go`:
```go
package connections

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"vaultory/internal/database/dbtest"
	"vaultory/internal/domain"
	"vaultory/internal/secret"
)

func newStore(t *testing.T) (*Store, *sql.DB) {
	t.Helper()
	db := dbtest.New(t)
	box, _ := secret.NewBox(bytes.Repeat([]byte{3}, 32))
	return NewStore(db, box), db
}

func pgInput(name string) Input {
	return Input{Name: name, Type: domain.Postgres, Host: "db.local", Username: "backup", Password: "s3cret", Database: "appdb"}
}

func TestCreateAppliesDefaultsAndEncryptsPassword(t *testing.T) {
	s, db := newStore(t)
	c, err := s.Create(context.Background(), pgInput("prod-pg"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Port != 5432 || c.TLSMode != "disable" || !c.HealthEnabled || c.HealthIntervalSeconds != 300 {
		t.Fatalf("defaults wrong: %+v", c)
	}
	var enc string
	db.QueryRow(`SELECT password_enc FROM database_connections`).Scan(&enc)
	if !strings.HasPrefix(enc, "v1:") || strings.Contains(enc, "s3cret") {
		t.Fatalf("password not encrypted: %q", enc)
	}
	my := pgInput("prod-my")
	my.Type = domain.MySQL
	c2, _ := s.Create(context.Background(), my)
	if c2.Port != 3306 {
		t.Fatalf("mysql default port = %d", c2.Port)
	}
}

func TestValidation(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	mut := map[string]func(*Input){
		"blank name":     func(i *Input) { i.Name = "  " },
		"bad type":       func(i *Input) { i.Type = "oracle" },
		"no host":        func(i *Input) { i.Host = "" },
		"host dash":      func(i *Input) { i.Host = "-x" },
		"bad port":       func(i *Input) { i.Port = 70000 },
		"no user":        func(i *Input) { i.Username = "" },
		"no database":    func(i *Input) { i.Database = "" },
		"db dash":        func(i *Input) { i.Database = "-x" },
		"bad tls":        func(i *Input) { i.TLSMode = "maybe" },
		"short interval": func(i *Input) { i.HealthIntervalSeconds = 5 },
		"no password":    func(i *Input) { i.Password = "" },
		"newline in pw":  func(i *Input) { i.Password = "a\nb" },
	}
	for name, m := range mut {
		in := pgInput("x")
		m(&in)
		_, err := s.Create(ctx, in)
		var v *ValidationError
		if !errors.As(err, &v) {
			t.Errorf("%s: want ValidationError, got %v", name, err)
		}
	}
}

func TestDuplicateNameAndUpdateKeepsPassword(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	c, _ := s.Create(ctx, pgInput("a"))
	if _, err := s.Create(ctx, pgInput("a")); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("want ErrNameTaken, got %v", err)
	}
	in := pgInput("a2")
	in.Password = "" // tidak diubah
	in.Host = "other.local"
	upd, err := s.Update(ctx, c.ID, in)
	if err != nil || upd.Host != "other.local" || upd.Name != "a2" {
		t.Fatalf("update: %+v %v", upd, err)
	}
	tg, err := s.Target(ctx, c.ID)
	if err != nil || tg.Password != "s3cret" || tg.Host != "other.local" || tg.Type != domain.Postgres {
		t.Fatalf("target: %+v %v", tg, err)
	}
	if _, err := s.Update(ctx, "missing", in); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestPublicHidesPassword(t *testing.T) {
	s, _ := newStore(t)
	c, _ := s.Create(context.Background(), pgInput("a"))
	p := c.Public()
	if !p.PasswordSet {
		t.Fatal("password_set must be true")
	}
}

func TestDeleteBlockedByJob(t *testing.T) {
	s, db := newStore(t)
	ctx := context.Background()
	c, _ := s.Create(ctx, pgInput("a"))
	db.Exec(`INSERT INTO backup_jobs(id,name,job_type,connection_id,created_at,updated_at) VALUES('j','Nightly DB','database',?,'x','x')`, c.ID)
	err := s.Delete(ctx, c.ID)
	var inUse *InUseError
	if !errors.As(err, &inUse) || inUse.Jobs[0] != "Nightly DB" {
		t.Fatalf("want InUseError, got %v", err)
	}
	db.Exec(`DELETE FROM backup_jobs`)
	if err := s.Delete(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
}

func TestListMonitored(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	a, _ := s.Create(ctx, pgInput("a"))
	off := pgInput("b")
	f := false
	off.HealthEnabled = &f
	s.Create(ctx, off)
	list, err := s.ListMonitored(ctx)
	if err != nil || len(list) != 1 || list[0].ID != a.ID || list[0].Interval != 300*time.Second || list[0].Target.Password != "s3cret" {
		t.Fatalf("monitored = %+v err=%v", list, err)
	}
}

func TestTargetFromInput(t *testing.T) {
	in := pgInput("x")
	in.Port = 6543
	tg := TargetFromInput(in)
	if tg.Port != 6543 || tg.Database != "appdb" || tg.Password != "s3cret" {
		t.Fatalf("%+v", tg)
	}
}
```

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/connections/ -v`
Expected: FAIL (`undefined: NewStore`)

- [ ] **Step 3: Implementasi model**

`internal/connections/model.go`:
```go
// Package connections mengelola profil koneksi database (PostgreSQL/MySQL/MariaDB).
package connections

import (
	"strings"
	"time"

	"vaultory/internal/domain"
)

type Connection struct {
	ID                    string
	Name                  string
	Type                  domain.DBType
	Host                  string
	Port                  int
	Username              string
	Password              string // terdekripsi; jangan di-serialize ke klien
	Database              string
	TLSMode               string
	ToolDir               string
	HealthEnabled         bool
	HealthIntervalSeconds int
	CreatedAt             time.Time
	UpdatedAt             time.Time
}

// Input adalah payload create/update. Pada update, Password kosong = tidak diubah.
type Input struct {
	Name                  string        `json:"name"`
	Type                  domain.DBType `json:"db_type"`
	Host                  string        `json:"host"`
	Port                  int           `json:"port"`
	Username              string        `json:"username"`
	Password              string        `json:"password"`
	Database              string        `json:"database_name"`
	TLSMode               string        `json:"tls_mode"`
	ToolDir               string        `json:"tool_dir"`
	HealthEnabled         *bool         `json:"health_enabled"`
	HealthIntervalSeconds int           `json:"health_interval_seconds"`
}

type Public struct {
	ID                    string        `json:"id"`
	Name                  string        `json:"name"`
	Type                  domain.DBType `json:"db_type"`
	Host                  string        `json:"host"`
	Port                  int           `json:"port"`
	Username              string        `json:"username"`
	PasswordSet           bool          `json:"password_set"`
	Database              string        `json:"database_name"`
	TLSMode               string        `json:"tls_mode"`
	ToolDir               string        `json:"tool_dir"`
	HealthEnabled         bool          `json:"health_enabled"`
	HealthIntervalSeconds int           `json:"health_interval_seconds"`
	CreatedAt             time.Time     `json:"created_at"`
	UpdatedAt             time.Time     `json:"updated_at"`
}

func (c Connection) Public() Public {
	return Public{ID: c.ID, Name: c.Name, Type: c.Type, Host: c.Host, Port: c.Port, Username: c.Username,
		PasswordSet: c.Password != "", Database: c.Database, TLSMode: c.TLSMode, ToolDir: c.ToolDir,
		HealthEnabled: c.HealthEnabled, HealthIntervalSeconds: c.HealthIntervalSeconds,
		CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt}
}

func (c Connection) Target() domain.DBTarget {
	return domain.DBTarget{Type: c.Type, Host: c.Host, Port: c.Port, User: c.Username, Password: c.Password,
		Database: c.Database, TLSMode: c.TLSMode, ToolDir: c.ToolDir}
}

// TargetFromInput membangun target dari payload yang belum disimpan (untuk "test koneksi").
func TargetFromInput(in Input) domain.DBTarget {
	return domain.DBTarget{Type: in.Type, Host: in.Host, Port: in.Port, User: in.Username, Password: in.Password,
		Database: in.Database, TLSMode: in.TLSMode, ToolDir: in.ToolDir}
}

// Monitored dipakai health monitor.
type Monitored struct {
	ID       string
	Name     string
	Target   domain.DBTarget
	Interval time.Duration
}

type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return e.Msg }

type InUseError struct{ Jobs []string }

func (e *InUseError) Error() string { return "connection is used by: " + strings.Join(e.Jobs, ", ") }
```

- [ ] **Step 4: Implementasi store**

`internal/connections/store.go`:
```go
package connections

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"vaultory/internal/domain"
	"vaultory/internal/secret"
)

var (
	ErrNotFound  = errors.New("connections: not found")
	ErrNameTaken = errors.New("connections: name already in use")
)

type Store struct {
	db  *sql.DB
	box *secret.Box
	now func() time.Time
}

func NewStore(db *sql.DB, box *secret.Box) *Store { return &Store{db: db, box: box, now: time.Now} }

func (s *Store) SetClock(f func() time.Time) { s.now = f }

// normalize menerapkan default dan memvalidasi. requirePassword true saat create.
func normalize(in *Input, requirePassword bool) error {
	in.Name = strings.TrimSpace(in.Name)
	if l := len(in.Name); l < 1 || l > 64 {
		return &ValidationError{"name must be 1-64 characters"}
	}
	if !in.Type.Valid() {
		return &ValidationError{"db_type must be postgres, mysql or mariadb"}
	}
	if in.Port == 0 {
		if in.Type == domain.Postgres {
			in.Port = 5432
		} else {
			in.Port = 3306
		}
	}
	if in.Port < 1 || in.Port > 65535 {
		return &ValidationError{"port must be between 1 and 65535"}
	}
	for field, v := range map[string]string{"host": in.Host, "username": in.Username, "database_name": in.Database} {
		if strings.TrimSpace(v) == "" {
			return &ValidationError{field + " is required"}
		}
		if strings.HasPrefix(v, "-") || strings.ContainsAny(v, "\x00\r\n") {
			return &ValidationError{field + " contains invalid characters"}
		}
	}
	if requirePassword && in.Password == "" {
		return &ValidationError{"password is required"}
	}
	if strings.ContainsAny(in.Password, "\x00\r\n") {
		return &ValidationError{"password contains invalid characters"}
	}
	switch in.TLSMode {
	case "":
		in.TLSMode = "disable"
	case "disable", "require", "verify-full":
	default:
		return &ValidationError{"tls_mode must be disable, require or verify-full"}
	}
	if in.HealthIntervalSeconds == 0 {
		in.HealthIntervalSeconds = 300
	}
	if in.HealthIntervalSeconds < 30 {
		return &ValidationError{"health_interval_seconds must be at least 30"}
	}
	return nil
}

const cols = `id, name, db_type, host, port, username, password_enc, database_name, tls_mode, tool_dir,
	health_enabled, health_interval_seconds, created_at, updated_at`

func (s *Store) scan(row interface{ Scan(...any) error }) (Connection, error) {
	var c Connection
	var typ, enc, created, updated string
	var he int
	if err := row.Scan(&c.ID, &c.Name, &typ, &c.Host, &c.Port, &c.Username, &enc, &c.Database, &c.TLSMode,
		&c.ToolDir, &he, &c.HealthIntervalSeconds, &created, &updated); err != nil {
		return Connection{}, err
	}
	c.Type = domain.DBType(typ)
	c.HealthEnabled = he == 1
	pw, err := s.box.Decrypt(enc)
	if err != nil {
		return Connection{}, err
	}
	c.Password = string(pw)
	c.CreatedAt, _ = domain.ParseTime(created)
	c.UpdatedAt, _ = domain.ParseTime(updated)
	return c, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func (s *Store) Create(ctx context.Context, in Input) (Connection, error) {
	if err := normalize(&in, true); err != nil {
		return Connection{}, err
	}
	enc, err := s.box.Encrypt([]byte(in.Password))
	if err != nil {
		return Connection{}, err
	}
	enabled := in.HealthEnabled == nil || *in.HealthEnabled
	id := uuid.NewString()
	now := domain.FormatTime(s.now())
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO database_connections(id,name,db_type,host,port,username,password_enc,database_name,tls_mode,tool_dir,
		 health_enabled,health_interval_seconds,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		id, in.Name, string(in.Type), in.Host, in.Port, in.Username, enc, in.Database, in.TLSMode, in.ToolDir,
		boolInt(enabled), in.HealthIntervalSeconds, now, now)
	if isUnique(err) {
		return Connection{}, ErrNameTaken
	}
	if err != nil {
		return Connection{}, err
	}
	return s.Get(ctx, id)
}

func (s *Store) Get(ctx context.Context, id string) (Connection, error) {
	c, err := s.scan(s.db.QueryRowContext(ctx, `SELECT `+cols+` FROM database_connections WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Connection{}, ErrNotFound
	}
	return c, err
}

func (s *Store) List(ctx context.Context) ([]Connection, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+cols+` FROM database_connections ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Connection
	for rows.Next() {
		c, err := s.scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Update: Password kosong mempertahankan password lama.
func (s *Store) Update(ctx context.Context, id string, in Input) (Connection, error) {
	cur, err := s.Get(ctx, id)
	if err != nil {
		return Connection{}, err
	}
	if err := normalize(&in, false); err != nil {
		return Connection{}, err
	}
	pw := in.Password
	if pw == "" {
		pw = cur.Password
	}
	enc, err := s.box.Encrypt([]byte(pw))
	if err != nil {
		return Connection{}, err
	}
	enabled := cur.HealthEnabled
	if in.HealthEnabled != nil {
		enabled = *in.HealthEnabled
	}
	_, err = s.db.ExecContext(ctx,
		`UPDATE database_connections SET name=?, db_type=?, host=?, port=?, username=?, password_enc=?, database_name=?,
		 tls_mode=?, tool_dir=?, health_enabled=?, health_interval_seconds=?, updated_at=? WHERE id=?`,
		in.Name, string(in.Type), in.Host, in.Port, in.Username, enc, in.Database, in.TLSMode, in.ToolDir,
		boolInt(enabled), in.HealthIntervalSeconds, domain.FormatTime(s.now()), id)
	if isUnique(err) {
		return Connection{}, ErrNameTaken
	}
	if err != nil {
		return Connection{}, err
	}
	return s.Get(ctx, id)
}

func (s *Store) Delete(ctx context.Context, id string) error {
	rows, err := s.db.QueryContext(ctx, `SELECT name FROM backup_jobs WHERE connection_id = ? ORDER BY name`, id)
	if err != nil {
		return err
	}
	var jobs []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return err
		}
		jobs = append(jobs, n)
	}
	rows.Close()
	if len(jobs) > 0 {
		return &InUseError{Jobs: jobs}
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM database_connections WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Target mengembalikan kredensial terdekripsi untuk dipakai dump/health (hanya di memori).
func (s *Store) Target(ctx context.Context, id string) (domain.DBTarget, error) {
	c, err := s.Get(ctx, id)
	if err != nil {
		return domain.DBTarget{}, err
	}
	return c.Target(), nil
}

// ListMonitored mengembalikan koneksi dengan health check aktif.
func (s *Store) ListMonitored(ctx context.Context) ([]Monitored, error) {
	all, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	var out []Monitored
	for _, c := range all {
		if c.HealthEnabled {
			out = append(out, Monitored{ID: c.ID, Name: c.Name, Target: c.Target(),
				Interval: time.Duration(c.HealthIntervalSeconds) * time.Second})
		}
	}
	return out, nil
}
```

- [ ] **Step 5: Jalankan test, commit**

Run: `gofmt -w internal/connections && go test ./internal/connections/ -v`
Expected: PASS semua

```bash
git add internal/connections
git commit -m "feat(connections): database connection store with encrypted passwords and validation"
```

---

### Task 3: Job (validasi, CRUD, destinasi multi-akun)

**Files:**
- Create: `internal/jobs/model.go`, `internal/jobs/validate.go`, `internal/jobs/store.go`
- Test: `internal/jobs/store_test.go`

- [ ] **Step 1: Dependensi**

Run: `go get github.com/robfig/cron/v3`

- [ ] **Step 2: Test (gagal dulu)**

`internal/jobs/store_test.go`:
```go
package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"

	"vaultory/internal/database/dbtest"
)

func seed(t *testing.T, db *sql.DB) (connID, acc1, acc2 string) {
	t.Helper()
	db.Exec(`INSERT INTO database_connections(id,name,db_type,host,port,username,password_enc,database_name,created_at,updated_at)
		VALUES('c1','pg','postgres','h',5432,'u','enc','d','x','x')`)
	for _, a := range [][2]string{{"a1", "gdrive-1"}, {"a2", "gdrive-2"}} {
		db.Exec(`INSERT INTO storage_accounts(id,name,provider,created_at,updated_at) VALUES(?,?, 'gdrive','x','x')`, a[0], a[1])
	}
	return "c1", "a1", "a2"
}

func dbInput(conn, acc string) Input {
	return Input{Name: "Nightly PG", Type: TypeDatabase, ConnectionID: conn,
		Destinations: []Destination{{AccountID: acc, RemoteDir: "pg"}}}
}

func TestCreateDatabaseJobWithDefaults(t *testing.T) {
	db := dbtest.New(t)
	conn, a1, _ := seed(t, db)
	s := NewStore(db)
	j, err := s.Create(context.Background(), dbInput(conn, a1))
	if err != nil {
		t.Fatal(err)
	}
	if j.ZipLevel != 6 || j.Timezone != "UTC" || !j.Enabled || j.ScheduleCron != "" || j.AllowOverlap {
		t.Fatalf("defaults wrong: %+v", j)
	}
	if len(j.Destinations) != 1 || j.Destinations[0].AccountID != a1 || j.Destinations[0].RemoteDir != "pg" {
		t.Fatalf("destinations: %+v", j.Destinations)
	}
}

func TestDifferentJobsUseDifferentAccountsOfSameProvider(t *testing.T) {
	db := dbtest.New(t)
	conn, a1, a2 := seed(t, db)
	s := NewStore(db)
	ctx := context.Background()
	jobA, _ := s.Create(ctx, dbInput(conn, a1))
	in := dbInput(conn, a2)
	in.Name = "Nightly B"
	jobB, err := s.Create(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	gotA, _ := s.Get(ctx, jobA.ID)
	gotB, _ := s.Get(ctx, jobB.ID)
	if gotA.Destinations[0].AccountID != a1 || gotB.Destinations[0].AccountID != a2 {
		t.Fatalf("accounts crossed: %+v / %+v", gotA.Destinations, gotB.Destinations)
	}
}

func TestMultipleDestinationsPerJob(t *testing.T) {
	db := dbtest.New(t)
	conn, a1, a2 := seed(t, db)
	in := dbInput(conn, a1)
	in.Destinations = append(in.Destinations, Destination{AccountID: a2})
	j, err := NewStore(db).Create(context.Background(), in)
	if err != nil || len(j.Destinations) != 2 {
		t.Fatalf("%+v %v", j, err)
	}
}

func TestFilesJob(t *testing.T) {
	db := dbtest.New(t)
	_, a1, _ := seed(t, db)
	s := NewStore(db)
	in := Input{Name: "Docs", Type: TypeFiles, FilesConfig: json.RawMessage(`{"paths":["/var/www"]}`),
		Destinations: []Destination{{AccountID: a1}}}
	j, err := s.Create(context.Background(), in)
	if err != nil || j.ConnectionID != "" || string(j.FilesConfig) != `{"paths":["/var/www"]}` {
		t.Fatalf("%+v %v", j, err)
	}
}

func TestValidationFailures(t *testing.T) {
	db := dbtest.New(t)
	conn, a1, _ := seed(t, db)
	s := NewStore(db)
	zero, five := 0, 5
	cases := map[string]func(*Input){
		"blank name":          func(i *Input) { i.Name = " " },
		"bad type":            func(i *Input) { i.Type = "x" },
		"db job no conn":      func(i *Input) { i.ConnectionID = "" },
		"unknown connection":  func(i *Input) { i.ConnectionID = "nope" },
		"files job no config": func(i *Input) { i.Type = TypeFiles; i.ConnectionID = ""; i.FilesConfig = nil },
		"files bad config":    func(i *Input) { i.Type = TypeFiles; i.ConnectionID = ""; i.FilesConfig = json.RawMessage(`{"paths":["rel"]}`) },
		"no destinations":     func(i *Input) { i.Destinations = nil },
		"unknown account":     func(i *Input) { i.Destinations = []Destination{{AccountID: "nope"}} },
		"duplicate account":   func(i *Input) { i.Destinations = []Destination{{AccountID: a1}, {AccountID: a1}} },
		"traversal remote":    func(i *Input) { i.Destinations = []Destination{{AccountID: a1, RemoteDir: "../x"}} },
		"bad cron":            func(i *Input) { i.ScheduleCron = "not a cron" },
		"bad timezone":        func(i *Input) { i.Timezone = "Mars/Base" },
		"zip level":           func(i *Input) { l := 10; i.ZipLevel = &l },
		"keep last zero":      func(i *Input) { i.RetentionKeepLast = &zero },
		"keep days zero":      func(i *Input) { i.RetentionKeepDays = &zero },
	}
	_ = five
	for name, mut := range cases {
		in := dbInput(conn, a1)
		mut(&in)
		_, err := s.Create(context.Background(), in)
		var v *ValidationError
		if !errors.As(err, &v) {
			t.Errorf("%s: want ValidationError, got %v", name, err)
		}
	}
}

func TestScheduleAndRetentionAccepted(t *testing.T) {
	db := dbtest.New(t)
	conn, a1, _ := seed(t, db)
	in := dbInput(conn, a1)
	in.ScheduleCron = "0 23 * * *"
	in.Timezone = "Asia/Jakarta"
	kl, kd := 7, 30
	in.RetentionKeepLast, in.RetentionKeepDays = &kl, &kd
	j, err := NewStore(db).Create(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if j.ScheduleCron != "0 23 * * *" || j.Timezone != "Asia/Jakarta" || *j.RetentionKeepLast != 7 || *j.RetentionKeepDays != 30 {
		t.Fatalf("%+v", j)
	}
	in2 := dbInput(conn, a1)
	in2.Name = "macro"
	in2.ScheduleCron = "@daily"
	if _, err := NewStore(db).Create(context.Background(), in2); err != nil {
		t.Fatalf("descriptor schedule must be accepted: %v", err)
	}
}

func TestUpdateReplacesDestinations(t *testing.T) {
	db := dbtest.New(t)
	conn, a1, a2 := seed(t, db)
	s := NewStore(db)
	ctx := context.Background()
	j, _ := s.Create(ctx, dbInput(conn, a1))
	in := dbInput(conn, a2)
	in.Name = "Renamed"
	upd, err := s.Update(ctx, j.ID, in)
	if err != nil || upd.Name != "Renamed" || len(upd.Destinations) != 1 || upd.Destinations[0].AccountID != a2 {
		t.Fatalf("%+v %v", upd, err)
	}
	if _, err := s.Update(ctx, "missing", in); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestDuplicateName(t *testing.T) {
	db := dbtest.New(t)
	conn, a1, _ := seed(t, db)
	s := NewStore(db)
	s.Create(context.Background(), dbInput(conn, a1))
	if _, err := s.Create(context.Background(), dbInput(conn, a1)); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("want ErrNameTaken, got %v", err)
	}
}

func TestListAndListScheduled(t *testing.T) {
	db := dbtest.New(t)
	conn, a1, _ := seed(t, db)
	s := NewStore(db)
	ctx := context.Background()
	manual, _ := s.Create(ctx, dbInput(conn, a1))
	sched := dbInput(conn, a1)
	sched.Name = "Scheduled"
	sched.ScheduleCron = "0 2 * * *"
	s.Create(ctx, sched)
	off := dbInput(conn, a1)
	off.Name = "Off"
	off.ScheduleCron = "0 3 * * *"
	f := false
	off.Enabled = &f
	s.Create(ctx, off)

	all, _ := s.List(ctx)
	if len(all) != 3 || len(all[0].Destinations) != 1 {
		t.Fatalf("list = %d", len(all))
	}
	scheduled, err := s.ListScheduled(ctx)
	if err != nil || len(scheduled) != 1 || scheduled[0].Name != "Scheduled" {
		t.Fatalf("scheduled = %+v %v", scheduled, err)
	}
	_ = manual
}

func TestDeleteBlockedWhileExecutionActive(t *testing.T) {
	db := dbtest.New(t)
	conn, a1, _ := seed(t, db)
	s := NewStore(db)
	ctx := context.Background()
	j, _ := s.Create(ctx, dbInput(conn, a1))
	db.Exec(`INSERT INTO backup_executions(id,job_id,trigger_type,status,queued_at) VALUES('e1',?, 'manual','running','x')`, j.ID)
	if err := s.Delete(ctx, j.ID); !errors.Is(err, ErrBusy) {
		t.Fatalf("want ErrBusy, got %v", err)
	}
	db.Exec(`UPDATE backup_executions SET status='succeeded'`)
	if err := s.Delete(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, j.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestOnChangeCallback(t *testing.T) {
	db := dbtest.New(t)
	conn, a1, _ := seed(t, db)
	s := NewStore(db)
	n := 0
	s.OnChange = func() { n++ }
	ctx := context.Background()
	j, _ := s.Create(ctx, dbInput(conn, a1))
	s.Update(ctx, j.ID, dbInput(conn, a1))
	s.Delete(ctx, j.ID)
	if n != 3 {
		t.Fatalf("OnChange called %d times, want 3", n)
	}
}
```

- [ ] **Step 3: Jalankan, pastikan gagal**

Run: `go test ./internal/jobs/ -v`
Expected: FAIL (`undefined: NewStore`)

- [ ] **Step 4: Implementasi model**

`internal/jobs/model.go`:
```go
// Package jobs mengelola definisi job backup (sumber, jadwal, retensi, destinasi).
package jobs

import (
	"encoding/json"
	"time"
)

type Type string

const (
	TypeDatabase Type = "database"
	TypeFiles    Type = "files"
)

type Destination struct {
	AccountID string `json:"account_id"`
	RemoteDir string `json:"remote_dir"`
}

type Job struct {
	ID                string          `json:"id"`
	Name              string          `json:"name"`
	Description       string          `json:"description"`
	Type              Type            `json:"job_type"`
	ConnectionID      string          `json:"connection_id,omitempty"`
	FilesConfig       json.RawMessage `json:"files_config,omitempty"`
	ZipLevel          int             `json:"zip_level"`
	ScheduleCron      string          `json:"schedule_cron"`
	Timezone          string          `json:"timezone"`
	AllowOverlap      bool            `json:"allow_overlap"`
	RetentionKeepLast *int            `json:"retention_keep_last"`
	RetentionKeepDays *int            `json:"retention_keep_days"`
	Enabled           bool            `json:"enabled"`
	Destinations      []Destination   `json:"destinations"`
	CreatedAt         time.Time       `json:"created_at"`
	UpdatedAt         time.Time       `json:"updated_at"`
}

type Input struct {
	Name              string          `json:"name"`
	Description       string          `json:"description"`
	Type              Type            `json:"job_type"`
	ConnectionID      string          `json:"connection_id"`
	FilesConfig       json.RawMessage `json:"files_config"`
	ZipLevel          *int            `json:"zip_level"`
	ScheduleCron      string          `json:"schedule_cron"`
	Timezone          string          `json:"timezone"`
	AllowOverlap      bool            `json:"allow_overlap"`
	RetentionKeepLast *int            `json:"retention_keep_last"`
	RetentionKeepDays *int            `json:"retention_keep_days"`
	Enabled           *bool           `json:"enabled"`
	Destinations      []Destination   `json:"destinations"`
}

type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return e.Msg }
```

- [ ] **Step 5: Implementasi validasi**

`internal/jobs/validate.go`:
```go
package jobs

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
	_ "time/tzdata" // zona waktu tersedia juga di Windows/minimal container

	"github.com/robfig/cron/v3"

	"vaultory/internal/backup/files"
	"vaultory/internal/storage"
)

func bad(format string, a ...any) error { return &ValidationError{Msg: fmt.Sprintf(format, a...)} }

// ValidateCron menerima ekspresi 5-field standar dan descriptor (@daily, @every 1h, ...).
func ValidateCron(expr string) error {
	if _, err := cron.ParseStandard(expr); err != nil {
		return bad("schedule_cron is invalid: %v", err)
	}
	return nil
}

// normalize menerapkan default dan memvalidasi tanpa menyentuh DB.
func normalize(in *Input) error {
	in.Name = strings.TrimSpace(in.Name)
	if l := len(in.Name); l < 1 || l > 100 {
		return bad("name must be 1-100 characters")
	}
	switch in.Type {
	case TypeDatabase:
		if in.ConnectionID == "" {
			return bad("connection_id is required for database jobs")
		}
		in.FilesConfig = nil
	case TypeFiles:
		if len(in.FilesConfig) == 0 {
			return bad("files_config is required for files jobs")
		}
		if _, err := files.ParseConfig(string(in.FilesConfig)); err != nil {
			return bad("%v", err)
		}
		in.ConnectionID = ""
	default:
		return bad("job_type must be database or files")
	}
	if in.ZipLevel == nil {
		six := 6
		in.ZipLevel = &six
	}
	if *in.ZipLevel < 0 || *in.ZipLevel > 9 {
		return bad("zip_level must be between 0 and 9")
	}
	if in.Timezone == "" {
		in.Timezone = "UTC"
	}
	if _, err := time.LoadLocation(in.Timezone); err != nil {
		return bad("unknown timezone %q", in.Timezone)
	}
	in.ScheduleCron = strings.TrimSpace(in.ScheduleCron)
	if in.ScheduleCron != "" {
		if err := ValidateCron(in.ScheduleCron); err != nil {
			return err
		}
	}
	if in.RetentionKeepLast != nil && *in.RetentionKeepLast < 1 {
		return bad("retention_keep_last must be at least 1")
	}
	if in.RetentionKeepDays != nil && *in.RetentionKeepDays < 1 {
		return bad("retention_keep_days must be at least 1")
	}
	if len(in.Destinations) == 0 {
		return bad("at least one destination is required")
	}
	seen := map[string]bool{}
	for i := range in.Destinations {
		d := &in.Destinations[i]
		if d.AccountID == "" {
			return bad("destination account_id is required")
		}
		if seen[d.AccountID] {
			return bad("the same storage account cannot be used twice in one job")
		}
		seen[d.AccountID] = true
		dir, err := storage.CleanPrefix(d.RemoteDir)
		if err != nil {
			return bad("destination remote_dir is invalid: %v", err)
		}
		d.RemoteDir = dir
	}
	return nil
}

type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// checkReferences memastikan koneksi dan akun yang dirujuk benar-benar ada.
func checkReferences(ctx context.Context, q querier, in Input) error {
	var n int
	if in.Type == TypeDatabase {
		if err := q.QueryRowContext(ctx, `SELECT count(*) FROM database_connections WHERE id = ?`, in.ConnectionID).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return bad("connection not found")
		}
	}
	for _, d := range in.Destinations {
		if err := q.QueryRowContext(ctx, `SELECT count(*) FROM storage_accounts WHERE id = ?`, d.AccountID).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return bad("storage account %q not found", d.AccountID)
		}
	}
	return nil
}
```

- [ ] **Step 6: Implementasi store**

`internal/jobs/store.go`:
```go
package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"vaultory/internal/domain"
)

var (
	ErrNotFound  = errors.New("jobs: not found")
	ErrNameTaken = errors.New("jobs: name already in use")
	ErrBusy      = errors.New("jobs: job has queued or running executions")
)

type Store struct {
	db  *sql.DB
	now func() time.Time
	// OnChange dipanggil setelah create/update/delete berhasil (mis. untuk sinkronisasi scheduler).
	OnChange func()
}

func NewStore(db *sql.DB) *Store { return &Store{db: db, now: time.Now} }

func (s *Store) SetClock(f func() time.Time) { s.now = f }

func (s *Store) changed() {
	if s.OnChange != nil {
		s.OnChange()
	}
}

func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func nullStr(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

const cols = `id, name, description, job_type, connection_id, files_config_json, zip_level, schedule_cron, timezone,
	allow_overlap, retention_keep_last, retention_keep_days, enabled, created_at, updated_at`

func scan(row interface{ Scan(...any) error }) (Job, error) {
	var j Job
	var typ, files, created, updated string
	var conn, cronExpr sql.NullString
	var keepLast, keepDays sql.NullInt64
	var overlap, enabled int
	if err := row.Scan(&j.ID, &j.Name, &j.Description, &typ, &conn, &files, &j.ZipLevel, &cronExpr, &j.Timezone,
		&overlap, &keepLast, &keepDays, &enabled, &created, &updated); err != nil {
		return Job{}, err
	}
	j.Type = Type(typ)
	j.ConnectionID = conn.String
	if files != "" {
		j.FilesConfig = json.RawMessage(files)
	}
	j.ScheduleCron = cronExpr.String
	j.AllowOverlap = overlap == 1
	j.Enabled = enabled == 1
	if keepLast.Valid {
		v := int(keepLast.Int64)
		j.RetentionKeepLast = &v
	}
	if keepDays.Valid {
		v := int(keepDays.Int64)
		j.RetentionKeepDays = &v
	}
	j.CreatedAt, _ = domain.ParseTime(created)
	j.UpdatedAt, _ = domain.ParseTime(updated)
	return j, nil
}

func nullInt(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

func (s *Store) loadDestinations(ctx context.Context, jobIDs ...string) (map[string][]Destination, error) {
	out := map[string][]Destination{}
	rows, err := s.db.QueryContext(ctx, `SELECT job_id, account_id, remote_dir FROM backup_job_destinations ORDER BY job_id, remote_dir, account_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	want := map[string]bool{}
	for _, id := range jobIDs {
		want[id] = true
	}
	for rows.Next() {
		var jid string
		var d Destination
		if err := rows.Scan(&jid, &d.AccountID, &d.RemoteDir); err != nil {
			return nil, err
		}
		if len(want) == 0 || want[jid] {
			out[jid] = append(out[jid], d)
		}
	}
	return out, rows.Err()
}

func (s *Store) Create(ctx context.Context, in Input) (Job, error) {
	if err := normalize(&in); err != nil {
		return Job{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Job{}, err
	}
	defer tx.Rollback()
	if err := checkReferences(ctx, tx, in); err != nil {
		return Job{}, err
	}
	id := uuid.NewString()
	now := domain.FormatTime(s.now())
	enabled := in.Enabled == nil || *in.Enabled
	_, err = tx.ExecContext(ctx,
		`INSERT INTO backup_jobs(`+cols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		id, in.Name, in.Description, string(in.Type), nullStr(in.ConnectionID), string(in.FilesConfig), *in.ZipLevel,
		nullStr(in.ScheduleCron), in.Timezone, boolInt(in.AllowOverlap), nullInt(in.RetentionKeepLast),
		nullInt(in.RetentionKeepDays), boolInt(enabled), now, now)
	if isUnique(err) {
		return Job{}, ErrNameTaken
	}
	if err != nil {
		return Job{}, err
	}
	for _, d := range in.Destinations {
		if _, err := tx.ExecContext(ctx, `INSERT INTO backup_job_destinations(job_id, account_id, remote_dir) VALUES(?,?,?)`,
			id, d.AccountID, d.RemoteDir); err != nil {
			return Job{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Job{}, err
	}
	s.changed()
	return s.Get(ctx, id)
}

func (s *Store) Get(ctx context.Context, id string) (Job, error) {
	j, err := scan(s.db.QueryRowContext(ctx, `SELECT `+cols+` FROM backup_jobs WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	if err != nil {
		return Job{}, err
	}
	dests, err := s.loadDestinations(ctx, id)
	if err != nil {
		return Job{}, err
	}
	j.Destinations = dests[id]
	return j, nil
}

func (s *Store) list(ctx context.Context, where string) ([]Job, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+cols+` FROM backup_jobs `+where+` ORDER BY name`)
	if err != nil {
		return nil, err
	}
	var out []Job
	for rows.Next() {
		j, err := scan(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, j)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	dests, err := s.loadDestinations(ctx)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Destinations = dests[out[i].ID]
	}
	return out, nil
}

func (s *Store) List(ctx context.Context) ([]Job, error) { return s.list(ctx, "") }

// ListScheduled mengembalikan job aktif yang punya jadwal.
func (s *Store) ListScheduled(ctx context.Context) ([]Job, error) {
	return s.list(ctx, "WHERE enabled = 1 AND schedule_cron IS NOT NULL")
}

func (s *Store) Update(ctx context.Context, id string, in Input) (Job, error) {
	if err := normalize(&in); err != nil {
		return Job{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Job{}, err
	}
	defer tx.Rollback()
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM backup_jobs WHERE id = ?`, id).Scan(&exists); err != nil {
		return Job{}, err
	}
	if exists == 0 {
		return Job{}, ErrNotFound
	}
	if err := checkReferences(ctx, tx, in); err != nil {
		return Job{}, err
	}
	enabled := in.Enabled == nil || *in.Enabled
	_, err = tx.ExecContext(ctx,
		`UPDATE backup_jobs SET name=?, description=?, job_type=?, connection_id=?, files_config_json=?, zip_level=?,
		 schedule_cron=?, timezone=?, allow_overlap=?, retention_keep_last=?, retention_keep_days=?, enabled=?, updated_at=?
		 WHERE id=?`,
		in.Name, in.Description, string(in.Type), nullStr(in.ConnectionID), string(in.FilesConfig), *in.ZipLevel,
		nullStr(in.ScheduleCron), in.Timezone, boolInt(in.AllowOverlap), nullInt(in.RetentionKeepLast),
		nullInt(in.RetentionKeepDays), boolInt(enabled), domain.FormatTime(s.now()), id)
	if isUnique(err) {
		return Job{}, ErrNameTaken
	}
	if err != nil {
		return Job{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM backup_job_destinations WHERE job_id = ?`, id); err != nil {
		return Job{}, err
	}
	for _, d := range in.Destinations {
		if _, err := tx.ExecContext(ctx, `INSERT INTO backup_job_destinations(job_id, account_id, remote_dir) VALUES(?,?,?)`,
			id, d.AccountID, d.RemoteDir); err != nil {
			return Job{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Job{}, err
	}
	s.changed()
	return s.Get(ctx, id)
}

// Delete menolak bila masih ada eksekusi queued/running. Riwayat eksekusi ikut terhapus (cascade).
func (s *Store) Delete(ctx context.Context, id string) error {
	var active int
	if err := s.db.QueryRowContext(ctx,
		`SELECT count(*) FROM backup_executions WHERE job_id = ? AND status IN ('queued','running')`, id).Scan(&active); err != nil {
		return err
	}
	if active > 0 {
		return ErrBusy
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM backup_jobs WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	s.changed()
	return nil
}
```

- [ ] **Step 7: Jalankan test**

Run: `gofmt -w internal/jobs && go test ./internal/jobs/ -v`
Expected: PASS semua. Catatan: baris `_ = five`/`_ = manual` di test hanya penahan variabel; hapus variabel tak terpakai tersebut bila gofmt/vet mengeluh.

- [ ] **Step 8: Commit**

```bash
git add internal/jobs go.mod go.sum
git commit -m "feat(jobs): job store with validation, multi-destination and schedule/retention config"
```

---

### Task 4: Store eksekusi — antrean dan siklus hidup

**Files:**
- Create: `internal/executions/model.go`, `internal/executions/store.go`
- Test: `internal/executions/store_test.go`

- [ ] **Step 1: Test (gagal dulu)**

`internal/executions/store_test.go`:
```go
package executions

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"vaultory/internal/database/dbtest"
	"vaultory/internal/domain"
)

func seedJob(t *testing.T, db *sql.DB, id, name string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO backup_jobs(id,name,job_type,files_config_json,created_at,updated_at)
		VALUES(?,?, 'files','{"paths":["/x"]}','x','x')`, id, name)
	if err != nil {
		t.Fatal(err)
	}
}

func newStore(t *testing.T) (*Store, *sql.DB) {
	t.Helper()
	db := dbtest.New(t)
	seedJob(t, db, "j1", "Job One")
	seedJob(t, db, "j2", "Job Two")
	return NewStore(db), db
}

func TestEnqueueAndGet(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	e, err := s.Enqueue(ctx, "j1", domain.TriggerManual, false)
	if err != nil {
		t.Fatal(err)
	}
	if e.Status != domain.StatusQueued || e.Trigger != domain.TriggerManual || e.JobID != "j1" || e.Attempt != 1 {
		t.Fatalf("%+v", e)
	}
	got, err := s.Get(ctx, e.ID)
	if err != nil || got.JobName != "Job One" || got.QueuedAt.IsZero() {
		t.Fatalf("get: %+v %v", got, err)
	}
	if _, err := s.Get(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestEnqueueOverlapPolicy(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	if _, err := s.Enqueue(ctx, "j1", domain.TriggerSchedule, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Enqueue(ctx, "j1", domain.TriggerSchedule, false); !errors.Is(err, ErrOverlap) {
		t.Fatalf("want ErrOverlap, got %v", err)
	}
	if _, err := s.Enqueue(ctx, "j1", domain.TriggerManual, true); err != nil {
		t.Fatalf("allow_overlap must permit: %v", err)
	}
	if _, err := s.Enqueue(ctx, "j2", domain.TriggerSchedule, false); err != nil {
		t.Fatalf("other job unaffected: %v", err)
	}
	if _, err := s.Enqueue(ctx, "missing", domain.TriggerManual, false); err == nil {
		t.Fatal("unknown job must fail")
	}
}

func TestClaimIsFIFOAndAtomic(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return base })
	first, _ := s.Enqueue(ctx, "j1", domain.TriggerManual, false)
	s.SetClock(func() time.Time { return base.Add(time.Minute) })
	second, _ := s.Enqueue(ctx, "j2", domain.TriggerManual, false)

	c1, err := s.Claim(ctx)
	if err != nil || c1 == nil || c1.ID != first.ID || c1.Status != domain.StatusRunning || c1.StartedAt == nil {
		t.Fatalf("claim 1: %+v %v", c1, err)
	}
	c2, _ := s.Claim(ctx)
	if c2 == nil || c2.ID != second.ID {
		t.Fatalf("claim 2: %+v", c2)
	}
	if c3, err := s.Claim(ctx); err != nil || c3 != nil {
		t.Fatalf("empty queue must return nil, got %+v %v", c3, err)
	}
}

func TestFinishEnforcesTransitions(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	e, _ := s.Enqueue(ctx, "j1", domain.TriggerManual, false)
	if err := s.Finish(ctx, e.ID, domain.StatusSucceeded, "", 0, 0); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("queued -> succeeded must fail, got %v", err)
	}
	s.Claim(ctx)
	if err := s.SetStage(ctx, e.ID, domain.StageUploading); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(ctx, e.ID, domain.StatusPartial, "1 of 2 destinations failed", 10, 2048); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, e.ID)
	if got.Status != domain.StatusPartial || got.Stage != "" || got.FinishedAt == nil || got.Error != "1 of 2 destinations failed" ||
		got.FilesCount != 10 || got.BytesProcessed != 2048 {
		t.Fatalf("%+v", got)
	}
	if err := s.Finish(ctx, e.ID, domain.StatusSucceeded, "", 0, 0); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("partial -> succeeded must fail, got %v", err)
	}
}

func TestCancelQueued(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	e, _ := s.Enqueue(ctx, "j1", domain.TriggerManual, false)
	ok, err := s.CancelQueued(ctx, e.ID)
	if err != nil || !ok {
		t.Fatalf("cancel queued: %v %v", ok, err)
	}
	if ok, _ := s.CancelQueued(ctx, e.ID); ok {
		t.Fatal("second cancel must report false")
	}
	got, _ := s.Get(ctx, e.ID)
	if got.Status != domain.StatusCancelled {
		t.Fatalf("status %s", got.Status)
	}
}

func TestMarkRunningInterrupted(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	a, _ := s.Enqueue(ctx, "j1", domain.TriggerManual, false)
	s.Claim(ctx)
	b, _ := s.Enqueue(ctx, "j2", domain.TriggerManual, false)
	ids, err := s.MarkRunningInterrupted(ctx)
	if err != nil || len(ids) != 1 || ids[0] != a.ID {
		t.Fatalf("ids = %v err=%v", ids, err)
	}
	ga, _ := s.Get(ctx, a.ID)
	gb, _ := s.Get(ctx, b.ID)
	if ga.Status != domain.StatusInterrupted || ga.FinishedAt == nil || gb.Status != domain.StatusQueued {
		t.Fatalf("a=%s b=%s", ga.Status, gb.Status)
	}
}

func TestListFiltersAndPagination(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var ids []string
	for i := 0; i < 5; i++ {
		s.SetClock(func() time.Time { return base.Add(time.Duration(i) * time.Minute) })
		job := "j1"
		if i%2 == 1 {
			job = "j2"
		}
		e, err := s.Enqueue(ctx, job, domain.TriggerManual, true)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, e.ID)
	}
	all, err := s.List(ctx, Filter{Limit: 3})
	if err != nil || len(all) != 3 || all[0].ID != ids[4] || all[2].ID != ids[2] {
		t.Fatalf("page1 = %+v err=%v", all, err)
	}
	next, _ := s.List(ctx, Filter{Limit: 3, BeforeID: all[2].ID})
	if len(next) != 2 || next[0].ID != ids[1] || next[1].ID != ids[0] {
		t.Fatalf("page2 = %+v", next)
	}
	onlyJ2, _ := s.List(ctx, Filter{JobID: "j2"})
	if len(onlyJ2) != 2 {
		t.Fatalf("job filter = %d", len(onlyJ2))
	}
	s.Claim(ctx)
	running, _ := s.List(ctx, Filter{Status: domain.StatusRunning})
	if len(running) != 1 {
		t.Fatalf("status filter = %d", len(running))
	}
}

func TestCountByStatus(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	s.Enqueue(ctx, "j1", domain.TriggerManual, true)
	s.Enqueue(ctx, "j1", domain.TriggerManual, true)
	s.Claim(ctx)
	counts, err := s.CountByStatus(ctx)
	if err != nil || counts[domain.StatusQueued] != 1 || counts[domain.StatusRunning] != 1 {
		t.Fatalf("%v %v", counts, err)
	}
}

func TestLastFinishedAtPerJobAndGlobal(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	if ts, err := s.LastBackupTime(ctx); err != nil || ts != nil {
		t.Fatalf("empty: %v %v", ts, err)
	}
	e, _ := s.Enqueue(ctx, "j1", domain.TriggerManual, false)
	s.Claim(ctx)
	s.Finish(ctx, e.ID, domain.StatusSucceeded, "", 1, 1)
	if ts, _ := s.LastBackupTime(ctx); ts == nil {
		t.Fatal("expected a timestamp after a successful backup")
	}
}
```

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/executions/ -v`
Expected: FAIL (`undefined: NewStore`)

- [ ] **Step 3: Implementasi model**

`internal/executions/model.go`:
```go
// Package executions menyimpan antrean persisten, siklus hidup eksekusi, artifact, status per-destinasi, dan log.
package executions

import (
	"errors"
	"time"

	"vaultory/internal/domain"
)

var (
	ErrNotFound          = errors.New("executions: not found")
	ErrOverlap           = errors.New("executions: job already has a queued or running execution")
	ErrInvalidTransition = errors.New("executions: invalid status transition")
	ErrNoArtifact        = errors.New("executions: no staged artifact available for retry")
)

type Execution struct {
	ID             string         `json:"id"`
	JobID          string         `json:"job_id"`
	JobName        string         `json:"job_name,omitempty"`
	Trigger        domain.Trigger `json:"trigger_type"`
	Status         domain.Status  `json:"status"`
	Stage          domain.Stage   `json:"stage"`
	Attempt        int            `json:"attempt"`
	QueuedAt       time.Time      `json:"queued_at"`
	StartedAt      *time.Time     `json:"started_at"`
	FinishedAt     *time.Time     `json:"finished_at"`
	Error          string         `json:"error_message"`
	FilesCount     int64          `json:"files_count"`
	BytesProcessed int64          `json:"bytes_processed"`
}

type Filter struct {
	JobID    string
	Status   domain.Status
	Limit    int    // default 50, maks 200
	BeforeID string // keyset pagination: ambil yang lebih lama dari eksekusi ini
}

type Artifact struct {
	ID          string    `json:"id"`
	ExecutionID string    `json:"execution_id"`
	FileName    string    `json:"file_name"`
	SizeBytes   int64     `json:"size_bytes"`
	SHA256      string    `json:"sha256"`
	StagingPath string    `json:"-"` // kosong setelah dibersihkan
	Staged      bool      `json:"staged"`
	CreatedAt   time.Time `json:"created_at"`
}

type Destination struct {
	ID            string            `json:"id"`
	ExecutionID   string            `json:"execution_id"`
	AccountID     string            `json:"account_id"`
	AccountName   string            `json:"account_name"`
	Provider      string            `json:"provider"`
	ObjectKey     string            `json:"object_key"`
	Status        domain.DestStatus `json:"status"`
	Attempts      int               `json:"attempts"`
	NextRetryAt   *time.Time        `json:"next_retry_at"`
	BytesUploaded int64             `json:"bytes_uploaded"`
	Error         string            `json:"error_message"`
	StartedAt     *time.Time        `json:"started_at"`
	FinishedAt    *time.Time        `json:"finished_at"`
	DeletedAt     *time.Time        `json:"deleted_at"`
}

type DestSpec struct {
	AccountID string
	ObjectKey string
}

type LogEntry struct {
	ID      int64     `json:"id"`
	Time    time.Time `json:"ts"`
	Level   string    `json:"level"`
	Stage   string    `json:"stage"`
	Message string    `json:"message"`
}

// ObjectRef menunjuk objek sukses di satu destinasi (dipakai retention).
type ObjectRef struct {
	DestID      string
	ExecutionID string
	AccountID   string
	ObjectKey   string
	Created     time.Time
}
```

- [ ] **Step 4: Implementasi store**

`internal/executions/store.go`:
```go
package executions

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"vaultory/internal/domain"
)

type Store struct {
	db  *sql.DB
	now func() time.Time
}

func NewStore(db *sql.DB) *Store { return &Store{db: db, now: time.Now} }

func (s *Store) SetClock(f func() time.Time) { s.now = f }

func ts(t time.Time) string { return domain.FormatTime(t) }

func parseNullTime(n sql.NullString) *time.Time {
	if !n.Valid {
		return nil
	}
	t, err := domain.ParseTime(n.String)
	if err != nil {
		return nil
	}
	return &t
}

const execCols = `e.id, e.job_id, e.trigger_type, e.status, e.stage, e.attempt, e.queued_at, e.started_at, e.finished_at,
	e.error_message, e.files_count, e.bytes_processed`

func scanExec(row interface{ Scan(...any) error }, withName bool) (Execution, error) {
	var e Execution
	var trig, status, stage, queued string
	var started, finished sql.NullString
	dest := []any{&e.ID, &e.JobID, &trig, &status, &stage, &e.Attempt, &queued, &started, &finished, &e.Error, &e.FilesCount, &e.BytesProcessed}
	if withName {
		dest = append(dest, &e.JobName)
	}
	if err := row.Scan(dest...); err != nil {
		return Execution{}, err
	}
	e.Trigger, e.Status, e.Stage = domain.Trigger(trig), domain.Status(status), domain.Stage(stage)
	e.QueuedAt, _ = domain.ParseTime(queued)
	e.StartedAt, e.FinishedAt = parseNullTime(started), parseNullTime(finished)
	return e, nil
}

// Enqueue membuat eksekusi berstatus queued. Bila allowOverlap=false dan job sudah punya eksekusi queued/running,
// mengembalikan ErrOverlap (dalam satu statement atomik).
func (s *Store) Enqueue(ctx context.Context, jobID string, trigger domain.Trigger, allowOverlap bool) (Execution, error) {
	if !trigger.Valid() {
		return Execution{}, errors.New("invalid trigger")
	}
	var exists int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM backup_jobs WHERE id = ?`, jobID).Scan(&exists); err != nil {
		return Execution{}, err
	}
	if exists == 0 {
		return Execution{}, errors.New("job not found")
	}
	id := uuid.NewString()
	ov := 0
	if allowOverlap {
		ov = 1
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO backup_executions(id, job_id, trigger_type, status, stage, attempt, queued_at)
		 SELECT ?, ?, ?, 'queued', '', 1, ?
		 WHERE ? = 1 OR NOT EXISTS (SELECT 1 FROM backup_executions WHERE job_id = ? AND status IN ('queued','running'))`,
		id, jobID, string(trigger), ts(s.now()), ov, jobID)
	if err != nil {
		return Execution{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Execution{}, ErrOverlap
	}
	return s.Get(ctx, id)
}

func (s *Store) Get(ctx context.Context, id string) (Execution, error) {
	e, err := scanExec(s.db.QueryRowContext(ctx,
		`SELECT `+execCols+`, j.name FROM backup_executions e JOIN backup_jobs j ON j.id = e.job_id WHERE e.id = ?`, id), true)
	if errors.Is(err, sql.ErrNoRows) {
		return Execution{}, ErrNotFound
	}
	return e, err
}

// Claim mengambil eksekusi queued tertua dan menandainya running (atomik). Mengembalikan nil bila antrean kosong.
func (s *Store) Claim(ctx context.Context) (*Execution, error) {
	row := s.db.QueryRowContext(ctx,
		`UPDATE backup_executions
		 SET status = 'running', stage = '', started_at = COALESCE(started_at, ?), finished_at = NULL
		 WHERE id = (SELECT id FROM backup_executions WHERE status = 'queued' ORDER BY queued_at, id LIMIT 1)
		 RETURNING id, job_id, trigger_type, status, stage, attempt, queued_at, started_at, finished_at,
		           error_message, files_count, bytes_processed`, ts(s.now()))
	e, err := scanExec(row, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &e, nil
}

func (s *Store) SetStage(ctx context.Context, id string, stage domain.Stage) error {
	_, err := s.db.ExecContext(ctx, `UPDATE backup_executions SET stage = ? WHERE id = ?`, string(stage), id)
	return err
}

// Finish memindahkan eksekusi ke status akhir sesuai state machine dan mengosongkan stage.
func (s *Store) Finish(ctx context.Context, id string, to domain.Status, errMsg string, files, bytes int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var cur string
	if err := tx.QueryRowContext(ctx, `SELECT status FROM backup_executions WHERE id = ?`, id).Scan(&cur); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if !domain.CanTransition(domain.Status(cur), to) {
		return ErrInvalidTransition
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE backup_executions SET status=?, stage='', finished_at=?, error_message=?, files_count=?, bytes_processed=? WHERE id=?`,
		string(to), ts(s.now()), errMsg, files, bytes, id); err != nil {
		return err
	}
	return tx.Commit()
}

// CancelQueued membatalkan eksekusi yang belum diklaim. false bila status bukan queued.
func (s *Store) CancelQueued(ctx context.Context, id string) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE backup_executions SET status='cancelled', finished_at=?, error_message='cancelled before start'
		 WHERE id = ? AND status = 'queued'`, ts(s.now()), id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// Requeue (retry upload): partial/failed/interrupted → queued, dengan syarat artifact masih ada di staging.
// Destinasi failed/skipped/uploading dikembalikan ke pending dengan attempts direset.
func (s *Store) Requeue(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var cur string
	if err := tx.QueryRowContext(ctx, `SELECT status FROM backup_executions WHERE id = ?`, id).Scan(&cur); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if !domain.CanTransition(domain.Status(cur), domain.StatusQueued) {
		return ErrInvalidTransition
	}
	var staged int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM backup_artifacts WHERE execution_id = ? AND staging_path IS NOT NULL`, id).Scan(&staged); err != nil {
		return err
	}
	if staged == 0 {
		return ErrNoArtifact
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE execution_destinations SET status='pending', attempts=0, next_retry_at=NULL, error_message='', finished_at=NULL
		 WHERE execution_id = ? AND status IN ('failed','skipped','uploading')`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE backup_executions SET status='queued', stage='', queued_at=?, finished_at=NULL, error_message='', attempt=attempt+1 WHERE id=?`,
		ts(s.now()), id); err != nil {
		return err
	}
	return tx.Commit()
}

// MarkRunningInterrupted dipanggil saat startup: semua eksekusi running menjadi interrupted. Mengembalikan id-nya.
func (s *Store) MarkRunningInterrupted(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`UPDATE backup_executions SET status='interrupted', stage='', finished_at=?, error_message='interrupted by application restart'
		 WHERE status='running' RETURNING id`, ts(s.now()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Store) List(ctx context.Context, f Filter) ([]Execution, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	var where []string
	var args []any
	if f.JobID != "" {
		where = append(where, "e.job_id = ?")
		args = append(args, f.JobID)
	}
	if f.Status != "" {
		where = append(where, "e.status = ?")
		args = append(args, string(f.Status))
	}
	if f.BeforeID != "" {
		where = append(where, "(e.queued_at, e.id) < (SELECT queued_at, id FROM backup_executions WHERE id = ?)")
		args = append(args, f.BeforeID)
	}
	q := `SELECT ` + execCols + `, j.name FROM backup_executions e JOIN backup_jobs j ON j.id = e.job_id`
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY e.queued_at DESC, e.id DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Execution
	for rows.Next() {
		e, err := scanExec(rows, true)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) CountByStatus(ctx context.Context) (map[domain.Status]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT status, count(*) FROM backup_executions GROUP BY status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[domain.Status]int{}
	for rows.Next() {
		var st string
		var n int
		if err := rows.Scan(&st, &n); err != nil {
			return nil, err
		}
		out[domain.Status(st)] = n
	}
	return out, rows.Err()
}

// LastBackupTime: waktu selesai terbaru dari eksekusi succeeded/partial. nil bila belum ada.
func (s *Store) LastBackupTime(ctx context.Context) (*time.Time, error) {
	var v sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT max(finished_at) FROM backup_executions WHERE status IN ('succeeded','partial')`).Scan(&v)
	if err != nil {
		return nil, err
	}
	return parseNullTime(v), nil
}

// LastQueuedAt: kapan eksekusi terakhir sebuah job diantrekan (untuk deteksi jadwal terlewat). nil bila belum pernah.
func (s *Store) LastQueuedAt(ctx context.Context, jobID string) (*time.Time, error) {
	var v sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT max(queued_at) FROM backup_executions WHERE job_id = ?`, jobID).Scan(&v); err != nil {
		return nil, err
	}
	return parseNullTime(v), nil
}
```

- [ ] **Step 5: Jalankan test**

Run: `gofmt -w internal/executions && go test ./internal/executions/ -v`
Expected: PASS semua. Bila `Claim` gagal karena `RETURNING` pada versi SQLite bawaan driver, pastikan `modernc.org/sqlite` ≥ v1.20 (`go get modernc.org/sqlite@latest`).

- [ ] **Step 6: Commit**

```bash
git add internal/executions
git commit -m "feat(executions): persistent queue, atomic claim, state-machine enforced lifecycle"
```

---

### Task 5: Artifact, status destinasi, dan log

**Files:**
- Create: `internal/executions/artifacts.go`, `internal/executions/destinations.go`, `internal/executions/logs.go`
- Test: `internal/executions/artifacts_test.go`

- [ ] **Step 1: Test (gagal dulu)**

`internal/executions/artifacts_test.go`:
```go
package executions

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"vaultory/internal/domain"
)

func seedAccounts(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, a := range [][2]string{{"a1", "gdrive-1"}, {"a2", "gdrive-2"}} {
		db.Exec(`INSERT INTO storage_accounts(id,name,provider,created_at,updated_at) VALUES(?,?,'gdrive','x','x')`, a[0], a[1])
	}
}

func runningExec(t *testing.T, s *Store, job string) Execution {
	t.Helper()
	ctx := context.Background()
	e, err := s.Enqueue(ctx, job, domain.TriggerManual, true)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := s.Claim(ctx)
	if c == nil || c.ID != e.ID {
		t.Fatalf("claimed %+v", c)
	}
	return e
}

func TestArtifactSaveAndClear(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	e := runningExec(t, s, "j1")
	if a, err := s.ArtifactFor(ctx, e.ID); err != nil || a != nil {
		t.Fatalf("no artifact yet: %v %v", a, err)
	}
	art, err := s.SaveArtifact(ctx, Artifact{ExecutionID: e.ID, FileName: "x.zip", SizeBytes: 123, SHA256: "abc", StagingPath: "/staging/e/x.zip"})
	if err != nil || art.ID == "" {
		t.Fatalf("save: %+v %v", art, err)
	}
	got, _ := s.ArtifactFor(ctx, e.ID)
	if got == nil || got.SHA256 != "abc" || got.StagingPath != "/staging/e/x.zip" || !got.Staged {
		t.Fatalf("%+v", got)
	}
	if err := s.ClearStaging(ctx, e.ID); err != nil {
		t.Fatal(err)
	}
	got, _ = s.ArtifactFor(ctx, e.ID)
	if got.StagingPath != "" || got.Staged {
		t.Fatalf("staging not cleared: %+v", got)
	}
}

func TestDestinationsLifecycleAndMultiAccount(t *testing.T) {
	s, db := newStore(t)
	seedAccounts(t, db)
	ctx := context.Background()
	e := runningExec(t, s, "j1")
	err := s.CreateDestinations(ctx, e.ID, []DestSpec{{"a1", "pg/x.zip"}, {"a2", "pg/x.zip"}})
	if err != nil {
		t.Fatal(err)
	}
	dests, _ := s.Destinations(ctx, e.ID)
	if len(dests) != 2 || dests[0].Status != domain.DestPending || dests[0].AccountName != "gdrive-1" || dests[1].AccountName != "gdrive-2" || dests[0].Provider != "gdrive" {
		t.Fatalf("%+v", dests)
	}

	if err := s.MarkDestUploading(ctx, dests[0].ID); err != nil {
		t.Fatal(err)
	}
	s.SetDestProgress(ctx, dests[0].ID, 500)
	if err := s.MarkDestSucceeded(ctx, dests[0].ID, 1000); err != nil {
		t.Fatal(err)
	}
	retry := time.Now().Add(time.Minute)
	s.MarkDestUploading(ctx, dests[1].ID)
	if err := s.MarkDestFailed(ctx, dests[1].ID, "quota exceeded", &retry); err != nil {
		t.Fatal(err)
	}

	dests, _ = s.Destinations(ctx, e.ID)
	d0, d1 := dests[0], dests[1]
	if d0.Status != domain.DestSucceeded || d0.Attempts != 1 || d0.BytesUploaded != 1000 || d0.FinishedAt == nil {
		t.Fatalf("d0 %+v", d0)
	}
	if d1.Status != domain.DestFailed || d1.Error != "quota exceeded" || d1.NextRetryAt == nil || d1.Attempts != 1 {
		t.Fatalf("d1 %+v", d1)
	}
	// kegagalan final: tanpa next retry
	s.MarkDestUploading(ctx, d1.ID)
	s.MarkDestFailed(ctx, d1.ID, "still failing", nil)
	dests, _ = s.Destinations(ctx, e.ID)
	if dests[1].NextRetryAt != nil || dests[1].Attempts != 2 {
		t.Fatalf("final failure: %+v", dests[1])
	}
}

func TestUniqueDestinationPerAccount(t *testing.T) {
	s, db := newStore(t)
	seedAccounts(t, db)
	e := runningExec(t, s, "j1")
	err := s.CreateDestinations(context.Background(), e.ID, []DestSpec{{"a1", "k"}, {"a1", "k2"}})
	if err == nil {
		t.Fatal("same account twice for one execution must fail")
	}
}

func TestRequeueResetsFailedDestinationsAndRequiresArtifact(t *testing.T) {
	s, db := newStore(t)
	seedAccounts(t, db)
	ctx := context.Background()
	e := runningExec(t, s, "j1")
	s.CreateDestinations(ctx, e.ID, []DestSpec{{"a1", "k"}, {"a2", "k"}})
	dests, _ := s.Destinations(ctx, e.ID)
	s.MarkDestUploading(ctx, dests[0].ID)
	s.MarkDestSucceeded(ctx, dests[0].ID, 10)
	s.MarkDestUploading(ctx, dests[1].ID)
	s.MarkDestFailed(ctx, dests[1].ID, "boom", nil)
	if err := s.Finish(ctx, e.ID, domain.StatusPartial, "1 failed", 0, 0); err != nil {
		t.Fatal(err)
	}

	if err := s.Requeue(ctx, e.ID); !errors.Is(err, ErrNoArtifact) {
		t.Fatalf("want ErrNoArtifact, got %v", err)
	}
	s.SaveArtifact(ctx, Artifact{ExecutionID: e.ID, FileName: "x.zip", SizeBytes: 1, SHA256: "h", StagingPath: "/p"})
	if err := s.Requeue(ctx, e.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, e.ID)
	if got.Status != domain.StatusQueued || got.Attempt != 2 || got.FinishedAt != nil || got.Error != "" {
		t.Fatalf("%+v", got)
	}
	dests, _ = s.Destinations(ctx, e.ID)
	if dests[0].Status != domain.DestSucceeded {
		t.Fatalf("succeeded destination must stay succeeded: %+v", dests[0])
	}
	if dests[1].Status != domain.DestPending || dests[1].Attempts != 0 || dests[1].Error != "" {
		t.Fatalf("failed destination must reset: %+v", dests[1])
	}
}

func TestLogsAppendAndPage(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	e := runningExec(t, s, "j1")
	for _, m := range []string{"one", "two", "three"} {
		if err := s.AddLog(ctx, e.ID, "info", "dumping", m); err != nil {
			t.Fatal(err)
		}
	}
	logs, err := s.Logs(ctx, e.ID, 0, 2)
	if err != nil || len(logs) != 2 || logs[0].Message != "one" || logs[1].Message != "two" {
		t.Fatalf("%+v %v", logs, err)
	}
	more, _ := s.Logs(ctx, e.ID, logs[1].ID, 10)
	if len(more) != 1 || more[0].Message != "three" || more[0].Stage != "dumping" {
		t.Fatalf("%+v", more)
	}
}

func TestSuccessfulObjectsAndMarkDeleted(t *testing.T) {
	s, db := newStore(t)
	seedAccounts(t, db)
	ctx := context.Background()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var ids []string
	for i := 0; i < 3; i++ {
		s.SetClock(func() time.Time { return base.Add(time.Duration(i) * 24 * time.Hour) })
		e := runningExec(t, s, "j1")
		s.CreateDestinations(ctx, e.ID, []DestSpec{{"a1", "k" + string(rune('0'+i))}})
		d, _ := s.Destinations(ctx, e.ID)
		s.MarkDestUploading(ctx, d[0].ID)
		if i < 2 {
			s.MarkDestSucceeded(ctx, d[0].ID, 1)
		} else {
			s.MarkDestFailed(ctx, d[0].ID, "x", nil)
		}
		ids = append(ids, d[0].ID)
	}
	objs, err := s.SuccessfulObjects(ctx, "j1")
	if err != nil || len(objs) != 2 || objs[0].ObjectKey != "k1" || objs[1].ObjectKey != "k0" {
		t.Fatalf("objs = %+v err=%v", objs, err)
	}
	if err := s.MarkDestDeleted(ctx, objs[1].DestID); err != nil {
		t.Fatal(err)
	}
	objs, _ = s.SuccessfulObjects(ctx, "j1")
	if len(objs) != 1 {
		t.Fatalf("deleted object must be excluded: %+v", objs)
	}
	_ = ids
}

func TestListArtifacts(t *testing.T) {
	s, db := newStore(t)
	seedAccounts(t, db)
	ctx := context.Background()
	e := runningExec(t, s, "j1")
	s.SaveArtifact(ctx, Artifact{ExecutionID: e.ID, FileName: "x.zip", SizeBytes: 5, SHA256: "h", StagingPath: "/p"})
	s.CreateDestinations(ctx, e.ID, []DestSpec{{"a1", "k"}, {"a2", "k"}})
	d, _ := s.Destinations(ctx, e.ID)
	s.MarkDestUploading(ctx, d[0].ID)
	s.MarkDestSucceeded(ctx, d[0].ID, 5)
	items, err := s.ListArtifacts(ctx, "", 10)
	if err != nil || len(items) != 1 {
		t.Fatalf("%+v %v", items, err)
	}
	it := items[0]
	if it.JobName != "Job One" || it.SizeBytes != 5 || it.DestinationsTotal != 2 || it.DestinationsSucceeded != 1 {
		t.Fatalf("%+v", it)
	}
}

func TestTrackedBytes(t *testing.T) {
	s, db := newStore(t)
	seedAccounts(t, db)
	ctx := context.Background()
	e := runningExec(t, s, "j1")
	s.SaveArtifact(ctx, Artifact{ExecutionID: e.ID, FileName: "x.zip", SizeBytes: 100, SHA256: "h", StagingPath: "/p"})
	s.CreateDestinations(ctx, e.ID, []DestSpec{{"a1", "k"}, {"a2", "k"}})
	d, _ := s.Destinations(ctx, e.ID)
	s.MarkDestUploading(ctx, d[0].ID)
	s.MarkDestSucceeded(ctx, d[0].ID, 100)
	s.MarkDestUploading(ctx, d[1].ID)
	s.MarkDestSucceeded(ctx, d[1].ID, 100)
	// dihitung per salinan tersimpan: 2 destinasi × 100 byte
	if total, err := s.TrackedBytes(ctx); err != nil || total != 200 {
		t.Fatalf("total = %d err=%v", total, err)
	}
}
```

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/executions/ -run 'Artifact|Destinations|Unique|Requeue|Logs|Successful|ListArtifacts|Tracked' -v`
Expected: FAIL (`s.ArtifactFor undefined`)

- [ ] **Step 3: Implementasi artifact**

`internal/executions/artifacts.go`:
```go
package executions

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"

	"vaultory/internal/domain"
)

func (s *Store) SaveArtifact(ctx context.Context, a Artifact) (Artifact, error) {
	a.ID = uuid.NewString()
	a.CreatedAt = s.now()
	var staging any
	if a.StagingPath != "" {
		staging = a.StagingPath
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO backup_artifacts(id, execution_id, file_name, size_bytes, sha256, staging_path, created_at) VALUES(?,?,?,?,?,?,?)`,
		a.ID, a.ExecutionID, a.FileName, a.SizeBytes, a.SHA256, staging, ts(a.CreatedAt))
	if err != nil {
		return Artifact{}, err
	}
	a.Staged = a.StagingPath != ""
	return a, nil
}

// ArtifactFor mengembalikan nil bila eksekusi belum menghasilkan artifact.
func (s *Store) ArtifactFor(ctx context.Context, executionID string) (*Artifact, error) {
	var a Artifact
	var staging sql.NullString
	var created string
	err := s.db.QueryRowContext(ctx,
		`SELECT id, execution_id, file_name, size_bytes, sha256, staging_path, created_at FROM backup_artifacts WHERE execution_id = ?`,
		executionID).Scan(&a.ID, &a.ExecutionID, &a.FileName, &a.SizeBytes, &a.SHA256, &staging, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	a.StagingPath = staging.String
	a.Staged = staging.Valid && staging.String != ""
	a.CreatedAt, _ = domain.ParseTime(created)
	return &a, nil
}

func (s *Store) ClearStaging(ctx context.Context, executionID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE backup_artifacts SET staging_path = NULL WHERE execution_id = ?`, executionID)
	return err
}

// StagedArtifacts mengembalikan semua artifact yang masih ada di staging (untuk pembersihan berkala).
func (s *Store) StagedArtifacts(ctx context.Context) ([]Artifact, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT a.id, a.execution_id, a.file_name, a.size_bytes, a.sha256, a.staging_path, a.created_at
		 FROM backup_artifacts a JOIN backup_executions e ON e.id = a.execution_id
		 WHERE a.staging_path IS NOT NULL AND e.status NOT IN ('queued','running')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Artifact
	for rows.Next() {
		var a Artifact
		var created string
		if err := rows.Scan(&a.ID, &a.ExecutionID, &a.FileName, &a.SizeBytes, &a.SHA256, &a.StagingPath, &created); err != nil {
			return nil, err
		}
		a.Staged = true
		a.CreatedAt, _ = domain.ParseTime(created)
		out = append(out, a)
	}
	return out, rows.Err()
}

type ArtifactItem struct {
	Artifact
	JobID                 string `json:"job_id"`
	JobName               string `json:"job_name"`
	DestinationsTotal     int    `json:"destinations_total"`
	DestinationsSucceeded int    `json:"destinations_succeeded"`
}

// ListArtifacts mengembalikan artifact terbaru lebih dulu, opsional per job.
func (s *Store) ListArtifacts(ctx context.Context, jobID string, limit int) ([]ArtifactItem, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `SELECT a.id, a.execution_id, a.file_name, a.size_bytes, a.sha256, a.staging_path, a.created_at, j.id, j.name,
		(SELECT count(*) FROM execution_destinations d WHERE d.execution_id = a.execution_id),
		(SELECT count(*) FROM execution_destinations d WHERE d.execution_id = a.execution_id AND d.status = 'succeeded' AND d.deleted_at IS NULL)
		FROM backup_artifacts a
		JOIN backup_executions e ON e.id = a.execution_id
		JOIN backup_jobs j ON j.id = e.job_id`
	var args []any
	if jobID != "" {
		q += ` WHERE j.id = ?`
		args = append(args, jobID)
	}
	q += ` ORDER BY a.created_at DESC, a.id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ArtifactItem
	for rows.Next() {
		var it ArtifactItem
		var staging sql.NullString
		var created string
		if err := rows.Scan(&it.ID, &it.ExecutionID, &it.FileName, &it.SizeBytes, &it.SHA256, &staging, &created,
			&it.JobID, &it.JobName, &it.DestinationsTotal, &it.DestinationsSucceeded); err != nil {
			return nil, err
		}
		it.StagingPath = staging.String
		it.Staged = staging.Valid && staging.String != ""
		it.CreatedAt, _ = domain.ParseTime(created)
		out = append(out, it)
	}
	return out, rows.Err()
}

// TrackedBytes: total ukuran salinan yang tersimpan (per destinasi sukses yang belum dihapus retention).
func (s *Store) TrackedBytes(ctx context.Context) (int64, error) {
	var n sql.NullInt64
	err := s.db.QueryRowContext(ctx,
		`SELECT sum(a.size_bytes) FROM execution_destinations d JOIN backup_artifacts a ON a.execution_id = d.execution_id
		 WHERE d.status = 'succeeded' AND d.deleted_at IS NULL`).Scan(&n)
	return n.Int64, err
}

var _ = time.Now
```
Hapus baris `var _ = time.Now` beserta import `time` bila tidak dipakai.

- [ ] **Step 4: Implementasi destinasi**

`internal/executions/destinations.go`:
```go
package executions

import (
	"context"
	"database/sql"
	"time"

	"github.com/google/uuid"

	"vaultory/internal/domain"
)

func (s *Store) CreateDestinations(ctx context.Context, executionID string, specs []DestSpec) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, sp := range specs {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO execution_destinations(id, execution_id, account_id, object_key, status) VALUES(?,?,?,?, 'pending')`,
			uuid.NewString(), executionID, sp.AccountID, sp.ObjectKey); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) Destinations(ctx context.Context, executionID string) ([]Destination, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT d.id, d.execution_id, d.account_id, a.name, a.provider, d.object_key, d.status, d.attempts, d.next_retry_at,
		        d.bytes_uploaded, d.error_message, d.started_at, d.finished_at, d.deleted_at
		 FROM execution_destinations d JOIN storage_accounts a ON a.id = d.account_id
		 WHERE d.execution_id = ? ORDER BY a.name, d.id`, executionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Destination
	for rows.Next() {
		var d Destination
		var status string
		var next, started, finished, deleted sql.NullString
		if err := rows.Scan(&d.ID, &d.ExecutionID, &d.AccountID, &d.AccountName, &d.Provider, &d.ObjectKey, &status,
			&d.Attempts, &next, &d.BytesUploaded, &d.Error, &started, &finished, &deleted); err != nil {
			return nil, err
		}
		d.Status = domain.DestStatus(status)
		d.NextRetryAt, d.StartedAt, d.FinishedAt, d.DeletedAt = parseNullTime(next), parseNullTime(started), parseNullTime(finished), parseNullTime(deleted)
		out = append(out, d)
	}
	return out, rows.Err()
}

// MarkDestUploading memulai percobaan baru: attempts+1, status uploading.
func (s *Store) MarkDestUploading(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE execution_destinations SET status='uploading', attempts=attempts+1, next_retry_at=NULL, error_message='',
		 bytes_uploaded=0, started_at=?, finished_at=NULL WHERE id=?`, ts(s.now()), id)
	return err
}

func (s *Store) SetDestProgress(ctx context.Context, id string, bytes int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE execution_destinations SET bytes_uploaded=? WHERE id=?`, bytes, id)
	return err
}

func (s *Store) MarkDestSucceeded(ctx context.Context, id string, bytes int64) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE execution_destinations SET status='succeeded', bytes_uploaded=?, error_message='', next_retry_at=NULL, finished_at=? WHERE id=?`,
		bytes, ts(s.now()), id)
	return err
}

// MarkDestFailed: nextRetry != nil berarti percobaan ulang dijadwalkan; nil berarti gagal final.
func (s *Store) MarkDestFailed(ctx context.Context, id, errMsg string, nextRetry *time.Time) error {
	var next any
	if nextRetry != nil {
		next = ts(*nextRetry)
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE execution_destinations SET status='failed', error_message=?, next_retry_at=?, finished_at=? WHERE id=?`,
		errMsg, next, ts(s.now()), id)
	return err
}

func (s *Store) MarkDestSkipped(ctx context.Context, id, reason string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE execution_destinations SET status='skipped', error_message=?, next_retry_at=NULL, finished_at=? WHERE id=?`,
		reason, ts(s.now()), id)
	return err
}

// MarkDestDeleted menandai objek sudah dihapus oleh retention.
func (s *Store) MarkDestDeleted(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE execution_destinations SET deleted_at=? WHERE id=?`, ts(s.now()), id)
	return err
}

// SuccessfulObjects mengembalikan objek sukses (belum dihapus) milik sebuah job, terbaru lebih dulu.
func (s *Store) SuccessfulObjects(ctx context.Context, jobID string) ([]ObjectRef, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT d.id, d.execution_id, d.account_id, d.object_key, d.finished_at
		 FROM execution_destinations d JOIN backup_executions e ON e.id = d.execution_id
		 WHERE e.job_id = ? AND d.status = 'succeeded' AND d.deleted_at IS NULL
		 ORDER BY d.finished_at DESC, d.id DESC`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ObjectRef
	for rows.Next() {
		var o ObjectRef
		var fin string
		if err := rows.Scan(&o.DestID, &o.ExecutionID, &o.AccountID, &o.ObjectKey, &fin); err != nil {
			return nil, err
		}
		o.Created, _ = domain.ParseTime(fin)
		out = append(out, o)
	}
	return out, rows.Err()
}
```

- [ ] **Step 5: Implementasi log**

`internal/executions/logs.go`:
```go
package executions

import (
	"context"

	"vaultory/internal/domain"
)

func (s *Store) AddLog(ctx context.Context, executionID, level, stage, message string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO backup_logs(execution_id, ts, level, stage, message) VALUES(?,?,?,?,?)`,
		executionID, ts(s.now()), level, stage, message)
	return err
}

// Logs mengembalikan log dengan id > afterID, urut naik (untuk paging dan tailing).
func (s *Store) Logs(ctx context.Context, executionID string, afterID int64, limit int) ([]LogEntry, error) {
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, ts, level, stage, message FROM backup_logs WHERE execution_id = ? AND id > ? ORDER BY id LIMIT ?`,
		executionID, afterID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LogEntry
	for rows.Next() {
		var l LogEntry
		var t string
		if err := rows.Scan(&l.ID, &t, &l.Level, &l.Stage, &l.Message); err != nil {
			return nil, err
		}
		l.Time, _ = domain.ParseTime(t)
		out = append(out, l)
	}
	return out, rows.Err()
}
```

- [ ] **Step 6: Jalankan seluruh test paket**

Run: `gofmt -w internal/executions && go vet ./internal/executions/ && go test ./internal/executions/ -v`
Expected: PASS semua.

- [ ] **Step 7: Commit**

```bash
git add internal/executions
git commit -m "feat(executions): artifacts, per-destination state, logs, retention source queries"
```

---

### Task 6: Retention (pemilihan dan penerapan per destinasi)

**Files:**
- Create: `internal/retention/select.go`, `internal/retention/service.go`
- Test: `internal/retention/select_test.go`, `internal/retention/service_test.go`

- [ ] **Step 1: Test pemilihan (gagal dulu)**

`internal/retention/select_test.go`:
```go
package retention

import (
	"testing"
	"time"
)

var now = time.Date(2026, 6, 30, 12, 0, 0, 0, time.UTC)

func items(daysAgo ...int) []Item {
	out := make([]Item, len(daysAgo))
	for i, d := range daysAgo {
		out[i] = Item{ID: string(rune('a' + i)), Created: now.AddDate(0, 0, -d)}
	}
	return out
}

func ids(in []Item) string {
	s := ""
	for _, i := range in {
		s += i.ID
	}
	return s
}

func ptr(n int) *int { return &n }

func TestKeepLast(t *testing.T) {
	got := Select(items(0, 1, 2, 3, 4), Policy{KeepLast: ptr(2)}, now)
	if ids(got) != "cde" {
		t.Fatalf("got %q, want cde", ids(got))
	}
}

func TestKeepDays(t *testing.T) {
	got := Select(items(0, 5, 10, 40), Policy{KeepDays: ptr(30)}, now)
	if ids(got) != "d" {
		t.Fatalf("got %q, want d", ids(got))
	}
}

func TestCombinedPolicyDeletesIfEitherViolated(t *testing.T) {
	got := Select(items(0, 1, 2, 3, 100), Policy{KeepLast: ptr(4), KeepDays: ptr(30)}, now)
	if ids(got) != "e" {
		t.Fatalf("got %q, want e", ids(got))
	}
	got = Select(items(0, 1, 2, 3), Policy{KeepLast: ptr(2), KeepDays: ptr(30)}, now)
	if ids(got) != "cd" {
		t.Fatalf("got %q, want cd", ids(got))
	}
}

func TestNewestAlwaysProtected(t *testing.T) {
	// semua objek lebih tua dari keep_days: yang terbaru tetap dipertahankan
	got := Select(items(60, 70, 80), Policy{KeepDays: ptr(30)}, now)
	if ids(got) != "bc" {
		t.Fatalf("got %q, want bc (newest protected)", ids(got))
	}
}

func TestUnsortedInputAndInactivePolicy(t *testing.T) {
	in := []Item{{ID: "old", Created: now.AddDate(0, 0, -50)}, {ID: "new", Created: now}, {ID: "mid", Created: now.AddDate(0, 0, -5)}}
	got := Select(in, Policy{KeepLast: ptr(1)}, now)
	if ids(got) != "midold" && ids(got) != "oldmid" {
		t.Fatalf("got %q", ids(got))
	}
	if got := Select(items(0, 100), Policy{}, now); len(got) != 0 {
		t.Fatalf("inactive policy must delete nothing, got %q", ids(got))
	}
	if got := Select(nil, Policy{KeepLast: ptr(1)}, now); len(got) != 0 {
		t.Fatal("empty input")
	}
}
```

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/retention/ -run 'Keep|Combined|Newest|Unsorted' -v`
Expected: FAIL (`undefined: Select`)

- [ ] **Step 3: Implementasi pemilihan**

`internal/retention/select.go`:
```go
// Package retention menentukan dan menghapus artifact lama per destinasi.
package retention

import (
	"sort"
	"time"
)

type Policy struct {
	KeepLast *int
	KeepDays *int
}

func (p Policy) Active() bool { return p.KeepLast != nil || p.KeepDays != nil }

type Item struct {
	ID      string
	Created time.Time
}

// Select mengembalikan item yang harus dihapus untuk SATU job pada SATU destinasi.
// Item dihapus bila melanggar salah satu kebijakan yang diset. Item terbaru selalu dilindungi sehingga
// destinasi tidak pernah kehilangan salinan sukses terakhirnya.
func Select(items []Item, p Policy, now time.Time) []Item {
	if !p.Active() || len(items) == 0 {
		return nil
	}
	sorted := append([]Item(nil), items...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Created.After(sorted[j].Created) })
	var out []Item
	for i, it := range sorted {
		if i == 0 {
			continue
		}
		if p.KeepLast != nil && i >= *p.KeepLast {
			out = append(out, it)
			continue
		}
		if p.KeepDays != nil && it.Created.Before(now.AddDate(0, 0, -*p.KeepDays)) {
			out = append(out, it)
		}
	}
	return out
}
```

- [ ] **Step 4: Test service (gagal dulu)**

`internal/retention/service_test.go`:
```go
package retention

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"testing"
	"time"

	"vaultory/internal/accounts"
	"vaultory/internal/database/dbtest"
	"vaultory/internal/domain"
	"vaultory/internal/executions"
	"vaultory/internal/jobs"
	"vaultory/internal/secret"
	"vaultory/internal/storage"
)

type fakeProv struct {
	deleted *[]string
	failKey string
}

func (f fakeProv) Test(context.Context) error { return nil }
func (fakeProv) Upload(context.Context, string, io.Reader, int64) error { return nil }
func (fakeProv) Stat(context.Context, string) (storage.Object, error) {
	return storage.Object{}, storage.ErrNotFound
}
func (f fakeProv) Delete(_ context.Context, key string) error {
	if key == f.failKey {
		return errors.New("provider down")
	}
	*f.deleted = append(*f.deleted, key)
	return nil
}
func (fakeProv) List(context.Context, string) ([]storage.Object, error) { return nil, nil }

type fakeFactory struct{ prov fakeProv }

func (f fakeFactory) Build(context.Context, accounts.Account) (storage.Provider, error) { return f.prov, nil }

type env struct {
	svc     *Service
	exec    *executions.Store
	jobsS   *jobs.Store
	db      *sql.DB
	deleted *[]string
	jobID   string
	accID   string
}

func newEnv(t *testing.T, policy jobs.Input) *env {
	t.Helper()
	db := dbtest.New(t)
	box, _ := secret.NewBox(bytes.Repeat([]byte{4}, 32))
	accStore := accounts.NewStore(db, box)
	acc, err := accStore.Create(context.Background(), accounts.Input{Name: "local", Provider: accounts.ProviderLocal})
	if err != nil {
		t.Fatal(err)
	}
	jobsS := jobs.NewStore(db)
	policy.Name = "Docs"
	policy.Type = jobs.TypeFiles
	policy.FilesConfig = []byte(`{"paths":["/x"]}`)
	policy.Destinations = []jobs.Destination{{AccountID: acc.ID}}
	job, err := jobsS.Create(context.Background(), policy)
	if err != nil {
		t.Fatal(err)
	}
	deleted := &[]string{}
	execS := executions.NewStore(db)
	svc := NewService(execS, jobsS, accStore, fakeFactory{fakeProv{deleted: deleted}})
	return &env{svc: svc, exec: execS, jobsS: jobsS, db: db, deleted: deleted, jobID: job.ID, accID: acc.ID}
}

// addBackup membuat eksekusi sukses ke satu destinasi dengan key tertentu, "daysAgo" hari sebelum now.
func (e *env) addBackup(t *testing.T, key string, daysAgo int) {
	t.Helper()
	ctx := context.Background()
	e.exec.SetClock(func() time.Time { return e.svc.now().AddDate(0, 0, -daysAgo) })
	ex, err := e.exec.Enqueue(ctx, e.jobID, domain.TriggerManual, true)
	if err != nil {
		t.Fatal(err)
	}
	e.exec.Claim(ctx)
	e.exec.CreateDestinations(ctx, ex.ID, []executions.DestSpec{{AccountID: e.accID, ObjectKey: key}})
	d, _ := e.exec.Destinations(ctx, ex.ID)
	e.exec.MarkDestUploading(ctx, d[0].ID)
	e.exec.MarkDestSucceeded(ctx, d[0].ID, 1)
	e.exec.Finish(ctx, ex.ID, domain.StatusSucceeded, "", 0, 0)
}

func keep(n int) *int { return &n }

func TestPreviewDoesNotDelete(t *testing.T) {
	e := newEnv(t, jobs.Input{RetentionKeepLast: keep(2)})
	for i, k := range []string{"k0", "k1", "k2", "k3"} {
		e.addBackup(t, k, i)
	}
	cands, err := e.svc.Preview(context.Background(), e.jobID)
	if err != nil || len(cands) != 2 || cands[0].ObjectKey != "k2" || cands[1].ObjectKey != "k3" || cands[0].AccountName != "local" {
		t.Fatalf("%+v %v", cands, err)
	}
	if len(*e.deleted) != 0 {
		t.Fatal("preview must not delete")
	}
}

func TestApplyDeletesAndMarksAndLogs(t *testing.T) {
	e := newEnv(t, jobs.Input{RetentionKeepLast: keep(2)})
	for i, k := range []string{"k0", "k1", "k2", "k3"} {
		e.addBackup(t, k, i)
	}
	res, err := e.svc.Apply(context.Background(), e.jobID)
	if err != nil || res.Deleted != 2 || len(res.Errors) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if len(*e.deleted) != 2 {
		t.Fatalf("deleted = %v", *e.deleted)
	}
	left, _ := e.exec.SuccessfulObjects(context.Background(), e.jobID)
	if len(left) != 2 {
		t.Fatalf("remaining objects = %d", len(left))
	}
	cands, _ := e.svc.Preview(context.Background(), e.jobID)
	if len(cands) != 0 {
		t.Fatalf("nothing left to delete, got %+v", cands)
	}
}

func TestApplyContinuesAfterProviderError(t *testing.T) {
	e := newEnv(t, jobs.Input{RetentionKeepLast: keep(1)})
	for i, k := range []string{"k0", "k1", "k2"} {
		e.addBackup(t, k, i)
	}
	e.svc.factory = fakeFactory{fakeProv{deleted: e.deleted, failKey: "k1"}}
	res, err := e.svc.Apply(context.Background(), e.jobID)
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != 1 || len(res.Errors) != 1 {
		t.Fatalf("%+v", res)
	}
	left, _ := e.exec.SuccessfulObjects(context.Background(), e.jobID)
	if len(left) != 2 { // k0 (dilindungi) dan k1 (gagal dihapus, tetap tercatat)
		t.Fatalf("remaining = %d", len(left))
	}
}

func TestNoPolicyDoesNothing(t *testing.T) {
	e := newEnv(t, jobs.Input{})
	e.addBackup(t, "k0", 0)
	e.addBackup(t, "k1", 100)
	res, err := e.svc.Apply(context.Background(), e.jobID)
	if err != nil || res.Deleted != 0 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestSweepAppliesToAllJobsWithPolicy(t *testing.T) {
	e := newEnv(t, jobs.Input{RetentionKeepDays: keep(10)})
	e.addBackup(t, "fresh", 0)
	e.addBackup(t, "stale", 20)
	total, err := e.svc.Sweep(context.Background())
	if err != nil || total != 1 {
		t.Fatalf("total = %d err=%v", total, err)
	}
	if len(*e.deleted) != 1 || (*e.deleted)[0] != "stale" {
		t.Fatalf("deleted = %v", *e.deleted)
	}
}
```

- [ ] **Step 5: Jalankan, pastikan gagal**

Run: `go test ./internal/retention/ -v`
Expected: FAIL (`undefined: NewService`)

- [ ] **Step 6: Implementasi service**

`internal/retention/service.go`:
```go
package retention

import (
	"context"
	"errors"
	"fmt"
	"time"

	"vaultory/internal/accounts"
	"vaultory/internal/executions"
	"vaultory/internal/jobs"
	"vaultory/internal/storage"
)

type Candidate struct {
	DestID      string    `json:"destination_id"`
	ExecutionID string    `json:"execution_id"`
	AccountID   string    `json:"account_id"`
	AccountName string    `json:"account_name"`
	ObjectKey   string    `json:"object_key"`
	Created     time.Time `json:"created_at"`
}

type Result struct {
	Deleted int      `json:"deleted"`
	Errors  []string `json:"errors"`
}

type Service struct {
	exec     *executions.Store
	jobs     *jobs.Store
	accounts *accounts.Store
	factory  accounts.ProviderFactory
	now      func() time.Time
}

func NewService(exec *executions.Store, jobsStore *jobs.Store, acc *accounts.Store, factory accounts.ProviderFactory) *Service {
	return &Service{exec: exec, jobs: jobsStore, accounts: acc, factory: factory, now: time.Now}
}

func (s *Service) SetClock(f func() time.Time) { s.now = f }

func policyOf(j jobs.Job) Policy { return Policy{KeepLast: j.RetentionKeepLast, KeepDays: j.RetentionKeepDays} }

// candidates mengelompokkan objek sukses per akun, lalu menerapkan kebijakan per kelompok.
func (s *Service) candidates(ctx context.Context, j jobs.Job) ([]Candidate, error) {
	p := policyOf(j)
	if !p.Active() {
		return nil, nil
	}
	objs, err := s.exec.SuccessfulObjects(ctx, j.ID)
	if err != nil {
		return nil, err
	}
	byAccount := map[string][]executions.ObjectRef{}
	var order []string
	for _, o := range objs {
		if _, ok := byAccount[o.AccountID]; !ok {
			order = append(order, o.AccountID)
		}
		byAccount[o.AccountID] = append(byAccount[o.AccountID], o)
	}
	var out []Candidate
	for _, accID := range order {
		group := byAccount[accID]
		items := make([]Item, len(group))
		byID := map[string]executions.ObjectRef{}
		for i, o := range group {
			items[i] = Item{ID: o.DestID, Created: o.Created}
			byID[o.DestID] = o
		}
		name := accID
		if a, err := s.accounts.Get(ctx, accID); err == nil {
			name = a.Name
		}
		for _, it := range Select(items, p, s.now()) {
			o := byID[it.ID]
			out = append(out, Candidate{DestID: o.DestID, ExecutionID: o.ExecutionID, AccountID: accID, AccountName: name,
				ObjectKey: o.ObjectKey, Created: o.Created})
		}
	}
	return out, nil
}

// Preview (dry-run) mengembalikan objek yang akan dihapus tanpa menghapus apa pun.
func (s *Service) Preview(ctx context.Context, jobID string) ([]Candidate, error) {
	j, err := s.jobs.Get(ctx, jobID)
	if err != nil {
		return nil, err
	}
	return s.candidates(ctx, j)
}

// Apply menghapus kandidat. Kegagalan satu objek dicatat dan tidak menghentikan yang lain.
func (s *Service) Apply(ctx context.Context, jobID string) (Result, error) {
	j, err := s.jobs.Get(ctx, jobID)
	if err != nil {
		return Result{}, err
	}
	cands, err := s.candidates(ctx, j)
	if err != nil {
		return Result{}, err
	}
	var res Result
	for _, c := range cands {
		if err := s.deleteOne(ctx, c); err != nil {
			msg := fmt.Sprintf("%s on %s: %v", c.ObjectKey, c.AccountName, err)
			res.Errors = append(res.Errors, msg)
			s.exec.AddLog(ctx, c.ExecutionID, "warn", "retention", "retention failed to delete "+msg)
			continue
		}
		res.Deleted++
		s.exec.AddLog(ctx, c.ExecutionID, "info", "retention", fmt.Sprintf("retention deleted %s from %s", c.ObjectKey, c.AccountName))
	}
	return res, nil
}

func (s *Service) deleteOne(ctx context.Context, c Candidate) error {
	acc, err := s.accounts.Get(ctx, c.AccountID)
	if err != nil {
		return err
	}
	prov, err := s.factory.Build(ctx, acc)
	if err != nil {
		return err
	}
	if err := prov.Delete(ctx, c.ObjectKey); err != nil && !errors.Is(err, storage.ErrNotFound) {
		return err
	}
	return s.exec.MarkDestDeleted(ctx, c.DestID)
}

// Sweep menerapkan retention pada semua job yang punya kebijakan; mengembalikan total objek terhapus.
func (s *Service) Sweep(ctx context.Context) (int, error) {
	all, err := s.jobs.List(ctx)
	if err != nil {
		return 0, err
	}
	total := 0
	for _, j := range all {
		if !policyOf(j).Active() {
			continue
		}
		res, err := s.Apply(ctx, j.ID)
		if err != nil {
			return total, err
		}
		total += res.Deleted
	}
	return total, nil
}
```
Catatan: `deleteOne` menghapus objek di provider **sebelum** menandai `deleted_at`; bila penandaan gagal setelah penghapusan berhasil, percobaan berikutnya memanggil `Delete` pada objek yang sudah tidak ada dan provider bersifat idempoten, jadi aman.

- [ ] **Step 7: Jalankan test**

Run: `gofmt -w internal/retention && go vet ./internal/retention/ && go test ./internal/retention/ -v`
Expected: PASS semua.

- [ ] **Step 8: Jalankan seluruh suite, commit**

Run: `go vet ./... && go test ./... -count=1`
Expected: PASS semua paket.

```bash
git add internal go.mod go.sum
git commit -m "feat(retention): per-destination retention selection, preview and apply"
```

---

## Self-Review (Plan 4a)

- **Spec coverage:** §5 state machine terpusat + uji transisi (Task 0) dan `Finish/Requeue/MarkRunningInterrupted` yang menegakkannya (Task 4); §4/§10 antrean persisten, klaim atomik FIFO, overlap dicegah atomik, `allow_overlap` (Task 4); §4 skema job: jadwal cron+timezone terverifikasi (`robfig/cron` parser + `LoadLocation`), retensi, zip level, destinasi multi-akun dengan `remote_dir` aman, job A→akun 1 dan job B→akun 2 diuji eksplisit (Task 3); §4 koneksi DB dengan password terenkripsi, tanpa membocorkan password, penghapusan diblokir bila dipakai (Task 2); §8.4 status per-destinasi independen, retry terjadwal (`next_retry_at`), reset hanya destinasi gagal saat requeue sehingga **tidak ada dump ulang** (Task 5); §9 retention per job per destinasi, dry-run, audit lewat `backup_logs` + `deleted_at` (Task 6); settings `missed_run_policy` (Task 1).
- **Belum di plan ini (sengaja → Plan 4b):** worker/pool/runner, backoff, scheduler + missed-run, health monitor, event hub/SSE, startup recovery, pembersihan staging, endpoint API koneksi/job/eksekusi/artifact/dashboard, wiring `app.go`.
- **Placeholder scan:** tidak ada TBD. Dua catatan kebersihan eksplisit: variabel penahan `_ = five`/`_ = manual`/`_ = ids` pada test dan `var _ = time.Now` di `artifacts.go` harus dihapus bila kompiler/vet menandai tidak terpakai.
- **Konsistensi tipe:** `domain.Status/DestStatus/Trigger` dipakai seragam; `executions.Execution/Artifact/Destination/DestSpec/ObjectRef/LogEntry/Filter`, error sentinel `ErrNotFound/ErrOverlap/ErrInvalidTransition/ErrNoArtifact`; `jobs.Input/Job/Destination/ErrBusy/ErrNameTaken/ValidationError` dan `jobs.Store.OnChange`; `connections.Input/Connection/Monitored/TargetFromInput/ValidationError/InUseError`; `retention.Service{Preview,Apply,Sweep}` memakai `accounts.ProviderFactory` dari Plan 3.
- **Risiko untuk diverifikasi saat eksekusi:** (1) `UPDATE ... RETURNING` dan row-value comparison `(a,b) < (SELECT ...)` memerlukan SQLite modern (modernc terbaru mendukung). (2) Window function tidak dipakai di plan ini. (3) Test `TestListFiltersAndPagination` bergantung pada urutan `(queued_at, id)`; waktu disimpan detik-presisi, jadi test memajukan jam per menit.
