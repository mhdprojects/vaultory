package worker

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"vaultory/internal/executions"
)

// StagingStore adalah bagian executions.Store yang dipakai PurgeStaging.
type StagingStore interface {
	StagedArtifacts(ctx context.Context) ([]executions.Artifact, error)
	ClearStagingIfIdle(ctx context.Context, executionID string) (bool, error)
	AddLog(ctx context.Context, executionID, level, stage, message string) error
}

// PurgeStaging menghapus artifact staging milik eksekusi yang sudah berakhir dan lebih tua dari maxAge.
// Mengembalikan jumlah folder yang benar-benar dihapus.
//
// Urutan per artifact: (1) folder harus benar-benar berada di bawah stagingDir — bila tidak, dilewati dengan
// peringatan dan referensinya dibiarkan; (2) referensi staging dibersihkan secara atomik hanya bila eksekusinya
// tidak queued/running (retry manual bisa terjadi setelah listing); (3) baru kemudian folder dihapus.
func PurgeStaging(ctx context.Context, store StagingStore, stagingDir string, maxAge time.Duration, now time.Time, log *slog.Logger) (int, error) {
	if log == nil {
		log = slog.Default()
	}
	arts, err := store.StagedArtifacts(ctx)
	if err != nil {
		return 0, err
	}
	cleanRoot := filepath.Clean(stagingDir)
	root := cleanRoot + string(filepath.Separator)
	purged := 0
	for _, a := range arts {
		if now.Sub(a.CreatedAt) < maxAge {
			continue
		}
		dir := filepath.Clean(filepath.Dir(a.StagingPath))
		if !strings.HasPrefix(dir+string(filepath.Separator), root) || dir == cleanRoot {
			log.Warn("staged artifact outside staging dir; not purged",
				"execution", a.ExecutionID, "path", a.StagingPath, "staging_dir", stagingDir)
			continue
		}
		cleared, err := store.ClearStagingIfIdle(ctx, a.ExecutionID)
		if err != nil {
			return purged, err
		}
		if !cleared {
			// eksekusi di-requeue/diklaim setelah listing, atau sudah dibersihkan: file masih dipakai
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			log.Warn("remove staged artifact", "execution", a.ExecutionID, "dir", dir, "error", err)
			store.AddLog(ctx, a.ExecutionID, "warn", "", "staged artifact expired but its files could not be removed: "+err.Error())
			continue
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
	// StagingMaxAgeFn (opsional) dibaca di setiap siklus sehingga perubahan dari UI berlaku tanpa restart.
	// Mengembalikan <= 0 → pakai StagingMaxAge.
	StagingMaxAgeFn func(ctx context.Context) time.Duration
	PurgeSessions   func(ctx context.Context) error
	PruneHealth     func(ctx context.Context) error
	Interval        time.Duration // default 6 jam bila 0
	Log             *slog.Logger
	Now             func() time.Time
}

// RunOnce menjalankan semua tugas pemeliharaan. Panic di satu tugas dicatat dan dipulihkan tanpa melewatkan
// tugas lain, sehingga goroutine background tidak menjatuhkan proses.
func (m *Maintenance) RunOnce(ctx context.Context) {
	log := m.Log
	if log == nil {
		log = slog.Default()
	}
	maxAge := m.StagingMaxAge
	if m.StagingMaxAgeFn != nil {
		if d := m.StagingMaxAgeFn(ctx); d > 0 {
			maxAge = d
		}
	}
	if maxAge <= 0 {
		maxAge = 7 * 24 * time.Hour
	}
	now := m.Now
	if now == nil {
		now = time.Now
	}
	safe(log, "purge staging", func() {
		if n, err := PurgeStaging(ctx, m.Exec, m.StagingDir, maxAge, now(), log); err != nil {
			log.Error("purge staging", "error", err)
		} else if n > 0 {
			log.Info("staging purged", "artifacts", n)
		}
	})
	if m.Retention != nil {
		safe(log, "retention sweep", func() {
			if n, err := m.Retention.Sweep(ctx); err != nil {
				log.Error("retention sweep", "error", err)
			} else if n > 0 {
				log.Info("retention sweep", "deleted", n)
			}
		})
	}
	if m.PurgeSessions != nil {
		safe(log, "purge sessions", func() {
			if err := m.PurgeSessions(ctx); err != nil {
				log.Error("purge sessions", "error", err)
			}
		})
	}
	if m.PruneHealth != nil {
		safe(log, "prune health history", func() {
			if err := m.PruneHealth(ctx); err != nil {
				log.Error("prune health history", "error", err)
			}
		})
	}
}

// safe menjalankan fn dan memulihkan panic-nya (dicatat beserta stack trace).
func safe(log *slog.Logger, task string, fn func()) {
	defer func() {
		if r := recover(); r != nil {
			log.Error("maintenance: panic recovered", "task", task, "panic", r, "stack", string(debug.Stack()))
		}
	}()
	fn()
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
