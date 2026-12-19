package api

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"vaultory/internal/accounts"
	"vaultory/internal/auth"
	"vaultory/internal/connections"
	"vaultory/internal/dashboard"
	"vaultory/internal/database/dbtest"
	"vaultory/internal/domain"
	"vaultory/internal/events"
	"vaultory/internal/executions"
	"vaultory/internal/health"
	"vaultory/internal/jobs"
	"vaultory/internal/retention"
	"vaultory/internal/secret"
)

// fakePool memenuhi WorkPool: Wake menghitung panggilan; Cancel hanya menerima id yang didaftarkan.
type fakePool struct {
	wakes atomic.Int64
	mu    sync.Mutex
	known map[string]bool
	// onCancel (opsional) meniru efek pool nyata untuk id yang diterima, mis. CancelQueued.
	onCancel func(ctx context.Context, id string)
}

func (p *fakePool) Wake() { p.wakes.Add(1) }

func (p *fakePool) Cancel(ctx context.Context, id string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.known[id] {
		return executions.ErrNotCancellable
	}
	if p.onCancel != nil {
		p.onCancel(ctx, id)
	}
	return nil
}

func (p *fakePool) allow(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.known == nil {
		p.known = map[string]bool{}
	}
	p.known[id] = true
}

// noNext: scheduler tanpa jadwal berikutnya.
type noNext struct{}

func (noNext) NextRun() (time.Time, string, bool) { return time.Time{}, "", false }

// newFullEnv membangun semua dependensi nyata di atas database uji; pemeriksaan health dipalsukan (selalu healthy).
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
	env := &testEnv{db: db, pool: pool, execs: execStore}
	// OnChange menggantikan sinkronisasi scheduler (dipasang oleh app); test menghitung panggilannya.
	jobStore.OnChange = func() { env.jobChanges.Add(1) }
	deps := Deps{
		Auth:        auth.NewService(auth.NewStore(db), auth.NewLimiter(5, time.Minute), time.Hour),
		Accounts:    accounts.NewService(accStore, accounts.NewFactory(), testRedirect),
		Connections: connStore, Jobs: jobStore, Execs: execStore, Health: hsvc,
		Retention: retention.NewService(execStore, jobStore, accStore, accounts.NewFactory()),
		Hub:       events.NewHub(), Pool: pool, Version: "test",
	}
	deps.Dashboard = dashboard.New(execStore, noNext{}, health.StatusSource{Store: healthStore, Conns: connStore})
	srv := httptest.NewServer(NewRouter(deps))
	t.Cleanup(srv.Close)
	env.srv, env.hub = srv, deps.Hub
	return env
}

// login menyiapkan user admin dan mengembalikan cookie sesinya.
func (e *testEnv) login(t *testing.T) *http.Cookie {
	t.Helper()
	r := e.do(t, "POST", "/api/v1/auth/setup", `{"username":"admin","password":"a-long-password"}`, true)
	c := sessionCookie(r)
	if c == nil {
		t.Fatalf("setup/login failed: %d %s", r.Code, r.Raw)
	}
	return c
}
