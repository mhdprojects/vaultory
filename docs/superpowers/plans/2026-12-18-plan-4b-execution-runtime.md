# Vaultory Plan 4b — Execution Runtime (Runner, Pool, Recovery, Scheduler, Health Monitor) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Mesin yang benar-benar menjalankan backup: `Runner` (health gate → build artifact → upload paralel per destinasi dengan retry/backoff → status akhir → cleanup → retention), `Pool` (worker terbatas, cancel), recovery startup, maintenance berkala, `Scheduler` (cron + missed-run), `health.Service`/`Monitor` (pengecekan database berkala), dan hub event SSE.

**Architecture:** Semua komponen berdiri sendiri di atas store Plan 4a lewat interface kecil sehingga dapat diuji dengan fake. Runner tidak tahu cara membuat artifact atau provider (diinjeksi: `BuilderFactory`, `accounts.ProviderFactory`). Pembatalan memakai `context.WithCancelCause`: `ErrCancelled` = dibatalkan user → `cancelled`; pembatalan konteks lain = shutdown → `interrupted` (artifact tetap di staging untuk dilanjutkan).

**Tech Stack:** Go stdlib (`log/slog`, `sync`), `github.com/robfig/cron/v3`.

**Prasyarat:** Plan 1–4a selesai.

**Spec:** `docs/superpowers/specs/2026-12-18-vaultory-backup-design.md` §5, §7, §8.4, §10.

**Semantik yang ditetapkan:**
- Percobaan upload per destinasi = `1 + retry_attempts`; jeda `backoff(attempt)` eksponensial + jitter, tersimpan di `next_retry_at`. Runner menunggu dalam proses yang sama (slot worker terpakai) — cukup untuk default (30s, 60s, 120s).
- Build artifact diulang hingga `1 + retry_attempts` kali untuk kegagalan transien; kesalahan konfigurasi/health `unhealthy` bersifat permanen (tanpa ulang).
- Retry upload manual dan recovery startup menjalankan **eksekusi yang sama** dari artifact di staging (tanpa dump ulang). Bila file staging hilang, eksekusi `failed` dengan pesan jelas.
- Recovery startup: `running` → `interrupted`; eksekusi `interrupted` (≤ 24 jam) yang punya artifact di staging di-requeue otomatis; yang tidak punya artifact dibiarkan `interrupted` (dump **tidak** diulang otomatis).

**Konvensi:** perintah dari `D:\Development\vaultory`, Git Bash.

---

## File Structure

| File | Tanggung jawab |
|---|---|
| `internal/executions/model.go`, `store.go` (modifikasi) | `ErrNotCancellable`, `InterruptedSince` |
| `internal/connections/store.go` (modifikasi) | `Normalize` terekspor |
| `internal/config/config.go` (modifikasi) | `TempDir()` |
| `internal/events/hub.go` | pub/sub event untuk SSE |
| `internal/worker/backoff.go` | `Backoff` |
| `internal/worker/runner.go`, `upload.go` | `Runner`, build + upload + finalisasi |
| `internal/worker/pool.go` | `Pool` (claim loop, cancel, shutdown) |
| `internal/worker/recovery.go` | `Recover` |
| `internal/worker/maintenance.go` | `PurgeStaging`, `Maintenance` |
| `internal/scheduler/scheduler.go` | cron → enqueue, missed-run, next run |
| `internal/health/service.go`, `monitor.go` | `Service`, `Monitor` |

---

### Task 0: Tambahan kecil pada paket yang sudah ada

**Files:**
- Modify: `internal/executions/model.go`, `internal/executions/store.go`, `internal/connections/store.go`, `internal/config/config.go`
- Test: `internal/executions/recovery_query_test.go`, `internal/connections/normalize_test.go`; tambahan di `internal/config/config_test.go`

- [ ] **Step 1: Test (gagal dulu)**

`internal/executions/recovery_query_test.go`:
```go
package executions

import (
	"context"
	"testing"
	"time"

	"vaultory/internal/domain"
)

func TestInterruptedSince(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)

	mk := func(at time.Time) string {
		s.SetClock(func() time.Time { return at })
		e, _ := s.Enqueue(ctx, "j1", domain.TriggerManual, true)
		s.Claim(ctx)
		if err := s.Finish(ctx, e.ID, domain.StatusInterrupted, "x", 0, 0); err != nil {
			t.Fatal(err)
		}
		return e.ID
	}
	recent := mk(now.Add(-2 * time.Hour))
	mk(now.Add(-72 * time.Hour))
	got, err := s.InterruptedSince(ctx, now.Add(-24*time.Hour))
	if err != nil || len(got) != 1 || got[0] != recent {
		t.Fatalf("got %v err=%v, want [%s]", got, err, recent)
	}
}
```

`internal/connections/normalize_test.go`:
```go
package connections

import (
	"testing"

	"vaultory/internal/domain"
)

func TestNormalizeExported(t *testing.T) {
	in, err := Normalize(Input{Name: " a ", Type: domain.MySQL, Host: "h", Username: "u", Database: "d"}, false)
	if err != nil || in.Name != "a" || in.Port != 3306 || in.TLSMode != "disable" {
		t.Fatalf("%+v %v", in, err)
	}
	if _, err := Normalize(Input{Name: "a", Type: domain.MySQL, Host: "h", Username: "u", Database: "d"}, true); err == nil {
		t.Fatal("password required when requirePassword=true")
	}
}
```

Tambahkan ke `internal/config/config_test.go`:
```go
func TestTempDir(t *testing.T) {
	c := Default()
	c.DataDir = filepath.Join("x", "data")
	if got, want := c.TempDir(), filepath.Join("x", "data", "tmp"); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}
```

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/executions/ ./internal/connections/ ./internal/config/ -run 'InterruptedSince|NormalizeExported|TempDir' -v`
Expected: FAIL (`undefined: ...`)

- [ ] **Step 3: Implementasi**

Tambahkan ke `internal/executions/model.go` pada blok `var (...)` error:
```go
	ErrNotCancellable = errors.New("executions: execution is not queued or running")
```

Tambahkan ke `internal/executions/store.go`:
```go
// InterruptedSince mengembalikan id eksekusi interrupted yang selesai pada/setelah since (untuk recovery).
func (s *Store) InterruptedSince(ctx context.Context, since time.Time) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id FROM backup_executions WHERE status = 'interrupted' AND finished_at >= ? ORDER BY finished_at`, ts(since))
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
```

Tambahkan ke `internal/connections/store.go`:
```go
// Normalize menerapkan default dan validasi pada payload (untuk "test koneksi" sebelum disimpan).
func Normalize(in Input, requirePassword bool) (Input, error) {
	err := normalize(&in, requirePassword)
	return in, err
}
```

Tambahkan ke `internal/config/config.go`:
```go
func (c *Config) TempDir() string { return filepath.Join(c.DataDir, "tmp") }
```

- [ ] **Step 4: Jalankan test, commit**

Run: `gofmt -w internal && go test ./internal/executions/ ./internal/connections/ ./internal/config/ -v`
Expected: PASS

```bash
git add internal
git commit -m "feat: interrupted-since query, exported connection normalize, temp dir config"
```

---

### Task 1: Hub event (SSE) dan backoff

**Files:**
- Create: `internal/events/hub.go`, `internal/worker/backoff.go`
- Test: `internal/events/hub_test.go`, `internal/worker/backoff_test.go`

- [ ] **Step 1: Test (gagal dulu)**

`internal/events/hub_test.go`:
```go
package events

import (
	"testing"
	"time"
)

func recv(t *testing.T, ch <-chan Event) Event {
	t.Helper()
	select {
	case e := <-ch:
		return e
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for event")
		return Event{}
	}
}

func TestPublishReachesAllSubscribers(t *testing.T) {
	h := NewHub()
	a, cancelA := h.Subscribe()
	b, cancelB := h.Subscribe()
	defer cancelA()
	defer cancelB()
	h.Publish(Event{Type: "execution.updated", Data: map[string]any{"id": "1"}})
	if recv(t, a).Type != "execution.updated" || recv(t, b).Type != "execution.updated" {
		t.Fatal("both subscribers must receive the event")
	}
}

func TestCancelStopsDelivery(t *testing.T) {
	h := NewHub()
	ch, cancel := h.Subscribe()
	cancel()
	h.Publish(Event{Type: "x"})
	if _, ok := <-ch; ok {
		t.Fatal("channel must be closed after cancel")
	}
	cancel() // idempoten
}

func TestSlowSubscriberDoesNotBlockPublisher(t *testing.T) {
	h := NewHub()
	_, cancel := h.Subscribe() // tidak pernah membaca
	defer cancel()
	done := make(chan struct{})
	go func() {
		for i := 0; i < 1000; i++ {
			h.Publish(Event{Type: "x"})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("publisher blocked by slow subscriber")
	}
}
```

`internal/worker/backoff_test.go`:
```go
package worker

import (
	"testing"
	"time"
)

func TestBackoffGrowsAndCaps(t *testing.T) {
	mid := func() float64 { return 0.5 } // jitter faktor 1.0
	init, max := 30*time.Second, 900*time.Second
	want := []time.Duration{30 * time.Second, 60 * time.Second, 120 * time.Second, 240 * time.Second, 480 * time.Second, 900 * time.Second, 900 * time.Second}
	for i, w := range want {
		if got := Backoff(i+1, init, max, mid); got != w {
			t.Errorf("attempt %d: got %v, want %v", i+1, got, w)
		}
	}
}

func TestBackoffJitterRange(t *testing.T) {
	init, max := 100*time.Second, time.Hour
	if got := Backoff(1, init, max, func() float64 { return 0 }); got != 80*time.Second {
		t.Errorf("min jitter = %v", got)
	}
	if got := Backoff(1, init, max, func() float64 { return 1 }); got != 120*time.Second {
		t.Errorf("max jitter = %v", got)
	}
	if got := Backoff(1, 900*time.Second, 900*time.Second, func() float64 { return 1 }); got != 900*time.Second {
		t.Errorf("jitter must not exceed max, got %v", got)
	}
}

func TestBackoffHugeAttemptDoesNotOverflow(t *testing.T) {
	if got := Backoff(200, 30*time.Second, 900*time.Second, func() float64 { return 0.5 }); got != 900*time.Second {
		t.Errorf("got %v", got)
	}
	if got := Backoff(0, 30*time.Second, 900*time.Second, func() float64 { return 0.5 }); got != 30*time.Second {
		t.Errorf("attempt 0 treated as 1, got %v", got)
	}
}
```

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/events/ ./internal/worker/ -v`
Expected: FAIL (`undefined: NewHub`, `undefined: Backoff`)

- [ ] **Step 3: Implementasi hub**

`internal/events/hub.go`:
```go
// Package events adalah pub/sub in-process untuk Server-Sent Events.
package events

import "sync"

type Event struct {
	Type string `json:"type"`
	Data any    `json:"data"`
}

type Hub struct {
	mu   sync.Mutex
	subs map[chan Event]struct{}
}

func NewHub() *Hub { return &Hub{subs: map[chan Event]struct{}{}} }

// Subscribe mengembalikan channel (buffer 64) dan fungsi cancel yang idempoten.
func (h *Hub) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 64)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			h.mu.Lock()
			delete(h.subs, ch)
			h.mu.Unlock()
			close(ch)
		})
	}
}

// Publish tidak pernah memblokir: subscriber yang lambat kehilangan event.
func (h *Hub) Publish(e Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- e:
		default:
		}
	}
}
```

- [ ] **Step 4: Implementasi backoff**

`internal/worker/backoff.go`:
```go
// Package worker menjalankan eksekusi backup: runner, pool, recovery, dan maintenance.
package worker

import "time"

// Backoff = min(max, initial * 2^(attempt-1)) dengan jitter ±20% (rnd ∈ [0,1)), tidak pernah melebihi max.
func Backoff(attempt int, initial, max time.Duration, rnd func() float64) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	d := initial
	for i := 1; i < attempt && d < max; i++ {
		d *= 2
	}
	if d > max {
		d = max
	}
	factor := 0.8 + 0.4*rnd()
	d = time.Duration(float64(d) * factor)
	if d > max {
		d = max
	}
	return d
}
```

- [ ] **Step 5: Jalankan test, commit**

Run: `gofmt -w internal && go test ./internal/events/ ./internal/worker/ -v`
Expected: PASS

```bash
git add internal/events internal/worker
git commit -m "feat(events,worker): sse event hub and exponential backoff with jitter"
```

---

### Task 2: Runner — kontrak, build artifact, health gate

**Files:**
- Create: `internal/worker/runner.go`
- Test: `internal/worker/runner_test.go` (helper + test build/health; test upload ditambah di Task 3)

- [ ] **Step 1: Helper test dan test build (gagal dulu)**

`internal/worker/runner_test.go`:
```go
package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"vaultory/internal/accounts"
	"vaultory/internal/backup/pipeline"
	"vaultory/internal/config"
	"vaultory/internal/connections"
	"vaultory/internal/database/dbtest"
	"vaultory/internal/domain"
	"vaultory/internal/events"
	"vaultory/internal/executions"
	"vaultory/internal/jobs"
	"vaultory/internal/retention"
	"vaultory/internal/secret"
	"vaultory/internal/storage"
)

// ---- fakes ----

// testSHA: SHA-256 hex valid (64 karakter) untuk fixture SaveArtifact langsung.
var testSHA = strings.Repeat("a", 64)

// zipSHA: SHA-256 hex dari isi yang ditulis fakeBuilder untuk job bernama name.
func zipSHA(name string) string {
	sum := sha256.Sum256([]byte("ZIPDATA:" + name))
	return hex.EncodeToString(sum[:])
}

type fakeBuilder struct {
	mu      sync.Mutex
	staging string
	dbCalls int
	fCalls  int
	failN   int // gagalkan N panggilan pertama
	lastDB  pipeline.DBJob
	onStage func(domain.Stage)
	log     func(string, domain.Stage, string)
}

