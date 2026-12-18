package settings

import (
	"context"
	"testing"

	"vaultory/internal/database/dbtest"
)

func TestGetSetDefault(t *testing.T) {
	s := New(dbtest.New(t))
	ctx := context.Background()
	if got, _ := s.Get(ctx, "missed_run_policy", "run_once"); got != "run_once" {
		t.Fatalf("default = %q", got)
	}
	if err := s.Set(ctx, "missed_run_policy", "skip"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, "missed_run_policy", "run_once"); got != "skip" {
		t.Fatalf("after set = %q", got)
	}
	if err := s.Set(ctx, "missed_run_policy", "run_once"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, "missed_run_policy", "skip"); got != "run_once" {
		t.Fatalf("overwrite = %q", got)
	}
}
