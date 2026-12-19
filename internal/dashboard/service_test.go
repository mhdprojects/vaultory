package dashboard

import (
	"context"
	"testing"
	"time"

	"vaultory/internal/domain"
)

type fakeExec struct {
	counts map[domain.Status]int
	last   *time.Time
	bytes  int64
}

func (f fakeExec) CountByStatus(context.Context) (map[domain.Status]int, error) { return f.counts, nil }
func (f fakeExec) LastBackupTime(context.Context) (*time.Time, error)           { return f.last, nil }
func (f fakeExec) TrackedBytes(context.Context) (int64, error)                  { return f.bytes, nil }

type fakeNext struct {
	at   time.Time
	name string
	ok   bool
}

func (f fakeNext) NextRun() (time.Time, string, bool) { return f.at, f.name, f.ok }

type fakeHealth struct{ statuses []domain.HealthStatus }

func (f fakeHealth) Statuses(context.Context) ([]domain.HealthStatus, error) { return f.statuses, nil }

func TestSummary(t *testing.T) {
	last := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	next := last.Add(24 * time.Hour)
	s := New(
		fakeExec{counts: map[domain.Status]int{domain.StatusRunning: 1, domain.StatusQueued: 2, domain.StatusFailed: 3, domain.StatusSucceeded: 10}, last: &last, bytes: 4096},
		fakeNext{at: next, name: "Nightly", ok: true},
		fakeHealth{statuses: []domain.HealthStatus{domain.Healthy, domain.Healthy, domain.Unhealthy, domain.Degraded}},
	)
	sum, err := s.Summary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if sum.Running != 1 || sum.Queued != 2 || sum.Failed != 3 || sum.Succeeded != 10 || sum.TrackedBytes != 4096 {
		t.Fatalf("%+v", sum)
	}
	if sum.LastBackupAt == nil || !sum.LastBackupAt.Equal(last) || sum.NextRun == nil || sum.NextRun.JobName != "Nightly" {
		t.Fatalf("%+v", sum)
	}
	if sum.Health.Healthy != 2 || sum.Health.Unhealthy != 1 || sum.Health.Degraded != 1 || sum.Health.Unknown != 0 {
		t.Fatalf("%+v", sum.Health)
	}
}

func TestSummaryEmpty(t *testing.T) {
	s := New(fakeExec{counts: map[domain.Status]int{}}, fakeNext{}, fakeHealth{})
	sum, err := s.Summary(context.Background())
	if err != nil || sum.LastBackupAt != nil || sum.NextRun != nil || sum.Running != 0 {
		t.Fatalf("%+v %v", sum, err)
	}
}