func (f *fakeBuilder) make(execID, name string) (pipeline.Result, error) {
	dir := filepath.Join(f.staging, execID)
	os.MkdirAll(dir, 0o755)
	file := pipeline.ArtifactFileName(name, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	path := filepath.Join(dir, file)
	content := []byte("ZIPDATA:" + name)
	if err := os.WriteFile(path, content, 0o644); err != nil {
		return pipeline.Result{}, err
	}
	return pipeline.Result{Path: path, FileName: file, Size: int64(len(content)), SHA256: zipSHA(name), Entries: 1, FilesCount: 2, Bytes: 10}, nil
}

func (f *fakeBuilder) maybeFail() error {
	if f.failN > 0 {
		f.failN--
		return errors.New("dump exploded")
	}
	return nil
}

func (f *fakeBuilder) Database(ctx context.Context, j pipeline.DBJob) (pipeline.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dbCalls++
	f.lastDB = j
	if f.onStage != nil {
		f.onStage(domain.StageDumping)
	}
	if err := f.maybeFail(); err != nil {
		return pipeline.Result{}, err
	}
	return f.make(j.ExecutionID, j.Name)
}

func (f *fakeBuilder) Files(ctx context.Context, j pipeline.FilesJob) (pipeline.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fCalls++
	if f.onStage != nil {
		f.onStage(domain.StageArchiving)
	}
	if err := f.maybeFail(); err != nil {
		return pipeline.Result{}, err
	}
	return f.make(j.ExecutionID, j.Name)
}

type fakeHealth struct {
	res   domain.HealthResult
	calls int
	saved []domain.HealthStatus
}

func (h *fakeHealth) Check(ctx context.Context, t domain.DBTarget) domain.HealthResult {
	h.calls++
	return h.res
}
func (h *fakeHealth) Save(ctx context.Context, id string, r domain.HealthResult) (bool, error) {
	h.saved = append(h.saved, r.Status)
	return true, nil
}

type fakeRetention struct{ calls []string }

func (r *fakeRetention) Apply(ctx context.Context, jobID string) (retention.Result, error) {
	r.calls = append(r.calls, jobID)
	return retention.Result{}, nil
}

type recPublisher struct {
	mu     sync.Mutex
	events []events.Event
}

func (p *recPublisher) Publish(e events.Event) {
	p.mu.Lock()
	p.events = append(p.events, e)
	p.mu.Unlock()
}

// wrapProv membungkus provider lokal agar upload bisa digagalkan/diblokir/dihitung per akun.
type wrapProv struct {
	storage.Provider
	f    *flakyFactory
	accID string
}

func (w wrapProv) Upload(ctx context.Context, key string, r io.Reader, size int64) error {
	w.f.mu.Lock()
	w.f.uploads[w.accID]++
	fail := w.f.fail[w.accID]
	block := w.f.block[w.accID]
	w.f.mu.Unlock()
	if block {
		<-ctx.Done()
		return ctx.Err()
	}
	if fail != nil {
		return fail
	}
	return w.Provider.Upload(ctx, key, r, size)
}

type flakyFactory struct {
	inner   accounts.Factory
	mu      sync.Mutex
	fail    map[string]error
	block   map[string]bool
	uploads map[string]int
}

func (f *flakyFactory) Build(ctx context.Context, a accounts.Account) (storage.Provider, error) {
	p, err := f.inner.Build(ctx, a)
	if err != nil {
		return nil, err
	}
	return wrapProv{Provider: p, f: f, accID: a.ID}, nil
}

// ---- environment ----

type env struct {
	r         *Runner
	exec      *executions.Store
	jobs      *jobs.Store
	accs      *accounts.Store
	conns     *connections.Store
	fb        *fakeBuilder
	hc        *fakeHealth
	fac       *flakyFactory
	ret       *fakeRetention
	pub       *recPublisher
	staging   string
	acc       [2]accounts.Account
	dirs      [2]string
	sleeps    []time.Duration
	sleepLock sync.Mutex
}

func newEnv(t *testing.T, retry int) *env {
	t.Helper()
	db := dbtest.New(t)
	box, _ := secret.NewBox(bytes.Repeat([]byte{5}, 32))
	e := &env{
		exec: executions.NewStore(db), jobs: jobs.NewStore(db), accs: accounts.NewStore(db, box),
		conns: connections.NewStore(db, box), staging: t.TempDir(),
		hc: &fakeHealth{res: domain.HealthResult{Status: domain.Healthy}}, ret: &fakeRetention{}, pub: &recPublisher{},
		fac: &flakyFactory{fail: map[string]error{}, block: map[string]bool{}, uploads: map[string]int{}},
	}
	e.fb = &fakeBuilder{staging: e.staging}
	for i := range e.acc {
		e.dirs[i] = t.TempDir()
		cfg, _ := json.Marshal(map[string]string{"base_path": e.dirs[i]})
		a, err := e.accs.Create(context.Background(), accounts.Input{
			Name: fmt.Sprintf("local-%d", i+1), Provider: accounts.ProviderLocal, Config: cfg,
			Secrets: storage.Secrets{Password: fmt.Sprintf("TOPSECRET%d", i+1)}})
		if err != nil {
			t.Fatal(err)
		}
		e.acc[i] = a
	}
	e.r = NewRunner(Deps{
		Exec: e.exec, Jobs: e.jobs, Conns: e.conns, Accounts: e.accs, Factory: e.fac,
		NewBuilder: func(onStage func(domain.Stage), log func(string, domain.Stage, string)) ArtifactBuilder {
			e.fb.onStage, e.fb.log = onStage, log
			return e.fb
		},
		Checker: e.hc, Health: e.hc, Retention: e.ret, Events: e.pub,
		Cfg:        config.WorkerConfig{MaxConcurrentJobs: 2, RetryAttempts: retry, RetryInitialDelaySeconds: 30, RetryMaxDelaySeconds: 900},
		StagingDir: e.staging,
		Sleep: func(ctx context.Context, d time.Duration) error {
			e.sleepLock.Lock()
			e.sleeps = append(e.sleeps, d)
			e.sleepLock.Unlock()
			return ctx.Err()
		},
		Rand: func() float64 { return 0.5 },
	})
	return e
}

func (e *env) filesJob(t *testing.T, name string, dests ...accounts.Account) jobs.Job {
	t.Helper()
	var ds []jobs.Destination
	for _, a := range dests {
		ds = append(ds, jobs.Destination{AccountID: a.ID, RemoteDir: "bk"})
	}
	j, err := e.jobs.Create(context.Background(), jobs.Input{Name: name, Type: jobs.TypeFiles,
		FilesConfig: json.RawMessage(`{"paths":["/x"]}`), Destinations: ds})
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func (e *env) claim(t *testing.T, jobID string) executions.Execution {
	t.Helper()
	ctx := context.Background()
	if _, err := e.exec.Enqueue(ctx, jobID, domain.TriggerManual, true); err != nil {
		t.Fatal(err)
	}
	c, err := e.exec.Claim(ctx)
	if err != nil || c == nil {
		t.Fatalf("claim: %v %v", c, err)
	}
	return *c
}

func (e *env) status(t *testing.T, id string) executions.Execution {
	t.Helper()
	x, err := e.exec.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func fileContent(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// ---- tests Task 2: build, health gate ----

func TestFilesJobBuildsArtifactAndCreatesDestinations(t *testing.T) {
	e := newEnv(t, 0)
	job := e.filesJob(t, "Docs Backup", e.acc[0], e.acc[1])
	x := e.claim(t, job.ID)
	e.r.Run(context.Background(), x)

	art, err := e.exec.ArtifactFor(context.Background(), x.ID)
	if err != nil || art == nil || art.SHA256 != zipSHA("Docs Backup") || art.FileName != "docs-backup-20260102-030405.zip" {
		t.Fatalf("artifact = %+v err=%v", art, err)
	}
	dests, _ := e.exec.Destinations(context.Background(), x.ID)
	if len(dests) != 2 {
		t.Fatalf("destinations = %d", len(dests))
	}
	wantKey := "bk/docs-backup/docs-backup-20260102-030405.zip"
	for _, d := range dests {
		if d.ObjectKey != wantKey {
			t.Errorf("object key = %q, want %q", d.ObjectKey, wantKey)
		}
	}
	if e.fb.fCalls != 1 || e.fb.dbCalls != 0 {
		t.Fatalf("builder calls files=%d db=%d", e.fb.fCalls, e.fb.dbCalls)
	}
}

func TestDatabaseJobUsesDecryptedTargetAndHealthGate(t *testing.T) {
	e := newEnv(t, 0)
	ctx := context.Background()
	conn, err := e.conns.Create(ctx, connections.Input{Name: "pg", Type: domain.Postgres, Host: "h", Username: "u", Password: "pw", Database: "appdb"})
	if err != nil {
		t.Fatal(err)
	}
	job, err := e.jobs.Create(ctx, jobs.Input{Name: "PG Nightly", Type: jobs.TypeDatabase, ConnectionID: conn.ID,
		Destinations: []jobs.Destination{{AccountID: e.acc[0].ID}}})
	if err != nil {
		t.Fatal(err)
	}
	x := e.claim(t, job.ID)
	e.r.Run(ctx, x)
	if e.hc.calls != 1 || e.fb.dbCalls != 1 {
		t.Fatalf("health calls=%d db calls=%d", e.hc.calls, e.fb.dbCalls)
	}
	if e.fb.lastDB.Target.Password != "pw" || e.fb.lastDB.Target.Database != "appdb" || e.fb.lastDB.ZipLevel != 6 {
		t.Fatalf("target = %+v", e.fb.lastDB)
	}
	if len(e.hc.saved) != 1 {
		t.Fatalf("health result must be recorded, saved=%v", e.hc.saved)
	}
}

func TestUnhealthyDatabaseFailsFastWithoutDumping(t *testing.T) {
	e := newEnv(t, 3)
	ctx := context.Background()
	conn, _ := e.conns.Create(ctx, connections.Input{Name: "pg", Type: domain.Postgres, Host: "h", Username: "u", Password: "pw", Database: "d"})
	job, _ := e.jobs.Create(ctx, jobs.Input{Name: "PG", Type: jobs.TypeDatabase, ConnectionID: conn.ID,
		Destinations: []jobs.Destination{{AccountID: e.acc[0].ID}}})
	e.hc.res = domain.HealthResult{Status: domain.Unhealthy, Message: "cannot connect: refused"}
	x := e.claim(t, job.ID)
	e.r.Run(ctx, x)
	got := e.status(t, x.ID)
	if got.Status != domain.StatusFailed || !strings.Contains(got.Error, "health check failed") || !strings.Contains(got.Error, "refused") {
		t.Fatalf("%+v", got)
	}
	if e.fb.dbCalls != 0 || len(e.sleeps) != 0 {
		t.Fatalf("must not dump or retry: dbCalls=%d sleeps=%v", e.fb.dbCalls, e.sleeps)
	}
}

func TestDegradedDatabaseProceedsWithWarning(t *testing.T) {
	e := newEnv(t, 0)
	ctx := context.Background()
	conn, _ := e.conns.Create(ctx, connections.Input{Name: "pg", Type: domain.Postgres, Host: "h", Username: "u", Password: "pw", Database: "d"})
	job, _ := e.jobs.Create(ctx, jobs.Input{Name: "PG", Type: jobs.TypeDatabase, ConnectionID: conn.ID,
		Destinations: []jobs.Destination{{AccountID: e.acc[0].ID}}})
	e.hc.res = domain.HealthResult{Status: domain.Degraded, Message: "pg_dump 14 is older than server 16"}
	x := e.claim(t, job.ID)
	e.r.Run(ctx, x)
	if e.fb.dbCalls != 1 {
		t.Fatal("degraded must still dump")
	}
	logs, _ := e.exec.Logs(ctx, x.ID, 0, 100)
	found := false
	for _, l := range logs {
		if l.Level == "warn" && strings.Contains(l.Message, "older than server") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected degraded warning in logs: %+v", logs)
	}
}

func TestBuildRetriesTransientFailuresThenFails(t *testing.T) {
	e := newEnv(t, 2)
	e.fb.failN = 10
	job := e.filesJob(t, "Docs", e.acc[0])
	x := e.claim(t, job.ID)
	e.r.Run(context.Background(), x)
	got := e.status(t, x.ID)
	if got.Status != domain.StatusFailed || !strings.Contains(got.Error, "dump exploded") {
		t.Fatalf("%+v", got)
	}
	if e.fb.fCalls != 3 || len(e.sleeps) != 2 {
		t.Fatalf("calls=%d sleeps=%v, want 3 calls and 2 sleeps", e.fb.fCalls, e.sleeps)
	}
	if e.sleeps[0] != 30*time.Second || e.sleeps[1] != 60*time.Second {
		t.Fatalf("backoff = %v", e.sleeps)
	}
	if art, _ := e.exec.ArtifactFor(context.Background(), x.ID); art != nil {
		t.Fatal("no artifact expected")
	}
	if _, err := os.Stat(filepath.Join(e.staging, x.ID)); err == nil {
		t.Fatal("staging directory must be cleaned after build failure")
	}
}

func TestBuildSucceedsAfterTransientFailure(t *testing.T) {
	e := newEnv(t, 2)
	e.fb.failN = 1
	job := e.filesJob(t, "Docs", e.acc[0])
	x := e.claim(t, job.ID)
	e.r.Run(context.Background(), x)
	if got := e.status(t, x.ID); got.Status != domain.StatusSucceeded {
		t.Fatalf("%+v", got)
	}
	if e.fb.fCalls != 2 {
		t.Fatalf("calls = %d", e.fb.fCalls)
	}
}

func TestMissingJobFails(t *testing.T) {
	e := newEnv(t, 0)
	job := e.filesJob(t, "Docs", e.acc[0])
	x := e.claim(t, job.ID)
	x.JobID = "does-not-exist"
	e.r.Run(context.Background(), x)
	if got := e.status(t, x.ID); got.Status != domain.StatusFailed || !strings.Contains(got.Error, "job unavailable") {
		t.Fatalf("%+v", got)
	}
}
```
Tambahkan `"io"` ke daftar import file test.

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/worker/ -v`
Expected: FAIL (`undefined: NewRunner`)

- [ ] **Step 3: Implementasi `runner.go`**

`internal/worker/runner.go`:
```go
package worker

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"time"

	"vaultory/internal/accounts"
	"vaultory/internal/backup/files"
	"vaultory/internal/backup/pipeline"
	"vaultory/internal/config"
	"vaultory/internal/connections"
	"vaultory/internal/domain"
	"vaultory/internal/events"
	"vaultory/internal/executions"
	"vaultory/internal/jobs"
	"vaultory/internal/retention"
	"vaultory/internal/storage"
)

// ErrCancelled dipakai sebagai cause pembatalan oleh user (beda dari shutdown aplikasi).
var ErrCancelled = errors.New("execution cancelled by user")

type permanentError struct{ err error }

func (p permanentError) Error() string { return p.err.Error() }
func (p permanentError) Unwrap() error { return p.err }

func permanent(format string, a ...any) error { return permanentError{fmt.Errorf(format, a...)} }

type logFunc func(level string, stage domain.Stage, msg string)

type ArtifactBuilder interface {
	Database(ctx context.Context, job pipeline.DBJob) (pipeline.Result, error)
	Files(ctx context.Context, job pipeline.FilesJob) (pipeline.Result, error)
}

type BuilderFactory func(onStage func(domain.Stage), log func(level string, stage domain.Stage, msg string)) ArtifactBuilder

type HealthChecker interface {
	Check(ctx context.Context, t domain.DBTarget) domain.HealthResult
}

type HealthRecorder interface {
	Save(ctx context.Context, connectionID string, r domain.HealthResult) (bool, error)
}

type Retainer interface {
	Apply(ctx context.Context, jobID string) (retention.Result, error)
}

type Publisher interface{ Publish(e events.Event) }

type nopPublisher struct{}

func (nopPublisher) Publish(events.Event) {}

type Deps struct {
	Exec       *executions.Store
	Jobs       *jobs.Store
	Conns      *connections.Store
	Accounts   *accounts.Store
	Factory    accounts.ProviderFactory
	NewBuilder BuilderFactory
	Checker    HealthChecker
	Health     HealthRecorder
	Retention  Retainer
	Events     Publisher
	Cfg        config.WorkerConfig
	StagingDir string
	Now        func() time.Time
	Sleep      func(ctx context.Context, d time.Duration) error
	Rand       func() float64
}

type Runner struct{ d Deps }

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func NewRunner(d Deps) *Runner {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Sleep == nil {
		d.Sleep = sleepCtx
	}
	if d.Rand == nil {
		d.Rand = rand.Float64
	}
	if d.Events == nil {
		d.Events = nopPublisher{}
	}
	return &Runner{d: d}
}

func (r *Runner) emitExec(e executions.Execution, status domain.Status, stage domain.Stage) {
	r.d.Events.Publish(events.Event{Type: "execution.updated", Data: map[string]any{
		"id": e.ID, "job_id": e.JobID, "status": status, "stage": stage}})
}

func (r *Runner) setStage(ctx context.Context, e executions.Execution, s domain.Stage) {
	r.d.Exec.SetStage(ctx, e.ID, s)
	r.emitExec(e, domain.StatusRunning, s)
}

func (r *Runner) finish(ctx context.Context, e executions.Execution, status domain.Status, msg string, files, bytes int64) {
	if err := r.d.Exec.Finish(ctx, e.ID, status, msg, files, bytes); err != nil {
		r.d.Exec.AddLog(ctx, e.ID, "error", "", "cannot record final status: "+err.Error())
		return
	}
	r.d.Exec.AddLog(ctx, e.ID, levelFor(status), "", fmt.Sprintf("execution %s", status))
	r.emitExec(e, status, domain.StageNone)
}

func levelFor(s domain.Status) string {
	switch s {
	case domain.StatusSucceeded:
		return "info"
	case domain.StatusCancelled, domain.StatusInterrupted, domain.StatusPartial:
		return "warn"
	}
	return "error"
}

// Run menjalankan satu eksekusi yang sudah diklaim (status running) sampai status akhir.
// ctx dibatalkan dengan cause ErrCancelled → cancelled; pembatalan lain → interrupted.
func (r *Runner) Run(ctx context.Context, e executions.Execution) {
	fctx := context.WithoutCancel(ctx) // penulisan status akhir tidak boleh ikut dibatalkan
	logf := func(level string, stage domain.Stage, msg string) {
		r.d.Exec.AddLog(fctx, e.ID, level, string(stage), msg)
	}

	job, err := r.d.Jobs.Get(fctx, e.JobID)
	if err != nil {
		r.finish(fctx, e, domain.StatusFailed, "job unavailable: "+err.Error(), e.FilesCount, e.BytesProcessed)
		return
	}
	art, err := r.d.Exec.ArtifactFor(fctx, e.ID)
	if err != nil {
		r.finish(fctx, e, domain.StatusFailed, "cannot read artifact state: "+err.Error(), e.FilesCount, e.BytesProcessed)
		return
	}

	switch {
	case art == nil:
		built, berr := r.build(ctx, e, job, logf)
		if berr != nil {
			os.RemoveAll(filepath.Join(r.d.StagingDir, e.ID))
			r.abort(ctx, e, nil, berr, 0, 0)
			return
		}
		art = &built.art
		e.FilesCount, e.BytesProcessed = built.files, built.bytes
	case !art.Staged || !fileExists(art.StagingPath):
		r.finish(fctx, e, domain.StatusFailed, "staged artifact is no longer available; run the job again", e.FilesCount, e.BytesProcessed)
		return
	default:
		logf("info", domain.StageUploading, "resuming from staged artifact "+art.FileName)
	}

	r.upload(ctx, e, art, logf)
	if ctx.Err() != nil {
		r.abort(ctx, e, art, ctx.Err(), e.FilesCount, e.BytesProcessed)
		return
	}
	r.conclude(fctx, e, job, art, logf)
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

type built struct {
	art          executions.Artifact
	files, bytes int64
}

func (r *Runner) build(ctx context.Context, e executions.Execution, job jobs.Job, logf logFunc) (built, error) {
	tries := 1 + r.d.Cfg.RetryAttempts
	initial := time.Duration(r.d.Cfg.RetryInitialDelaySeconds) * time.Second
	max := time.Duration(r.d.Cfg.RetryMaxDelaySeconds) * time.Second
	for attempt := 1; ; attempt++ {
		b, err := r.buildOnce(ctx, e, job, logf)
		if err == nil {
			return b, nil
		}
		var perm permanentError
		if ctx.Err() != nil || errors.As(err, &perm) || attempt >= tries {
			return built{}, err
		}
		delay := Backoff(attempt, initial, max, r.d.Rand)
		logf("warn", domain.StageNone, fmt.Sprintf("build attempt %d/%d failed: %v; retrying in %s", attempt, tries, err, delay.Round(time.Second)))
		if err := r.d.Sleep(ctx, delay); err != nil {
			return built{}, err
		}
	}
}

func (r *Runner) buildOnce(ctx context.Context, e executions.Execution, job jobs.Job, logf logFunc) (built, error) {
	fctx := context.WithoutCancel(ctx)
	b := r.d.NewBuilder(func(s domain.Stage) { r.setStage(fctx, e, s) }, logf)

	var res pipeline.Result
	var err error
	switch job.Type {
	case jobs.TypeDatabase:
		target, terr := r.d.Conns.Target(ctx, job.ConnectionID)
		if terr != nil {
			return built{}, permanent("database connection unavailable: %v", terr)
		}
		if herr := r.healthGate(ctx, job, target, logf); herr != nil {
			return built{}, herr
		}
		res, err = b.Database(ctx, pipeline.DBJob{ExecutionID: e.ID, Name: job.Name, Target: target, ZipLevel: job.ZipLevel})
	case jobs.TypeFiles:
		cfg, perr := files.ParseConfig(string(job.FilesConfig))
		if perr != nil {
			return built{}, permanent("%v", perr)
		}
		res, err = b.Files(ctx, pipeline.FilesJob{ExecutionID: e.ID, Name: job.Name, Config: cfg, ZipLevel: job.ZipLevel})
	default:
		return built{}, permanent("unknown job type %q", job.Type)
	}
	if err != nil {
		return built{}, err
	}

	art, err := r.d.Exec.SaveArtifact(fctx, executions.Artifact{ExecutionID: e.ID, FileName: res.FileName,
		SizeBytes: res.Size, SHA256: res.SHA256, StagingPath: res.Path})
	if err != nil {
		return built{}, permanent("cannot record artifact: %v", err)
	}
	slug := pipeline.Slug(job.Name)
	specs := make([]executions.DestSpec, 0, len(job.Destinations))
	for _, d := range job.Destinations {
		specs = append(specs, executions.DestSpec{AccountID: d.AccountID, ObjectKey: storage.JoinKey(d.RemoteDir, slug, res.FileName)})
	}
	if err := r.d.Exec.CreateDestinations(fctx, e.ID, specs); err != nil {
		return built{}, permanent("cannot create destinations: %v", err)
	}
	logf("info", domain.StageValidating, fmt.Sprintf("artifact %s ready (%d bytes)", res.FileName, res.Size))
	return built{art: art, files: res.FilesCount, bytes: res.Bytes}, nil
}

// healthGate memeriksa database sebelum dump agar kegagalan konfigurasi/jaringan cepat terlihat.
func (r *Runner) healthGate(ctx context.Context, job jobs.Job, target domain.DBTarget, logf logFunc) error {
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	res := r.d.Checker.Check(cctx, target)
	if changed, err := r.d.Health.Save(context.WithoutCancel(ctx), job.ConnectionID, res); err == nil && changed {
		r.d.Events.Publish(events.Event{Type: "health.changed", Data: map[string]any{
			"connection_id": job.ConnectionID, "status": res.Status, "message": res.Message}})
	}
	switch res.Status {
	case domain.Unhealthy:
		return permanent("database health check failed: %s", res.Message)
	case domain.Degraded:
		logf("warn", domain.StageDumping, "database health is degraded: "+res.Message)
	}
	logf("info", domain.StageDumping, fmt.Sprintf("database health check: %s (%d ms)", res.Status, res.LatencyMS))
	return nil
}

// abort menutup eksekusi yang berhenti sebelum selesai: cancel user, shutdown, atau kegagalan build.
func (r *Runner) abort(ctx context.Context, e executions.Execution, art *executions.Artifact, cause error, files, bytes int64) {
	fctx := context.WithoutCancel(ctx)
	switch {
	case ctx.Err() != nil && errors.Is(context.Cause(ctx), ErrCancelled):
		r.skipUnfinished(fctx, e.ID, "cancelled")
		if art != nil {
			r.cleanStaging(fctx, e.ID, art)
		} else {
			os.RemoveAll(filepath.Join(r.d.StagingDir, e.ID))
		}
		r.finish(fctx, e, domain.StatusCancelled, "cancelled by user", files, bytes)
	case ctx.Err() != nil:
		r.finish(fctx, e, domain.StatusInterrupted, "interrupted by application shutdown", files, bytes)
	default:
		r.finish(fctx, e, domain.StatusFailed, cause.Error(), files, bytes)
	}
}

func (r *Runner) skipUnfinished(ctx context.Context, execID, reason string) {
	dests, err := r.d.Exec.Destinations(ctx, execID)
	if err != nil {
		return
	}
	for _, d := range dests {
		if d.Status == domain.DestPending || d.Status == domain.DestUploading || (d.Status == domain.DestFailed && d.NextRetryAt != nil) {
			r.d.Exec.MarkDestSkipped(ctx, d.ID, reason)
		}
	}
}

// cleanStaging menghapus folder artifact eksekusi, hanya bila berada di bawah StagingDir.
func (r *Runner) cleanStaging(ctx context.Context, execID string, art *executions.Artifact) {
	dir := filepath.Clean(filepath.Dir(art.StagingPath))
	root := filepath.Clean(r.d.StagingDir) + string(filepath.Separator)
	if strings.HasPrefix(dir+string(filepath.Separator), root) && dir != filepath.Clean(r.d.StagingDir) {
		os.RemoveAll(dir)
	}
	r.d.Exec.ClearStaging(ctx, execID)
}

// conclude menentukan status akhir dari keadaan semua destinasi, membersihkan staging dan menjalankan retention.
func (r *Runner) conclude(ctx context.Context, e executions.Execution, job jobs.Job, art *executions.Artifact, logf logFunc) {
	dests, err := r.d.Exec.Destinations(ctx, e.ID)
	if err != nil {
		r.finish(ctx, e, domain.StatusFailed, "cannot read destinations: "+err.Error(), e.FilesCount, e.BytesProcessed)
		return
	}
	ok := 0
	var failedNames []string
	for _, d := range dests {
		if d.Status == domain.DestSucceeded {
			ok++
		} else {
			failedNames = append(failedNames, d.AccountName)
		}
	}
	switch {
	case len(dests) > 0 && ok == len(dests):
		r.cleanStaging(ctx, e.ID, art)
		r.finish(ctx, e, domain.StatusSucceeded, "", e.FilesCount, e.BytesProcessed)
	case ok > 0:
		r.finish(ctx, e, domain.StatusPartial,
			fmt.Sprintf("%d of %d destinations failed: %s", len(dests)-ok, len(dests), strings.Join(failedNames, ", ")),
			e.FilesCount, e.BytesProcessed)
	default:
		r.finish(ctx, e, domain.StatusFailed, "all destinations failed", e.FilesCount, e.BytesProcessed)
	}
	if ok > 0 && r.d.Retention != nil {
		if res, err := r.d.Retention.Apply(ctx, job.ID); err != nil {
			logf("warn", domain.StageNone, "retention failed: "+err.Error())
		} else if res.Deleted > 0 {
			logf("info", domain.StageNone, fmt.Sprintf("retention removed %d old artifact(s)", res.Deleted))
		}
	}
}
```

- [ ] **Step 4: Stub `upload` sementara agar paket terkompilasi**

Buat `internal/worker/upload.go` sementara (diganti penuh di Task 3):
```go
package worker

import (
	"context"

	"vaultory/internal/executions"
)

func (r *Runner) upload(ctx context.Context, e executions.Execution, art *executions.Artifact, logf logFunc) {}
```

- [ ] **Step 5: Jalankan test**

Run: `gofmt -w internal/worker && go test ./internal/worker/ -run 'FilesJob|Database|Unhealthy|Degraded|Build|MissingJob' -v`
Expected: PASS. Catatan: `TestFilesJobBuildsArtifactAndCreatesDestinations` tidak menunggu status akhir (upload masih stub); yang diuji hanya build dan pembuatan destinasi. `TestDatabaseJobUsesDecryptedTargetAndHealthGate` juga hanya memeriksa fase build.

- [ ] **Step 6: Commit**

```bash
git add internal/worker
git commit -m "feat(worker): runner build phase with health gate, build retry and abort handling"
```

---

### Task 3: Runner — fase upload, retry per destinasi, finalisasi

**Files:**
- Modify: `internal/worker/upload.go` (ganti stub)
- Test: `internal/worker/upload_test.go`

- [ ] **Step 1: Test (gagal dulu)**

`internal/worker/upload_test.go`:
```go
package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vaultory/internal/domain"
)

func TestSucceedsOnAllDestinationsAndCleansStaging(t *testing.T) {
	e := newEnv(t, 0)
	job := e.filesJob(t, "Docs Backup", e.acc[0], e.acc[1])
	x := e.claim(t, job.ID)
	e.r.Run(context.Background(), x)

	got := e.status(t, x.ID)
	if got.Status != domain.StatusSucceeded || got.Error != "" || got.FilesCount != 2 || got.BytesProcessed != 10 {
		t.Fatalf("%+v", got)
	}
	key := "bk/docs-backup/docs-backup-20260102-030405.zip"
	for i := range e.dirs {
		if c := fileContent(t, filepath.Join(e.dirs[i], filepath.FromSlash(key))); c != "ZIPDATA:Docs Backup" {
			t.Errorf("destination %d content = %q", i, c)
		}
	}
	if _, err := os.Stat(filepath.Join(e.staging, x.ID)); err == nil {
		t.Fatal("staging must be removed after full success")
	}
	art, _ := e.exec.ArtifactFor(context.Background(), x.ID)
	if art.Staged {
		t.Fatal("artifact must be marked as not staged")
	}
	dests, _ := e.exec.Destinations(context.Background(), x.ID)
	for _, d := range dests {
		if d.Status != domain.DestSucceeded || d.Attempts != 1 || d.BytesUploaded != art.SizeBytes {
			t.Errorf("destination %+v", d)
		}
	}
	if len(e.ret.calls) != 1 || e.ret.calls[0] != job.ID {
		t.Fatalf("retention calls = %v", e.ret.calls)
	}
	if len(e.pub.events) == 0 {
		t.Fatal("events must be published")
	}
}

func TestPartialThenRetryUploadReusesArtifactWithoutRebuild(t *testing.T) {
	e := newEnv(t, 1)
	ctx := context.Background()
	e.fac.fail[e.acc[1].ID] = errors.New("quota exceeded")
	job := e.filesJob(t, "Docs", e.acc[0], e.acc[1])
	x := e.claim(t, job.ID)
	e.r.Run(ctx, x)

	got := e.status(t, x.ID)
	if got.Status != domain.StatusPartial || !strings.Contains(got.Error, "1 of 2 destinations failed") || !strings.Contains(got.Error, "local-2") {
		t.Fatalf("%+v", got)
	}
	dests, _ := e.exec.Destinations(ctx, x.ID)
	if dests[0].Status != domain.DestSucceeded || dests[1].Status != domain.DestFailed ||
		dests[1].Attempts != 2 || dests[1].NextRetryAt != nil || dests[1].Error != "quota exceeded" {
		t.Fatalf("%+v", dests)
	}
	if len(e.sleeps) != 1 {
		t.Fatalf("one retry wait expected, sleeps=%v", e.sleeps)
	}
	if art, _ := e.exec.ArtifactFor(ctx, x.ID); !art.Staged {
		t.Fatal("artifact must stay staged while a destination is failed")
	}
	if len(e.ret.calls) != 1 {
		t.Fatalf("retention should still run after partial success: %v", e.ret.calls)
	}

	// perbaiki masalah, retry upload manual
	delete(e.fac.fail, e.acc[1].ID)
	if err := e.exec.Requeue(ctx, x.ID); err != nil {
		t.Fatal(err)
	}
	c, _ := e.exec.Claim(ctx)
	e.r.Run(ctx, *c)

	got = e.status(t, x.ID)
	if got.Status != domain.StatusSucceeded {
		t.Fatalf("%+v", got)
	}
	if e.fb.fCalls != 1 {
		t.Fatalf("artifact must not be rebuilt, builder called %d times", e.fb.fCalls)
	}
	if e.fac.uploads[e.acc[0].ID] != 1 {
		t.Fatalf("successful destination must not be re-uploaded, uploads = %d", e.fac.uploads[e.acc[0].ID])
	}
	if _, err := os.Stat(filepath.Join(e.staging, x.ID)); err == nil {
		t.Fatal("staging must be removed after the retry completes everything")
	}
}

func TestAllDestinationsFailMeansFailedAndKeepsArtifact(t *testing.T) {
	e := newEnv(t, 0)
	e.fac.fail[e.acc[0].ID] = errors.New("down")
	e.fac.fail[e.acc[1].ID] = errors.New("down")
	job := e.filesJob(t, "Docs", e.acc[0], e.acc[1])
	x := e.claim(t, job.ID)
	e.r.Run(context.Background(), x)
	got := e.status(t, x.ID)
	if got.Status != domain.StatusFailed || got.Error != "all destinations failed" {
		t.Fatalf("%+v", got)
	}
	if art, _ := e.exec.ArtifactFor(context.Background(), x.ID); !art.Staged {
		t.Fatal("artifact must be kept for retry")
	}
	if len(e.ret.calls) != 0 {
		t.Fatal("retention must not run when nothing was uploaded")
	}
}

func TestRetrySchedulesBackoffBetweenAttempts(t *testing.T) {
	e := newEnv(t, 3)
	e.fac.fail[e.acc[0].ID] = errors.New("flaky")
	job := e.filesJob(t, "Docs", e.acc[0])
	x := e.claim(t, job.ID)
	e.r.Run(context.Background(), x)
	// 4 percobaan total → 3 jeda: 30s, 60s, 120s (jitter netral)
	if len(e.sleeps) != 3 || e.sleeps[0].Seconds() != 30 || e.sleeps[1].Seconds() != 60 || e.sleeps[2].Seconds() != 120 {
		t.Fatalf("sleeps = %v", e.sleeps)
	}
	dests, _ := e.exec.Destinations(context.Background(), x.ID)
	if dests[0].Attempts != 4 {
		t.Fatalf("attempts = %d", dests[0].Attempts)
	}
}

func TestProviderErrorsAreRedactedFromStoredMessages(t *testing.T) {
	e := newEnv(t, 0)
	e.fac.fail[e.acc[0].ID] = errors.New("auth failed for password TOPSECRET1 on host")
	job := e.filesJob(t, "Docs", e.acc[0])
	x := e.claim(t, job.ID)
	e.r.Run(context.Background(), x)
	dests, _ := e.exec.Destinations(context.Background(), x.ID)
	if strings.Contains(dests[0].Error, "TOPSECRET1") || !strings.Contains(dests[0].Error, "auth failed") {
		t.Fatalf("destination error = %q", dests[0].Error)
	}
	logs, _ := e.exec.Logs(context.Background(), x.ID, 0, 200)
	for _, l := range logs {
		if strings.Contains(l.Message, "TOPSECRET1") {
			t.Fatalf("secret leaked in log: %q", l.Message)
		}
	}
}

func TestMissingStagedFileFailsWithoutRebuild(t *testing.T) {
	e := newEnv(t, 0)
	ctx := context.Background()
	e.fac.fail[e.acc[0].ID] = errors.New("down")
	job := e.filesJob(t, "Docs", e.acc[0])
	x := e.claim(t, job.ID)
	e.r.Run(ctx, x)
	art, _ := e.exec.ArtifactFor(ctx, x.ID)
	os.Remove(art.StagingPath)
	if err := e.exec.Requeue(ctx, x.ID); err != nil {
		t.Fatal(err)
	}
	c, _ := e.exec.Claim(ctx)
	e.r.Run(ctx, *c)
	got := e.status(t, x.ID)
	if got.Status != domain.StatusFailed || !strings.Contains(got.Error, "no longer available") {
		t.Fatalf("%+v", got)
	}
	if e.fb.fCalls != 1 {
		t.Fatalf("must not rebuild, calls = %d", e.fb.fCalls)
	}
}

func TestUserCancelDuringUploadMarksCancelledAndCleans(t *testing.T) {
	e := newEnv(t, 3)
	ctx := context.Background()
	e.fac.mu.Lock()
	e.fac.block[e.acc[1].ID] = true
	e.fac.mu.Unlock()
	job := e.filesJob(t, "Docs", e.acc[0], e.acc[1])
	x := e.claim(t, job.ID)

	rctx, cancel := context.WithCancelCause(ctx)
	done := make(chan struct{})
	go func() { e.r.Run(rctx, x); close(done) }()
	waitFor(t, "second destination to start uploading", func() bool {
		d, _ := e.exec.Destinations(ctx, x.ID)
		return len(d) == 2 && d[1].Status == domain.DestUploading
	})
	cancel(ErrCancelled)
	<-done

	got := e.status(t, x.ID)
	if got.Status != domain.StatusCancelled {
		t.Fatalf("%+v", got)
	}
	dests, _ := e.exec.Destinations(ctx, x.ID)
	if dests[0].Status != domain.DestSucceeded || dests[1].Status != domain.DestSkipped {
		t.Fatalf("%+v", dests)
	}
	if _, err := os.Stat(filepath.Join(e.staging, x.ID)); err == nil {
		t.Fatal("staging must be removed after user cancel")
	}
}

func TestShutdownMarksInterruptedAndKeepsStagingForResume(t *testing.T) {
	e := newEnv(t, 3)
	ctx := context.Background()
	e.fac.mu.Lock()
	e.fac.block[e.acc[0].ID] = true
	e.fac.mu.Unlock()
	job := e.filesJob(t, "Docs", e.acc[0])
	x := e.claim(t, job.ID)

	rctx, cancel := context.WithCancel(ctx) // pembatalan biasa = shutdown
	done := make(chan struct{})
	go func() { e.r.Run(rctx, x); close(done) }()
	waitFor(t, "destination uploading", func() bool {
		d, _ := e.exec.Destinations(ctx, x.ID)
		return len(d) == 1 && d[0].Status == domain.DestUploading
	})
	cancel()
	<-done

	if got := e.status(t, x.ID); got.Status != domain.StatusInterrupted {
		t.Fatalf("%+v", got)
	}
	if art, _ := e.exec.ArtifactFor(ctx, x.ID); !art.Staged {
		t.Fatal("artifact must remain staged for resume")
	}
	// requeue lalu lanjutkan tanpa dump ulang
	e.fac.mu.Lock()
	e.fac.block[e.acc[0].ID] = false
	e.fac.mu.Unlock()
	if err := e.exec.Requeue(ctx, x.ID); err != nil {
		t.Fatal(err)
	}
	c, _ := e.exec.Claim(ctx)
	e.r.Run(ctx, *c)
	if got := e.status(t, x.ID); got.Status != domain.StatusSucceeded || e.fb.fCalls != 1 {
		t.Fatalf("%+v builderCalls=%d", got, e.fb.fCalls)
	}
}
```

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/worker/ -run 'Succeeds|Partial|AllDestinations|RetrySchedules|Redacted|MissingStaged|UserCancel|Shutdown' -v`
Expected: FAIL (upload masih stub → status/isi tidak sesuai)

- [ ] **Step 3: Implementasi upload**

Ganti isi `internal/worker/upload.go`:
```go
package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"vaultory/internal/domain"
	"vaultory/internal/events"
	"vaultory/internal/executions"
	"vaultory/internal/storage"
)

const maxParallelUploads = 3

type countingReader struct {
	r interface{ Read([]byte) (int, error) }
	n atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

// upload mengunggah ke semua destinasi yang belum selesai, mengulang yang gagal sesuai jadwal backoff,
// sampai tidak ada lagi pekerjaan atau ctx dibatalkan. Tiap destinasi independen.
func (r *Runner) upload(ctx context.Context, e executions.Execution, art *executions.Artifact, logf logFunc) {
	fctx := context.WithoutCancel(ctx)
	r.setStage(fctx, e, domain.StageUploading)
	asOf := r.d.Now()
	for ctx.Err() == nil {
		if n := r.d.Now(); n.After(asOf) {
			asOf = n
		}
		dests, err := r.d.Exec.Destinations(fctx, e.ID)
		if err != nil {
			logf("error", domain.StageUploading, "cannot read destinations: "+err.Error())
			return
		}
		var due []executions.Destination
		var wake *time.Time
		for _, d := range dests {
			switch {
			case d.Status == domain.DestPending, d.Status == domain.DestUploading:
				due = append(due, d)
			case d.Status == domain.DestFailed && d.NextRetryAt != nil:
				if !d.NextRetryAt.After(asOf) {
					due = append(due, d)
				} else if wake == nil || d.NextRetryAt.Before(*wake) {
					t := *d.NextRetryAt
					wake = &t
				}
			}
		}
		if len(due) > 0 {
			r.uploadBatch(ctx, e, due, art, logf)
			continue
		}
		if wake == nil {
			return
		}
		wait := wake.Sub(asOf)
		logf("info", domain.StageUploading, fmt.Sprintf("waiting %s before retrying failed destinations", wait.Round(time.Second)))
		if err := r.d.Sleep(ctx, wait); err != nil {
			return
		}
		asOf = *wake
	}
}

func (r *Runner) uploadBatch(ctx context.Context, e executions.Execution, due []executions.Destination, art *executions.Artifact, logf logFunc) {
	sem := make(chan struct{}, maxParallelUploads)
	var wg sync.WaitGroup
	for _, d := range due {
		d := d
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			r.uploadOne(ctx, e, d, art, logf)
		}()
	}
	wg.Wait()
}

func (r *Runner) emitDest(e executions.Execution, d executions.Destination, status domain.DestStatus, bytes int64) {
	r.d.Events.Publish(events.Event{Type: "destination.updated", Data: map[string]any{
		"execution_id": e.ID, "id": d.ID, "account_id": d.AccountID, "status": status, "bytes_uploaded": bytes}})
}

func (r *Runner) uploadOne(ctx context.Context, e executions.Execution, d executions.Destination, art *executions.Artifact, logf logFunc) {
	fctx := context.WithoutCancel(ctx)
	if err := r.d.Exec.MarkDestUploading(fctx, d.ID); err != nil {
		logf("error", domain.StageUploading, "cannot start upload to "+d.AccountName+": "+err.Error())
		return
	}
	attempt := d.Attempts + 1
	r.emitDest(e, d, domain.DestUploading, 0)
	logf("info", domain.StageUploading, fmt.Sprintf("uploading to %s (attempt %d)", d.AccountName, attempt))

	err := r.transfer(ctx, e, d, art)
	if err == nil {
		r.d.Exec.MarkDestSucceeded(fctx, d.ID, art.SizeBytes)
		logf("info", domain.StageUploading, "uploaded to "+d.AccountName)
		r.emitDest(e, d, domain.DestSucceeded, art.SizeBytes)
		return
	}
	if ctx.Err() != nil {
		return // dibatalkan: status diurus oleh abort()
	}
	var next *time.Time
	if attempt <= r.d.Cfg.RetryAttempts {
		delay := Backoff(attempt, time.Duration(r.d.Cfg.RetryInitialDelaySeconds)*time.Second,
			time.Duration(r.d.Cfg.RetryMaxDelaySeconds)*time.Second, r.d.Rand)
		t := r.d.Now().Add(delay)
		next = &t
	}
	r.d.Exec.MarkDestFailed(fctx, d.ID, err.Error(), next)
	if next != nil {
		logf("warn", domain.StageUploading, fmt.Sprintf("upload to %s failed: %v (will retry)", d.AccountName, err))
	} else {
		logf("error", domain.StageUploading, fmt.Sprintf("upload to %s failed: %v", d.AccountName, err))
	}
	r.emitDest(e, d, domain.DestFailed, 0)
}

// transfer mengunggah file staging ke satu destinasi lalu memverifikasi ukuran di sisi remote.
// Pesan error sudah di-redact dari rahasia akun.
func (r *Runner) transfer(ctx context.Context, e executions.Execution, d executions.Destination, art *executions.Artifact) error {
	acc, err := r.d.Accounts.Get(ctx, d.AccountID)
	if err != nil {
		return fmt.Errorf("storage account unavailable: %w", err)
	}
	err = r.transferWith(ctx, e, d, art, acc.Secrets)
	if err == nil {
		return nil
	}
	return errors.New(redactSecrets(err.Error(), acc.Secrets))
}

func redactSecrets(msg string, s storage.Secrets) string {
	for _, v := range []string{s.Password, s.PrivateKey, s.Passphrase, s.ClientSecret, s.RefreshToken, s.AccessKey, s.SecretKey} {
		if v != "" {
			msg = strings.ReplaceAll(msg, v, "***")
		}
	}
	return msg
}

func (r *Runner) transferWith(ctx context.Context, e executions.Execution, d executions.Destination, art *executions.Artifact, _ storage.Secrets) error {
	acc, err := r.d.Accounts.Get(ctx, d.AccountID)
	if err != nil {
		return err
	}
	prov, err := r.d.Factory.Build(ctx, acc)
	if err != nil {
		return err
	}
	f, err := os.Open(art.StagingPath)
	if err != nil {
		return fmt.Errorf("cannot open staged artifact: %w", err)
	}
	defer f.Close()

	cr := &countingReader{r: f}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				n := cr.n.Load()
				r.d.Exec.SetDestProgress(context.WithoutCancel(ctx), d.ID, n)
				r.emitDest(e, d, domain.DestUploading, n)
			}
		}
	}()
	uerr := prov.Upload(ctx, d.ObjectKey, cr, art.SizeBytes)
	close(stop)
	wg.Wait()
	if uerr != nil {
		return uerr
	}
	obj, err := prov.Stat(ctx, d.ObjectKey)
	if err != nil {
		return fmt.Errorf("upload verification failed: %w", err)
	}
	if obj.Size != art.SizeBytes {
		return fmt.Errorf("upload verification failed: remote size %d, expected %d", obj.Size, art.SizeBytes)
	}
	return nil
}
```
Catatan: `transfer` memanggil `Accounts.Get` dua kali (sekali untuk rahasia redaksi, sekali di `transferWith`). Rapikan menjadi satu: ubah `transferWith` menerima `acc accounts.Account` dan hapus parameter `storage.Secrets`; lakukan saat mengimplementasikan (perilaku test tidak berubah). Tambahkan import `accounts` bila dipakai.

- [ ] **Step 4: Rapikan duplikasi `Accounts.Get`**

Ubah `transfer`/`transferWith` menjadi:
```go
func (r *Runner) transfer(ctx context.Context, e executions.Execution, d executions.Destination, art *executions.Artifact) error {
	acc, err := r.d.Accounts.Get(ctx, d.AccountID)
	if err != nil {
		return fmt.Errorf("storage account unavailable: %w", err)
	}
	if err := r.transferWith(ctx, e, d, art, acc); err != nil {
		return errors.New(redactSecrets(err.Error(), acc.Secrets))
	}
	return nil
}

