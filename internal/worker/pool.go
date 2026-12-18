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
	store  *executions.Store
	runner Runnable
	n      int
	poll   time.Duration
	wake   chan struct{}
	log    *slog.Logger
	mu     sync.Mutex
	cond   *sync.Cond // disinyalkan (dengan mu) setiap kali claiming berkurang
	// claiming menghitung worker yang sedang di antara Claim dan pendaftaran cancel func. Selama > 0,
	// eksekusi yang sudah running di DB mungkin belum ada di cancels; Cancel menunggu jendela ini tertutup.
	claiming int
	cancels  map[string]context.CancelCauseFunc
	wg       sync.WaitGroup

	afterClaim func() // hook test: dipanggil setelah Claim, sebelum pendaftaran cancel func
}

func NewPool(store *executions.Store, runner Runnable, n int, log *slog.Logger) *Pool {
	if n < 1 {
		n = 1
	}
	p := &Pool{store: store, runner: runner, n: n, poll: 2 * time.Second, log: log,
		wake: make(chan struct{}, n), cancels: map[string]context.CancelCauseFunc{}}
	p.cond = sync.NewCond(&p.mu)
	return p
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
		e, ectx, cancel, err := p.claim(ctx)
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
		p.run(ctx, ectx, cancel, *e)
	}
}

// claim mengklaim satu eksekusi dan mendaftarkan cancel func-nya di bawah mu, dalam satu langkah yang sama
// dengan penurunan claiming, sehingga Cancel tidak pernah melihat eksekusi running milik pool ini
// yang belum terdaftar tanpa menunggu.
func (p *Pool) claim(ctx context.Context) (*executions.Execution, context.Context, context.CancelCauseFunc, error) {
	p.mu.Lock()
	p.claiming++
	p.mu.Unlock()
	var (
		e      *executions.Execution
		err    error
		ectx   context.Context
		cancel context.CancelCauseFunc
	)
	defer func() {
		p.mu.Lock()
		if e != nil && cancel != nil {
			p.cancels[e.ID] = cancel
		}
		p.claiming--
		p.cond.Broadcast()
		p.mu.Unlock()
	}()
	e, err = p.store.Claim(ctx)
	if p.afterClaim != nil {
		p.afterClaim()
	}
	if err != nil || e == nil {
		return nil, nil, nil, err
	}
	ectx, cancel = context.WithCancelCause(ctx)
	return e, ectx, cancel, nil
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

// run menjalankan eksekusi yang cancel func-nya sudah terdaftar oleh claim.
func (p *Pool) run(ctx, ectx context.Context, cancel context.CancelCauseFunc, e executions.Execution) {
	defer func() {
		p.mu.Lock()
		delete(p.cancels, e.ID)
		p.mu.Unlock()
		cancel(nil)
	}()
	defer func() {
		if r := recover(); r != nil {
			p.log.Error("execution panicked", "execution", e.ID, "panic", r)
			if err := p.store.Finish(context.WithoutCancel(ctx), e.ID, domain.StatusFailed, "internal error", e.FilesCount, e.BytesProcessed); err != nil {
				p.log.Error("cannot record panicked execution as failed", "execution", e.ID, "error", err)
			}
		}
	}()
	p.runner.Run(ectx, e)
}

// Cancel membatalkan eksekusi yang sedang berjalan di proses ini, atau yang masih queued.
func (p *Pool) Cancel(ctx context.Context, id string) error {
	if p.cancelRegistered(id, false) {
		return nil
	}
	ok, err := p.store.CancelQueued(ctx, id)
	if err != nil {
		return err
	}
	if ok {
		return nil
	}
	// Bukan queued lagi: mungkin baru saja diklaim worker yang belum mendaftarkan cancel func-nya.
	// Claim yang mengubahnya menjadi running pasti sudah menaikkan claiming, jadi tunggu jendela itu tertutup.
	if p.cancelRegistered(id, true) {
		return nil
	}
	return executions.ErrNotCancellable
}

// cancelRegistered membatalkan id dengan ErrCancelled bila terdaftar. Dengan wait, menunggu dulu sampai
// tidak ada worker di tengah claim (atau id terdaftar).
func (p *Pool) cancelRegistered(id string, wait bool) bool {
	p.mu.Lock()
	cancel, ok := p.cancels[id]
	for wait && !ok && p.claiming > 0 {
		p.cond.Wait()
		cancel, ok = p.cancels[id]
	}
	p.mu.Unlock()
	if ok {
		cancel(ErrCancelled)
	}
	return ok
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
