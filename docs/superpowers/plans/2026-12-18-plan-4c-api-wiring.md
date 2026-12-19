# Vaultory Plan 4c — API, Dashboard, SSE, and Runtime Wiring Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Membuka semua kemampuan Plan 4a/4b lewat REST API (`/connections`, `/jobs`, `/executions`, `/artifacts`, `/dashboard`, `/events` SSE), menambah layanan dashboard, lalu merangkai semuanya di `app.Run` (recovery → pool → scheduler → monitor → maintenance, dengan graceful shutdown).

**Architecture:** Handler tipis: validasi → panggil store/service → `writeJSON`/`writeError`. Handler yang memicu pekerjaan hanya meng-enqueue lalu `Pool.Wake()`. Dependensi runtime dimasukkan lewat interface kecil di paket `api` agar mudah diuji.

**Tech Stack:** chi v5, `net/http` SSE, paket-paket Plan 1–4b.

**Prasyarat:** Plan 1–4b selesai.

**Spec:** `docs/superpowers/specs/2026-12-18-vaultory-backup-design.md` §12 (API), §10.

**Konvensi API (dari Plan 1/3):** envelope `{data, error, request_id}`; helper `writeJSON`, `writeError`, `writeErrorDetails`, `decodeJSON`; semua rute di bawah `/api/v1`, terautentikasi dan CSRF-protected. Test API memakai harness `e.do(t, method, path, body, csrf, cookie...)` dan helper login dari `handlers_accounts_test.go` (Plan 3); Task 1 memperluas harness itu.

---

## File Structure

| File | Tanggung jawab |
|---|---|
| `internal/dashboard/service.go` | ringkasan dashboard |
| `internal/api/router.go` (modifikasi) | `Deps` baru + rute |
| `internal/api/errors.go` | `mapStoreError` bersama |
| `internal/api/handlers_connections.go` | CRUD koneksi + health |
| `internal/api/handlers_jobs.go` | CRUD job, run, retention preview/apply |
| `internal/api/handlers_executions.go` | list/detail/logs/cancel/retry-upload/artifacts |
| `internal/api/handlers_dashboard.go` | `/dashboard` + `/events` (SSE) |
| `internal/app/app.go` (modifikasi) | wiring runtime + graceful shutdown |

---

### Task 0: Layanan dashboard

**Files:**
- Create: `internal/dashboard/service.go`
- Test: `internal/dashboard/service_test.go`

- [ ] **Step 1: Test (gagal dulu)**

`internal/dashboard/service_test.go`:
```go
package dashboard

import (
	"context"
	"testing"
	"time"

	"vaultory/internal/domain"
)

type fakeExec struct {
	counts map[domain.Status]int
	last   *time.Time
	bytes  int64
}

func (f fakeExec) CountByStatus(context.Context) (map[domain.Status]int, error) { return f.counts, nil }
func (f fakeExec) LastBackupTime(context.Context) (*time.Time, error)           { return f.last, nil }
func (f fakeExec) TrackedBytes(context.Context) (int64, error)                  { return f.bytes, nil }

type fakeNext struct {
	at   time.Time
	name string
	ok   bool
}

func (f fakeNext) NextRun() (time.Time, string, bool) { return f.at, f.name, f.ok }

type fakeHealth struct{ statuses []domain.HealthStatus }

func (f fakeHealth) Statuses(context.Context) ([]domain.HealthStatus, error) { return f.statuses, nil }

func TestSummary(t *testing.T) {
	last := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	next := last.Add(24 * time.Hour)
	s := New(
		fakeExec{counts: map[domain.Status]int{domain.StatusRunning: 1, domain.StatusQueued: 2, domain.StatusFailed: 3, domain.StatusSucceeded: 10}, last: &last, bytes: 4096},
		fakeNext{at: next, name: "Nightly", ok: true},
		fakeHealth{statuses: []domain.HealthStatus{domain.Healthy, domain.Healthy, domain.Unhealthy, domain.Degraded}},
	)
	sum, err := s.Summary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if sum.Running != 1 || sum.Queued != 2 || sum.Failed != 3 || sum.Succeeded != 10 || sum.TrackedBytes != 4096 {
		t.Fatalf("%+v", sum)
	}
	if sum.LastBackupAt == nil || !sum.LastBackupAt.Equal(last) || sum.NextRun == nil || sum.NextRun.JobName != "Nightly" {
		t.Fatalf("%+v", sum)
	}
	if sum.Health.Healthy != 2 || sum.Health.Unhealthy != 1 || sum.Health.Degraded != 1 || sum.Health.Unknown != 0 {
		t.Fatalf("%+v", sum.Health)
	}
}

func TestSummaryEmpty(t *testing.T) {
	s := New(fakeExec{counts: map[domain.Status]int{}}, fakeNext{}, fakeHealth{})
	sum, err := s.Summary(context.Background())
	if err != nil || sum.LastBackupAt != nil || sum.NextRun != nil || sum.Running != 0 {
		t.Fatalf("%+v %v", sum, err)
	}
}
```

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/dashboard/ -v`
Expected: FAIL (`undefined: New`)

- [ ] **Step 3: Implementasi**

`internal/dashboard/service.go`:
```go
// Package dashboard merangkum status sistem untuk halaman utama.
package dashboard

import (
	"context"
	"time"

	"vaultory/internal/domain"
)

type ExecSource interface {
	CountByStatus(ctx context.Context) (map[domain.Status]int, error)
	LastBackupTime(ctx context.Context) (*time.Time, error)
	TrackedBytes(ctx context.Context) (int64, error)
}

type NextRunSource interface {
	NextRun() (time.Time, string, bool)
}

// HealthSource mengembalikan status terbaru tiap koneksi yang dipantau (kosong/"unknown" bila belum pernah dicek).
type HealthSource interface {
	Statuses(ctx context.Context) ([]domain.HealthStatus, error)
}

type NextRun struct {
	At      time.Time `json:"at"`
	JobName string    `json:"job_name"`
}

type HealthCounts struct {
	Healthy   int `json:"healthy"`
	Degraded  int `json:"degraded"`
	Unhealthy int `json:"unhealthy"`
	Unknown   int `json:"unknown"`
}

type Summary struct {
	Running      int          `json:"running"`
	Queued       int          `json:"queued"`
	Succeeded    int          `json:"succeeded"`
	Partial      int          `json:"partial"`
	Failed       int          `json:"failed"`
	LastBackupAt *time.Time   `json:"last_backup_at"`
	NextRun      *NextRun     `json:"next_run"`
	TrackedBytes int64        `json:"tracked_bytes"`
	Health       HealthCounts `json:"health"`
}

type Service struct {
	exec   ExecSource
	next   NextRunSource
	health HealthSource
}

func New(e ExecSource, n NextRunSource, h HealthSource) *Service {
	return &Service{exec: e, next: n, health: h}
}

func (s *Service) Summary(ctx context.Context) (Summary, error) {
	var out Summary
	counts, err := s.exec.CountByStatus(ctx)
	if err != nil {
		return out, err
	}
	out.Running, out.Queued = counts[domain.StatusRunning], counts[domain.StatusQueued]
	out.Succeeded, out.Partial, out.Failed = counts[domain.StatusSucceeded], counts[domain.StatusPartial], counts[domain.StatusFailed]
	if out.LastBackupAt, err = s.exec.LastBackupTime(ctx); err != nil {
		return out, err
	}
	if out.TrackedBytes, err = s.exec.TrackedBytes(ctx); err != nil {
		return out, err
	}
	if at, name, ok := s.next.NextRun(); ok {
		out.NextRun = &NextRun{At: at, JobName: name}
	}
	statuses, err := s.health.Statuses(ctx)
	if err != nil {
		return out, err
	}
	for _, st := range statuses {
		switch st {
		case domain.Healthy:
			out.Health.Healthy++
		case domain.Degraded:
			out.Health.Degraded++
		case domain.Unhealthy:
			out.Health.Unhealthy++
		default:
			out.Health.Unknown++
		}
	}
	return out, nil
}
```

- [ ] **Step 4: Jalankan test, commit**

Run: `gofmt -w internal/dashboard && go test ./internal/dashboard/ -v`
Expected: PASS

```bash
git add internal/dashboard
git commit -m "feat(dashboard): status summary service"
```

---

### Task 1: Router, error mapping, handler koneksi

**Files:**
- Modify: `internal/api/router.go`
- Create: `internal/api/errors.go`, `internal/api/handlers_connections.go`
- Test: `internal/api/handlers_connections_test.go`

- [ ] **Step 1: Perluas `Deps` dan harness test**

Pada `internal/api/router.go`, ganti `Deps` dengan:
```go
type WorkPool interface {
	Wake()
	Cancel(ctx context.Context, id string) error
}

