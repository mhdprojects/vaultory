package scheduler

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"vaultory/internal/domain"
	"vaultory/internal/executions"
	"vaultory/internal/jobs"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

type fakeJobs struct{ list []jobs.Job }

func (f *fakeJobs) ListScheduled(ctx context.Context) ([]jobs.Job, error) { return f.list, nil }

type fakeQueue struct {
	mu       sync.Mutex
	enqueued []string
	overlap  bool
	last     map[string]*time.Time
}

func (q *fakeQueue) Enqueue(ctx context.Context, jobID string, trig domain.Trigger, allowOverlap bool) (executions.Execution, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.overlap && !allowOverlap {
		return executions.Execution{}, executions.ErrOverlap
	}
	q.enqueued = append(q.enqueued, jobID+":"+string(trig))
	return executions.Execution{ID: "e", JobID: jobID}, nil
}

func (q *fakeQueue) LastQueuedAt(ctx context.Context, jobID string) (*time.Time, error) {
	return q.last[jobID], nil
}

func job(id, expr, tz string, created time.Time) jobs.Job {
	return jobs.Job{ID: id, Name: "Job " + id, ScheduleCron: expr, Timezone: tz, Enabled: true, CreatedAt: created}
}

func newSched(fj *fakeJobs, q *fakeQueue, policy string, now time.Time) (*Scheduler, *int) {
	woke := 0
	s := New(fj, q, func() { woke++ }, func(context.Context) string { return policy }, quiet())
	s.now = func() time.Time { return now }
	return s, &woke
}

func TestMissed(t *testing.T) {
	last := time.Date(2026, 3, 1, 3, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		spec string
		tz   string
		now  time.Time
		want bool
	}{
		{"before next fire", "0 2 * * *", "UTC", time.Date(2026, 3, 2, 1, 0, 0, 0, time.UTC), false},
		{"after next fire", "0 2 * * *", "UTC", time.Date(2026, 3, 2, 3, 0, 0, 0, time.UTC), true},
		{"timezone shifts the fire time", "0 2 * * *", "Asia/Jakarta", time.Date(2026, 3, 1, 20, 0, 0, 0, time.UTC), true}, // 03:00 WIB
		{"descriptor", "@hourly", "UTC", time.Date(2026, 3, 1, 4, 30, 0, 0, time.UTC), true},
	}
	for _, c := range cases {
		got, err := Missed(c.spec, c.tz, last, c.now)
		if err != nil || got != c.want {
			t.Errorf("%s: got %v err=%v, want %v", c.name, got, err, c.want)
		}
	}
	if _, err := Missed("garbage", "UTC", last, last); err == nil {
		t.Error("invalid spec must error")
	}
	if _, err := Missed("0 2 * * *", "Mars/Base", last, last); err == nil {
		t.Error("invalid timezone must error")
	}
}

func TestSyncRegistersValidJobsAndSkipsInvalid(t *testing.T) {
	now := time.Now()
	fj := &fakeJobs{list: []jobs.Job{
		job("a", "0 2 * * *", "UTC", now),
		job("b", "@every 1h", "Asia/Jakarta", now),
		job("bad", "not cron", "UTC", now),
		job("badtz", "0 2 * * *", "Mars/Base", now),
	}}
	s, _ := newSched(fj, &fakeQueue{}, "skip", now)
	s.start()
	defer s.Stop()
	if err := s.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := s.Count(); got != 2 {
		t.Fatalf("registered %d entries, want 2", got)
	}
	// ubah daftar job: satu dihapus
	fj.list = fj.list[:1]
	s.Sync(context.Background())
	if got := s.Count(); got != 1 {
		t.Fatalf("after resync %d entries, want 1", got)
	}
}

func TestNextRunReturnsEarliest(t *testing.T) {
	now := time.Now()
	fj := &fakeJobs{list: []jobs.Job{
		job("soon", "@every 1m", "UTC", now),
		job("later", "@every 1h", "UTC", now),
	}}
	s, _ := newSched(fj, &fakeQueue{}, "skip", now)
	s.start()
	defer s.Stop()
	s.Sync(context.Background())
	at, name, ok := s.NextRun()
	if !ok || name != "Job soon" || at.After(now.Add(2*time.Minute)) {
		t.Fatalf("next = %v %q %v", at, name, ok)
	}
	empty, _ := newSched(&fakeJobs{}, &fakeQueue{}, "skip", now)
	if _, _, ok := empty.NextRun(); ok {
		t.Fatal("no jobs: NextRun must report false")
	}
}

func TestTriggerEnqueuesAndWakes(t *testing.T) {
	q := &fakeQueue{}
	s, woke := newSched(&fakeJobs{}, q, "skip", time.Now())
	s.trigger(context.Background(), job("a", "@daily", "UTC", time.Now()), "schedule")
	if len(q.enqueued) != 1 || q.enqueued[0] != "a:schedule" || *woke != 1 {
		t.Fatalf("enqueued=%v woke=%d", q.enqueued, *woke)
	}
}