func (r *Runner) transferWith(ctx context.Context, e executions.Execution, d executions.Destination, art *executions.Artifact, acc accounts.Account) error {
	prov, err := r.d.Factory.Build(ctx, acc)
	...
```
(sisa isi `transferWith` tetap, tanpa baris `acc, err := r.d.Accounts.Get(...)` di awalnya) dan tambahkan import `"vaultory/internal/accounts"`.

- [ ] **Step 5: Jalankan seluruh test worker**

Run: `gofmt -w internal/worker && go vet ./internal/worker/ && go test ./internal/worker/ -race -v`
Expected: PASS semua (termasuk test Task 2). Jalankan dengan `-race` untuk memastikan tidak ada data race pada progress goroutine.

- [ ] **Step 6: Commit**

```bash
git add internal/worker
git commit -m "feat(worker): parallel per-destination upload with verification, retry/backoff and finalization"
```

---

### Task 4: Pool, recovery, dan maintenance

**Files:**
- Create: `internal/worker/pool.go`, `internal/worker/recovery.go`, `internal/worker/maintenance.go`
- Test: `internal/worker/pool_test.go`, `internal/worker/recovery_test.go`, `internal/worker/maintenance_test.go`

- [ ] **Step 1: Test pool (gagal dulu)**

`internal/worker/pool_test.go`:
```go
package worker

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"vaultory/internal/database/dbtest"
	"vaultory/internal/domain"
	"vaultory/internal/executions"
)

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func poolStore(t *testing.T) (*executions.Store, *sql.DB) {
	t.Helper()
	db := dbtest.New(t)
	db.Exec(`INSERT INTO backup_jobs(id,name,job_type,files_config_json,created_at,updated_at)
		VALUES('j1','Job','files','{"paths":["/x"]}','x','x')`)
	return executions.NewStore(db), db
}