type Deps struct {
	Auth        *auth.Service
	Accounts    *accounts.Service
	Connections *connections.Store
	Jobs        *jobs.Store
	Execs       *executions.Store
	Health      *health.Service
	Retention   *retention.Service
	Dashboard   *dashboard.Service
	Hub         *events.Hub
	Pool        WorkPool
	Version     string
	PublicURL   string
}
```
(tambah import `context` dan paket-paket terkait). Pada harness test di `handlers_accounts_test.go`, buat konstruktor `newFullEnv(t)` yang membangun semua dependensi nyata di atas `dbtest.New(t)`:
```go
func newFullEnv(t *testing.T) *testEnv {
	t.Helper()
	db := dbtest.New(t)
	box, _ := secret.NewBox(bytes.Repeat([]byte{6}, 32))
	accStore := accounts.NewStore(db, box)
	jobStore := jobs.NewStore(db)
	execStore := executions.NewStore(db)
	connStore := connections.NewStore(db, box)
	healthStore := health.NewStore(db)
	fake := func(ctx context.Context, tg domain.DBTarget) domain.HealthResult {
		return domain.HealthResult{Status: domain.Healthy, LatencyMS: 2, Message: "ok"}
	}
	hsvc := health.NewService(fake, healthStore, nil)
	pool := &fakePool{}
	deps := Deps{
		Auth: newAuthService(t, db), Accounts: accounts.NewService(accStore, accounts.NewFactory()),
		Connections: connStore, Jobs: jobStore, Execs: execStore, Health: hsvc,
		Retention: retention.NewService(execStore, jobStore, accStore, accounts.NewFactory()),
		Hub: events.NewHub(), Pool: pool, Version: "test",
	}
	deps.Dashboard = dashboard.New(execStore, noNext{}, healthStatuses{store: healthStore, conns: connStore})
	return startEnv(t, deps, db, pool) // gunakan pola httptest.NewServer(NewRouter(deps)) yang sama dengan newEnv Plan 3
}
```
dengan `fakePool` (`Wake` menghitung panggilan; `Cancel` mengembalikan `executions.ErrNotCancellable` bila id tak dikenal), `noNext` (`NextRun` → `ok=false`) dan `healthStatuses` (adapter `HealthSource`: untuk tiap koneksi di `conns.List`, ambil `store.Latest`, kembalikan statusnya, `""` bila belum ada). Adapter `healthStatuses` yang sama dipakai di `app.go` (Task 4) — letakkan di `internal/health/statuses.go`:
```go
package health

import (
	"context"

	"vaultory/internal/connections"
	"vaultory/internal/domain"
)

type StatusSource struct {
	Store *Store
	Conns *connections.Store
}

func (s StatusSource) Statuses(ctx context.Context) ([]domain.HealthStatus, error) {
	list, err := s.Conns.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]domain.HealthStatus, 0, len(list))
	for _, c := range list {
		rec, err := s.Store.Latest(ctx, c.ID)
		if err != nil {
			return nil, err
		}
		if rec == nil {
			out = append(out, "")
		} else {
			out = append(out, rec.Status)
		}
	}
	return out, nil
}
```
Di test, ganti `healthStatuses{...}` dengan `health.StatusSource{Store: healthStore, Conns: connStore}` dan hapus tipe `healthStatuses`.

- [ ] **Step 2: Test koneksi (gagal dulu)**

`internal/api/handlers_connections_test.go`:
```go
package api

import (
	"encoding/json"
	"strings"
	"testing"
)

const pgBody = `{"name":"prod-pg","db_type":"postgres","host":"db.local","username":"backup","password":"s3cret","database_name":"appdb"}`

func TestConnectionsRequireAuth(t *testing.T) {
	e := newFullEnv(t)
	if r := e.do(t, "GET", "/api/v1/connections", "", false); r.Code != 401 {
		t.Fatalf("want 401, got %d", r.Code)
	}
}

func TestConnectionCRUDNeverLeaksPassword(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	r := e.do(t, "POST", "/api/v1/connections", pgBody, true, c)
	if r.Code != 201 && r.Code != 200 {
		t.Fatalf("create: %d %s", r.Code, r.Body)
	}
	if strings.Contains(r.Body, "s3cret") {
		t.Fatalf("password leaked: %s", r.Body)
	}
	var created struct {
		Data struct {
			ID          string `json:"id"`
			PasswordSet bool   `json:"password_set"`
			Port        int    `json:"port"`
		} `json:"data"`
	}
	json.Unmarshal([]byte(r.Body), &created)
	if !created.Data.PasswordSet || created.Data.Port != 5432 {
		t.Fatalf("%+v", created.Data)
	}
	if r := e.do(t, "POST", "/api/v1/connections", pgBody, true, c); r.Code != 409 {
		t.Fatalf("duplicate must be 409, got %d", r.Code)
	}
	r = e.do(t, "GET", "/api/v1/connections", "", false, c)
	if strings.Contains(r.Body, "s3cret") || !strings.Contains(r.Body, "prod-pg") || !strings.Contains(r.Body, `"health"`) {
		t.Fatalf("list: %s", r.Body)
	}
	upd := `{"name":"prod-pg","db_type":"postgres","host":"other.local","username":"backup","database_name":"appdb"}`
	if r := e.do(t, "PUT", "/api/v1/connections/"+created.Data.ID, upd, true, c); r.Code != 200 {
		t.Fatalf("update w/o password: %d %s", r.Code, r.Body)
	}
	if r := e.do(t, "DELETE", "/api/v1/connections/"+created.Data.ID, "", true, c); r.Code != 200 {
		t.Fatalf("delete: %d", r.Code)
	}
	if r := e.do(t, "GET", "/api/v1/connections/"+created.Data.ID, "", false, c); r.Code != 404 {
		t.Fatalf("get after delete: %d", r.Code)
	}
}