func TestTriggerOverlapIsSkippedQuietly(t *testing.T) {
	q := &fakeQueue{overlap: true}
	s, woke := newSched(&fakeJobs{}, q, "skip", time.Now())
	s.trigger(context.Background(), job("a", "@daily", "UTC", time.Now()), "schedule")
	if len(q.enqueued) != 0 || *woke != 0 {
		t.Fatalf("overlap must not enqueue: %v woke=%d", q.enqueued, *woke)
	}
	j := job("b", "@daily", "UTC", time.Now())
	j.AllowOverlap = true
	s.trigger(context.Background(), j, "schedule")
	if len(q.enqueued) != 1 {
		t.Fatal("allow_overlap must enqueue even with an active run")
	}
}

func TestCatchUpRunOnce(t *testing.T) {
	now := time.Date(2026, 3, 5, 12, 0, 0, 0, time.UTC)
	old := now.AddDate(0, 0, -3)
	recent := now.Add(-time.Hour)
	fj := &fakeJobs{list: []jobs.Job{
		job("stale", "0 2 * * *", "UTC", old),                      // terakhir 3 hari lalu → terlewat
		job("fresh", "0 2 * * *", "UTC", old),                      // baru jalan 1 jam lalu → tidak terlewat
		job("never", "0 2 * * *", "UTC", now.Add(-30*time.Minute)), // dibuat 30 menit lalu, belum ada jadwal lewat
	}}
	q := &fakeQueue{last: map[string]*time.Time{"fresh": &recent}}
	s, woke := newSched(fj, q, "run_once", now)
	s.catchUp(context.Background())
	if len(q.enqueued) != 1 || q.enqueued[0] != "stale:schedule" || *woke != 1 {
		t.Fatalf("enqueued=%v woke=%d", q.enqueued, *woke)
	}
}

func TestCatchUpSkipPolicyDoesNothing(t *testing.T) {
	now := time.Date(2026, 3, 5, 12, 0, 0, 0, time.UTC)
	fj := &fakeJobs{list: []jobs.Job{job("stale", "0 2 * * *", "UTC", now.AddDate(0, 0, -3))}}
	q := &fakeQueue{}
	s, _ := newSched(fj, q, "skip", now)
	s.catchUp(context.Background())
	if len(q.enqueued) != 0 {
		t.Fatalf("skip policy must not enqueue: %v", q.enqueued)
	}
}

type panicQueue struct{ fakeQueue }

func (q *panicQueue) Enqueue(ctx context.Context, jobID string, trig domain.Trigger, allowOverlap bool) (executions.Execution, error) {
	panic("boom")
}

func TestCronJobRecoversFromPanic(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	s := New(&fakeJobs{}, &panicQueue{}, nil, func(context.Context) string { return "skip" }, log)
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("panic escaped the cron job: %v", r)
			}
		}()
		s.cronJob(job("a", "@daily", "UTC", time.Now())).Run()
	}()
	if !strings.Contains(buf.String(), "panic") {
		t.Fatalf("panic must be logged, log=%q", buf.String())
	}
}

type errLastQueue struct{ fakeQueue }

func (q *errLastQueue) LastQueuedAt(ctx context.Context, jobID string) (*time.Time, error) {
	return nil, errors.New("db closed")
}

func TestCatchUpSkipsJobWhenLastQueuedAtFails(t *testing.T) {
	now := time.Date(2026, 3, 5, 12, 0, 0, 0, time.UTC)
	fj := &fakeJobs{list: []jobs.Job{job("stale", "0 2 * * *", "UTC", now.AddDate(0, 0, -3))}}
	q := &errLastQueue{}
	var buf bytes.Buffer
	s := New(fj, q, nil, func(context.Context) string { return "run_once" }, slog.New(slog.NewTextHandler(&buf, nil)))
	s.now = func() time.Time { return now }
	s.catchUp(context.Background())
	if len(q.enqueued) != 0 {
		t.Fatalf("LastQueuedAt error must skip the job, enqueued=%v", q.enqueued)
	}
	if !strings.Contains(buf.String(), "db closed") {
		t.Fatalf("LastQueuedAt error must be logged, log=%q", buf.String())
	}
}

func TestCatchUpLogsInvalidSchedule(t *testing.T) {
	now := time.Date(2026, 3, 5, 12, 0, 0, 0, time.UTC)
	fj := &fakeJobs{list: []jobs.Job{job("bad", "not cron", "UTC", now.AddDate(0, 0, -3))}}
	q := &fakeQueue{}
	var buf bytes.Buffer
	s := New(fj, q, nil, func(context.Context) string { return "run_once" }, slog.New(slog.NewTextHandler(&buf, nil)))
	s.now = func() time.Time { return now }
	s.catchUp(context.Background())
	if len(q.enqueued) != 0 || !strings.Contains(buf.String(), "job=") {
		t.Fatalf("invalid schedule must be logged and skipped: enqueued=%v log=%q", q.enqueued, buf.String())
	}
}