type gateRunner struct {
	cur, max, done atomic.Int32
	release        chan struct{}
	started        chan string
	mu             sync.Mutex
	causes         map[string]error
}

func newGateRunner() *gateRunner {
	return &gateRunner{release: make(chan struct{}), started: make(chan string, 16), causes: map[string]error{}}
}

func (g *gateRunner) Run(ctx context.Context, e executions.Execution) {
	n := g.cur.Add(1)
	for {
		m := g.max.Load()
		if n <= m || g.max.CompareAndSwap(m, n) {
			break
		}
	}
	g.started <- e.ID
	select {
	case <-g.release:
	case <-ctx.Done():
		g.mu.Lock()
		g.causes[e.ID] = context.Cause(ctx)
		g.mu.Unlock()
	}
	g.cur.Add(-1)
	g.done.Add(1)
}

func TestPoolBoundsConcurrency(t *testing.T) {
	store, _ := poolStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	g := newGateRunner()
	p := NewPool(store, g, 2, quietLog())
	p.SetPoll(20 * time.Millisecond)
	for i := 0; i < 4; i++ {
		if _, err := store.Enqueue(ctx, "j1", domain.TriggerManual, true); err != nil {
			t.Fatal(err)
		}
	}
	p.Start(ctx)
	waitFor(t, "two running", func() bool { return g.cur.Load() == 2 })
	time.Sleep(100 * time.Millisecond)
	if g.cur.Load() != 2 {
		t.Fatalf("concurrency must stay at 2, got %d", g.cur.Load())
	}
	close(g.release)
	waitFor(t, "all four done", func() bool { return g.done.Load() == 4 })
	if g.max.Load() != 2 {
		t.Fatalf("max concurrency = %d, want 2", g.max.Load())
	}
	cancel()
	if !p.Wait(2 * time.Second) {
		t.Fatal("pool did not stop")
	}
}

