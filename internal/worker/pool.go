package worker

import (
	"context"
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