func TestConnectionValidationReturns422(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	r := e.do(t, "POST", "/api/v1/connections", `{"name":"x","db_type":"oracle","host":"h","username":"u","password":"p","database_name":"d"}`, true, c)
	if r.Code != 422 || !strings.Contains(r.Body, "validation") || strings.Contains(r.Body, "connections:") {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	// test koneksi (belum disimpan) memakai validasi yang sama
	r = e.do(t, "POST", "/api/v1/connections/test", `{"name":"x","db_type":"postgres","host":"-x","username":"u","password":"p","database_name":"d"}`, true, c)
	if r.Code != 422 {
		t.Fatalf("test input validation: %d %s", r.Code, r.Body)
	}
}

func TestConnectionUnreadablePasswordIsRepairable(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	r := e.do(t, "POST", "/api/v1/connections", pgBody, true, c)
	var created struct{ Data struct{ ID string } }
	json.Unmarshal([]byte(r.Body), &created)
	// simulasikan password_enc korup (mis. kunci enkripsi salah); sesuaikan nama field harness bila berbeda
	if _, err := e.db.Exec(`UPDATE database_connections SET password_enc='v1:garbage'`); err != nil {
		t.Fatal(err)
	}
	// tampilan memakai GetTolerant: tetap bisa dilihat, dengan flag password_unreadable
	r = e.do(t, "GET", "/api/v1/connections/"+created.Data.ID, "", false, c)
	if r.Code != 200 || !strings.Contains(r.Body, `"password_unreadable":true`) {
		t.Fatalf("get: %d %s", r.Code, r.Body)
	}
	// check-now butuh dekripsi -> 409 secrets_unreadable
	r = e.do(t, "POST", "/api/v1/connections/"+created.Data.ID+"/health-check", "", true, c)
	if r.Code != 409 || !strings.Contains(r.Body, "secrets_unreadable") {
		t.Fatalf("check now: %d %s", r.Code, r.Body)
	}
	// riwayat health tetap terbaca
	if r := e.do(t, "GET", "/api/v1/connections/"+created.Data.ID+"/health", "", false, c); r.Code != 200 {
		t.Fatalf("history: %d %s", r.Code, r.Body)
	}
}

func TestHealthCheckEndpoints(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	r := e.do(t, "POST", "/api/v1/connections/test", pgBody, true, c)
	if r.Code != 200 || !strings.Contains(r.Body, `"healthy"`) {
		t.Fatalf("test unsaved: %d %s", r.Code, r.Body)
	}
	r = e.do(t, "POST", "/api/v1/connections", pgBody, true, c)
	var created struct{ Data struct{ ID string } }
	json.Unmarshal([]byte(r.Body), &created)
	r = e.do(t, "POST", "/api/v1/connections/"+created.Data.ID+"/health-check", "", true, c)
	if r.Code != 200 || !strings.Contains(r.Body, `"healthy"`) {
		t.Fatalf("check now: %d %s", r.Code, r.Body)
	}
	r = e.do(t, "GET", "/api/v1/connections/"+created.Data.ID+"/health?limit=5", "", false, c)
	if r.Code != 200 || !strings.Contains(r.Body, `"healthy"`) {
		t.Fatalf("history: %d %s", r.Code, r.Body)
	}
	if r := e.do(t, "POST", "/api/v1/connections/missing/health-check", "", true, c); r.Code != 404 {
		t.Fatalf("missing: %d", r.Code)
	}
}
```
`e.login(t)` adalah helper yang menyiapkan user + cookie sesi (jika belum ada di harness Plan 3, bungkus pola setup+login yang dipakai test akun menjadi `login`).

- [ ] **Step 3: Jalankan, pastikan gagal**

Run: `go test ./internal/api/ -run Connection -v`
Expected: FAIL (`undefined: newFullEnv` / rute 404)

- [ ] **Step 4: Implementasi `errors.go`**

`internal/api/errors.go`:
```go
package api

import (
	"errors"
	"net/http"

	"vaultory/internal/connections"
	"vaultory/internal/executions"
	"vaultory/internal/jobs"
)

// mapStoreError menerjemahkan error domain ke respons HTTP. Error tak dikenal → 500 tanpa membocorkan detail.
func mapStoreError(w http.ResponseWriter, r *http.Request, err error) {
	var jv *jobs.ValidationError
	var inUse *connections.InUseError
	switch {
	case errors.Is(err, connections.ErrInvalid): // termasuk *connections.ValidationError
		// 422 konsisten dengan API akun (Plan 3); pesan bersih lewat UserMessage (tanpa prefix paket).
		writeError(w, r, http.StatusUnprocessableEntity, "validation", connections.UserMessage(err))
	case errors.As(err, &jv):
		writeError(w, r, http.StatusUnprocessableEntity, "validation", jv.Msg)
	case errors.Is(err, connections.ErrSecretsUnreadable):
		// password tersimpan tak bisa didekripsi (kunci salah / data korup); perbaiki dengan PUT berisi password baru
		writeError(w, r, http.StatusConflict, "secrets_unreadable", connections.UserMessage(err))
	case errors.As(err, &inUse):
		// InUseError tanpa job (diblokir FK lain) harus tampil sebagai [] bukan null
		jobNames := inUse.Jobs
		if jobNames == nil {
			jobNames = []string{}
		}
		writeErrorDetails(w, r, http.StatusConflict, "in_use", connections.UserMessage(err), map[string]any{"jobs": jobNames})
	case errors.Is(err, connections.ErrNotFound), errors.Is(err, jobs.ErrNotFound), errors.Is(err, executions.ErrNotFound), errors.Is(err, executions.ErrJobNotFound):
		writeError(w, r, http.StatusNotFound, "not_found", "resource not found")
	case errors.Is(err, connections.ErrNameTaken), errors.Is(err, jobs.ErrNameTaken):
		writeError(w, r, http.StatusConflict, "name_taken", "name already in use")
	case errors.Is(err, jobs.ErrBusy):
		writeError(w, r, http.StatusConflict, "busy", "job has queued or running executions")
	case errors.Is(err, executions.ErrInvalidInput):
		writeError(w, r, http.StatusUnprocessableEntity, "validation", "invalid request parameter")
	case errors.Is(err, executions.ErrOverlap):
		writeError(w, r, http.StatusConflict, "overlap", "job already has a queued or running execution")
	case errors.Is(err, executions.ErrNoArtifact):
		writeError(w, r, http.StatusConflict, "no_artifact", "no staged artifact is available; run the job again")
	case errors.Is(err, executions.ErrInvalidTransition), errors.Is(err, executions.ErrNotCancellable):
		writeError(w, r, http.StatusConflict, "invalid_state", "operation not allowed in the current state")
	default:
		writeError(w, r, http.StatusInternalServerError, "internal", "internal error")
	}
}
```

- [ ] **Step 5: Implementasi handler koneksi**

`internal/api/handlers_connections.go`:
```go
package api

import (
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"vaultory/internal/connections"
	"vaultory/internal/health"
)

type connectionHandlers struct {
	conns  *connections.Store
	health *health.Service
}

// connectionView menyertakan connections.Public (termasuk password_set dan password_unreadable;
// password_unreadable true = password tersimpan tak bisa didekripsi, UI harus meminta input ulang
// lewat PUT). Password tidak pernah diserialisasi.
type connectionView struct {
	connections.Public
	Health *health.Record `json:"health"`
}

func (h connectionHandlers) view(r *http.Request, c connections.Connection) (connectionView, error) {
	rec, err := h.health.Latest(r.Context(), c.ID)
	return connectionView{Public: c.Public(), Health: rec}, err
}

func (h connectionHandlers) list(w http.ResponseWriter, r *http.Request) {
	all, err := h.conns.List(r.Context())
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	out := make([]connectionView, 0, len(all))
	for _, c := range all {
		v, err := h.view(r, c)
		if err != nil {
			mapStoreError(w, r, err)
			return
		}
		out = append(out, v)
	}
	writeJSON(w, r, http.StatusOK, out)
}

func (h connectionHandlers) get(w http.ResponseWriter, r *http.Request) {
	// GetTolerant: hanya data tampilan yang dibutuhkan, sehingga koneksi dengan password rusak tetap bisa dilihat/diedit.
	c, err := h.conns.GetTolerant(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	v, err := h.view(r, c)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, v)
}

func (h connectionHandlers) create(w http.ResponseWriter, r *http.Request) {
	var in connections.Input
	if !decodeJSON(w, r, &in) {
		return
	}
	c, err := h.conns.Create(r.Context(), in)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	// pengecekan awal agar status langsung terlihat; kegagalan bukan error pembuatan
	h.health.CheckNow(r.Context(), c.ID, c.Target())
	v, _ := h.view(r, c)
	writeJSON(w, r, http.StatusCreated, v)
}

func (h connectionHandlers) update(w http.ResponseWriter, r *http.Request) {
	var in connections.Input
	if !decodeJSON(w, r, &in) {
		return
	}
	c, err := h.conns.Update(r.Context(), chi.URLParam(r, "id"), in)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	v, _ := h.view(r, c)
	writeJSON(w, r, http.StatusOK, v)
}

func (h connectionHandlers) delete(w http.ResponseWriter, r *http.Request) {
	if err := h.conns.Delete(r.Context(), chi.URLParam(r, "id")); err != nil {
		mapStoreError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]bool{"deleted": true})
}

