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
