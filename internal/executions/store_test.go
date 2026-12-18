package executions

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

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
	start := make(chan struct{})
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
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
	close(start)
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
	start := make(chan struct{})
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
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
	close(start)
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
		start := make(chan struct{})
		wg.Add(2)
		go func() { defer wg.Done(); <-start; cancelled, _ = s.CancelQueued(ctx, e.ID) }()
		go func() { defer wg.Done(); <-start; claimed, _ = s.Claim(ctx) }()
		close(start)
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

func addArtifact(t *testing.T, db *sql.DB, id, execID string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO backup_artifacts(id,execution_id,file_name,size_bytes,sha256,staging_path,created_at)
		VALUES(?,?, 'f.zip',1,'h','/stage/f.zip','x')`, id, execID); err != nil {
		t.Fatal(err)
	}
}

// failedWithArtifact membuat eksekusi failed berartifact untuk job.
func failedWithArtifact(t *testing.T, s *Store, db *sql.DB, job, artID string) Execution {
	t.Helper()
	ctx := context.Background()
	e, err := s.Enqueue(ctx, job, domain.TriggerManual, true)
	if err != nil {
		t.Fatal(err)
	}
	if c, err := s.Claim(ctx); err != nil || c == nil || c.ID != e.ID {
		t.Fatalf("claim: %+v %v", c, err)
	}
	if err := s.Finish(ctx, e.ID, domain.StatusFailed, "x", 0, 0); err != nil {
		t.Fatal(err)
	}
	addArtifact(t, db, artID, e.ID)
	return e
}

func TestRequeueBlockedByOverlap(t *testing.T) {
	s, db := newStore(t)
	ctx := context.Background()
	a := failedWithArtifact(t, s, db, "j1", "a1")
	if _, err := s.Enqueue(ctx, "j1", domain.TriggerSchedule, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Requeue(ctx, a.ID); !errors.Is(err, ErrOverlap) {
		t.Fatalf("want ErrOverlap, got %v", err)
	}
	got, _ := s.Get(ctx, a.ID)
	if got.Status != domain.StatusFailed || got.Attempt != 1 {
		t.Fatalf("must be unchanged: %+v", got)
	}
}

func TestRequeueOverlapIgnoresOtherJobs(t *testing.T) {
	s, db := newStore(t)
	ctx := context.Background()
	a := failedWithArtifact(t, s, db, "j1", "a1")
	if _, err := s.Enqueue(ctx, "j2", domain.TriggerSchedule, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Requeue(ctx, a.ID); err != nil {
		t.Fatalf("other job's queued run must not block: %v", err)
	}
}

func TestRequeueOverlapRunningBlocks(t *testing.T) {
	s, db := newStore(t)
	ctx := context.Background()
	a := failedWithArtifact(t, s, db, "j1", "a1")
	if _, err := s.Enqueue(ctx, "j1", domain.TriggerSchedule, false); err != nil {
		t.Fatal(err)
	}
	if c, _ := s.Claim(ctx); c == nil {
		t.Fatal("claim")
	}
	if err := s.Requeue(ctx, a.ID); !errors.Is(err, ErrOverlap) {
		t.Fatalf("running sibling must block: %v", err)
	}
}

func TestRequeueAllowOverlapPermits(t *testing.T) {
	s, db := newStore(t)
	ctx := context.Background()
	if _, err := db.Exec(`UPDATE backup_jobs SET allow_overlap = 1 WHERE id = 'j1'`); err != nil {
		t.Fatal(err)
	}
	a := failedWithArtifact(t, s, db, "j1", "a1")
	if _, err := s.Enqueue(ctx, "j1", domain.TriggerSchedule, true); err != nil {
		t.Fatal(err)
	}
	if err := s.Requeue(ctx, a.ID); err != nil {
		t.Fatalf("allow_overlap=1 must permit: %v", err)
	}
}

func TestRequeueOverlapPrecedence(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	// invalid transition menang atas overlap
	q, _ := s.Enqueue(ctx, "j1", domain.TriggerManual, false)
	if err := s.Requeue(ctx, q.ID); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("queued: %v", err)
	}
	// overlap menang atas no-artifact
	s.Claim(ctx)
	s.Finish(ctx, q.ID, domain.StatusFailed, "x", 0, 0)
	if _, err := s.Enqueue(ctx, "j1", domain.TriggerManual, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Requeue(ctx, q.ID); !errors.Is(err, ErrOverlap) {
		t.Fatalf("overlap before no-artifact: %v", err)
	}
	// tanpa overlap, no-artifact tetap berlaku
	other := mustFail(t, s, "j2")
	if err := s.Requeue(ctx, other); !errors.Is(err, ErrNoArtifact) {
		t.Fatalf("no artifact: %v", err)
	}
}

// mustFail membuat eksekusi j-lain berstatus failed (klaim tepat eksekusi itu).
func mustFail(t *testing.T, s *Store, job string) string {
	t.Helper()
	ctx := context.Background()
	e, err := s.Enqueue(ctx, job, domain.TriggerManual, true)
	if err != nil {
		t.Fatal(err)
	}
	// klaim sampai eksekusi ini terambil (eksekusi lain yang queued ikut running)
	for {
		c, err := s.Claim(ctx)
		if err != nil || c == nil {
			t.Fatalf("claim: %v %v", c, err)
		}
		if c.ID == e.ID {
			break
		}
	}
	if err := s.Finish(ctx, e.ID, domain.StatusFailed, "x", 0, 0); err != nil {
		t.Fatal(err)
	}
	return e.ID
}

func TestRequeueTwoInterruptedSameJob(t *testing.T) {
	s, db := newStore(t)
	ctx := context.Background()
	var ids []string
	for i, art := range []string{"art-a", "art-b"} {
		e, err := s.Enqueue(ctx, "j1", domain.TriggerManual, true)
		if err != nil {
			t.Fatal(err)
		}
		if c, _ := s.Claim(ctx); c == nil || c.ID != e.ID {
			t.Fatalf("claim %d", i)
		}
		addArtifact(t, db, art, e.ID)
		ids = append(ids, e.ID)
	}
	marked, err := s.MarkRunningInterrupted(ctx)
	if err != nil || len(marked) != 2 {
		t.Fatalf("marked %v %v", marked, err)
	}
	if err := s.Requeue(ctx, ids[0]); err != nil {
		t.Fatalf("first: %v", err)
	}
	if err := s.Requeue(ctx, ids[1]); !errors.Is(err, ErrOverlap) {
		t.Fatalf("second want ErrOverlap, got %v", err)
	}
	if got, _ := s.Get(ctx, ids[1]); got.Status != domain.StatusInterrupted {
		t.Fatalf("second must stay interrupted: %s", got.Status)
	}
}

func TestListUnknownBeforeID(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	s.Enqueue(ctx, "j1", domain.TriggerManual, true)
	if _, err := s.List(ctx, Filter{BeforeID: "does-not-exist"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("want ErrInvalidInput, got %v", err)
	}
}

func seedAccount(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO storage_accounts(id,name,provider,created_at,updated_at) VALUES(?,?, 'local','x','x')`, id, id); err != nil {
		t.Fatal(err)
	}
}