// testInput memeriksa kredensial yang belum disimpan; hasilnya tidak dipersist.
func (h connectionHandlers) testInput(w http.ResponseWriter, r *http.Request) {
	var in connections.Input
	if !decodeJSON(w, r, &in) {
		return
	}
	in, err := connections.Normalize(in, true)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, h.health.CheckTarget(r.Context(), connections.TargetFromInput(in)))
}

func (h connectionHandlers) checkNow(w http.ResponseWriter, r *http.Request) {
	// Get ketat: butuh password terdekripsi; bila tak terbaca -> mapStoreError memberi 409 secrets_unreadable.
	c, err := h.conns.Get(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, h.health.CheckNow(r.Context(), c.ID, c.Target()))
}

func (h connectionHandlers) history(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	// GetTolerant: hanya memastikan koneksi ada (404 bila tidak); riwayat tak butuh password.
	if _, err := h.conns.GetTolerant(r.Context(), id); err != nil {
		mapStoreError(w, r, err)
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	recs, err := h.health.History(r.Context(), id, limit)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, recs)
}
```

- [ ] **Step 6: Daftarkan rute koneksi**

Di grup terautentikasi `router.go`:
```go
			if d.Connections != nil {
				ch := connectionHandlers{conns: d.Connections, health: d.Health}
				r.Route("/connections", func(r chi.Router) {
					r.Get("/", ch.list)
					r.Post("/", ch.create)
					r.Post("/test", ch.testInput)
					r.Route("/{id}", func(r chi.Router) {
						r.Get("/", ch.get)
						r.Put("/", ch.update)
						r.Delete("/", ch.delete)
						r.Post("/health-check", ch.checkNow)
						r.Get("/health", ch.history)
					})
				})
			}
```

- [ ] **Step 7: Jalankan test, commit**

Run: `gofmt -w internal && go vet ./internal/api/ && go test ./internal/api/ -v`
Expected: PASS (termasuk test Plan 1/3).

```bash
git add internal
git commit -m "feat(api): connection endpoints with health checks, shared error mapping, extended deps"
```

---

### Task 2: Handler job, run manual, retention

**Files:**
- Create: `internal/api/handlers_jobs.go`
- Test: `internal/api/handlers_jobs_test.go`

- [ ] **Step 1: Test (gagal dulu)**

`internal/api/handlers_jobs_test.go`:
```go
package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// seedAccountAndConn membuat 2 akun lokal dan 1 koneksi; mengembalikan id-nya.
func seedAccountsAndConn(t *testing.T, e *testEnv, c any) (a1, a2, conn string) {
	t.Helper()
	id := func(body string, path string) string {
		r := e.do(t, "POST", path, body, true, c)
		if r.Code != 200 && r.Code != 201 {
			t.Fatalf("seed %s: %d %s", path, r.Code, r.Body)
		}
		var v struct{ Data struct{ ID string } }
		json.Unmarshal([]byte(r.Body), &v)
		return v.Data.ID
	}
	a1 = id(localBody(t, "local-1"), "/api/v1/storage-accounts")
	a2 = id(localBody(t, "local-2"), "/api/v1/storage-accounts")
	conn = id(pgBody, "/api/v1/connections")
	return
}

func jobBody(conn string, dests ...string) string {
	var ds []string
	for _, d := range dests {
		ds = append(ds, fmt.Sprintf(`{"account_id":%q,"remote_dir":"pg"}`, d))
	}
	return fmt.Sprintf(`{"name":"Nightly PG","job_type":"database","connection_id":%q,"schedule_cron":"0 23 * * *","timezone":"Asia/Jakarta","destinations":[%s]}`,
		conn, strings.Join(ds, ","))
}

func TestJobCRUDAndSchedulerSyncCallback(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	a1, a2, conn := seedAccountsAndConn(t, e, c)

	r := e.do(t, "POST", "/api/v1/jobs", jobBody(conn, a1, a2), true, c)
	if r.Code != 201 {
		t.Fatalf("create: %d %s", r.Code, r.Body)
	}
	var created struct {
		Data struct {
			ID           string `json:"id"`
			Destinations []any  `json:"destinations"`
			ZipLevel     int    `json:"zip_level"`
		} `json:"data"`
	}
	json.Unmarshal([]byte(r.Body), &created)
	if len(created.Data.Destinations) != 2 || created.Data.ZipLevel != 6 {
		t.Fatalf("%+v", created.Data)
	}
	if r := e.do(t, "POST", "/api/v1/jobs", jobBody(conn, a1), true, c); r.Code != 409 {
		t.Fatalf("duplicate name: %d", r.Code)
	}
	if r := e.do(t, "GET", "/api/v1/jobs", "", false, c); r.Code != 200 || !strings.Contains(r.Body, "Nightly PG") {
		t.Fatalf("list: %d %s", r.Code, r.Body)
	}
	upd := strings.Replace(jobBody(conn, a2), "Nightly PG", "Renamed", 1)
	if r := e.do(t, "PUT", "/api/v1/jobs/"+created.Data.ID, upd, true, c); r.Code != 200 || !strings.Contains(r.Body, "Renamed") {
		t.Fatalf("update: %d %s", r.Code, r.Body)
	}
	if r := e.do(t, "DELETE", "/api/v1/jobs/"+created.Data.ID, "", true, c); r.Code != 200 {
		t.Fatalf("delete: %d", r.Code)
	}
}

func TestJobValidationErrors(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	a1, _, conn := seedAccountsAndConn(t, e, c)
	bad := strings.Replace(jobBody(conn, a1), "0 23 * * *", "nonsense", 1)
	if r := e.do(t, "POST", "/api/v1/jobs", bad, true, c); r.Code != 422 {
		t.Fatalf("bad cron: %d %s", r.Code, r.Body)
	}
}

func TestRunNowEnqueuesWakesAndRejectsOverlap(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	a1, _, conn := seedAccountsAndConn(t, e, c)
	r := e.do(t, "POST", "/api/v1/jobs", jobBody(conn, a1), true, c)
	var job struct{ Data struct{ ID string } }
	json.Unmarshal([]byte(r.Body), &job)

	r = e.do(t, "POST", "/api/v1/jobs/"+job.Data.ID+"/run", "", true, c)
	if r.Code != 202 || !strings.Contains(r.Body, `"queued"`) {
		t.Fatalf("run: %d %s", r.Code, r.Body)
	}
	if e.pool.wakes != 1 {
		t.Fatalf("pool must be woken, wakes=%d", e.pool.wakes)
	}
	if r := e.do(t, "POST", "/api/v1/jobs/"+job.Data.ID+"/run", "", true, c); r.Code != 409 {
		t.Fatalf("overlap must be 409, got %d", r.Code)
	}
	if r := e.do(t, "POST", "/api/v1/jobs/missing/run", "", true, c); r.Code != 404 {
		t.Fatalf("missing job: %d", r.Code)
	}
}

func TestRetentionPreviewIsReadOnly(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	a1, _, conn := seedAccountsAndConn(t, e, c)
	r := e.do(t, "POST", "/api/v1/jobs", jobBody(conn, a1), true, c)
	var job struct{ Data struct{ ID string } }
	json.Unmarshal([]byte(r.Body), &job)
	r = e.do(t, "GET", "/api/v1/jobs/"+job.Data.ID+"/retention-preview", "", false, c)
	if r.Code != 200 || !strings.Contains(r.Body, `"data":[]`) {
		t.Fatalf("preview: %d %s", r.Code, r.Body)
	}
	if r := e.do(t, "POST", "/api/v1/jobs/"+job.Data.ID+"/retention-apply", "", true, c); r.Code != 200 {
		t.Fatalf("apply: %d %s", r.Code, r.Body)
	}
}
```
Tambahkan `pool *fakePool` pada `testEnv` (di-set oleh `newFullEnv`) dan `wakes int` pada `fakePool`.

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/api/ -run 'Job|RunNow|Retention' -v`
Expected: FAIL (rute 404)

- [ ] **Step 3: Implementasi**

