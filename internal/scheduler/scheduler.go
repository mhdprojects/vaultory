// Package scheduler memicu job terjadwal: callback cron hanya meng-enqueue eksekusi.
package scheduler

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/robfig/cron/v3"

	"vaultory/internal/domain"
	"vaultory/internal/executions"
	"vaultory/internal/jobs"
	"vaultory/internal/settings"
)

var parser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

type JobSource interface {
	ListScheduled(ctx context.Context) ([]jobs.Job, error)
}

type Queue interface {
	Enqueue(ctx context.Context, jobID string, trigger domain.Trigger, allowOverlap bool) (executions.Execution, error)
	LastQueuedAt(ctx context.Context, jobID string) (*time.Time, error)
}

type entry struct {
	id   cron.EntryID
	name string
}

type Scheduler struct {
	jobs   JobSource
	q      Queue
	wake   func()
	policy func(ctx context.Context) string // "run_once" | "skip"
	log    *slog.Logger
	now    func() time.Time

	mu      sync.Mutex
	c       *cron.Cron
	entries map[string]entry
}

func New(j JobSource, q Queue, wake func(), policy func(ctx context.Context) string, log *slog.Logger) *Scheduler {
	return &Scheduler{jobs: j, q: q, wake: wake, policy: policy, log: log, now: time.Now, entries: map[string]entry{}}
}

func specFor(expr, tz string) string {
	if tz == "" {
		tz = "UTC"
	}
	return "CRON_TZ=" + tz + " " + expr
}

// Missed true bila ada waktu jadwal yang jatuh di antara last dan now.
func Missed(expr, tz string, last, now time.Time) (bool, error) {
	if _, err := time.LoadLocation(tz); err != nil {
		return false, err
	}
	sched, err := parser.Parse(specFor(expr, tz))
	if err != nil {
		return false, err
	}
	next := sched.Next(last)
	return !next.After(now), nil
}

func (s *Scheduler) start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.c == nil {
		s.c = cron.New(cron.WithParser(parser))
		s.c.Start()
	}
}

// Start menyalakan cron, memuat jadwal, lalu menjalankan catch-up jadwal yang terlewat (sesuai kebijakan).
func (s *Scheduler) Start(ctx context.Context) error {
	s.start()
	if err := s.Sync(ctx); err != nil {
		return err
	}
	s.catchUp(ctx)
	return nil
}

// Stop menghentikan cron dan menunggu callback yang sedang berjalan.
func (s *Scheduler) Stop() {
	s.mu.Lock()
	c := s.c
	s.mu.Unlock()
	if c != nil {
		<-c.Stop().Done()
	}
}

// Sync membangun ulang entri cron dari daftar job aktif yang terjadwal. Aman dipanggil berulang.
func (s *Scheduler) Sync(ctx context.Context) error {
	list, err := s.jobs.ListScheduled(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.c == nil {
		return errors.New("scheduler not started")
	}
	for _, e := range s.entries {
		s.c.Remove(e.id)
	}
	s.entries = map[string]entry{}
	for _, j := range list {
		j := j
		sched, err := parser.Parse(specFor(j.ScheduleCron, j.Timezone))
		if err != nil {
			s.log.Error("invalid schedule, job skipped", "job", j.Name, "schedule", j.ScheduleCron, "timezone", j.Timezone, "error", err)
			continue
		}
		id := s.c.Schedule(sched, s.cronJob(j))
		s.entries[j.ID] = entry{id: id, name: j.Name}
	}
	return nil
}

func (s *Scheduler) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.entries)
}

// NextRun mengembalikan waktu eksekusi terdekat di antara semua job terjadwal.
func (s *Scheduler) NextRun() (time.Time, string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var best time.Time
	var name string
	found := false
	if s.c == nil {
		return best, name, false
	}
	names := make(map[cron.EntryID]string, len(s.entries))
	for _, e := range s.entries {
		names[e.id] = e.name
	}
	for _, ce := range s.c.Entries() {
		n, ok := names[ce.ID]
		if !ok || ce.Next.IsZero() {
			continue
		}
		if !found || ce.Next.Before(best) {
			best, name, found = ce.Next, n, true
		}
	}
	return best, name, found
}

// slogCron menyesuaikan slog.Logger ke antarmuka cron.Logger.
type slogCron struct{ log *slog.Logger }

func (l slogCron) Info(msg string, kv ...any) { l.log.Info("cron: "+msg, kv...) }
func (l slogCron) Error(err error, msg string, kv ...any) {
	l.log.Error("cron: "+msg, append(kv, "error", err)...)
}

// cronJob membungkus trigger dengan pemulihan panic agar panic di callback tidak menjatuhkan proses.
func (s *Scheduler) cronJob(j jobs.Job) cron.Job {
	return cron.NewChain(cron.Recover(slogCron{s.log})).Then(cron.FuncJob(func() {
		s.trigger(context.Background(), j, domain.TriggerSchedule)
	}))
}

func (s *Scheduler) trigger(ctx context.Context, j jobs.Job, trig domain.Trigger) {
	_, err := s.q.Enqueue(ctx, j.ID, trig, j.AllowOverlap)
	switch {
	case errors.Is(err, executions.ErrOverlap):
		s.log.Info("scheduled run skipped: job already queued or running", "job", j.Name)
	case err != nil:
		s.log.Error("enqueue scheduled run", "job", j.Name, "error", err)
	default:
		s.log.Info("scheduled run enqueued", "job", j.Name, "trigger", string(trig))
		if s.wake != nil {
			s.wake()
		}
	}
}

// catchUp: bila kebijakan "run_once", job yang jadwalnya terlewat saat aplikasi mati dijalankan satu kali.
func (s *Scheduler) catchUp(ctx context.Context) {
	if s.policy(ctx) != settings.PolicyRunOnce {
		return
	}
	list, err := s.jobs.ListScheduled(ctx)
	if err != nil {
		s.log.Error("catch-up: list jobs", "error", err)
		return
	}
	now := s.now()
	for _, j := range list {
		// Sengaja: LastQueuedAt mencakup semua trigger (termasuk manual), sehingga run manual setelah
		// jadwal terakhir juga dianggap "sudah jalan". Job yang belum pernah jalan memakai CreatedAt sebagai dasar.
		last := j.CreatedAt
		l, err := s.q.LastQueuedAt(ctx, j.ID)
		if err != nil {
			s.log.Error("catch-up: last queued time, job skipped", "job", j.Name, "error", err)
			continue
		}
		if l != nil && l.After(last) {
			last = *l
		}
		missed, err := Missed(j.ScheduleCron, j.Timezone, last, now)
		if err != nil {
			s.log.Error("catch-up: invalid schedule, job skipped", "job", j.Name, "schedule", j.ScheduleCron, "timezone", j.Timezone, "error", err)
			continue
		}
		if missed {
			s.log.Info("catching up missed schedule", "job", j.Name)
			s.trigger(ctx, j, domain.TriggerSchedule)
		}
	}
}
