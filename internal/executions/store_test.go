package executions

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"vaultory/internal/database/dbtest"
	"vaultory/internal/domain"
)

func seedJob(t *testing.T, db *sql.DB, id, name string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO backup_jobs(id,name,job_type,files_config_json,created_at,updated_at)
		VALUES(?,?, 'files','{"paths":["/x"]}','x','x')`, id, name)
	if err != nil {
		t.Fatal(err)
	}
}

func newStore(t *testing.T) (*Store, *sql.DB) {
	t.Helper()
	db := dbtest.New(t)
	seedJob(t, db, "j1", "Job One")
	seedJob(t, db, "j2", "Job Two")
	return NewStore(db), db
}

func TestEnqueueAndGet(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	e, err := s.Enqueue(ctx, "j1", domain.TriggerManual, false)
	if err != nil {
		t.Fatal(err)
	}
	if e.Status != domain.StatusQueued || e.Trigger != domain.TriggerManual || e.JobID != "j1" || e.Attempt != 1 {
		t.Fatalf("%+v", e)
	}
	got, err := s.Get(ctx, e.ID)
	if err != nil || got.JobName != "Job One" || got.QueuedAt.IsZero() {
		t.Fatalf("get: %+v %v", got, err)
	}
	if _, err := s.Get(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestEnqueueOverlapPolicy(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	if _, err := s.Enqueue(ctx, "j1", domain.TriggerSchedule, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Enqueue(ctx, "j1", domain.TriggerSchedule, false); !errors.Is(err, ErrOverlap) {
		t.Fatalf("want ErrOverlap, got %v", err)
	}
	if _, err := s.Enqueue(ctx, "j1", domain.TriggerManual, true); err != nil {
		t.Fatalf("allow_overlap must permit: %v", err)
	}
	if _, err := s.Enqueue(ctx, "j2", domain.TriggerSchedule, false); err != nil {
		t.Fatalf("other job unaffected: %v", err)
	}
	if _, err := s.Enqueue(ctx, "missing", domain.TriggerManual, false); !errors.Is(err, ErrJobNotFound) {
		t.Fatalf("unknown job must be ErrJobNotFound, got %v", err)
	}
	if _, err := s.Enqueue(ctx, "j2", domain.Trigger("bogus"), true); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("bad trigger: %v", err)
	}
}

func TestEnqueueOverlapRaceExactlyOne(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	var ok, overlap int32
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.Enqueue(ctx, "j1", domain.TriggerSchedule, false)
			switch {
			case err == nil:
				atomic.AddInt32(&ok, 1)
			case errors.Is(err, ErrOverlap):
				atomic.AddInt32(&overlap, 1)
			default:
				t.Errorf("unexpected: %v", err)
			}
		}()
	}
	wg.Wait()
	if ok != 1 || overlap != 7 {
		t.Fatalf("ok=%d overlap=%d", ok, overlap)
	}
}

func TestClaimIsFIFOAndAtomic(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return base })
	first, _ := s.Enqueue(ctx, "j1", domain.TriggerManual, false)
	s.SetClock(func() time.Time { return base.Add(time.Minute) })
	second, _ := s.Enqueue(ctx, "j2", domain.TriggerManual, false)

	c1, err := s.Claim(ctx)
	if err != nil || c1 == nil || c1.ID != first.ID || c1.Status != domain.StatusRunning || c1.StartedAt == nil {
		t.Fatalf("claim 1: %+v %v", c1, err)
	}
	c2, _ := s.Claim(ctx)
	if c2 == nil || c2.ID != second.ID {
		t.Fatalf("claim 2: %+v", c2)
	}
	if c3, err := s.Claim(ctx); err != nil || c3 != nil {
		t.Fatalf("empty queue must return nil, got %+v %v", c3, err)
	}
}

func TestClaimFIFOTiebreakSameTimestamp(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return base })
	var ids []string
	for i := 0; i < 20; i++ {
		e, err := s.Enqueue(ctx, "j1", domain.TriggerManual, true)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, e.ID)
	}
	for i, want := range ids {
		c, err := s.Claim(ctx)
		if err != nil || c == nil || c.ID != want {
			t.Fatalf("claim %d: %+v %v want %s", i, c, err, want)
		}
	}
}

func TestClaimConcurrentOneWinnerPerRow(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	const rows = 10
	for i := 0; i < rows; i++ {
		if _, err := s.Enqueue(ctx, "j1", domain.TriggerManual, true); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	won := map[string]int{}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				c, err := s.Claim(ctx)
				if err != nil {
					t.Errorf("claim: %v", err)
					return
				}
				if c == nil {
					return
				}
				mu.Lock()
				won[c.ID]++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(won) != rows {
		t.Fatalf("claimed %d distinct, want %d", len(won), rows)
	}
	for id, n := range won {
		if n != 1 {
			t.Fatalf("%s claimed %d times", id, n)
		}
	}
}

func TestFinishEnforcesTransitions(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	e, _ := s.Enqueue(ctx, "j1", domain.TriggerManual, false)
	if err := s.Finish(ctx, e.ID, domain.StatusSucceeded, "", 0, 0); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("queued -> succeeded must fail, got %v", err)
	}
	s.Claim(ctx)
	if err := s.SetStage(ctx, e.ID, domain.StageUploading); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(ctx, e.ID, domain.StatusPartial, "1 of 2 destinations failed", 10, 2048); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, e.ID)
	if got.Status != domain.StatusPartial || got.Stage != "" || got.FinishedAt == nil || got.Error != "1 of 2 destinations failed" ||
		got.FilesCount != 10 || got.BytesProcessed != 2048 {
		t.Fatalf("%+v", got)
	}
	if err := s.Finish(ctx, e.ID, domain.StatusSucceeded, "", 0, 0); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("partial -> succeeded must fail, got %v", err)
	}
	if err := s.Finish(ctx, "nope", domain.StatusFailed, "", 0, 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown id: %v", err)
	}
}

func TestFinishRejectsNonTerminalTargetAndTruncates(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	e, _ := s.Enqueue(ctx, "j1", domain.TriggerManual, false)
	s.Claim(ctx)
	if err := s.Finish(ctx, e.ID, domain.StatusQueued, "", 0, 0); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("running -> queued via Finish must fail: %v", err)
	}
	long := make([]byte, 10000)
	for i := range long {
		long[i] = 'x'
	}
	if err := s.Finish(ctx, e.ID, domain.StatusFailed, string(long), 0, 0); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, e.ID)
	if len(got.Error) > maxErrLen {
		t.Fatalf("error not truncated: %d", len(got.Error))
	}
}

func TestSetStageOnlyWhileRunning(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	e, _ := s.Enqueue(ctx, "j1", domain.TriggerManual, false)
	if err := s.SetStage(ctx, e.ID, domain.StageDumping); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("queued setstage: %v", err)
	}
	s.Claim(ctx)
	if err := s.SetStage(ctx, e.ID, domain.Stage("bogus")); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("bogus stage: %v", err)
	}
	if err := s.SetStage(ctx, "nope", domain.StageDumping); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
}

func TestCancelQueued(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	e, _ := s.Enqueue(ctx, "j1", domain.TriggerManual, false)
	ok, err := s.CancelQueued(ctx, e.ID)
	if err != nil || !ok {
		t.Fatalf("cancel queued: %v %v", ok, err)
	}
	if ok, _ := s.CancelQueued(ctx, e.ID); ok {
		t.Fatal("second cancel must report false")
	}
	got, _ := s.Get(ctx, e.ID)
	if got.Status != domain.StatusCancelled || got.FinishedAt == nil {
		t.Fatalf("status %s", got.Status)
	}
	// running tidak bisa dibatalkan lewat CancelQueued
	r, _ := s.Enqueue(ctx, "j1", domain.TriggerManual, false)
	s.Claim(ctx)
	if ok, _ := s.CancelQueued(ctx, r.ID); ok {
		t.Fatal("running must not be cancelled by CancelQueued")
	}
}

func TestCancelVsClaimRaceNeverBoth(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	for i := 0; i < 20; i++ {
		e, err := s.Enqueue(ctx, "j1", domain.TriggerManual, true)
		if err != nil {
			t.Fatal(err)
		}
		var cancelled bool
		var claimed *Execution
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); cancelled, _ = s.CancelQueued(ctx, e.ID) }()
		go func() { defer wg.Done(); claimed, _ = s.Claim(ctx) }()
		wg.Wait()
		got, _ := s.Get(ctx, e.ID)
		if cancelled && claimed != nil && claimed.ID == e.ID {
			t.Fatal("both cancelled and claimed")
		}
		if cancelled != (got.Status == domain.StatusCancelled) {
			t.Fatalf("inconsistent: cancelled=%v status=%s", cancelled, got.Status)
		}
		if got.Status == domain.StatusRunning {
			s.Finish(ctx, e.ID, domain.StatusFailed, "x", 0, 0)
		}
	}
}

func TestMarkRunningInterrupted(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	a, _ := s.Enqueue(ctx, "j1", domain.TriggerManual, false)
	s.Claim(ctx)
	b, _ := s.Enqueue(ctx, "j2", domain.TriggerManual, false)
	ids, err := s.MarkRunningInterrupted(ctx)
	if err != nil || len(ids) != 1 || ids[0] != a.ID {
		t.Fatalf("ids = %v err=%v", ids, err)
	}
	ga, _ := s.Get(ctx, a.ID)
	gb, _ := s.Get(ctx, b.ID)
	if ga.Status != domain.StatusInterrupted || ga.FinishedAt == nil || gb.Status != domain.StatusQueued {
		t.Fatalf("a=%s b=%s", ga.Status, gb.Status)
	}
	if ids, err := s.MarkRunningInterrupted(ctx); err != nil || len(ids) != 0 {
		t.Fatalf("idempotent: %v %v", ids, err)
	}
}

func TestRequeueRules(t *testing.T) {
	s, db := newStore(t)
	ctx := context.Background()
	e, _ := s.Enqueue(ctx, "j1", domain.TriggerManual, false)
	if err := s.Requeue(ctx, e.ID); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("queued requeue: %v", err)
	}
	s.Claim(ctx)
	s.Finish(ctx, e.ID, domain.StatusFailed, "x", 0, 0)
	if err := s.Requeue(ctx, e.ID); !errors.Is(err, ErrNoArtifact) {
		t.Fatalf("no artifact: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO backup_artifacts(id,execution_id,file_name,size_bytes,sha256,staging_path,created_at)
		VALUES('a1',?, 'f.zip',1,'h','/stage/f.zip','x')`, e.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Requeue(ctx, e.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, e.ID)
	if got.Status != domain.StatusQueued || got.Attempt != 2 || got.FinishedAt != nil || got.Error != "" {
		t.Fatalf("%+v", got)
	}
	if err := s.Requeue(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
}

func TestListFiltersAndPagination(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var ids []string
	for i := 0; i < 5; i++ {
		s.SetClock(func() time.Time { return base.Add(time.Duration(i) * time.Minute) })
		job := "j1"
		if i%2 == 1 {
			job = "j2"
		}
		e, err := s.Enqueue(ctx, job, domain.TriggerManual, true)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, e.ID)
	}
	all, err := s.List(ctx, Filter{Limit: 3})
	if err != nil || len(all) != 3 || all[0].ID != ids[4] || all[2].ID != ids[2] {
		t.Fatalf("page1 = %+v err=%v", all, err)
	}
	next, _ := s.List(ctx, Filter{Limit: 3, BeforeID: all[2].ID})
	if len(next) != 2 || next[0].ID != ids[1] || next[1].ID != ids[0] {
		t.Fatalf("page2 = %+v", next)
	}
	onlyJ2, _ := s.List(ctx, Filter{JobID: "j2"})
	if len(onlyJ2) != 2 {
		t.Fatalf("job filter = %d", len(onlyJ2))
	}
	s.Claim(ctx)
	running, _ := s.List(ctx, Filter{Status: domain.StatusRunning})
	if len(running) != 1 {
		t.Fatalf("status filter = %d", len(running))
	}
	if _, err := s.List(ctx, Filter{Status: domain.Status("bogus")}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("bad status: %v", err)
	}
	if l, err := s.List(ctx, Filter{Limit: 100000}); err != nil || len(l) != 5 {
		t.Fatalf("big limit: %d %v", len(l), err)
	}
	if l, err := s.List(ctx, Filter{Limit: -5}); err != nil || len(l) != 5 {
		t.Fatalf("neg limit: %d %v", len(l), err)
	}
}