func TestWakePicksUpNewWorkQuickly(t *testing.T) {
	store, _ := poolStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	g := newGateRunner()
	close(g.release)
	p := NewPool(store, g, 1, quietLog())
	p.SetPoll(time.Hour) // hanya Wake yang bisa memicu
	p.Start(ctx)
	time.Sleep(50 * time.Millisecond)
	store.Enqueue(ctx, "j1", domain.TriggerManual, true)
	p.Wake()
	waitFor(t, "execution processed after Wake", func() bool { return g.done.Load() == 1 })
}

func TestCancelRunningUsesErrCancelledCause(t *testing.T) {
	store, _ := poolStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	g := newGateRunner()
	p := NewPool(store, g, 1, quietLog())
	p.SetPoll(20 * time.Millisecond)
	e, _ := store.Enqueue(ctx, "j1", domain.TriggerManual, true)
	p.Start(ctx)
	<-g.started
	if err := p.Cancel(ctx, e.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "runner observed cancel", func() bool { return g.done.Load() == 1 })
	g.mu.Lock()
	cause := g.causes[e.ID]
	g.mu.Unlock()
	if !errors.Is(cause, ErrCancelled) {
		t.Fatalf("cause = %v, want ErrCancelled", cause)
	}
}

func TestCancelQueuedAndUnknown(t *testing.T) {
	store, _ := poolStore(t)
	ctx := context.Background()
	p := NewPool(store, newGateRunner(), 1, quietLog()) // tidak di-start
	e, _ := store.Enqueue(ctx, "j1", domain.TriggerManual, true)
	if err := p.Cancel(ctx, e.ID); err != nil {
		t.Fatalf("cancel queued: %v", err)
	}
	if got, _ := store.Get(ctx, e.ID); got.Status != domain.StatusCancelled {
		t.Fatalf("%+v", got)
	}
	if err := p.Cancel(ctx, e.ID); !errors.Is(err, executions.ErrNotCancellable) {
		t.Fatalf("second cancel: %v", err)
	}
	if err := p.Cancel(ctx, "nope"); !errors.Is(err, executions.ErrNotCancellable) {
		t.Fatalf("unknown id: %v", err)
	}
}

func TestShutdownCancelsRunningWithoutUserCause(t *testing.T) {
	store, _ := poolStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	g := newGateRunner()
	p := NewPool(store, g, 1, quietLog())
	p.SetPoll(20 * time.Millisecond)
	e, _ := store.Enqueue(ctx, "j1", domain.TriggerManual, true)
	p.Start(ctx)
	<-g.started
	cancel()
	if !p.Wait(2 * time.Second) {
		t.Fatal("pool did not stop")
	}
	g.mu.Lock()
	cause := g.causes[e.ID]
	g.mu.Unlock()
	if errors.Is(cause, ErrCancelled) || !errors.Is(cause, context.Canceled) {
		t.Fatalf("shutdown cause = %v", cause)
	}
}
```

- [ ] **Step 2: Test recovery dan maintenance (gagal dulu)**

`internal/worker/recovery_test.go`:
```go
package worker

import (
	"context"
	"testing"
	"time"

	"vaultory/internal/domain"
	"vaultory/internal/executions"
)

func TestRecoverRequeuesInterruptedWithStagedArtifactOnly(t *testing.T) {
	store, db := poolStore(t)
	ctx := context.Background()
	db.Exec(`INSERT INTO storage_accounts(id,name,provider,created_at,updated_at) VALUES('a1','acc','local','x','x')`)

	// A: running dengan artifact + destinasi pending → harus di-requeue
	a, _ := store.Enqueue(ctx, "j1", domain.TriggerManual, true)
	store.Claim(ctx)
	if _, err := store.SaveArtifact(ctx, executions.Artifact{ExecutionID: a.ID, FileName: "a.zip", SizeBytes: 1, SHA256: testSHA, StagingPath: "/stage/a.zip"}); err != nil {
		t.Fatal(err)
	}
	store.CreateDestinations(ctx, a.ID, []executions.DestSpec{{AccountID: "a1", ObjectKey: "k"}})

	// B: running tanpa artifact (mati saat dump) → tetap interrupted, tidak dijalankan ulang
	b, _ := store.Enqueue(ctx, "j1", domain.TriggerManual, true)
	store.Claim(ctx)

	// C: queued → tidak disentuh
	c, _ := store.Enqueue(ctx, "j1", domain.TriggerManual, true)

	n, err := Recover(ctx, store, time.Now(), quietLog())
	if err != nil || n != 1 {
		t.Fatalf("requeued = %d err=%v", n, err)
	}
	ga, _ := store.Get(ctx, a.ID)
	gb, _ := store.Get(ctx, b.ID)
	gc, _ := store.Get(ctx, c.ID)
	if ga.Status != domain.StatusQueued || gb.Status != domain.StatusInterrupted || gc.Status != domain.StatusQueued {
		t.Fatalf("a=%s b=%s c=%s", ga.Status, gb.Status, gc.Status)
	}
}