`internal/api/handlers_jobs.go`:
```go
package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"vaultory/internal/domain"
	"vaultory/internal/executions"
	"vaultory/internal/jobs"
	"vaultory/internal/retention"
)

type jobHandlers struct {
	jobs  *jobs.Store
	execs *executions.Store
	ret   *retention.Service
	pool  WorkPool
}

func (h jobHandlers) list(w http.ResponseWriter, r *http.Request) {
	list, err := h.jobs.List(r.Context())
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	if list == nil {
		list = []jobs.Job{}
	}
	writeJSON(w, r, http.StatusOK, list)
}

func (h jobHandlers) get(w http.ResponseWriter, r *http.Request) {
	j, err := h.jobs.Get(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, j)
}

func (h jobHandlers) create(w http.ResponseWriter, r *http.Request) {
	var in jobs.Input
	if !decodeJSON(w, r, &in) {
		return
	}
	j, err := h.jobs.Create(r.Context(), in)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusCreated, j)
}

func (h jobHandlers) update(w http.ResponseWriter, r *http.Request) {
	var in jobs.Input
	if !decodeJSON(w, r, &in) {
		return
	}
	j, err := h.jobs.Update(r.Context(), chi.URLParam(r, "id"), in)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, j)
}

func (h jobHandlers) delete(w http.ResponseWriter, r *http.Request) {
	if err := h.jobs.Delete(r.Context(), chi.URLParam(r, "id")); err != nil {
		mapStoreError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]bool{"deleted": true})
}

// run hanya meng-enqueue; pekerjaan sebenarnya dijalankan pool.
func (h jobHandlers) run(w http.ResponseWriter, r *http.Request) {
	j, err := h.jobs.Get(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	e, err := h.execs.Enqueue(r.Context(), j.ID, domain.TriggerManual, j.AllowOverlap)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	h.pool.Wake()
	writeJSON(w, r, http.StatusAccepted, e)
}

func (h jobHandlers) retentionPreview(w http.ResponseWriter, r *http.Request) {
	c, err := h.ret.Preview(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	if c == nil {
		c = []retention.Candidate{}
	}
	writeJSON(w, r, http.StatusOK, c)
}

func (h jobHandlers) retentionApply(w http.ResponseWriter, r *http.Request) {
	res, err := h.ret.Apply(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, res)
}
```

- [ ] **Step 4: Daftarkan rute job**

```go
			if d.Jobs != nil {
				jh := jobHandlers{jobs: d.Jobs, execs: d.Execs, ret: d.Retention, pool: d.Pool}
				r.Route("/jobs", func(r chi.Router) {
					r.Get("/", jh.list)
					r.Post("/", jh.create)
					r.Route("/{id}", func(r chi.Router) {
						r.Get("/", jh.get)
						r.Put("/", jh.update)
						r.Delete("/", jh.delete)
						r.Post("/run", jh.run)
						r.Get("/retention-preview", jh.retentionPreview)
						r.Post("/retention-apply", jh.retentionApply)
					})
				})
			}
```

- [ ] **Step 5: Jalankan test, commit**

Run: `gofmt -w internal && go vet ./internal/api/ && go test ./internal/api/ -v`
Expected: PASS

```bash
git add internal
git commit -m "feat(api): job endpoints, manual run (enqueue only), retention preview/apply"
```

---

### Task 3: Handler eksekusi, artifact, dashboard, SSE

**Files:**
- Create: `internal/api/handlers_executions.go`, `internal/api/handlers_dashboard.go`
- Test: `internal/api/handlers_executions_test.go`

- [ ] **Step 1: Test (gagal dulu)**

`internal/api/handlers_executions_test.go`:
```go
package api

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"vaultory/internal/domain"
	"vaultory/internal/events"
)

func newJob(t *testing.T, e *testEnv, c any) string {
	t.Helper()
	a1, _, conn := seedAccountsAndConn(t, e, c)
	r := e.do(t, "POST", "/api/v1/jobs", jobBody(conn, a1), true, c)
	var job struct{ Data struct{ ID string } }
	json.Unmarshal([]byte(r.Body), &job)
	return job.Data.ID
}

func TestExecutionListDetailLogs(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	jobID := newJob(t, e, c)
	x, _ := e.execs.Enqueue(context.Background(), jobID, domain.TriggerManual, true)
	e.execs.AddLog(context.Background(), x.ID, "info", "dumping", "hello log")

	r := e.do(t, "GET", "/api/v1/executions?job_id="+jobID+"&limit=10", "", false, c)
	if r.Code != 200 || !strings.Contains(r.Body, x.ID) || !strings.Contains(r.Body, "Nightly PG") {
		t.Fatalf("list: %d %s", r.Code, r.Body)
	}
	r = e.do(t, "GET", "/api/v1/executions/"+x.ID, "", false, c)
	if r.Code != 200 || !strings.Contains(r.Body, `"destinations"`) || !strings.Contains(r.Body, `"queued"`) {
		t.Fatalf("detail: %d %s", r.Code, r.Body)
	}
	r = e.do(t, "GET", "/api/v1/executions/"+x.ID+"/logs", "", false, c)
	if r.Code != 200 || !strings.Contains(r.Body, "hello log") {
		t.Fatalf("logs: %d %s", r.Code, r.Body)
	}
	if r := e.do(t, "GET", "/api/v1/executions/nope", "", false, c); r.Code != 404 {
		t.Fatalf("missing: %d", r.Code)
	}
	if r := e.do(t, "GET", "/api/v1/executions?status=bogus", "", false, c); r.Code != 422 {
		t.Fatalf("bad status filter: %d", r.Code)
	}
}

func TestCancelDelegatesToPool(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	jobID := newJob(t, e, c)
	x, _ := e.execs.Enqueue(context.Background(), jobID, domain.TriggerManual, true)
	e.pool.known = map[string]bool{x.ID: true}
	if r := e.do(t, "POST", "/api/v1/executions/"+x.ID+"/cancel", "", true, c); r.Code != 200 {
		t.Fatalf("cancel: %d %s", r.Code, r.Body)
	}
	if r := e.do(t, "POST", "/api/v1/executions/other/cancel", "", true, c); r.Code != 409 {
		t.Fatalf("not cancellable: %d", r.Code)
	}
}

func TestRetryUploadRequeuesAndWakes(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	jobID := newJob(t, e, c)
	ctx := context.Background()
	x, _ := e.execs.Enqueue(ctx, jobID, domain.TriggerManual, true)
	e.execs.Claim(ctx)
	if r := e.do(t, "POST", "/api/v1/executions/"+x.ID+"/retry-upload", "", true, c); r.Code != 409 {
		t.Fatalf("running execution cannot be retried: %d", r.Code)
	}
	e.execs.Finish(ctx, x.ID, domain.StatusFailed, "boom", 0, 0)
	if r := e.do(t, "POST", "/api/v1/executions/"+x.ID+"/retry-upload", "", true, c); r.Code != 409 || !strings.Contains(r.Body, "no_artifact") {
		t.Fatalf("without artifact: %d %s", r.Code, r.Body)
	}
	if _, err := e.execs.SaveArtifact(ctx, executionsArtifact(x.ID)); err != nil {
		t.Fatal(err)
	}
	if r := e.do(t, "POST", "/api/v1/executions/"+x.ID+"/retry-upload", "", true, c); r.Code != 202 {
		t.Fatalf("retry: %d %s", r.Code, r.Body)
	}
	if e.pool.wakes == 0 {
		t.Fatal("pool must be woken")
	}
}

func TestArtifactsAndDashboard(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	if r := e.do(t, "GET", "/api/v1/artifacts", "", false, c); r.Code != 200 || !strings.Contains(r.Body, `"data":[]`) {
		t.Fatalf("artifacts: %d %s", r.Code, r.Body)
	}
	r := e.do(t, "GET", "/api/v1/dashboard", "", false, c)
	if r.Code != 200 || !strings.Contains(r.Body, `"tracked_bytes"`) || !strings.Contains(r.Body, `"health"`) {
		t.Fatalf("dashboard: %d %s", r.Code, r.Body)
	}
}

func TestEventsStreamDeliversPublishedEvents(t *testing.T) {
	e := newFullEnv(t)
	c := e.login(t)
	req, _ := http.NewRequest("GET", e.srv.URL+"/api/v1/events", nil)
	req.Header.Set("Cookie", cookieHeader(c))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("status %d type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	go func() {
		time.Sleep(100 * time.Millisecond)
		e.hub.Publish(events.Event{Type: "execution.updated", Data: map[string]any{"id": "x1"}})
	}()
	sc := bufio.NewScanner(resp.Body)
	deadline := time.After(3 * time.Second)
	got := make(chan string, 1)
	go func() {
		for sc.Scan() {
			if strings.HasPrefix(sc.Text(), "event: execution.updated") {
				got <- sc.Text()
				return
			}
		}
	}()
	select {
	case <-got:
	case <-deadline:
		t.Fatal("no event received")
	}
}

func TestEventsRequireAuth(t *testing.T) {
	e := newFullEnv(t)
	if r := e.do(t, "GET", "/api/v1/events", "", false); r.Code != 401 {
		t.Fatalf("want 401, got %d", r.Code)
	}
}
```
Helper pendukung di harness: `executionsArtifact(id)` mengembalikan `executions.Artifact{ExecutionID: id, FileName: "x.zip", SizeBytes: 1, SHA256: strings.Repeat("a", 64), StagingPath: "/p"}`; `fakePool.known map[string]bool` (Cancel sukses hanya bila id ada di `known`); `testEnv` memiliki `srv`, `execs`, `hub`, `pool`; `cookieHeader(c)` merangkai header Cookie dari nilai `c` yang dikembalikan `login`.