func TestListPaginationSameTimestamp(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	s.SetClock(func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) })
	for i := 0; i < 7; i++ {
		s.Enqueue(ctx, "j1", domain.TriggerManual, true)
	}
	seen := map[string]bool{}
	before := ""
	for {
		page, err := s.List(ctx, Filter{Limit: 2, BeforeID: before})
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		for _, e := range page {
			if seen[e.ID] {
				t.Fatalf("dup %s", e.ID)
			}
			seen[e.ID] = true
		}
		before = page[len(page)-1].ID
	}
	if len(seen) != 7 {
		t.Fatalf("saw %d", len(seen))
	}
}

func TestCountByStatus(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	s.Enqueue(ctx, "j1", domain.TriggerManual, true)
	s.Enqueue(ctx, "j1", domain.TriggerManual, true)
	s.Claim(ctx)
	counts, err := s.CountByStatus(ctx)
	if err != nil || counts[domain.StatusQueued] != 1 || counts[domain.StatusRunning] != 1 {
		t.Fatalf("%v %v", counts, err)
	}
}

func TestLastFinishedAtPerJobAndGlobal(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	if ts, err := s.LastBackupTime(ctx); err != nil || ts != nil {
		t.Fatalf("empty: %v %v", ts, err)
	}
	if ts, err := s.LastQueuedAt(ctx, "j1"); err != nil || ts != nil {
		t.Fatalf("empty queued: %v %v", ts, err)
	}
	e, _ := s.Enqueue(ctx, "j1", domain.TriggerManual, false)
	if ts, _ := s.LastQueuedAt(ctx, "j1"); ts == nil {
		t.Fatal("expected queued_at")
	}
	s.Claim(ctx)
	s.Finish(ctx, e.ID, domain.StatusSucceeded, "", 1, 1)
	if ts, _ := s.LastBackupTime(ctx); ts == nil {
		t.Fatal("expected a timestamp after a successful backup")
	}
}