func TestRecoverPicksUpRecentlyInterruptedFromGracefulShutdown(t *testing.T) {
	store, _ := poolStore(t)
	ctx := context.Background()
	a, _ := store.Enqueue(ctx, "j1", domain.TriggerManual, true)
	store.Claim(ctx)
	if _, err := store.SaveArtifact(ctx, executions.Artifact{ExecutionID: a.ID, FileName: "a.zip", SizeBytes: 1, SHA256: testSHA, StagingPath: "/stage/a.zip"}); err != nil {
		t.Fatal(err)
	}
	store.Finish(ctx, a.ID, domain.StatusInterrupted, "shutdown", 0, 0) // shutdown yang rapi

	n, err := Recover(ctx, store, time.Now(), quietLog())
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if got, _ := store.Get(ctx, a.ID); got.Status != domain.StatusQueued {
		t.Fatalf("status = %s", got.Status)
	}
}
```

`internal/worker/maintenance_test.go`:
```go
package worker

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"vaultory/internal/domain"
	"vaultory/internal/executions"
)

func TestPurgeStagingRemovesOnlyOldFinishedArtifacts(t *testing.T) {
	store, _ := poolStore(t)
	ctx := context.Background()
	staging := t.TempDir()
	now := time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC)

	mk := func(age time.Duration, finish bool) (id, dir string) {
		store.SetClock(func() time.Time { return now.Add(-age) })
		e, _ := store.Enqueue(ctx, "j1", domain.TriggerManual, true)
		store.Claim(ctx)
		dir = filepath.Join(staging, e.ID)
		os.MkdirAll(dir, 0o755)
		os.WriteFile(filepath.Join(dir, "x.zip"), []byte("z"), 0o644)
		if _, err := store.SaveArtifact(ctx, executions.Artifact{ExecutionID: e.ID, FileName: "x.zip", SizeBytes: 1, SHA256: testSHA, StagingPath: filepath.Join(dir, "x.zip")}); err != nil {
			t.Fatal(err)
		}
		if finish {
			store.Finish(ctx, e.ID, domain.StatusFailed, "x", 0, 0)
		}
		return e.ID, dir
	}
	oldID, oldDir := mk(10*24*time.Hour, true)
	_, newDir := mk(1*24*time.Hour, true)
	_, runDir := mk(10*24*time.Hour, false) // masih running: jangan disentuh

	n, err := PurgeStaging(ctx, store, staging, 7*24*time.Hour, now)
	if err != nil || n != 1 {
		t.Fatalf("purged = %d err=%v", n, err)
	}
	if _, err := os.Stat(oldDir); err == nil {
		t.Fatal("old staged artifact must be removed")
	}
	for _, d := range []string{newDir, runDir} {
		if _, err := os.Stat(d); err != nil {
			t.Fatalf("%s must be kept", d)
		}
	}
	if a, _ := store.ArtifactFor(ctx, oldID); a.Staged {
		t.Fatal("staging flag must be cleared")
	}
}

func TestPurgeStagingNeverDeletesOutsideStagingDir(t *testing.T) {
	store, _ := poolStore(t)
	ctx := context.Background()
	staging := t.TempDir()
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "precious.txt"), []byte("keep"), 0o644)
	now := time.Now()
	store.SetClock(func() time.Time { return now.Add(-30 * 24 * time.Hour) })
	e, _ := store.Enqueue(ctx, "j1", domain.TriggerManual, true)
	store.Claim(ctx)
	if _, err := store.SaveArtifact(ctx, executions.Artifact{ExecutionID: e.ID, FileName: "x.zip", SizeBytes: 1, SHA256: testSHA, StagingPath: filepath.Join(outside, "x.zip")}); err != nil {
		t.Fatal(err)
	}
	store.Finish(ctx, e.ID, domain.StatusFailed, "x", 0, 0)

	if _, err := PurgeStaging(ctx, store, staging, time.Hour, now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(outside, "precious.txt")); err != nil {
		t.Fatal("files outside the staging dir must never be deleted")
	}
}

type fakeSweeper struct{ n int }

func (f *fakeSweeper) Sweep(ctx context.Context) (int, error) { f.n++; return 0, nil }

func TestMaintenanceRunOnceCallsAllTasks(t *testing.T) {
	store, _ := poolStore(t)
	sw := &fakeSweeper{}
	purged, pruned := 0, 0
	m := &Maintenance{Exec: store, Retention: sw, StagingDir: t.TempDir(), StagingMaxAge: time.Hour,
		PurgeSessions: func(ctx context.Context) error { purged++; return nil },
		PruneHealth:   func(ctx context.Context) error { pruned++; return nil },
		Log:           quietLog(), Now: time.Now}
	m.RunOnce(context.Background())
	if sw.n != 1 || purged != 1 || pruned != 1 {
		t.Fatalf("sweep=%d sessions=%d health=%d", sw.n, purged, pruned)
	}
}
```

- [ ] **Step 3: Jalankan, pastikan gagal**

Run: `go test ./internal/worker/ -run 'Pool|Wake|Cancel|Shutdown|Recover|Purge|Maintenance' -v`
Expected: FAIL (`undefined: NewPool`)

- [ ] **Step 4: Implementasi pool**

`internal/worker/pool.go`:
```go
package worker

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"vaultory/internal/domain"
	"vaultory/internal/executions"
)

// Runnable adalah yang dijalankan pool untuk tiap eksekusi yang diklaim.
type Runnable interface {
	Run(ctx context.Context, e executions.Execution)
}

type Pool struct {
	store   *executions.Store
	runner  Runnable
	n       int
	poll    time.Duration
	wake    chan struct{}
	log     *slog.Logger
	mu      sync.Mutex
	cancels map[string]context.CancelCauseFunc
	wg      sync.WaitGroup
}

func NewPool(store *executions.Store, runner Runnable, n int, log *slog.Logger) *Pool {
	if n < 1 {
		n = 1
	}
	return &Pool{store: store, runner: runner, n: n, poll: 2 * time.Second, log: log,
		wake: make(chan struct{}, n), cancels: map[string]context.CancelCauseFunc{}}
}

func (p *Pool) SetPoll(d time.Duration) { p.poll = d }

// Wake membangunkan satu worker yang sedang menunggu (dipanggil setelah Enqueue).
func (p *Pool) Wake() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// Start menjalankan n worker sampai ctx dibatalkan.
func (p *Pool) Start(ctx context.Context) {
	for i := 0; i < p.n; i++ {
		p.wg.Add(1)
		go p.loop(ctx)
	}
}

func (p *Pool) loop(ctx context.Context) {
	defer p.wg.Done()
	for ctx.Err() == nil {
		e, err := p.store.Claim(ctx)
		if err != nil {
			if ctx.Err() == nil {
				p.log.Error("claim execution", "error", err)
			}
			p.idle(ctx)
			continue
		}
		if e == nil {
			p.idle(ctx)
			continue
		}
		p.run(ctx, *e)
	}
}

func (p *Pool) idle(ctx context.Context) {
	t := time.NewTimer(p.poll)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-p.wake:
	case <-t.C:
	}
}

func (p *Pool) run(ctx context.Context, e executions.Execution) {
	ectx, cancel := context.WithCancelCause(ctx)
	p.mu.Lock()
	p.cancels[e.ID] = cancel
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.cancels, e.ID)
		p.mu.Unlock()
		cancel(nil)
	}()
	defer func() {
		if r := recover(); r != nil {
			p.log.Error("execution panicked", "execution", e.ID, "panic", r)
			p.store.Finish(context.WithoutCancel(ctx), e.ID, domain.StatusFailed, "internal error", 0, 0)
		}
	}()
	p.runner.Run(ectx, e)
}

// Cancel membatalkan eksekusi yang sedang berjalan di proses ini, atau yang masih queued.
func (p *Pool) Cancel(ctx context.Context, id string) error {
	p.mu.Lock()
	cancel, running := p.cancels[id]
	p.mu.Unlock()
	if running {
		cancel(ErrCancelled)
		return nil
	}
	ok, err := p.store.CancelQueued(ctx, id)
	if err != nil {
		return err
	}
	if !ok {
		return executions.ErrNotCancellable
	}
	return nil
}

// Wait menunggu semua worker berhenti (setelah ctx Start dibatalkan). false bila melewati timeout.
func (p *Pool) Wait(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() { p.wg.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

var _ = errors.New
```
Hapus `var _ = errors.New` dan import `errors` bila tidak dipakai.

- [ ] **Step 5: Implementasi recovery**

`internal/worker/recovery.go`:
```go
package worker

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"vaultory/internal/executions"
)

// Recover dijalankan sekali saat startup, sebelum pool dan scheduler berjalan.
//  1. Semua eksekusi running → interrupted (prosesnya sudah mati).
//  2. Eksekusi interrupted dalam 24 jam terakhir yang masih punya artifact di staging di-requeue; worker
//     melanjutkan upload dari artifact itu tanpa dump ulang.
//  3. Eksekusi tanpa artifact (mati saat dump) dibiarkan interrupted — dump tidak diulang otomatis.
func Recover(ctx context.Context, store *executions.Store, now time.Time, log *slog.Logger) (int, error) {
	marked, err := store.MarkRunningInterrupted(ctx)
	if err != nil {
		return 0, err
	}
	recent, err := store.InterruptedSince(ctx, now.Add(-24*time.Hour))
	if err != nil {
		return 0, err
	}
	seen := map[string]bool{}
	requeued := 0
	for _, id := range append(marked, recent...) {
		if seen[id] {
			continue
		}
		seen[id] = true
		switch err := store.Requeue(ctx, id); {
		case err == nil:
			requeued++
			store.AddLog(ctx, id, "info", "", "recovered after restart: resuming upload from staged artifact")
		case errors.Is(err, executions.ErrNoArtifact), errors.Is(err, executions.ErrInvalidTransition):
			store.AddLog(ctx, id, "warn", "", "interrupted by restart; no staged artifact to resume, run the job again")
		case errors.Is(err, executions.ErrOverlap):
			// job melarang overlap dan sudah ada eksekusi queued/running: biarkan run tetap interrupted
			log.Warn("recover execution skipped: job already has an active execution", "execution", id)
			store.AddLog(ctx, id, "warn", "", "interrupted by restart; job already has a queued or running execution, run the job again")
		default:
			log.Error("recover execution", "execution", id, "error", err)
		}
	}
	if len(marked) > 0 || requeued > 0 {
		log.Info("startup recovery", "interrupted", len(marked), "requeued", requeued)
	}
	return requeued, nil
}
```

- [ ] **Step 6: Implementasi maintenance**

`internal/worker/maintenance.go`:
```go
package worker

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"vaultory/internal/executions"
)

// PurgeStaging menghapus artifact staging milik eksekusi yang sudah berakhir dan lebih tua dari maxAge.
// Folder hanya dihapus bila benar-benar berada di bawah stagingDir.
func PurgeStaging(ctx context.Context, store *executions.Store, stagingDir string, maxAge time.Duration, now time.Time) (int, error) {
	arts, err := store.StagedArtifacts(ctx)
	if err != nil {
		return 0, err
	}
	root := filepath.Clean(stagingDir) + string(filepath.Separator)
	purged := 0
	for _, a := range arts {
		if now.Sub(a.CreatedAt) < maxAge {
			continue
		}
		dir := filepath.Clean(filepath.Dir(a.StagingPath))
		if strings.HasPrefix(dir+string(filepath.Separator), root) && dir != filepath.Clean(stagingDir) {
			os.RemoveAll(dir)
		}
		if err := store.ClearStaging(ctx, a.ExecutionID); err != nil {
			return purged, err
		}
		store.AddLog(ctx, a.ExecutionID, "info", "", "staged artifact removed after retention period")
		purged++
	}
	return purged, nil
}

type Sweeper interface {
	Sweep(ctx context.Context) (int, error)
}

type Maintenance struct {
	Exec          *executions.Store
	Retention     Sweeper
	StagingDir    string
	StagingMaxAge time.Duration // default 7 hari bila 0
	PurgeSessions func(ctx context.Context) error
	PruneHealth   func(ctx context.Context) error
	Interval      time.Duration // default 6 jam bila 0
	Log           *slog.Logger
	Now           func() time.Time
}

func (m *Maintenance) RunOnce(ctx context.Context) {
	maxAge := m.StagingMaxAge
	if maxAge == 0 {
		maxAge = 7 * 24 * time.Hour
	}
	now := m.Now
	if now == nil {
		now = time.Now
	}
	if n, err := PurgeStaging(ctx, m.Exec, m.StagingDir, maxAge, now()); err != nil {
		m.Log.Error("purge staging", "error", err)
	} else if n > 0 {
		m.Log.Info("staging purged", "artifacts", n)
	}
	if m.Retention != nil {
		if n, err := m.Retention.Sweep(ctx); err != nil {
			m.Log.Error("retention sweep", "error", err)
		} else if n > 0 {
			m.Log.Info("retention sweep", "deleted", n)
		}
	}
	if m.PurgeSessions != nil {
		if err := m.PurgeSessions(ctx); err != nil {
			m.Log.Error("purge sessions", "error", err)
		}
	}
	if m.PruneHealth != nil {
		if err := m.PruneHealth(ctx); err != nil {
			m.Log.Error("prune health history", "error", err)
		}
	}
}

// Run menjalankan RunOnce segera lalu berkala sampai ctx dibatalkan.
func (m *Maintenance) Run(ctx context.Context) {
	interval := m.Interval
	if interval == 0 {
		interval = 6 * time.Hour
	}
	m.RunOnce(ctx)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.RunOnce(ctx)
		}
	}
}
```

- [ ] **Step 7: Jalankan test**

Run: `gofmt -w internal/worker && go vet ./internal/worker/ && go test ./internal/worker/ -race -v`
Expected: PASS semua.

- [ ] **Step 8: Commit**

```bash
git add internal/worker
git commit -m "feat(worker): bounded pool with cancel, startup recovery, staging purge and maintenance loop"
```

---

### Task 5: Scheduler (cron → enqueue, missed run, next run)

**Files:**
- Create: `internal/scheduler/scheduler.go`
- Test: `internal/scheduler/scheduler_test.go`

- [ ] **Step 1: Test (gagal dulu)**

`internal/scheduler/scheduler_test.go`:
```go
package scheduler

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"vaultory/internal/domain"
	"vaultory/internal/executions"
	"vaultory/internal/jobs"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