**Catatan implementasi (menggantikan kode di bawah bila berbeda; lihat kode aktual di repo):**
- Parameter query tidak valid (`status`, `limit`, `after`, `before`) → **422 `validation`**, konsisten dengan `mapStoreError` (store sendiri mengembalikan `ErrInvalidInput` → 422). 400 hanya untuk JSON body yang rusak.
- `cancel`: cek keberadaan dulu (id tak dikenal → 404, bukan 409). `Pool.Cancel` sukses tidak menjamin hasil akhir `cancelled` (eksekusi running bisa berakhir succeeded/partial/failed/interrupted), jadi respons 200 berisi `{"cancel_requested":true,"status":<status hasil baca ulang>}`; status akhir dikirim lewat SSE.
- Rute eksekusi didaftarkan hanya bila `Execs` dan `Pool` non-nil; `/artifacts` bila `Execs` non-nil.
- `eventsHandler(hub, keepalive)`: subscribe sebelum mengirim `: connected` (klien yang menerimanya pasti menerima event berikutnya), deadline per-tulis lewat `http.ResponseController` (klien macet tidak menahan goroutine; menimpa WriteTimeout server), tipe event yang memuat baris baru dibuang, kegagalan tulis/flush mengakhiri stream dan melepas subscription.
- `events.Hub.Len()` ditambahkan untuk test kebocoran subscriber.
- Test memakai `e.pool.allow(id)`, `e.pool.wakes.Load()`, `req.AddCookie(c)`, `r.Raw`; test SSE menunggu kondisi dengan deadline (tanpa sleep tetap).

- [ ] **Step 2: Jalankan, pastikan gagal**

Run: `go test ./internal/api/ -run 'Execution|Cancel|RetryUpload|Artifacts|Events' -v`
Expected: FAIL (rute 404)

- [ ] **Step 3: Implementasi handler eksekusi**

`internal/api/handlers_executions.go`:
```go
package api

import (
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"vaultory/internal/domain"
	"vaultory/internal/executions"
)

type executionHandlers struct {
	execs *executions.Store
	pool  WorkPool
}

func (h executionHandlers) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := executions.Filter{JobID: q.Get("job_id"), Status: domain.Status(q.Get("status")), BeforeID: q.Get("before")}
	if f.Status != "" && !f.Status.Valid() {
		writeError(w, r, http.StatusUnprocessableEntity, "validation", "unknown status filter")
		return
	}
	f.Limit, _ = strconv.Atoi(q.Get("limit"))
	list, err := h.execs.List(r.Context(), f)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	if list == nil {
		list = []executions.Execution{}
	}
	writeJSON(w, r, http.StatusOK, list)
}

type executionDetail struct {
	executions.Execution
	Artifact     *executions.Artifact    `json:"artifact"`
	Destinations []executions.Destination `json:"destinations"`
}

func (h executionHandlers) get(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	e, err := h.execs.Get(r.Context(), id)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	art, err := h.execs.ArtifactFor(r.Context(), id)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	dests, err := h.execs.Destinations(r.Context(), id)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	if dests == nil {
		dests = []executions.Destination{}
	}
	writeJSON(w, r, http.StatusOK, executionDetail{Execution: e, Artifact: art, Destinations: dests})
}

func (h executionHandlers) logs(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if _, err := h.execs.Get(r.Context(), id); err != nil {
		mapStoreError(w, r, err)
		return
	}
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	logs, err := h.execs.Logs(r.Context(), id, after, limit)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	if logs == nil {
		logs = []executions.LogEntry{}
	}
	writeJSON(w, r, http.StatusOK, logs)
}

func (h executionHandlers) cancel(w http.ResponseWriter, r *http.Request) {
	if err := h.pool.Cancel(r.Context(), chi.URLParam(r, "id")); err != nil {
		mapStoreError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]bool{"cancelled": true})
}

// retryUpload mengantrekan ulang eksekusi yang sama; worker melanjutkan dari artifact di staging (tanpa dump ulang).
func (h executionHandlers) retryUpload(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := h.execs.Requeue(r.Context(), id); err != nil {
		mapStoreError(w, r, err)
		return
	}
	h.pool.Wake()
	e, err := h.execs.Get(r.Context(), id)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusAccepted, e)
}

func (h executionHandlers) artifacts(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	items, err := h.execs.ListArtifacts(r.Context(), r.URL.Query().Get("job_id"), limit)
	if err != nil {
		mapStoreError(w, r, err)
		return
	}
	if items == nil {
		items = []executions.ArtifactItem{}
	}
	writeJSON(w, r, http.StatusOK, items)
}
```

- [ ] **Step 4: Implementasi dashboard dan SSE**

`internal/api/handlers_dashboard.go`:
```go
package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"vaultory/internal/dashboard"
	"vaultory/internal/events"
)

func dashboardHandler(svc *dashboard.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s, err := svc.Summary(r.Context())
		if err != nil {
			mapStoreError(w, r, err)
			return
		}
		writeJSON(w, r, http.StatusOK, s)
	}
}

// eventsHandler: Server-Sent Events. Heartbeat tiap 25 detik menjaga koneksi di balik proxy.
func eventsHandler(hub *events.Hub) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		fl, ok := w.(http.Flusher)
		if !ok {
			writeError(w, r, http.StatusInternalServerError, "internal", "streaming unsupported")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, ": connected\n\n")
		fl.Flush()

		ch, cancel := hub.Subscribe()
		defer cancel()
		beat := time.NewTicker(25 * time.Second)
		defer beat.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-beat.C:
				fmt.Fprint(w, ": ping\n\n")
				fl.Flush()
			case ev, open := <-ch:
				if !open {
					return
				}
				b, err := json.Marshal(ev.Data)
				if err != nil {
					continue
				}
				fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, b)
				fl.Flush()
			}
		}
	}
}
```
Catatan: `middleware.Recoverer`/`RequestID` dari chi tidak membungkus `ResponseWriter` sehingga `http.Flusher` tetap tersedia; jangan menambahkan middleware kompresi pada rute ini.

- [ ] **Step 5: Daftarkan rute**

