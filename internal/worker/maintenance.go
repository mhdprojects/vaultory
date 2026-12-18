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