type fakeJobs struct{ list []jobs.Job }

func (f *fakeJobs) ListScheduled(ctx context.Context) ([]jobs.Job, error) { return f.list, nil }

type fakeQueue struct {
	mu       sync.Mutex
	enqueued []string
	overlap  bool
	last     map[string]*time.Time
}

func (q *fakeQueue) Enqueue(ctx context.Context, jobID string, trig domain.Trigger, allowOverlap bool) (executions.Execution, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.overlap && !allowOverlap {
		return executions.Execution{}, executions.ErrOverlap
	}
	q.enqueued = append(q.enqueued, jobID+":"+string(trig))
	return executions.Execution{ID: "e", JobID: jobID}, nil
}

func (q *fakeQueue) LastQueuedAt(ctx context.Context, jobID string) (*time.Time, error) {
	return q.last[jobID], nil
}

func job(id, expr, tz string, created time.Time) jobs.Job {
	return jobs.Job{ID: id, Name: "Job " + id, ScheduleCron: expr, Timezone: tz, Enabled: true, CreatedAt: created}
}

func newSched(fj *fakeJobs, q *fakeQueue, policy string, now time.Time) (*Scheduler, *int) {
	woke := 0
	s := New(fj, q, func() { woke++ }, func(context.Context) string { return policy }, quiet())
	s.now = func() time.Time { return now }
	return s, &woke
}

func TestMissed(t *testing.T) {
	last := time.Date(2026, 3, 1, 3, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		spec string
		tz   string
		now  time.Time
		want bool
	}{
		{"before next fire", "0 2 * * *", "UTC", time.Date(2026, 3, 2, 1, 0, 0, 0, time.UTC), false},
		{"after next fire", "0 2 * * *", "UTC", time.Date(2026, 3, 2, 3, 0, 0, 0, time.UTC), true},
		{"timezone shifts the fire time", "0 2 * * *", "Asia/Jakarta", time.Date(2026, 3, 1, 20, 0, 0, 0, time.UTC), true}, // 03:00 WIB
		{"descriptor", "@hourly", "UTC", time.Date(2026, 3, 1, 4, 30, 0, 0, time.UTC), true},
	}
	for _, c := range cases {
		got, err := Missed(c.spec, c.tz, last, c.now)
		if err != nil || got != c.want {
			t.Errorf("%s: got %v err=%v, want %v", c.name, got, err, c.want)
		}
	}
	if _, err := Missed("garbage", "UTC", last, last); err == nil {
		t.Error("invalid spec must error")
	}
	if _, err := Missed("0 2 * * *", "Mars/Base", last, last); err == nil {
		t.Error("invalid timezone must error")
	}
}

func TestSyncRegistersValidJobsAndSkipsInvalid(t *testing.T) {
	now := time.Now()
	fj := &fakeJobs{list: []jobs.Job{
		job("a", "0 2 * * *", "UTC", now),
		job("b", "@every 1h", "Asia/Jakarta", now),
		job("bad", "not cron", "UTC", now),
		job("badtz", "0 2 * * *", "Mars/Base", now),
	}}
	s, _ := newSched(fj, &fakeQueue{}, "skip", now)
	s.start()
	defer s.Stop()
	if err := s.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := s.Count(); got != 2 {
		t.Fatalf("registered %d entries, want 2", got)
	}
	// ubah daftar job: satu dihapus
	fj.list = fj.list[:1]
	s.Sync(context.Background())
	if got := s.Count(); got != 1 {
		t.Fatalf("after resync %d entries, want 1", got)
	}
}

func TestNextRunReturnsEarliest(t *testing.T) {
	now := time.Now()
	fj := &fakeJobs{list: []jobs.Job{
		job("soon", "@every 1m", "UTC", now),
		job("later", "@every 1h", "UTC", now),
	}}
	s, _ := newSched(fj, &fakeQueue{}, "skip", now)
	s.start()
	defer s.Stop()
	s.Sync(context.Background())
	at, name, ok := s.NextRun()
	if !ok || name != "Job soon" || at.After(now.Add(2*time.Minute)) {
		t.Fatalf("next = %v %q %v", at, name, ok)
	}
	empty, _ := newSched(&fakeJobs{}, &fakeQueue{}, "skip", now)
	if _, _, ok := empty.NextRun(); ok {
		t.Fatal("no jobs: NextRun must report false")
	}
}

func TestTriggerEnqueuesAndWakes(t *testing.T) {
	q := &fakeQueue{}
	s, woke := newSched(&fakeJobs{}, q, "skip", time.Now())
	s.trigger(context.Background(), job("a", "@daily", "UTC", time.Now()), "schedule")
	if len(q.enqueued) != 1 || q.enqueued[0] != "a:schedule" || *woke != 1 {
		t.Fatalf("enqueued=%v woke=%d", q.enqueued, *woke)
	}
}

func TestTriggerOverlapIsSkippedQuietly(t *testing.T) {
	q := &fakeQueue{overlap: true}
	s, woke := newSched(&fakeJobs{}, q, "skip", time.Now())
	s.trigger(context.Background(), job("a", "@daily", "UTC", time.Now()), "schedule")
	if len(q.enqueued) != 0 || *woke != 0 {
		t.Fatalf("overlap must not enqueue: %v woke=%d", q.enqueued, *woke)
	}
	j := job("b", "@daily", "UTC", time.Now())
	j.AllowOverlap = true
	s.trigger(context.Background(), j, "schedule")
	if len(q.enqueued) != 1 {
		t.Fatal("allow_overlap must enqueue even with an active run")
	}
}

func TestCatchUpRunOnce(t *testing.T) {
	now := time.Date(2026, 3, 5, 12, 0, 0, 0, time.UTC)
	old := now.AddDate(0, 0, -3)
	recent := now.Add(-time.Hour)
	fj := &fakeJobs{list: []jobs.Job{
		job("stale", "0 2 * * *", "UTC", old),  // terakhir 3 hari lalu → terlewat
		job("fresh", "0 2 * * *", "UTC", old),  // baru jalan 1 jam lalu → tidak terlewat
		job("never", "0 2 * * *", "UTC", now.Add(-30*time.Minute)), // dibuat 30 menit lalu, belum ada jadwal lewat
	}}
	q := &fakeQueue{last: map[string]*time.Time{"fresh": &recent}}
	s, woke := newSched(fj, q, "run_once", now)
	s.catchUp(context.Background())
	if len(q.enqueued) != 1 || q.enqueued[0] != "stale:schedule" || *woke != 1 {
		t.Fatalf("enqueued=%v woke=%d", q.enqueued, *woke)
	}
}

func TestCatchUpSkipPolicyDoesNothing(t *testing.T) {
	now := time.Date(2026, 3, 5, 12, 0, 0, 0, time.UTC)
	fj := &fakeJobs{list: []jobs.Job{job("stale", "0 2 * * *", "UTC", now.AddDate(0, 0, -3))}}
	q := &fakeQueue{}
	s, _ := newSched(fj, q, "skip", now)
	s.catchUp(context.Background())
	if len(q.enqueued) != 0 {
		t.Fatalf("skip policy must not enqueue: %v", q.enqueued)
	}
}

var _ = errors.New
```
Hapus `var _ = errors.New` dan import `errors` bila tidak dipakai.

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/scheduler/ -v`
Expected: FAIL (`undefined: New`)

- [ ] **Step 3: Implementasi**

`internal/scheduler/scheduler.go`:
```go
// Package scheduler memicu job terjadwal: callback cron hanya meng-enqueue eksekusi.
package scheduler

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/robfig/cron/v3"

	"vaultory/internal/domain"
	"vaultory/internal/executions"
	"vaultory/internal/jobs"
	"vaultory/internal/settings"
)

var parser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

type JobSource interface {
	ListScheduled(ctx context.Context) ([]jobs.Job, error)
}

type Queue interface {
	Enqueue(ctx context.Context, jobID string, trigger domain.Trigger, allowOverlap bool) (executions.Execution, error)
	LastQueuedAt(ctx context.Context, jobID string) (*time.Time, error)
}

type entry struct {
	id   cron.EntryID
	name string
}

type Scheduler struct {
	jobs   JobSource
	q      Queue
	wake   func()
	policy func(ctx context.Context) string // "run_once" | "skip"
	log    *slog.Logger
	now    func() time.Time

	mu      sync.Mutex
	c       *cron.Cron
	entries map[string]entry
}

func New(j JobSource, q Queue, wake func(), policy func(ctx context.Context) string, log *slog.Logger) *Scheduler {
	return &Scheduler{jobs: j, q: q, wake: wake, policy: policy, log: log, now: time.Now, entries: map[string]entry{}}
}

func specFor(expr, tz string) string {
	if tz == "" {
		tz = "UTC"
	}
	return "CRON_TZ=" + tz + " " + expr
}

// Missed true bila ada waktu jadwal yang jatuh di antara last dan now.
func Missed(expr, tz string, last, now time.Time) (bool, error) {
	if _, err := time.LoadLocation(tz); err != nil {
		return false, err
	}
	sched, err := parser.Parse(specFor(expr, tz))
	if err != nil {
		return false, err
	}
	next := sched.Next(last)
	return !next.After(now), nil
}

func (s *Scheduler) start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.c == nil {
		s.c = cron.New(cron.WithParser(parser))
		s.c.Start()
	}
}

// Start menyalakan cron, memuat jadwal, lalu menjalankan catch-up jadwal yang terlewat (sesuai kebijakan).
func (s *Scheduler) Start(ctx context.Context) error {
	s.start()
	if err := s.Sync(ctx); err != nil {
		return err
	}
	s.catchUp(ctx)
	return nil
}

// Stop menghentikan cron dan menunggu callback yang sedang berjalan.
func (s *Scheduler) Stop() {
	s.mu.Lock()
	c := s.c
	s.mu.Unlock()
	if c != nil {
		<-c.Stop().Done()
	}
}

// Sync membangun ulang entri cron dari daftar job aktif yang terjadwal. Aman dipanggil berulang.
func (s *Scheduler) Sync(ctx context.Context) error {
	list, err := s.jobs.ListScheduled(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.c == nil {
		return errors.New("scheduler not started")
	}
	for _, e := range s.entries {
		s.c.Remove(e.id)
	}
	s.entries = map[string]entry{}
	for _, j := range list {
		j := j
		sched, err := parser.Parse(specFor(j.ScheduleCron, j.Timezone))
		if err != nil {
			s.log.Error("invalid schedule, job skipped", "job", j.Name, "schedule", j.ScheduleCron, "timezone", j.Timezone, "error", err)
			continue
		}
		id := s.c.Schedule(sched, cron.FuncJob(func() { s.trigger(context.Background(), j, domain.TriggerSchedule) }))
		s.entries[j.ID] = entry{id: id, name: j.Name}
	}
	return nil
}

func (s *Scheduler) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.entries)
}

// NextRun mengembalikan waktu eksekusi terdekat di antara semua job terjadwal.
func (s *Scheduler) NextRun() (time.Time, string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var best time.Time
	var name string
	found := false
	if s.c == nil {
		return best, name, false
	}
	for _, e := range s.entries {
		n := s.c.Entry(e.id).Next
		if n.IsZero() {
			continue
		}
		if !found || n.Before(best) {
			best, name, found = n, e.name, true
		}
	}
	return best, name, found
}

func (s *Scheduler) trigger(ctx context.Context, j jobs.Job, trig domain.Trigger) {
	_, err := s.q.Enqueue(ctx, j.ID, trig, j.AllowOverlap)
	switch {
	case errors.Is(err, executions.ErrOverlap):
		s.log.Info("scheduled run skipped: job already queued or running", "job", j.Name)
	case err != nil:
		s.log.Error("enqueue scheduled run", "job", j.Name, "error", err)
	default:
		s.log.Info("scheduled run enqueued", "job", j.Name, "trigger", string(trig))
		if s.wake != nil {
			s.wake()
		}
	}
}

// catchUp: bila kebijakan "run_once", job yang jadwalnya terlewat saat aplikasi mati dijalankan satu kali.
func (s *Scheduler) catchUp(ctx context.Context) {
	if s.policy(ctx) != settings.PolicyRunOnce {
		return
	}
	list, err := s.jobs.ListScheduled(ctx)
	if err != nil {
		s.log.Error("catch-up: list jobs", "error", err)
		return
	}
	now := s.now()
	for _, j := range list {
		last := j.CreatedAt
		if l, err := s.q.LastQueuedAt(ctx, j.ID); err == nil && l != nil && l.After(last) {
			last = *l
		}
		missed, err := Missed(j.ScheduleCron, j.Timezone, last, now)
		if err != nil {
			continue
		}
		if missed {
			s.log.Info("catching up missed schedule", "job", j.Name)
			s.trigger(ctx, j, domain.TriggerSchedule)
		}
	}
}
```
Test memanggil `s.trigger(ctx, job, "schedule")` dengan string literal; ini valid karena `domain.Trigger` adalah tipe string dan literal tak bertipe dapat dikonversi implisit.

**Catatan:** konstanta `settings.PolicyRunOnce`/`settings.PolicySkip` (beserta `Store.MissedRunPolicy`/`Store.Timezone` dan validasi `Set`) SUDAH ada dari Plan 4a. Jangan didefinisikan ulang; langkah ini tidak perlu mengubah `internal/settings/settings.go`.

- [ ] **Step 4: Jalankan test**

