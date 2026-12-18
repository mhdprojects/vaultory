package health

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"vaultory/internal/database/dbtest"
	"vaultory/internal/domain"
)

type fakeSource struct{ list []Monitored }

func (f fakeSource) ListMonitored(ctx context.Context) ([]Monitored, error) { return f.list, nil }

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

func newMonitor(t *testing.T, list []Monitored, rec *recorder) (*Monitor, *Store) {
	t.Helper()
	db := dbtest.New(t)
	for _, m := range list {
		seedConn(t, db, m.ID)
	}
	store := NewStore(db)
	svc := NewService(rec.check, store, rec.onChange)
	return NewMonitor(fakeSource{list}, svc, store, 4, 7, quiet()), store
}

func mon(id, host string, interval time.Duration) Monitored {
	return Monitored{ID: id, Name: id, Interval: interval, Target: domain.DBTarget{Type: domain.Postgres, Host: host}}
}

func TestRunOnceChecksOnlyDueConnections(t *testing.T) {
	rec := &recorder{status: domain.Healthy}
	list := []Monitored{mon("c1", "h1", time.Minute), mon("c2", "h2", time.Hour)}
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
	m, store := newMonitor(t, []Monitored{mon("c1", "h1", time.Minute)}, rec)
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
	m, store := newMonitor(t, []Monitored{mon("c1", "h1", time.Second)}, rec)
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
	m, store := newMonitor(t, []Monitored{mon("c1", "h1", time.Minute)}, rec)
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

func TestRunOnceRecoversPanickingCheck(t *testing.T) {
	db := dbtest.New(t)
	seedConn(t, db, "c1")
	seedConn(t, db, "c2")
	store := NewStore(db)
	var mu sync.Mutex
	var checked []string
	check := func(ctx context.Context, tg domain.DBTarget) domain.HealthResult {
		if tg.Host == "boom" {
			panic("driver exploded")
		}
		mu.Lock()
		checked = append(checked, tg.Host)
		mu.Unlock()
		return domain.HealthResult{Status: domain.Healthy}
	}
	svc := NewService(check, store, nil)
	m := NewMonitor(fakeSource{[]Monitored{mon("c1", "boom", time.Minute), mon("c2", "h2", time.Minute)}}, svc, store, 1, 7, quiet())
	ctx := context.Background()
	m.RunOnce(ctx) // tidak boleh panic
	if len(checked) != 1 || checked[0] != "h2" {
		t.Fatalf("checked = %v, want h2 checked despite panic", checked)
	}
	// panic dicatat sebagai unhealthy agar interval tetap dihormati
	r, err := store.Latest(ctx, "c1")
	if err != nil || r == nil || r.Status != domain.Unhealthy || !strings.Contains(r.Message, "panic") {
		t.Fatalf("panic result not stored as unhealthy: %+v err=%v", r, err)
	}
	m.RunOnce(ctx) // dalam interval: tidak ada yang dicek ulang
	if len(checked) != 1 {
		t.Fatalf("checked = %v, nothing must be re-checked within interval", checked)
	}
}

func TestCheckNowCancelledDuringCheckSavesNothing(t *testing.T) {
	db := dbtest.New(t)
	seedConn(t, db, "c1")
	store := NewStore(db)
	ctx, cancel := context.WithCancel(context.Background())
	var changes []string
	check := func(cctx context.Context, tg domain.DBTarget) domain.HealthResult {
		cancel() // shutdown / request dibatalkan selagi pengecekan berjalan
		<-cctx.Done()
		return domain.HealthResult{Status: domain.Unhealthy, Message: cctx.Err().Error()}
	}
	svc := NewService(check, store, func(id string, r domain.HealthResult) { changes = append(changes, id) })
	svc.CheckNow(ctx, "c1", domain.DBTarget{Host: "h"})
	if h, _ := store.History(context.Background(), "c1", 10); len(h) != 0 {
		t.Fatalf("cancelled check must not be saved: %+v", h)
	}
	if len(changes) != 0 {
		t.Fatalf("onChange must not fire on cancelled check: %v", changes)
	}
}

func TestRunOnceStopsStartingChecksAfterCancel(t *testing.T) {
	db := dbtest.New(t)
	list := []Monitored{mon("c1", "h1", time.Minute), mon("c2", "h2", time.Minute), mon("c3", "h3", time.Minute)}
	for _, c := range list {
		seedConn(t, db, c.ID)
	}
	store := NewStore(db)
	ctx, cancel := context.WithCancel(context.Background())
	var mu sync.Mutex
	var checked []string
	check := func(cctx context.Context, tg domain.DBTarget) domain.HealthResult {
		mu.Lock()
		checked = append(checked, tg.Host)
		mu.Unlock()
		cancel()
		<-cctx.Done()
		return domain.HealthResult{Status: domain.Unhealthy}
	}
	m := NewMonitor(fakeSource{list}, NewService(check, store, nil), store, 1, 7, quiet())
	m.RunOnce(ctx) // harus kembali; tidak memulai pengecekan baru setelah ctx dibatalkan
	if len(checked) != 1 {
		t.Fatalf("checked = %v, want only first check", checked)
	}
}