```go
			if d.Execs != nil {
				eh := executionHandlers{execs: d.Execs, pool: d.Pool}
				r.Get("/executions", eh.list)
				r.Route("/executions/{id}", func(r chi.Router) {
					r.Get("/", eh.get)
					r.Get("/logs", eh.logs)
					r.Post("/cancel", eh.cancel)
					r.Post("/retry-upload", eh.retryUpload)
				})
				r.Get("/artifacts", eh.artifacts)
			}
			if d.Dashboard != nil {
				r.Get("/dashboard", dashboardHandler(d.Dashboard))
			}
			if d.Hub != nil {
				r.Get("/events", eventsHandler(d.Hub))
			}
```
(`r.Get("/executions", ...)` ditulis tanpa trailing slash; pastikan `Route("/executions/{id}")` dan `Get("/executions")` tidak bentrok — chi mengizinkan keduanya.)

- [ ] **Step 6: Jalankan test, commit**

Run: `gofmt -w internal && go vet ./internal/api/ && go test ./internal/api/ -race -v`
Expected: PASS

```bash
git add internal
git commit -m "feat(api): executions, artifacts, dashboard and SSE event stream"
```

---

### Task 4: Wiring runtime di `app.Run`

**Files:**
- Modify: `internal/app/app.go`
- Test: `internal/app/app_runtime_test.go`

Tujuan: urutan startup aman, shutdown rapi. Test menjalankan `app.Run` end-to-end dengan akun `local` dan job `files` nyata (tanpa tool eksternal) untuk membuktikan seluruh rantai: API → enqueue → worker → ZIP → upload → status `succeeded`.

- [ ] **Step 1: Test integrasi (gagal dulu)**

`internal/app/app_runtime_test.go`:
```go
package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vaultory/internal/config"
)

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

type client struct {
	t    *testing.T
	base string
	c    *http.Client
}

func (c client) call(method, path, body string) (int, map[string]any) {
	req, _ := http.NewRequest(method, c.base+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Vaultory-CSRF", "1")
	resp, err := c.c.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var out map[string]any
	json.Unmarshal(b, &out)
	return resp.StatusCode, out
}

func data(m map[string]any) map[string]any { d, _ := m["data"].(map[string]any); return d }

func TestEndToEndFilesBackupToTwoLocalAccounts(t *testing.T) {
	dataDir := t.TempDir()
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "hello.txt"), []byte("hello vaultory"), 0o644)
	destA, destB := t.TempDir(), t.TempDir()

	t.Setenv("VAULTORY_MASTER_KEY", "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8=") // 32 byte base64
	cfg := config.Default()
	cfg.DataDir = dataDir
	cfg.Server.Listen = freeAddr(t)
	cfg.Worker.PollIntervalMillis = 50

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, "test") }()

	jar, _ := cookiejar.New(nil)
	cl := client{t: t, base: "http://" + cfg.Server.Listen, c: &http.Client{Jar: jar, Timeout: 5 * time.Second}}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if code, _ := cl.call("GET", "/api/v1/health", ""); code == 200 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("server did not start")
		}
		time.Sleep(50 * time.Millisecond)
	}

	if code, _ := cl.call("POST", "/api/v1/auth/setup", `{"username":"admin","password":"a-long-password"}`); code != 200 && code != 201 {
		t.Fatalf("setup: %d", code)
	}
	if code, _ := cl.call("POST", "/api/v1/auth/login", `{"username":"admin","password":"a-long-password"}`); code != 200 {
		t.Fatalf("login: %d", code)
	}
	var accIDs []string
	for i, dir := range []string{destA, destB} {
		cfgJSON, _ := json.Marshal(map[string]string{"base_path": dir})
		body := fmt.Sprintf(`{"name":"local-%d","provider":"local","config":%s,"secrets":{}}`, i+1, cfgJSON)
		code, out := cl.call("POST", "/api/v1/storage-accounts", body)
		if code != 200 && code != 201 {
			t.Fatalf("account: %d %v", code, out)
		}
		accIDs = append(accIDs, data(out)["id"].(string))
	}
	srcJSON, _ := json.Marshal(src)
	jobBody := fmt.Sprintf(`{"name":"Docs","job_type":"files","files_config":{"paths":[%s]},"destinations":[{"account_id":%q,"remote_dir":"bk"},{"account_id":%q,"remote_dir":"bk"}]}`,
		srcJSON, accIDs[0], accIDs[1])
	code, out := cl.call("POST", "/api/v1/jobs", jobBody)
	if code != 201 {
		t.Fatalf("job: %d %v", code, out)
	}
	jobID := data(out)["id"].(string)

	code, out = cl.call("POST", "/api/v1/jobs/"+jobID+"/run", "")
	if code != 202 {
		t.Fatalf("run: %d %v", code, out)
	}
	execID := data(out)["id"].(string)

	var status string
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		_, out = cl.call("GET", "/api/v1/executions/"+execID, "")
		status, _ = data(out)["status"].(string)
		if status == "succeeded" || status == "failed" || status == "partial" {
			break
		}
	}
	if status != "succeeded" {
		t.Fatalf("status = %q, detail: %v", status, out)
	}
	for _, dir := range []string{destA, destB} {
		matches, _ := filepath.Glob(filepath.Join(dir, "bk", "docs", "docs-*.zip"))
		if len(matches) != 1 {
			t.Fatalf("expected one zip under %s, got %v", dir, matches)
		}
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("graceful shutdown timed out")
	}
}
```
Test mengasumsikan `config.Worker` punya field `PollIntervalMillis` (default 2000); tambahkan di Step 2 bila belum ada, dan `Run` memiliki signature `Run(ctx context.Context, cfg config.Config, version string) error` (sesuaikan dengan signature aktual dari Plan 1 Task 8 — bila `Run` menerima `cfg` berbeda, ubah pemanggilan di test saja).

- [ ] **Step 2: Tambah opsi poll interval ke konfigurasi**

Di `internal/config/config.go`, pada `WorkerConfig` tambahkan `PollIntervalMillis int \`yaml:"poll_interval_ms"\``, default `2000` di `Default()`, validasi `>= 10`, dan test kecil `TestWorkerPollDefault` yang memastikan default 2000.

- [ ] **Step 3: Jalankan, pastikan gagal**

Run: `go test ./internal/app/ -run EndToEnd -v`
Expected: FAIL (rute `/storage-accounts` ada tetapi `/jobs` 404 → job gagal dibuat)

- [ ] **Step 4: Rangkai runtime di `app.Run`**

Di `internal/app/app.go`, setelah `db`/`box`/`authSvc` dibuat dan sebelum `http.Server` dibuat, tambahkan (impor paket terkait; nama variabel `accStore` menggantikan pembuatan inline `accounts.NewStore` dari Plan 3):
```go
	log := slog.Default()
	hub := events.NewHub()

	accStore := accounts.NewStore(db, box)
	factory := accounts.NewFactory()
	accountSvc := accounts.NewService(accStore, factory)
	connStore := connections.NewStore(db, box)
	execStore := executions.NewStore(db)
	settingsStore := settings.New(db)
	healthStore := health.NewStore(db)
	checker := health.NewChecker(health.DefaultDeps())
	healthSvc := health.NewService(checker.Check, healthStore, func(id string, res domain.HealthResult) {
		hub.Publish(events.Event{Type: "health.changed", Data: map[string]any{"connection_id": id, "status": res.Status, "message": res.Message}})
	})
	retSvc := retention.NewService(execStore, nil, accStore, factory) // jobs store diisi setelah dibuat (lihat di bawah)

	// scheduler bergantung pada jobs.Store.OnChange; pool bergantung pada runner
	var sched *scheduler.Scheduler
	jobStore := jobs.NewStore(db)
	retSvc = retention.NewService(execStore, jobStore, accStore, factory)

	stagingDir := cfg.StagingDir()
	if err := os.MkdirAll(stagingDir, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.TempDir(), 0o755); err != nil {
		return err
	}
	runner := worker.NewRunner(worker.Deps{
		Exec: execStore, Jobs: jobStore, Conns: connStore, Accounts: accStore, Factory: factory,
		NewBuilder: func(onStage func(domain.Stage), logf func(string, domain.Stage, string)) worker.ArtifactBuilder {
			b := pipeline.NewBuilder(pipeline.DefaultDeps(), stagingDir, cfg.TempDir())
			b.OnStage, b.Log = onStage, logf
			return b
		},
		Checker: checker, Health: healthStore, Retention: retSvc, Events: hub,
		Cfg: cfg.Worker, StagingDir: stagingDir,
	})
	pool := worker.NewPool(execStore, runner, cfg.Worker.MaxConcurrentJobs, log)
	pool.SetPoll(time.Duration(cfg.Worker.PollIntervalMillis) * time.Millisecond)

	sched = scheduler.New(jobStore, execStore, pool.Wake,
		func(ctx context.Context) string {
			v, _ := settingsStore.Get(ctx, settings.KeyMissedRunPolicy, settings.PolicyRunOnce)
			return v
		}, log)
	jobStore.OnChange = func() {
		if err := sched.Sync(context.Background()); err != nil {
			log.Error("scheduler sync", "error", err)
		}
	}

	dash := dashboard.New(execStore, sched, health.StatusSource{Store: healthStore, Conns: connStore})
```
`cfg.StagingDir()` ada di Plan 1 (`<data_dir>/staging`); bila namanya berbeda, pakai yang sudah ada.

