package health

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"vaultory/internal/domain"
)

// Monitored adalah koneksi yang dipantau health monitor. Didefinisikan di sini (bukan di paket
// connections) karena connections mengimpor health; connections.Monitored adalah alias tipe ini.
type Monitored struct {
	ID       string
	Name     string
	Target   domain.DBTarget
	Interval time.Duration
}

type Source interface {
	ListMonitored(ctx context.Context) ([]Monitored, error)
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

// recoverPanic mencatat panic agar loop monitor tidak menjatuhkan proses.
func (m *Monitor) recoverPanic(where string) {
	if r := recover(); r != nil {
		m.log.Error("health monitor: panic recovered", "where", where, "panic", r, "stack", string(debug.Stack()))
	}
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
		if ctx.Err() != nil {
			break
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			// slot mungkin sudah diambil bersamaan dengan pembatalan; tidak memulai pengecekan baru
			break
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			defer m.recoverCheckPanic(ctx, c)
			m.svc.CheckNow(ctx, c.ID, c.Target)
		}()
	}
	wg.Wait()
}

// recoverCheckPanic memulihkan panic dari satu pengecekan dan mencatatnya sebagai unhealthy agar
// interval koneksi tetap dihormati (tanpa ini koneksi dicek ulang setiap tick).
func (m *Monitor) recoverCheckPanic(ctx context.Context, c Monitored) {
	r := recover()
	if r == nil {
		return
	}
	m.log.Error("health monitor: panic recovered", "where", "check "+c.Name, "panic", r, "stack", string(debug.Stack()))
	if ctx.Err() != nil {
		return
	}
	defer m.recoverPanic("record panic " + c.Name)
	msg := fmt.Sprintf("health check panic: %v", r)
	if len(msg) > 200 {
		msg = msg[:200]
	}
	m.svc.record(context.WithoutCancel(ctx), c.ID, domain.HealthResult{Status: domain.Unhealthy, Message: msg})
}

// Prune menghapus riwayat lama (retention hari) dan membatasi 500 baris per koneksi.
func (m *Monitor) Prune(ctx context.Context) error {
	return m.store.Prune(ctx, m.now().AddDate(0, 0, -m.retentionDays), 500)
}

// runOnceSafe menjalankan RunOnce dan memulihkan panic di goroutine pemanggil.
func (m *Monitor) runOnceSafe(ctx context.Context) {
	defer m.recoverPanic("run once")
	m.RunOnce(ctx)
}

// Run memeriksa berkala sampai ctx dibatalkan.
func (m *Monitor) Run(ctx context.Context) {
	m.runOnceSafe(ctx)
	t := time.NewTicker(m.tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.runOnceSafe(ctx)
		}
	}
}
