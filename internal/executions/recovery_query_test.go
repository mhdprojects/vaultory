package executions

import (
	"context"
	"testing"
	"time"

	"vaultory/internal/domain"
)

func TestInterruptedSince(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)

	mk := func(at time.Time) string {
		s.SetClock(func() time.Time { return at })
		e, _ := s.Enqueue(ctx, "j1", domain.TriggerManual, true)
		s.Claim(ctx)
		if err := s.Finish(ctx, e.ID, domain.StatusInterrupted, "x", 0, 0); err != nil {
			t.Fatal(err)
		}
		return e.ID
	}
	recent := mk(now.Add(-2 * time.Hour))
	mk(now.Add(-72 * time.Hour))
	got, err := s.InterruptedSince(ctx, now.Add(-24*time.Hour))
	if err != nil || len(got) != 1 || got[0] != recent {
		t.Fatalf("got %v err=%v, want [%s]", got, err, recent)
	}
}
