package worker

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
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

// Cancel yang datang tepat setelah Claim menandai running, tetapi sebelum pool mendaftarkan cancel func,
// harus tetap membatalkan eksekusi itu (bukan ErrNotCancellable).
func TestCancelDuringClaimWindowCancelsRunning(t *testing.T) {
	store, _ := poolStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	g := newGateRunner()
	p := NewPool(store, g, 1, quietLog())
	p.SetPoll(20 * time.Millisecond)
	claimed := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	p.afterClaim = func() {
		once.Do(func() {
			close(claimed)
			<-release
		})
	}
	e, _ := store.Enqueue(ctx, "j1", domain.TriggerManual, true)
	p.Start(ctx)
	<-claimed
	if got, _ := store.Get(ctx, e.ID); got.Status != domain.StatusRunning {
		t.Fatalf("status = %s, want running", got.Status)
	}
	res := make(chan error, 1)
	go func() { res <- p.Cancel(ctx, e.ID) }()
	time.Sleep(50 * time.Millisecond) // beri Cancel kesempatan masuk jendela; hasil benar tidak bergantung pada ini
	close(release)
	if err := <-res; err != nil {
		t.Fatalf("cancel in claim window: %v", err)
	}
	waitFor(t, "runner observed cancel", func() bool { return g.done.Load() == 1 })
	g.mu.Lock()
	cause := g.causes[e.ID]
	g.mu.Unlock()
	if !errors.Is(cause, ErrCancelled) {
		t.Fatalf("cause = %v, want ErrCancelled", cause)
	}
	cancel()
	if !p.Wait(2 * time.Second) {
		t.Fatal("pool did not stop")
	}
}