func seedDest(t *testing.T, db *sql.DB, id, execID, acc, status string, attempts int) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO execution_destinations(id,execution_id,account_id,object_key,status,attempts,next_retry_at,error_message,finished_at)
		VALUES(?,?,?, 'k', ?, ?, 'x', 'boom', 'x')`, id, execID, acc, status, attempts); err != nil {
		t.Fatal(err)
	}
}

func destState(t *testing.T, db *sql.DB, id string) (status string, attempts int, errMsg string) {
	t.Helper()
	if err := db.QueryRow(`SELECT status, attempts, error_message FROM execution_destinations WHERE id=?`, id).Scan(&status, &attempts, &errMsg); err != nil {
		t.Fatal(err)
	}
	return
}

func TestRequeueResetsDestinations(t *testing.T) {
	s, db := newStore(t)
	ctx := context.Background()
	for _, a := range []string{"acc1", "acc2", "acc3", "acc4"} {
		seedAccount(t, db, a)
	}
	e := failedWithArtifact(t, s, db, "j1", "a1")
	seedDest(t, db, "d-ok", e.ID, "acc1", "succeeded", 2)
	seedDest(t, db, "d-fail", e.ID, "acc2", "failed", 3)
	seedDest(t, db, "d-skip", e.ID, "acc3", "skipped", 1)
	seedDest(t, db, "d-up", e.ID, "acc4", "uploading", 1)
	if err := s.Requeue(ctx, e.ID); err != nil {
		t.Fatal(err)
	}
	if st, at, _ := destState(t, db, "d-ok"); st != "succeeded" || at != 2 {
		t.Fatalf("succeeded must be preserved: %s %d", st, at)
	}
	for _, id := range []string{"d-fail", "d-skip", "d-up"} {
		st, at, msg := destState(t, db, id)
		if st != "pending" || at != 0 || msg != "" {
			t.Fatalf("%s: %s %d %q", id, st, at, msg)
		}
		var next, fin sql.NullString
		if err := db.QueryRow(`SELECT next_retry_at, finished_at FROM execution_destinations WHERE id=?`, id).Scan(&next, &fin); err != nil {
			t.Fatal(err)
		}
		if next.Valid || fin.Valid {
			t.Fatalf("%s: next/finished not cleared", id)
		}
	}
}

func TestRequeueAfterInterruptedWithUploadingDest(t *testing.T) {
	s, db := newStore(t)
	ctx := context.Background()
	seedAccount(t, db, "acc1")
	e, _ := s.Enqueue(ctx, "j1", domain.TriggerManual, false)
	s.Claim(ctx)
	s.SetStage(ctx, e.ID, domain.StageUploading)
	addArtifact(t, db, "a1", e.ID)
	seedDest(t, db, "d1", e.ID, "acc1", "uploading", 1)
	ids, err := s.MarkRunningInterrupted(ctx)
	if err != nil || len(ids) != 1 {
		t.Fatalf("%v %v", ids, err)
	}
	if err := s.Requeue(ctx, e.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, e.ID)
	if got.Status != domain.StatusQueued || got.Attempt != 2 || got.Stage != "" || got.FinishedAt != nil {
		t.Fatalf("%+v", got)
	}
	if st, at, _ := destState(t, db, "d1"); st != "pending" || at != 0 {
		t.Fatalf("dest %s %d", st, at)
	}
}

func TestLastBackupTimeFiltersStatus(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(m int) { s.SetClock(func() time.Time { return base.Add(time.Duration(m) * time.Minute) }) }
	run := func(m int, to domain.Status) {
		at(m)
		e, err := s.Enqueue(ctx, "j1", domain.TriggerManual, true)
		if err != nil {
			t.Fatal(err)
		}
		if c, _ := s.Claim(ctx); c == nil || c.ID != e.ID {
			t.Fatal("claim")
		}
		if err := s.Finish(ctx, e.ID, to, "", 0, 0); err != nil {
			t.Fatal(err)
		}
	}
	run(1, domain.StatusSucceeded)
	run(5, domain.StatusFailed) // lebih baru tetapi tidak dihitung
	at(9)
	s.Enqueue(ctx, "j1", domain.TriggerManual, true) // queued tidak dihitung
	got, err := s.LastBackupTime(ctx)
	if err != nil || got == nil || !got.Equal(base.Add(time.Minute)) {
		t.Fatalf("succeeded only: %v %v", got, err)
	}
	// partial dihitung: jalankan lewat eksekusi baru yang diklaim paling awal
	s.Claim(ctx)
	l, _ := s.List(ctx, Filter{Status: domain.StatusRunning})
	if len(l) != 1 {
		t.Fatalf("running = %d", len(l))
	}
	at(11)
	if err := s.Finish(ctx, l[0].ID, domain.StatusPartial, "", 0, 0); err != nil {
		t.Fatal(err)
	}
	got, _ = s.LastBackupTime(ctx)
	if got == nil || !got.Equal(base.Add(11*time.Minute)) {
		t.Fatalf("partial counts: %v", got)
	}
}

func TestLastQueuedAtPerJob(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, job := range []string{"j1", "j2", "j1"} {
		s.SetClock(func() time.Time { return base.Add(time.Duration(i) * time.Hour) })
		if _, err := s.Enqueue(ctx, job, domain.TriggerManual, true); err != nil {
			t.Fatal(err)
		}
	}
	j1, _ := s.LastQueuedAt(ctx, "j1")
	j2, _ := s.LastQueuedAt(ctx, "j2")
	if j1 == nil || !j1.Equal(base.Add(2*time.Hour)) || j2 == nil || !j2.Equal(base.Add(time.Hour)) {
		t.Fatalf("j1=%v j2=%v", j1, j2)
	}
	if none, _ := s.LastQueuedAt(ctx, "ghost"); none != nil {
		t.Fatalf("unknown job: %v", none)
	}
}

func TestRequeueClearsDestinationProgress(t *testing.T) {
	s, db := newStore(t)
	ctx := context.Background()
	for _, a := range []string{"acc1", "acc2"} {
		seedAccount(t, db, a)
	}
	e := failedWithArtifact(t, s, db, "j1", "a1")
	seedDest(t, db, "d-ok", e.ID, "acc1", "succeeded", 1)
	seedDest(t, db, "d-fail", e.ID, "acc2", "failed", 2)
	if _, err := db.Exec(`UPDATE execution_destinations SET bytes_uploaded=77, started_at='2026-01-01T00:00:00Z'`); err != nil {
		t.Fatal(err)
	}
	if err := s.Requeue(ctx, e.ID); err != nil {
		t.Fatal(err)
	}
	var bytes int64
	var started sql.NullString
	if err := db.QueryRow(`SELECT bytes_uploaded, started_at FROM execution_destinations WHERE id='d-fail'`).Scan(&bytes, &started); err != nil {
		t.Fatal(err)
	}
	if bytes != 0 || started.Valid {
		t.Fatalf("reset destination must clear progress: bytes=%d started=%v", bytes, started)
	}
	if err := db.QueryRow(`SELECT bytes_uploaded, started_at FROM execution_destinations WHERE id='d-ok'`).Scan(&bytes, &started); err != nil {
		t.Fatal(err)
	}
	if bytes != 77 || !started.Valid {
		t.Fatalf("succeeded destination must be untouched: bytes=%d started=%v", bytes, started)
	}
}

func TestTruncateToRuneBoundary(t *testing.T) {
	cases := []struct {
		in   string
		max  int
		want string
	}{
		{"aé", 3, "aé"}, // pas muat
		{"aéb", 2, "a"}, // rune 2-byte melintasi batas
		{"a€b", 3, "a"}, // rune 3-byte, batas di tengah
		{"a€b", 4, "a€"},
		{"a\U0001F600b", 4, "a"}, // rune 4-byte
		{"a\U0001F600b", 5, "a\U0001F600"},
		{"é", 1, ""}, // tidak ada rune utuh yang muat
		{"abc", 0, ""},
	}
	for _, c := range cases {
		got := truncateTo(c.in, c.max)
		if got != c.want || !utf8.ValidString(got) || len(got) > c.max {
			t.Fatalf("truncateTo(%q,%d) = %q want %q", c.in, c.max, got, c.want)
		}
	}
}

func TestMarkDestFailedTruncatesAtBoundary(t *testing.T) {
	s, db := newStore(t)
	seedAccount(t, db, "acc1")
	ctx := context.Background()
	e := failedWithArtifact(t, s, db, "j1", "a1")
	seedDest(t, db, "d1", e.ID, "acc1", "uploading", 1)
	read := func() string {
		_, _, msg := destState(t, db, "d1")
		return msg
	}
	reset := func() {
		if _, err := db.Exec(`UPDATE execution_destinations SET status='uploading' WHERE id='d1'`); err != nil {
			t.Fatal(err)
		}
	}
	exact := strings.Repeat("a", maxErrLen)
	if err := s.MarkDestFailed(ctx, "d1", exact, nil); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != exact {
		t.Fatalf("2000-byte message must be stored whole, got %d bytes", len(got))
	}
	reset()
	if err := s.MarkDestFailed(ctx, "d1", exact+"b", nil); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != exact {
		t.Fatalf("2001-byte message must be cut to %d, got %d", maxErrLen, len(got))
	}
	reset()
	straddle := strings.Repeat("a", maxErrLen-1) + "étail" // rune 2-byte melintasi batas 2000
	if err := s.MarkDestFailed(ctx, "d1", straddle, nil); err != nil {
		t.Fatal(err)
	}
	got := read()
	if !utf8.ValidString(got) || got != strings.Repeat("a", maxErrLen-1) {
		t.Fatalf("straddling rune must be dropped: len=%d valid=%v", len(got), utf8.ValidString(got))
	}
}
