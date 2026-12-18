package retention

import (
	"context"
	"errors"
	"testing"
	"time"

	"vaultory/internal/accounts"
	"vaultory/internal/jobs"
	"vaultory/internal/storage"
)

func TestTiesDeterministicAndNewestProtected(t *testing.T) {
	in := []Item{{ID: "a", Created: now}, {ID: "b", Created: now}, {ID: "c", Created: now}}
	got := Select(in, Policy{KeepLast: ptr(1)}, now)
	if ids(got) != "ba" {
		t.Fatalf("got %q, want ba (c protected by ID tiebreak)", ids(got))
	}
}

func TestKeepLastZeroStillProtectsNewest(t *testing.T) {
	got := Select(items(0, 1, 2), Policy{KeepLast: ptr(0)}, now)
	if ids(got) != "bc" {
		t.Fatalf("got %q", ids(got))
	}
}

func TestNegativeAndZeroTimeAreSafe(t *testing.T) {
	if got := Select(items(0, 100), Policy{KeepLast: ptr(-1), KeepDays: ptr(-5)}, now); len(got) != 0 {
		t.Fatalf("negative policy must delete nothing: %q", ids(got))
	}
	in := []Item{{ID: "n", Created: now}, {ID: "z"}}
	if got := Select(in, Policy{KeepLast: ptr(1)}, now); len(got) != 0 {
		t.Fatalf("zero-time item must never be selected: %q", ids(got))
	}
}

func TestKeepDaysBoundaryExactlyCutoffKept(t *testing.T) {
	cut := now.AddDate(0, 0, -30)
	in := []Item{{ID: "n", Created: now}, {ID: "e", Created: cut}, {ID: "o", Created: cut.Add(-time.Second)}}
	got := Select(in, Policy{KeepDays: ptr(30)}, now)
	if ids(got) != "o" {
		t.Fatalf("got %q", ids(got))
	}
}

func TestSelectDoesNotMutateInput(t *testing.T) {
	in := items(3, 0, 1)
	before := ids(in)
	Select(in, Policy{KeepLast: ptr(1)}, now)
	if ids(in) != before {
		t.Fatal("input mutated")
	}
}

func TestApplyNeverDeletesNewestAndKeyEscapeRejected(t *testing.T) {
	e := newEnv(t, jobs.Input{RetentionKeepLast: keep(1)})
	e.addBackup(t, "k0", 0)
	e.addBackup(t, "../escape", 5)
	e.addBackup(t, "k2", 6)
	res, err := e.svc.Apply(context.Background(), e.jobID)
	if err != nil || res.Deleted != 1 || len(res.Errors) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if len(*e.deleted) != 1 || (*e.deleted)[0] != "k2" {
		t.Fatalf("deleted = %v", *e.deleted)
	}
	left, _ := e.exec.SuccessfulObjects(context.Background(), e.jobID)
	if len(left) != 2 {
		t.Fatalf("left = %d", len(left))
	}
}

type failFactory struct{}

func (failFactory) Build(context.Context, accounts.Account) (storage.Provider, error) {
	return nil, errors.New("bad config")
}

func TestUnbuildableAccountDeletesNothing(t *testing.T) {
	e := newEnv(t, jobs.Input{RetentionKeepLast: keep(1)})
	e.addBackup(t, "k0", 0)
	e.addBackup(t, "k1", 1)
	e.svc.factory = failFactory{}
	res, err := e.svc.Apply(context.Background(), e.jobID)
	if err != nil || res.Deleted != 0 || len(res.Errors) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	left, _ := e.exec.SuccessfulObjects(context.Background(), e.jobID)
	if len(left) != 2 {
		t.Fatal("nothing may be marked deleted")
	}
}

func TestCancelledContextStopsWithoutDeleting(t *testing.T) {
	e := newEnv(t, jobs.Input{RetentionKeepLast: keep(1)})
	e.addBackup(t, "k0", 0)
	e.addBackup(t, "k1", 1)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := e.svc.Apply(ctx, e.jobID); err == nil {
		t.Fatal("expected error")
	}
	if len(*e.deleted) != 0 {
		t.Fatal("must not delete after cancel")
	}
}

func TestAlreadyGoneObjectIsMarkedDeleted(t *testing.T) {
	e := newEnv(t, jobs.Input{RetentionKeepLast: keep(1)})
	e.addBackup(t, "k0", 0)
	e.addBackup(t, "k1", 1)
	e.svc.factory = fakeFactory{fakeProv{deleted: e.deleted, notFound: true}}
	res, err := e.svc.Apply(context.Background(), e.jobID)
	if err != nil || res.Deleted != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	left, _ := e.exec.SuccessfulObjects(context.Background(), e.jobID)
	if len(left) != 1 {
		t.Fatalf("left = %d", len(left))
	}
}