Run: `gofmt -w internal && go vet ./internal/scheduler/ && go test ./internal/scheduler/ -race -v`
Expected: PASS semua. Catatan: pada `TestCatchUpRunOnce`, job `never` dibuat 30 menit sebelum `now` (12:00) dan jadwal 02:00 → `Next(created)` jatuh keesokan hari → tidak terlewat.

- [ ] **Step 5: Commit**

```bash
git add internal
git commit -m "feat(scheduler): cron scheduler with overlap-safe enqueue, missed-run catch-up and next-run"
```

---

### Task 6: Health service dan monitor berkala

**Files:**
- Create: `internal/health/service.go`, `internal/health/monitor.go`
- Test: `internal/health/monitor_test.go`

- [ ] **Step 1: Test (gagal dulu)**

`internal/health/monitor_test.go`:
```go
package health

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"vaultory/internal/connections"
	"vaultory/internal/database/dbtest"
	"vaultory/internal/domain"
)

type fakeSource struct{ list []connections.Monitored }

func (f fakeSource) ListMonitored(ctx context.Context) ([]connections.Monitored, error) { return f.list, nil }

type recorder struct {
	mu      sync.Mutex
	checked []string
	changes []string
	status  domain.HealthStatus
}

func (r *recorder) check(ctx context.Context, t domain.DBTarget) domain.HealthResult {
	r.mu.Lock()
	r.checked = append(r.checked, t.Host)
	st := r.status
	r.mu.Unlock()
	return domain.HealthResult{Status: st, LatencyMS: 3, Message: "m"}
}

func (r *recorder) onChange(id string, res domain.HealthResult) {
	r.mu.Lock()
	r.changes = append(r.changes, id+":"+string(res.Status))
	r.mu.Unlock()
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func newMonitor(t *testing.T, list []connections.Monitored, rec *recorder) (*Monitor, *Store) {
	t.Helper()
	db := dbtest.New(t)
	for _, m := range list {
		seedConn(t, db, m.ID)
	}
	store := NewStore(db)
	svc := NewService(rec.check, store, rec.onChange)
	return NewMonitor(fakeSource{list}, svc, store, 4, 7, quiet()), store
}

func mon(id, host string, interval time.Duration) connections.Monitored {
	return connections.Monitored{ID: id, Name: id, Interval: interval, Target: domain.DBTarget{Type: domain.Postgres, Host: host}}
}

func TestRunOnceChecksOnlyDueConnections(t *testing.T) {
	rec := &recorder{status: domain.Healthy}
	list := []connections.Monitored{mon("c1", "h1", time.Minute), mon("c2", "h2", time.Hour)}
	m, store := newMonitor(t, list, rec)
	ctx := context.Background()

	// c2 baru dicek 1 menit lalu (interval 1 jam) → belum due; c1 belum pernah dicek → due
	store.now = func() time.Time { return time.Now().Add(-time.Minute) }
	store.Save(ctx, "c2", domain.HealthResult{Status: domain.Healthy})
	store.now = time.Now

	m.RunOnce(ctx)
	if len(rec.checked) != 1 || rec.checked[0] != "h1" {
		t.Fatalf("checked = %v, want only h1", rec.checked)
	}
	if r, _ := store.Latest(ctx, "c1"); r == nil || r.Status != domain.Healthy {
		t.Fatalf("result not stored: %+v", r)
	}
}

func TestRunOnceRechecksAfterIntervalElapsed(t *testing.T) {
	rec := &recorder{status: domain.Healthy}
	m, store := newMonitor(t, []connections.Monitored{mon("c1", "h1", time.Minute)}, rec)
	ctx := context.Background()
	store.now = func() time.Time { return time.Now().Add(-2 * time.Minute) }
	store.Save(ctx, "c1", domain.HealthResult{Status: domain.Healthy})
	store.now = time.Now
	m.RunOnce(ctx)
	if len(rec.checked) != 1 {
		t.Fatalf("overdue connection must be re-checked, checked=%v", rec.checked)
	}
}

func TestChangeCallbackOnlyOnStatusChange(t *testing.T) {
	rec := &recorder{status: domain.Healthy}
	m, store := newMonitor(t, []connections.Monitored{mon("c1", "h1", time.Second)}, rec)
	ctx := context.Background()
	m.RunOnce(ctx) // pertama: berubah (belum ada riwayat)
	store.now = func() time.Time { return time.Now().Add(time.Minute) }
	m.now = store.now
	m.RunOnce(ctx) // sama: tidak ada perubahan
	rec.mu.Lock()
	rec.status = domain.Unhealthy
	rec.mu.Unlock()
	store.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	m.now = store.now
	m.RunOnce(ctx) // berubah menjadi unhealthy
	if len(rec.changes) != 2 || rec.changes[0] != "c1:healthy" || rec.changes[1] != "c1:unhealthy" {
		t.Fatalf("changes = %v", rec.changes)
	}
}

func TestServiceCheckNowStoresAndReturns(t *testing.T) {
	rec := &recorder{status: domain.Degraded}
	db := dbtest.New(t)
	seedConn(t, db, "c1")
	store := NewStore(db)
	svc := NewService(rec.check, store, rec.onChange)
	res := svc.CheckNow(context.Background(), "c1", domain.DBTarget{Host: "h"})
	if res.Status != domain.Degraded {
		t.Fatalf("%+v", res)
	}
	if h, _ := svc.History(context.Background(), "c1", 10); len(h) != 1 {
		t.Fatalf("history = %d", len(h))
	}
	// CheckTarget (koneksi belum disimpan) tidak menyimpan apa pun
	svc.CheckTarget(context.Background(), domain.DBTarget{Host: "h"})
	if h, _ := svc.History(context.Background(), "c1", 10); len(h) != 1 {
		t.Fatal("CheckTarget must not persist")
	}
}

func TestPruneRemovesOldHistory(t *testing.T) {
	rec := &recorder{status: domain.Healthy}
	m, store := newMonitor(t, []connections.Monitored{mon("c1", "h1", time.Minute)}, rec)
	ctx := context.Background()
	store.now = func() time.Time { return time.Now().AddDate(0, 0, -30) }
	store.Save(ctx, "c1", domain.HealthResult{Status: domain.Healthy})
	store.now = time.Now
	store.Save(ctx, "c1", domain.HealthResult{Status: domain.Healthy})
	if err := m.Prune(ctx); err != nil {
		t.Fatal(err)
	}
	if h, _ := store.History(ctx, "c1", 10); len(h) != 1 {
		t.Fatalf("history after prune = %d", len(h))
	}
}
```
`seedConn` sudah didefinisikan di `store_test.go` pada paket `health` (Plan 2 Task 9).

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/health/ -run 'RunOnce|ChangeCallback|ServiceCheckNow|Prune' -v`
Expected: FAIL (`undefined: NewService`)

- [ ] **Step 3: Implementasi service**

`internal/health/service.go`:
```go
package health

import (
	"context"
	"time"

	"vaultory/internal/domain"
)

type CheckFunc func(ctx context.Context, t domain.DBTarget) domain.HealthResult

// ChangeFunc dipanggil saat status sebuah koneksi berubah (atau pengecekan pertama).
type ChangeFunc func(connectionID string, res domain.HealthResult)

// Service menggabungkan pengecekan, penyimpanan riwayat, dan notifikasi perubahan status.
type Service struct {
	check    CheckFunc
	store    *Store
	onChange ChangeFunc
}

func NewService(check CheckFunc, store *Store, onChange ChangeFunc) *Service {
	return &Service{check: check, store: store, onChange: onChange}
}

const checkTimeout = 25 * time.Second

// CheckNow memeriksa koneksi tersimpan, menyimpan hasilnya, dan memicu onChange bila status berubah.
func (s *Service) CheckNow(ctx context.Context, connectionID string, t domain.DBTarget) domain.HealthResult {
	cctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	res := s.check(cctx, t)
	changed, err := s.store.Save(context.WithoutCancel(ctx), connectionID, res)
	if err == nil && changed && s.onChange != nil {
		s.onChange(connectionID, res)
	}
	return res
}

// CheckTarget memeriksa target yang belum disimpan; hasilnya tidak dipersist.
func (s *Service) CheckTarget(ctx context.Context, t domain.DBTarget) domain.HealthResult {
	cctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	return s.check(cctx, t)
}

func (s *Service) Latest(ctx context.Context, connectionID string) (*Record, error) {
	return s.store.Latest(ctx, connectionID)
}

func (s *Service) History(ctx context.Context, connectionID string, limit int) ([]Record, error) {
	return s.store.History(ctx, connectionID, limit)
}
```

- [ ] **Step 4: Implementasi monitor**

`internal/health/monitor.go`:
```go
package health

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"vaultory/internal/connections"
)

type Source interface {
	ListMonitored(ctx context.Context) ([]connections.Monitored, error)
}

// Monitor memeriksa koneksi yang jatuh tempo (sesuai interval masing-masing) dengan konkurensi terbatas.
type Monitor struct {
	src           Source
	svc           *Service
	store         *Store
	maxConcurrent int
	retentionDays int
	tick          time.Duration
	now           func() time.Time
	log           *slog.Logger
}

func NewMonitor(src Source, svc *Service, store *Store, maxConcurrent, retentionDays int, log *slog.Logger) *Monitor {
	if maxConcurrent < 1 {
		maxConcurrent = 1
	}
	return &Monitor{src: src, svc: svc, store: store, maxConcurrent: maxConcurrent, retentionDays: retentionDays,
		tick: 10 * time.Second, now: time.Now, log: log}
}

// RunOnce memeriksa semua koneksi yang due dan menunggu hingga selesai.
func (m *Monitor) RunOnce(ctx context.Context) {
	list, err := m.src.ListMonitored(ctx)
	if err != nil {
		m.log.Error("health monitor: list connections", "error", err)
		return
	}
	now := m.now()
	sem := make(chan struct{}, m.maxConcurrent)
	var wg sync.WaitGroup
	for _, c := range list {
		last, err := m.store.Latest(ctx, c.ID)
		if err != nil {
			m.log.Error("health monitor: latest", "connection", c.Name, "error", err)
			continue
		}
		if last != nil && now.Sub(last.CheckedAt) < c.Interval {
			continue
		}
		c := c
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			m.svc.CheckNow(ctx, c.ID, c.Target)
		}()
	}
	wg.Wait()
}

// Prune menghapus riwayat lama (retention hari) dan membatasi 500 baris per koneksi.
func (m *Monitor) Prune(ctx context.Context) error {
	return m.store.Prune(ctx, m.now().AddDate(0, 0, -m.retentionDays), 500)
}

// Run memeriksa berkala sampai ctx dibatalkan.
func (m *Monitor) Run(ctx context.Context) {
	m.RunOnce(ctx)
	t := time.NewTicker(m.tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.RunOnce(ctx)
		}
	}
}
```
Catatan: `Store.now` dan `Monitor.now` memakai jam yang sama pada test lewat penugasan manual; pada produksi keduanya `time.Now`.

- [ ] **Step 5: Jalankan test**

Run: `gofmt -w internal/health && go vet ./internal/health/ && go test ./internal/health/ -race -v`
Expected: PASS semua (termasuk test Plan 2).

- [ ] **Step 6: Jalankan seluruh suite**

Run: `go vet ./... && go test ./... -count=1`
Expected: PASS semua paket.

- [ ] **Step 7: Commit**

```bash
git add internal
git commit -m "feat(health): health service and periodic monitor with change notifications and pruning"
```

---

## Self-Review (Plan 4b)

- **Spec coverage:** §4.1 handler tidak menjalankan backup/scheduler hanya enqueue (Scheduler.trigger → `Enqueue`; Runner di worker); §5 state machine dijalankan Runner lewat `Finish` (transisi ditegakkan store); status/stage dipisah (`setStage` event); §5 retry upload tanpa dump ulang + recovery (Task 3 `TestPartialThenRetryUploadReusesArtifactWithoutRebuild`, Task 4 recovery); cancel user vs shutdown (`ErrCancelled` cause → cancelled/interrupted); §7 health: gate sebelum dump (unhealthy gagal cepat tanpa retry, degraded lanjut dengan warning), monitor berkala dengan interval per koneksi, event hanya saat berubah, pruning; §8.4 upload paralel maks 3 per eksekusi, status independen per destinasi, verifikasi ukuran remote, backoff eksponensial+jitter, redaksi rahasia pada pesan error/log; §9 retention dipanggil setelah eksekusi dengan ≥1 upload sukses dan harian lewat maintenance; §10 overlap dicegah, missed-run `run_once`/`skip`, zona waktu per job (`CRON_TZ`), worker terbatas, graceful shutdown (pool.Wait), `next run` untuk dashboard; staging dibersihkan saat sukses penuh, dan dipurge setelah 7 hari dengan pengaman path.
- **Placeholder scan:** tidak ada TBD. Catatan kebersihan eksplisit: baris penahan `var _ = errors.New` (pool.go, scheduler_test.go) dan duplikasi `Accounts.Get` di `transfer` sudah ditandai untuk dirapikan (Task 3 Step 4).
- **Konsistensi tipe:** `worker.Deps/Runner/ArtifactBuilder/BuilderFactory/HealthChecker/HealthRecorder/Retainer/Publisher/Runnable/Pool/Maintenance/Sweeper`, `worker.ErrCancelled`, `executions.ErrNotCancellable`, `scheduler.New(jobs, queue, wake, policy, log)` + `Missed/Sync/Start/Stop/NextRun/Count`, `health.Service/Monitor/CheckFunc/ChangeFunc`, `settings.PolicyRunOnce/PolicySkip`, `events.Hub/Event` dipakai konsisten antar task dan akan dipakai Plan 4c.
- **Risiko untuk diverifikasi saat eksekusi:** (1) `TestShutdownMarksInterrupted...` bergantung pada `Finish` dengan konteks bebas-batal; jalankan dengan `-race`. (2) Test scheduler memanggil `s.start()` (cron nyata tetapi tanpa menunggu pemicu); callback cron tidak diuji lewat waktu nyata, hanya lewat `trigger` langsung. (3) Runner menunggu retry dalam proses yang sama sehingga satu slot worker terpakai selama jeda backoff (didokumentasikan).
