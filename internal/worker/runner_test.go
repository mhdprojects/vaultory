package worker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	res     domain.HealthResult
	calls   int
	saved   []domain.HealthStatus
	onCheck func() // hook test: dipanggil di dalam Check
}

func (h *fakeHealth) Check(ctx context.Context, t domain.DBTarget) domain.HealthResult {
	h.calls++
	if h.onCheck != nil {
		h.onCheck()
	}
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
	mu        sync.Mutex
	events    []events.Event
	onPublish func(events.Event) // hook test: dipanggil setelah event dicatat
}

func (p *recPublisher) Publish(e events.Event) {
	p.mu.Lock()
	p.events = append(p.events, e)
	hook := p.onPublish
	p.mu.Unlock()
	if hook != nil {
		hook(e)
	}
}

func (p *recPublisher) count(typ string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, e := range p.events {
		if e.Type == typ {
			n++
		}
	}
	return n
}

// wrapProv membungkus provider lokal agar upload bisa digagalkan/diblokir/dihitung per akun.
type wrapProv struct {
	storage.Provider
	f     *flakyFactory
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
	db        *sql.DB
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
	clock     time.Time
	sleepLock sync.Mutex
}

func newEnv(t *testing.T, retry int) *env {
	t.Helper()
	db := dbtest.New(t)
	box, _ := secret.NewBox(bytes.Repeat([]byte{5}, 32))
	e := &env{
		db:   db,
		exec: executions.NewStore(db), jobs: jobs.NewStore(db), accs: accounts.NewStore(db, box),
		conns: connections.NewStore(db, box), staging: t.TempDir(),
		hc: &fakeHealth{res: domain.HealthResult{Status: domain.Healthy}}, ret: &fakeRetention{}, pub: &recPublisher{},
		fac:   &flakyFactory{fail: map[string]error{}, block: map[string]bool{}, uploads: map[string]int{}},
		clock: time.Now().UTC().Truncate(time.Second), // next_retry_at disimpan per detik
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
		// Jam palsu: hanya maju lewat Sleep, agar jeda backoff yang dihitung deterministik.
		Now: func() time.Time {
			e.sleepLock.Lock()
			defer e.sleepLock.Unlock()
			return e.clock
		},
		Sleep: func(ctx context.Context, d time.Duration) error {
			e.sleepLock.Lock()
			e.sleeps = append(e.sleeps, d)
			e.clock = e.clock.Add(d)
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
	// Path harus absolut di OS berjalan (di Windows "/x" tidak absolut); fakeBuilder tidak membacanya.
	fc, _ := json.Marshal(map[string][]string{"paths": {t.TempDir()}})
	j, err := e.jobs.Create(context.Background(), jobs.Input{Name: name, Type: jobs.TypeFiles,
		FilesConfig: fc, Destinations: ds})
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
	if art, err := e.exec.ArtifactFor(context.Background(), x.ID); err != nil || art == nil || art.SHA256 != zipSHA("Docs") {
		t.Fatalf("artifact = %+v err=%v", art, err)
	}
	if len(e.sleeps) != 1 || e.sleeps[0] != 30*time.Second {
		t.Fatalf("sleeps = %v", e.sleeps)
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

func TestCancelAfterAllDestinationsFinishedConcludesNormally(t *testing.T) {
	e := newEnv(t, 0)
	ctx := context.Background()
	job := e.filesJob(t, "Docs", e.acc[0])
	x := e.claim(t, job.ID)

	rctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	// batalkan tepat setelah destinasi terakhir tercatat berhasil, sebelum Run menentukan status akhir
	e.pub.onPublish = func(ev events.Event) {
		if m, _ := ev.Data.(map[string]any); ev.Type == "destination.updated" && m["status"] == domain.DestSucceeded {
			cancel(ErrCancelled)
		}
	}
	e.r.Run(rctx, x)

	if got := e.status(t, x.ID); got.Status != domain.StatusSucceeded {
		t.Fatalf("%+v", got)
	}
	if len(e.ret.calls) != 1 {
		t.Fatalf("retention must run after success: %v", e.ret.calls)
	}
}

func TestHealthGateDoesNotRecordCancelledCheck(t *testing.T) {
	e := newEnv(t, 0)
	ctx := context.Background()
	conn, _ := e.conns.Create(ctx, connections.Input{Name: "pg", Type: domain.Postgres, Host: "h", Username: "u", Password: "pw", Database: "d"})
	job, _ := e.jobs.Create(ctx, jobs.Input{Name: "PG", Type: jobs.TypeDatabase, ConnectionID: conn.ID,
		Destinations: []jobs.Destination{{AccountID: e.acc[0].ID}}})
	x := e.claim(t, job.ID)

	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	e.hc.res = domain.HealthResult{Status: domain.Unhealthy, Message: "context canceled"}
	e.hc.onCheck = cancel // pemeriksaan terputus oleh shutdown
	e.r.Run(rctx, x)

	if len(e.hc.saved) != 0 {
		t.Fatalf("cancelled health check must not be recorded, saved=%v", e.hc.saved)
	}
	if n := e.pub.count("health.changed"); n != 0 {
		t.Fatalf("health.changed published %d times", n)
	}
	if got := e.status(t, x.ID); got.Status != domain.StatusInterrupted {
		t.Fatalf("%+v", got)
	}
}