Lalu urutan start (sebelum `srv.ListenAndServe`) dan shutdown:
```go
	// 1) pemulihan dulu, sebelum pool/scheduler berjalan
	if _, err := worker.Recover(ctx, execStore, time.Now(), log); err != nil {
		return fmt.Errorf("startup recovery: %w", err)
	}
	// 2) runtime
	workCtx, stopWork := context.WithCancel(context.Background())
	defer stopWork()
	pool.Start(workCtx)
	if err := sched.Start(ctx); err != nil {
		return fmt.Errorf("scheduler: %w", err)
	}
	monitor := health.NewMonitor(connStore, healthSvc, healthStore, cfg.Health.MaxConcurrent, cfg.Health.RetentionDays, log)
	maint := &worker.Maintenance{Exec: execStore, Retention: retSvc, StagingDir: stagingDir,
		PurgeSessions: authSvc.PurgeExpired, PruneHealth: monitor.Prune, Log: log}
	var bg sync.WaitGroup
	bg.Add(2)
	go func() { defer bg.Done(); monitor.Run(workCtx) }()
	go func() { defer bg.Done(); maint.Run(workCtx) }()
```
Router:
```go
		Handler: api.NewRouter(api.Deps{
			Auth: authSvc, Accounts: accountSvc, Connections: connStore, Jobs: jobStore, Execs: execStore,
			Health: healthSvc, Retention: retSvc, Dashboard: dash, Hub: hub, Pool: pool,
			Version: version, PublicURL: cfg.Server.PublicURL}),
```
Shutdown (ganti blok shutdown yang ada, urutan penting: berhenti menerima request → hentikan scheduler → hentikan worker dan tunggu agar eksekusi sempat menjadi `interrupted`):
```go
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelShutdown()
	srv.Shutdown(shutdownCtx)
	sched.Stop()
	stopWork()
	if !pool.Wait(10 * time.Second) {
		log.Warn("workers did not stop in time; unfinished executions will be recovered on next start")
	}
	bg.Wait()
	return nil
```
`authSvc.PurgeExpired(ctx) error` ditambahkan bila belum ada (membungkus penghapusan sesi kedaluwarsa dari Plan 1; bila Plan 1 sudah punya fungsi serupa, bungkus dengan adaptor `func(ctx) error`). `cfg.Health.MaxConcurrent`/`RetentionDays` dari config Plan 1 (default 4 dan 7). Server SSE harus berhenti saat shutdown: `srv.RegisterOnShutdown(hub.Close)` — tambahkan `Close()` pada `events.Hub` yang menutup semua channel (idempoten) beserta test kecil di `hub_test.go`:
```go
func TestCloseEndsSubscribers(t *testing.T) {
	h := NewHub()
	ch, _ := h.Subscribe()
	h.Close()
	if _, ok := <-ch; ok {
		t.Fatal("subscriber channel must be closed")
	}
	h.Close() // idempoten
}
```
```go
func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		delete(h.subs, ch)
		close(ch)
	}
}
```
Karena `cancel()` dari `Subscribe` mengecek `delete` sebelum `close`, ubah `cancel` agar hanya menutup channel bila masih terdaftar (hindari double close):
```go
		once.Do(func() {
			h.mu.Lock()
			if _, ok := h.subs[ch]; ok {
				delete(h.subs, ch)
				close(ch)
			}
			h.mu.Unlock()
		})
```

- [ ] **Step 5: Jalankan test**

Run: `gofmt -w internal cmd && go vet ./... && go test ./internal/events/ ./internal/app/ -race -v`
Expected: PASS. Test end-to-end membuktikan: setup+login → akun lokal ×2 → job files → run → status `succeeded` → satu ZIP di tiap akun → shutdown rapi.

- [ ] **Step 6: Jalankan seluruh suite**

Run: `go vet ./... && go test ./... -count=1`
Expected: PASS semua paket.

- [ ] **Step 7: Smoke test manual**

```bash
export VAULTORY_DATA_DIR="$(mktemp -d)"; go run ./cmd/vaultory & sleep 2
H='-H Content-Type:application/json -H X-Vaultory-CSRF:1'
curl -s -c /tmp/vj $H -X POST localhost:8080/api/v1/auth/setup -d '{"username":"admin","password":"a-long-password"}' >/dev/null
curl -s -b /tmp/vj localhost:8080/api/v1/dashboard
kill %1
```
Expected: JSON dashboard dengan semua hitungan 0, `next_run: null`; proses berhenti bersih saat `kill`.

- [ ] **Step 8: Commit**

```bash
git add internal cmd
git commit -m "feat(app): wire recovery, worker pool, scheduler, health monitor, maintenance and graceful shutdown"
```

---

## Self-Review (Plan 4c)

- **Spec coverage §12 (API):** koneksi (+test sebelum simpan, health check manual, riwayat), job (+run, retention preview/apply), eksekusi (list/detail/logs/cancel/retry-upload), artifact, dashboard, SSE `/events`; password tidak pernah dikembalikan (diuji); kesalahan domain dipetakan seragam (422 validasi, 400 JSON rusak, 404, 409). §10: handler hanya meng-enqueue lalu `Wake`; manual run menghormati overlap (409). Wiring: recovery sebelum pool, scheduler tersinkron lewat `jobs.Store.OnChange`, monitor dan maintenance berjalan di background, shutdown berurutan sehingga eksekusi aktif menjadi `interrupted` dan dipulihkan saat start berikutnya.
- **Bukti end-to-end:** `TestEndToEndFilesBackupToTwoLocalAccounts` menjalankan rantai penuh API → antrean → worker → ZIP → upload ke dua akun berbeda → status `succeeded` tanpa tool eksternal; ini memverifikasi persyaratan "job A → akun 1, job B → akun 2" pada level sistem (multi-akun sudah diuji pada level job di Plan 4a).
- **Placeholder scan:** tidak ada TBD. Titik adaptasi eksplisit: signature `app.Run`, nama `cfg.StagingDir()`, `authSvc.PurgeExpired`, serta helper harness `login`/`cookieHeader`/`startEnv` mengikuti pola Plan 1/3 dan harus disesuaikan dengan nama aktual saat eksekusi.
- **Konsistensi tipe:** `api.Deps` (field baru) dipakai identik di router, harness test, dan `app.go`; `api.WorkPool` dipenuhi `*worker.Pool` (`Wake`, `Cancel`); `health.StatusSource` dipakai di test dan `app.go`; `events.Hub.Close` menambah kontrak Plan 4b.
- **Risiko:** SSE membutuhkan `http.Flusher` — jangan tambahkan middleware kompresi/pembungkus writer; `http.Server.WriteTimeout` harus 0 atau panjang agar stream tidak terputus (Plan 1 menetapkan `ReadHeaderTimeout` saja — pertahankan).
